package repositories

import (
	"context"
	"slices"
	"sort"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

func allocationRegion(region models.Region) int {
	switch region {
	case models.RegionTalnakh:
		return 0
	case models.RegionCenter:
		return 1
	default:
		return 2
	}
}

func sortAllocationBookings(bookings []models.Booking, direction models.FlightDirection) {
	sort.SliceStable(bookings, func(i, j int) bool {
		a, b := bookings[i], bookings[j]
		if a.Region != b.Region {
			if direction.ToAirport() {
				return allocationRegion(a.Region) < allocationRegion(b.Region)
			}
			return a.Region < b.Region
		}
		if a.Seats != b.Seats {
			return a.Seats > b.Seats
		}
		return a.ID < b.ID
	})
}

func allocationFits(trip allocationTrip, b models.Booking, direction models.FlightDirection) bool {
	if trip.d.Capacity-trip.used < b.Seats {
		return false
	}
	if !direction.ToAirport() && (trip.mixed || (trip.region != "" && trip.region != b.Region)) {
		return false
	}
	return b.PickupAt == nil || trip.d.StartsAt == nil ||
		(!b.PickupAt.Before(*trip.d.StartsAt) && b.PickupAt.Before(*trip.d.EndsAt))
}

type allocationScore struct {
	seats          [3]int
	cars, capacity int
}

func (s allocationScore) better(other allocationScore) bool {
	if c := slices.Compare(s.seats[:], other.seats[:]); c != 0 {
		return c > 0
	}
	if s.cars != other.cars {
		return s.cars < other.cars
	}
	return s.capacity < other.capacity
}

// planAllocation не меняет сохранённые назначения. Сначала сохраняем максимум
// спроса (в аэропорт — с приоритетом Талнаха, Центра, Кайеркана), затем уменьшаем
// число новых машин и их суммарную вместимость. При одинаковом спросе последнее
// равносильно минимуму пустых мест. Перебор ограничен, чтобы не держать общий
// замок планирования слишком долго; начальный жадный план всегда допустим.
func planAllocation(ctx context.Context, bookings []models.Booking, trips []allocationTrip, direction models.FlightDirection) ([]int, bool, error) {
	const maxNodes = 100000
	deadline := time.Now().Add(150 * time.Millisecond)
	trips = slices.Clone(trips)
	initial := slices.Clone(trips)
	choices := make([]int, len(bookings))
	for i := range choices {
		choices[i] = -1
	}
	if len(bookings) == 0 || len(trips) == 0 {
		return choices, false, ctx.Err()
	}
	opened := make([]bool, len(trips))
	drivers := map[int64]bool{}
	driverCounts := map[int64]int{}
	for i, t := range trips {
		opened[i] = t.d.ID != 0
		if opened[i] {
			drivers[t.d.DriverID] = true
		}
		driverCounts[t.d.DriverID]++
	}
	region := func(b models.Booking) int {
		if direction.ToAirport() {
			return allocationRegion(b.Region)
		}
		return 0
	}
	var score allocationScore
	assign := func(i, j int) {
		b, t := bookings[i], &trips[j]
		if !opened[j] {
			opened[j] = true
			drivers[t.d.DriverID] = true
			score.cars++
			score.capacity += t.d.Capacity
		}
		t.used += b.Seats
		if t.region == "" {
			t.region = b.Region
		}
		score.seats[region(b)] += b.Seats
		choices[i] = j
	}
	// Сначала готовый безопасный вариант: дополняем поездки, затем берём машину
	// под весь оставшийся совместимый спрос либо самую большую доступную.
	for i, b := range bookings {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		selected, demand := -1, 0
		for _, rest := range bookings[i:] {
			if direction.ToAirport() || rest.Region == b.Region {
				// Заведомо неподъёмная группа не должна завышать размер машины.
				for j, t := range trips {
					if (opened[j] || !drivers[t.d.DriverID]) && allocationFits(t, rest, direction) {
						demand += rest.Seats
						break
					}
				}
			}
		}
		for j, t := range trips {
			if (!opened[j] && drivers[t.d.DriverID]) || !allocationFits(t, b, direction) {
				continue
			}
			if selected == -1 {
				selected = j
				continue
			}
			previous := trips[selected]
			if opened[j] != opened[selected] {
				if opened[j] {
					selected = j
				}
			} else if opened[j] {
				if t.d.Capacity-t.used < previous.d.Capacity-previous.used {
					selected = j
				}
			} else if (t.d.Capacity >= demand && (previous.d.Capacity < demand || t.d.Capacity < previous.d.Capacity)) ||
				(t.d.Capacity < demand && previous.d.Capacity < demand && t.d.Capacity > previous.d.Capacity) {
				selected = j
			}
		}
		if selected >= 0 {
			assign(i, selected)
		}
	}
	best, bestScore := slices.Clone(choices), score
	if len(bookings) > 100 {
		return best, true, nil
	}
	trips = initial
	clear(drivers)
	for i, t := range trips {
		opened[i] = t.d.ID != 0
		if opened[i] {
			drivers[t.d.DriverID] = true
		}
	}
	for i := range choices {
		choices[i] = -1
	}
	score = allocationScore{}
	remaining := make([][3]int, len(bookings)+1)
	for i := len(bookings) - 1; i >= 0; i-- {
		remaining[i] = remaining[i+1]
		remaining[i][region(bookings[i])] += bookings[i].Seats
	}
	// Одинаковые свободные машины с независимыми водителями взаимозаменяемы.
	// Общего водителя сохраняем в ключе: его машины нельзя выбрать одновременно.
	type slotKey struct {
		capacity, used int
		region         models.Region
		existing, open bool
		driver         int64
		start, end     time.Time
	}
	nodes, limited := 0, false
	var visit func(int)
	visit = func(i int) {
		if limited {
			return
		}
		nodes++
		if nodes > maxNodes || (nodes%256 == 0 && (ctx.Err() != nil || time.Now().After(deadline))) {
			limited = true
			return
		}
		upper := score
		for r := range upper.seats {
			upper.seats[r] += remaining[i][r]
		}
		if !upper.better(bestScore) {
			return
		}
		if i == len(bookings) {
			bestScore = score
			copy(best, choices)
			return
		}
		b := bookings[i]
		seen := map[slotKey]bool{}
		for j, t := range trips {
			if (!opened[j] && drivers[t.d.DriverID]) || !allocationFits(t, b, direction) {
				continue
			}
			key := slotKey{capacity: t.d.Capacity, used: t.used, existing: t.d.ID != 0, open: opened[j]}
			if !direction.ToAirport() {
				key.region = t.region
			}
			if driverCounts[t.d.DriverID] > 1 {
				key.driver = t.d.DriverID
			}
			if t.d.StartsAt != nil {
				key.start, key.end = *t.d.StartsAt, *t.d.EndsAt
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			previous, wasOpen := score, opened[j]
			assign(i, j)
			visit(i + 1)
			trips[j], opened[j], score, choices[i] = t, wasOpen, previous, -1
			if !wasOpen {
				delete(drivers, t.d.DriverID)
			}
		}
		visit(i + 1)
	}
	visit(0)
	return best, limited, ctx.Err()
}
