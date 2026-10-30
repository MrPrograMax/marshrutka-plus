package repositories

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

func allocationCars(capacities ...int) []allocationTrip {
	var trips []allocationTrip
	for i, capacity := range capacities {
		trips = append(trips, allocationTrip{d: models.Dispatch{VehicleID: int64(i + 1), DriverID: int64(i + 1), Capacity: capacity}})
	}
	return trips
}

func allocationGroups(seats ...int) []models.Booking {
	var bookings []models.Booking
	for i, n := range seats {
		bookings = append(bookings, models.Booking{ID: int64(i + 1), Seats: n, Region: models.RegionTalnakh})
	}
	return bookings
}

func TestAllocationFleetObjectives(t *testing.T) {
	for _, tc := range []struct {
		name       string
		groups     []int
		cars       []int
		want       []int
		unassigned int
	}{
		{"one large instead of two small", []int{4, 4}, []int{4, 4, 8}, []int{8}, 0},
		{"six fit six", []int{3, 3}, []int{4, 6, 8}, []int{6}, 0},
		{"small demand preserves large car", []int{3}, []int{8, 6, 4}, []int{4}, 0},
		{"fewer empty seats after car count", []int{6, 6}, []int{8, 6, 6}, []int{6, 6}, 0},
		{"whole groups need a different packing", []int{4, 3, 3}, []int{6, 4}, []int{4, 6}, 0},
		{"oversize group does not inflate car", []int{9, 3}, []int{4, 8}, []int{4}, 1},
		{"groups cannot be split", []int{5}, []int{4, 4}, nil, 1},
		{"no fleet", []int{2}, nil, nil, 1},
		{"no demand", nil, []int{4, 8}, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bookings, cars := allocationGroups(tc.groups...), allocationCars(tc.cars...)
			sortAllocationBookings(bookings, models.Departure)
			choices, limited, err := planAllocation(context.Background(), bookings, cars, models.Departure)
			if err != nil || limited {
				t.Fatalf("plan: limited=%v err=%v", limited, err)
			}
			used, pending := map[int]int{}, 0
			for i, j := range choices {
				if j < 0 {
					pending++
				} else {
					used[j] += bookings[i].Seats
				}
			}
			var capacities []int
			for j, seats := range used {
				if seats > cars[j].d.Capacity {
					t.Fatal("overflow")
				}
				capacities = append(capacities, cars[j].d.Capacity)
			}
			slices.Sort(capacities)
			if !slices.Equal(capacities, tc.want) || pending != tc.unassigned {
				t.Fatalf("capacities=%v pending=%d; want=%v pending=%d", capacities, pending, tc.want, tc.unassigned)
			}
		})
	}
}

func TestAllocationDistrictsAndSharedDrivers(t *testing.T) {
	bookings := allocationGroups(2, 3, 3)
	bookings[0].Region, bookings[1].Region = models.RegionKayerkan, models.RegionCenter
	sortAllocationBookings(bookings, models.Departure)
	if bookings[0].Region != models.RegionTalnakh || bookings[1].Region != models.RegionCenter || bookings[2].Region != models.RegionKayerkan {
		t.Fatal("wrong pickup priority")
	}
	for _, tc := range []struct {
		name      string
		direction models.FlightDirection
		cars      []allocationTrip
		want      []bool
	}{
		{"departure pools districts", models.Departure, allocationCars(8), []bool{true, true, true}},
		{"arrival keeps districts separate", models.Arrival, allocationCars(8), []bool{true, false, false}},
		{"shortage prioritizes Talnakh then center", models.Departure, allocationCars(6), []bool{true, true, false}},
		{"shortage prioritizes Talnakh even over more seats elsewhere", models.Departure, allocationCars(4), []bool{true, false, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			choices, _, err := planAllocation(context.Background(), bookings, tc.cars, tc.direction)
			if err != nil {
				t.Fatal(err)
			}
			for i, assigned := range tc.want {
				if (choices[i] >= 0) != assigned {
					t.Fatalf("choices=%v want assigned=%v", choices, tc.want)
				}
			}
		})
	}
	cars := allocationCars(4, 6)
	cars[1].d.DriverID = cars[0].d.DriverID
	choices, _, err := planAllocation(context.Background(), allocationGroups(4, 4), cars, models.Departure)
	if err != nil || (choices[0] >= 0 && choices[1] >= 0) {
		t.Fatalf("shared driver assigned twice: %v, %v", choices, err)
	}
}

func TestAllocationLargeInputAndCancellation(t *testing.T) {
	groups := make([]int, 120)
	for i := range groups {
		groups[i] = 1
	}
	bookings, cars := allocationGroups(groups...), allocationCars(8, 8, 6, 4)
	choices, limited, err := planAllocation(context.Background(), bookings, cars, models.Departure)
	if err != nil || !limited {
		t.Fatalf("expected bounded search: %v, %v", limited, err)
	}
	used := make([]int, len(cars))
	for i, j := range choices {
		if j >= 0 {
			used[j] += bookings[i].Seats
		}
	}
	for j, n := range used {
		if n != cars[j].d.Capacity {
			t.Fatalf("fallback failed to fill car: %v", used)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := planAllocation(ctx, bookings, cars, models.Departure); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled search: %v", err)
	}
}

// На небольших наборах сверяем результат с полным перебором всех назначений,
// независимо от отсечений и жадного начального плана основного алгоритма.
func TestAllocationMatchesExhaustivePlans(t *testing.T) {
	rng := rand.New(rand.NewPCG(17, 42))
	regions := []models.Region{models.RegionTalnakh, models.RegionCenter, models.RegionKayerkan}
	for trial := range 80 {
		direction := models.Departure
		if trial%2 == 0 {
			direction = models.Arrival
		}
		bookings := allocationGroups(1, 1, 1, 1, 1)
		for i := range bookings {
			bookings[i].Seats = 1 + rng.IntN(5)
			bookings[i].Region = regions[rng.IntN(3)]
		}
		cars := allocationCars(2+rng.IntN(7), 2+rng.IntN(7), 2+rng.IntN(7))
		if trial%3 == 0 {
			cars[1].d.DriverID = cars[0].d.DriverID
		}
		sortAllocationBookings(bookings, direction)
		value := func(choices []int) ([5]int, bool) {
			var score [5]int
			used, districts, drivers := map[int]int{}, map[int]models.Region{}, map[int64]int{}
			for i, j := range choices {
				if j < 0 {
					continue
				}
				b := bookings[i]
				used[j] += b.Seats
				if used[j] > cars[j].d.Capacity {
					return score, false
				}
				if previous, ok := drivers[cars[j].d.DriverID]; ok && previous != j {
					return score, false
				}
				drivers[cars[j].d.DriverID] = j
				if direction == models.Arrival {
					if previous, ok := districts[j]; ok && previous != b.Region {
						return score, false
					}
					districts[j] = b.Region
					score[0] += b.Seats
				} else {
					for k, region := range regions {
						if b.Region == region {
							score[k] += b.Seats
						}
					}
				}
			}
			for j := range used {
				score[3]--
				score[4] -= cars[j].d.Capacity
			}
			return score, true
		}
		var optimum [5]int
		all := make([]int, len(bookings))
		var enumerate func(int)
		enumerate = func(i int) {
			if i == len(all) {
				if score, valid := value(all); valid && slices.Compare(score[:], optimum[:]) > 0 {
					optimum = score
				}
				return
			}
			for j := -1; j < len(cars); j++ {
				all[i] = j
				enumerate(i + 1)
			}
		}
		enumerate(0)
		choices, limited, err := planAllocation(context.Background(), bookings, cars, direction)
		score, valid := value(choices)
		if err != nil || limited || !valid || score != optimum {
			t.Fatalf("trial %d: score=%v optimum=%v valid=%v limited=%v err=%v", trial, score, optimum, valid, limited, err)
		}
	}
}
