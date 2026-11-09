package repositories

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

func (h *capacityFixture) car(capacity int) (int64, int64) {
	h.t.Helper()
	driver, err := NewPostgresDriverRepository(h.db).Create(h.ctx, &models.Driver{Name: "[test] Водитель", Phone: "test"})
	capacityMust(h.t, err)
	vehicle, err := h.vehicles.Create(h.ctx, &models.Vehicle{Plate: fmt.Sprintf("[test] car-%d", driver), Capacity: capacity, DefaultDriverID: &driver})
	capacityMust(h.t, err)
	return vehicle, driver
}

func (h *capacityFixture) otherFlight(direction models.FlightDirection) int64 {
	h.t.Helper()
	f := sampleFlight()
	f.Direction = direction
	f.Number = "104"
	f.ScheduledAt = f.ScheduledAt.Add(10 * time.Hour)
	id, err := NewPostgresFlightRepository(h.db).Upsert(h.ctx, f)
	capacityMust(h.t, err)
	return id
}

func planningWindow() (time.Time, time.Time) {
	start := sampleFlight().ScheduledAt
	return start, start.Add(time.Hour)
}

func TestFlightDirectionsAndPickup(t *testing.T) {
	h := newCapacityFixture(t)
	repo := NewPostgresFlightRepository(h.db)
	f := sampleFlight()
	f.Direction = models.Departure
	departure, err := repo.Upsert(h.ctx, f)
	capacityMust(t, err)
	if departure == h.flight {
		t.Fatal("opposite directions merged")
	}
	for _, tc := range []struct {
		flight int64
		pickup time.Time
		want   error
	}{
		{departure, f.ScheduledAt.Add(-time.Hour), nil},
		{departure, f.ScheduledAt, ErrPickupTime},
		{departure, f.ScheduledAt.Add(time.Hour), ErrPickupTime},
		{h.flight, f.ScheduledAt.Add(-time.Hour), ErrPickupTime},
	} {
		id, err := h.bookings.Create(h.ctx, &models.Booking{FlightID: tc.flight, Seats: 1, Phone: "test", DropoffAddr: "test", Region: models.RegionCenter, Channel: models.ChannelPhone, PickupAt: &tc.pickup})
		if !errors.Is(err, tc.want) {
			t.Fatalf("pickup: %v, want %v", err, tc.want)
		}
		if err == nil {
			b := h.get(id)
			if b.Direction != models.Departure || b.PickupAt == nil || !b.PickupAt.Equal(tc.pickup) {
				t.Fatal("pickup/direction not persisted")
			}
		}
	}
	f.ScheduledAt = f.ScheduledAt.Add(-2 * time.Hour)
	if _, err := repo.Upsert(h.ctx, f); !errors.Is(err, ErrInvalidWindow) {
		t.Fatalf("invalid reschedule: %v", err)
	}
	got, err := repo.Get(h.ctx, departure)
	capacityMust(t, err)
	if !got.ScheduledAt.Equal(sampleFlight().ScheduledAt) {
		t.Fatal("rejected schedule persisted")
	}
}

func TestAutoAllocationPreservesGroupsRegionsAndManualAssignments(t *testing.T) {
	h := newCapacityFixture(t)
	manual, _ := h.dispatch(3)
	kept := h.booking(2, &manual)
	small, _ := h.car(4)
	large, _ := h.car(8)
	a, b, c := h.booking(2, nil), h.booking(2, nil), h.booking(3, nil)
	c.Region = models.RegionTalnakh
	capacityMust(t, h.bookings.Edit(h.ctx, c, h.actor, ""))
	oversize := h.booking(9, nil)
	r, err := h.dispatches.AutoAllocate(h.ctx, h.flight)
	capacityMust(t, err)
	if r.Assigned != 3 || r.Created != 2 || len(r.Pending) != 1 || r.Pending[0] != oversize.ID {
		t.Fatalf("allocation: %+v", r)
	}
	if *h.get(kept.ID).DispatchID != manual {
		t.Fatal("manual assignment changed")
	}
	d1, err := h.dispatches.Get(h.ctx, *h.get(a.ID).DispatchID)
	capacityMust(t, err)
	d2, err := h.dispatches.Get(h.ctx, *h.get(c.ID).DispatchID)
	capacityMust(t, err)
	// Oversized group is left intact; the remaining center demand fits the smaller car.
	if d1.VehicleID != small || d2.VehicleID != large || *h.get(b.ID).DispatchID != d1.ID || h.used(d1.ID) != 4 || h.used(d2.ID) != 3 {
		t.Fatalf("unexpected cars/groups: %+v %+v", d1, d2)
	}
	r, err = h.dispatches.AutoAllocate(h.ctx, h.flight)
	capacityMust(t, err)
	if r.Assigned != 0 || r.Created != 0 || len(r.Pending) != 1 {
		t.Fatalf("repeat: %+v", r)
	}
}

func (h *capacityFixture) bookingInRegion(seats int, region models.Region, dispatch *int64) *models.Booking {
	h.t.Helper()
	b := h.booking(seats, dispatch)
	b.Region = region
	capacityMust(h.t, h.bookings.Edit(h.ctx, b, h.actor, ""))
	return h.get(b.ID)
}

func TestDepartureAllocationPoolsDistrictsIntoOneLargeCar(t *testing.T) {
	h := newCapacityFixture(t)
	h.flight = h.otherFlight(models.Departure)
	h.car(4)
	h.car(4)
	large, _ := h.car(8)
	// Созданы в обратном порядке: приоритет не должен зависеть от ID заявки.
	kayerkan := h.bookingInRegion(2, models.RegionKayerkan, nil)
	center := h.bookingInRegion(3, models.RegionCenter, nil)
	talnakh := h.bookingInRegion(3, models.RegionTalnakh, nil)
	results := make([]AllocationResult, 10)
	expectConcurrent(t, concurrentCalls(10, func(i int) error {
		var err error
		results[i], err = h.dispatches.AutoAllocate(h.ctx, h.flight)
		return err
	}), 10, nil)
	assigned, created := 0, 0
	for _, r := range results {
		assigned += r.Assigned
		created += r.Created
	}
	if assigned != 3 || created != 1 {
		t.Fatalf("concurrent pooling: assigned=%d created=%d", assigned, created)
	}
	d, err := h.dispatches.Get(h.ctx, *h.get(talnakh.ID).DispatchID)
	capacityMust(t, err)
	if d.VehicleID != large || d.AutoRegion != models.RegionTalnakh || h.used(d.ID) != 8 {
		t.Fatalf("unexpected pooled car: %+v", d)
	}
	for _, b := range []*models.Booking{kayerkan, center} {
		if *h.get(b.ID).DispatchID != d.ID {
			t.Fatal("districts were split into separate cars")
		}
	}
	stops := []models.Booking{*kayerkan, *center, *talnakh}
	models.SortStops(stops, models.Departure)
	if stops[0].ID != talnakh.ID || stops[1].ID != center.ID || stops[2].ID != kayerkan.ID {
		t.Fatal("wrong default route order")
	}
}

func TestDepartureAllocationMinimizesWasteAndPreservesMixedManualTrip(t *testing.T) {
	t.Run("two six-seat cars instead of eight plus six", func(t *testing.T) {
		h := newCapacityFixture(t)
		h.flight = h.otherFlight(models.Departure)
		large, _ := h.car(8)
		h.car(6)
		h.car(6)
		bs := []*models.Booking{h.booking(6, nil), h.booking(6, nil)}
		r, err := h.dispatches.AutoAllocate(h.ctx, h.flight)
		capacityMust(t, err)
		if r.Created != 2 || r.Assigned != 2 || r.SearchLimited {
			t.Fatalf("allocation: %+v", r)
		}
		for _, b := range bs {
			d, err := h.dispatches.Get(h.ctx, *h.get(b.ID).DispatchID)
			capacityMust(t, err)
			if d.VehicleID == large || d.Capacity != 6 {
				t.Fatal("unnecessarily used the eight-seat car")
			}
		}
	})
	t.Run("top up mixed manual trip without moving passengers", func(t *testing.T) {
		h := newCapacityFixture(t)
		h.flight = h.otherFlight(models.Departure)
		manual, _ := h.dispatch(6)
		kept := []*models.Booking{h.bookingInRegion(1, models.RegionTalnakh, &manual), h.bookingInRegion(1, models.RegionCenter, &manual)}
		h.car(8)
		bs := []*models.Booking{h.bookingInRegion(2, models.RegionTalnakh, nil), h.bookingInRegion(1, models.RegionCenter, nil), h.bookingInRegion(1, models.RegionKayerkan, nil)}
		r, err := h.dispatches.AutoAllocate(h.ctx, h.flight)
		capacityMust(t, err)
		if r.Created != 0 || r.Assigned != 3 || h.used(manual) != 6 {
			t.Fatalf("allocation: %+v", r)
		}
		for _, b := range append(kept, bs...) {
			if *h.get(b.ID).DispatchID != manual {
				t.Fatal("manual trip was not preserved")
			}
		}
	})
}

func TestDepartureAllocationShortageAndSharedDriver(t *testing.T) {
	h := newCapacityFixture(t)
	h.flight = h.otherFlight(models.Departure)
	_, driver := h.car(6)
	_, err := h.vehicles.Create(h.ctx, &models.Vehicle{Plate: "[test] same driver", Capacity: 4, DefaultDriverID: &driver})
	capacityMust(t, err)
	kayerkan := h.bookingInRegion(2, models.RegionKayerkan, nil)
	center := h.bookingInRegion(3, models.RegionCenter, nil)
	talnakh := h.bookingInRegion(3, models.RegionTalnakh, nil)
	r, err := h.dispatches.AutoAllocate(h.ctx, h.flight)
	capacityMust(t, err)
	if r.Assigned != 2 || r.Created != 1 || len(r.Pending) != 1 || r.Pending[0] != kayerkan.ID {
		t.Fatalf("priority/shared driver: %+v", r)
	}
	if h.get(kayerkan.ID).DispatchID != nil || *h.get(center.ID).DispatchID != *h.get(talnakh.ID).DispatchID {
		t.Fatal("incorrect district priority")
	}
	r, err = h.dispatches.AutoAllocate(h.ctx, h.flight)
	capacityMust(t, err)
	if r.Assigned != 0 || r.Created != 0 || len(r.Pending) != 1 {
		t.Fatalf("repeat must not reuse busy driver: %+v", r)
	}
}

func TestAutoAllocationUnavailableResources(t *testing.T) {
	h := newCapacityFixture(t)
	start, end := planningWindow()
	v, err := h.vehicles.Create(h.ctx, &models.Vehicle{Plate: "no driver", Capacity: 8})
	capacityMust(t, err)
	_, _ = v, err
	archived, driver := h.car(8)
	capacityMust(t, NewPostgresDriverRepository(h.db).SetActive(h.ctx, driver, false))
	_ = archived
	v, driver = h.car(8)
	other := h.otherFlight(models.Departure)
	_, err = h.dispatches.Create(h.ctx, &models.Dispatch{FlightID: other, VehicleID: v, DriverID: driver, StartsAt: &start, EndsAt: &end})
	capacityMust(t, err)
	// Another car shares the busy driver; it must also stay unavailable.
	_, err = h.vehicles.Create(h.ctx, &models.Vehicle{Plate: "shared driver", Capacity: 8, DefaultDriverID: &driver})
	capacityMust(t, err)
	b := h.booking(1, nil)
	r, err := h.dispatches.AutoAllocate(h.ctx, h.flight)
	capacityMust(t, err)
	if r.Assigned != 0 || r.Created != 0 || len(r.Pending) != 1 || r.Pending[0] != b.ID {
		t.Fatalf("busy/archived allocation: %+v", r)
	}
}

func TestConcurrentAutoAllocationAcrossDirections(t *testing.T) {
	h := newCapacityFixture(t)
	h.car(4)
	first := h.flight
	h.booking(2, nil)
	second := h.otherFlight(models.Departure)
	h.flight = second
	h.booking(2, nil)
	flights := []int64{first, second}
	results := make([]AllocationResult, 2)
	out := concurrentCalls(2, func(i int) error {
		var err error
		results[i], err = h.dispatches.AutoAllocate(h.ctx, flights[i])
		return err
	})
	expectConcurrent(t, out, 2, nil)
	if results[0].Assigned+results[1].Assigned != 1 || results[0].Created+results[1].Created != 1 {
		t.Fatalf("double reservation: %+v", results)
	}
}

func TestConcurrentAutoAllocationSameFlight(t *testing.T) {
	h := newCapacityFixture(t)
	h.car(4)
	for range 4 {
		h.booking(1, nil)
	}
	results := make([]AllocationResult, 10)
	out := concurrentCalls(10, func(i int) error {
		var err error
		results[i], err = h.dispatches.AutoAllocate(h.ctx, h.flight)
		return err
	})
	expectConcurrent(t, out, 10, nil)
	assigned, created := 0, 0
	for _, r := range results {
		assigned += r.Assigned
		created += r.Created
	}
	if assigned != 4 || created != 1 {
		t.Fatalf("concurrent allocation duplicated: assigned=%d created=%d", assigned, created)
	}
}

func TestAutoAllocationUsesOpenTripStatuses(t *testing.T) {
	for _, status := range []models.DispatchStatus{models.DispatchPlanned, models.DispatchDispatched, models.DispatchCompleted, models.DispatchCancelled} {
		t.Run(string(status), func(t *testing.T) {
			h := newCapacityFixture(t)
			v, driver := h.car(4)
			other := h.otherFlight(models.Arrival)
			// Даже прошедшее плановое время не освобождает незакрытую поездку.
			start, end := planningWindow()
			id, err := h.dispatches.Create(h.ctx, &models.Dispatch{FlightID: other, VehicleID: v, DriverID: driver, StartsAt: &start, EndsAt: &end})
			capacityMust(t, err)
			capacityMust(t, h.dispatches.UpdateStatus(h.ctx, id, status, nil))
			b := h.booking(1, nil)
			r, err := h.dispatches.AutoAllocate(h.ctx, h.flight)
			capacityMust(t, err)
			if status == models.DispatchPlanned || status == models.DispatchDispatched {
				if r.Assigned != 0 || len(r.Pending) != 1 || h.get(b.ID).DispatchID != nil {
					t.Fatalf("busy trip allocated: %+v", r)
				}
				capacityMust(t, h.dispatches.UpdateStatus(h.ctx, id, models.DispatchCancelled, nil))
				r, err = h.dispatches.AutoAllocate(h.ctx, h.flight)
				capacityMust(t, err)
			}
			if r.Assigned != 1 || r.Created != 1 {
				t.Fatalf("closed trip did not release resources: %+v", r)
			}
		})
	}
}

func TestAutoAllocationWithoutTimesAndReplacement(t *testing.T) {
	h := newCapacityFixture(t)
	h.flight = h.otherFlight(models.Departure)
	h.car(4)
	b := h.booking(2, nil)
	b.PickupAt = ptrTime(sampleFlight().ScheduledAt)
	capacityMust(t, h.bookings.Edit(h.ctx, b, h.actor, ""))
	r, err := h.dispatches.AutoAllocate(h.ctx, h.flight)
	capacityMust(t, err)
	if r.Assigned != 1 {
		t.Fatalf("allocation needs no window: %+v", r)
	}
	b = h.get(b.ID)
	d, err := h.dispatches.Get(h.ctx, *b.DispatchID)
	capacityMust(t, err)
	if d.StartsAt != nil || d.EndsAt != nil || b.PickupAt == nil {
		t.Fatal("auto invented a window or lost pickup")
	}
	v, driver := h.car(8)
	d.VehicleID, d.DriverID = v, driver
	capacityMust(t, h.dispatches.Edit(h.ctx, d))
	changed, err := h.dispatches.Get(h.ctx, d.ID)
	capacityMust(t, err)
	if changed.VehicleID != v || h.used(d.ID) != 2 {
		t.Fatal("replacement without time lost passengers")
	}
}

func TestAutoAllocationOnlyTopsUpPlannedTrips(t *testing.T) {
	h := newCapacityFixture(t)
	id, _ := h.dispatch(4)
	h.booking(1, &id)
	b := h.booking(1, nil)
	r, err := h.dispatches.AutoAllocate(h.ctx, h.flight)
	capacityMust(t, err)
	if r.Assigned != 1 || r.Created != 0 || *h.get(b.ID).DispatchID != id {
		t.Fatalf("planned trip not reused: %+v", r)
	}
	capacityMust(t, h.dispatches.UpdateStatus(h.ctx, id, models.DispatchDispatched, nil))
	late := h.booking(1, nil)
	r, err = h.dispatches.AutoAllocate(h.ctx, h.flight)
	capacityMust(t, err)
	if r.Assigned != 0 || len(r.Pending) != 1 || h.get(late.ID).DispatchID != nil {
		t.Fatal("auto added passengers to a dispatched car")
	}
}

func TestConcurrentAutoAndManualPlanning(t *testing.T) {
	h := newCapacityFixture(t)
	start, end := planningWindow()
	v, driver := h.car(4)
	h.booking(2, nil)
	other := h.otherFlight(models.Departure)
	out := concurrentCalls(2, func(i int) error {
		if i == 0 {
			_, err := h.dispatches.AutoAllocate(h.ctx, h.flight)
			return err
		}
		_, err := h.dispatches.Create(h.ctx, &models.Dispatch{FlightID: other, VehicleID: v, DriverID: driver, StartsAt: &start, EndsAt: &end})
		return err
	})
	for _, err := range out {
		if err != nil && !errors.Is(err, ErrResourceBusy) {
			t.Fatal(err)
		}
	}
	var n int
	capacityMust(t, h.db.QueryRowContext(h.ctx, `SELECT count(*) FROM dispatches`).Scan(&n))
	if n != 1 {
		t.Fatalf("manual/auto double booking: %d", n)
	}
}

func TestTripReplacementOverlapAndPickup(t *testing.T) {
	h := newCapacityFixture(t)
	start, end := planningWindow()
	v, driver := h.car(4)
	id, err := h.dispatches.Create(h.ctx, &models.Dispatch{FlightID: h.flight, VehicleID: v, DriverID: driver, StartsAt: &start, EndsAt: &end})
	capacityMust(t, err)
	b := h.booking(3, &id)
	other := h.otherFlight(models.Departure)
	v2, driver2 := h.car(2)
	for _, pair := range [][2]int64{{v, driver2}, {v2, driver}} {
		_, err = h.dispatches.Create(h.ctx, &models.Dispatch{FlightID: other, VehicleID: pair[0], DriverID: pair[1], StartsAt: &start, EndsAt: &end})
		if !errors.Is(err, ErrResourceBusy) {
			t.Fatalf("overlap accepted: %v", err)
		}
	}
	d, err := h.dispatches.Get(h.ctx, id)
	capacityMust(t, err)
	d.VehicleID, d.DriverID = v2, driver2
	if err := h.dispatches.Edit(h.ctx, d); !errors.Is(err, ErrCapacityExceeded) {
		t.Fatalf("undersized replacement: %v", err)
	}
	unchanged, err := h.dispatches.Get(h.ctx, id)
	capacityMust(t, err)
	if unchanged.VehicleID != v || *h.get(b.ID).DispatchID != id {
		t.Fatal("failed replacement lost assignment")
	}
	v3, driver3 := h.car(6)
	d.VehicleID, d.DriverID = v3, driver3
	capacityMust(t, h.dispatches.Edit(h.ctx, d))
	if err := h.dispatches.Edit(h.ctx, d); !errors.Is(err, ErrBookingConflict) {
		t.Fatalf("stale replacement: %v", err)
	}
	// Original resources are now free; touching boundaries do not overlap.
	_, err = h.dispatches.Create(h.ctx, &models.Dispatch{FlightID: other, VehicleID: v3, DriverID: driver3, StartsAt: &end, EndsAt: ptrTime(end.Add(time.Hour))})
	capacityMust(t, err)
	h.flight = other
	p := h.booking(1, nil)
	p.PickupAt = ptrTime(start.Add(-time.Minute))
	capacityMust(t, h.bookings.Edit(h.ctx, p, h.actor, ""))
	trip, err := h.dispatches.Create(h.ctx, &models.Dispatch{FlightID: other, VehicleID: v, DriverID: driver, StartsAt: &start, EndsAt: &end})
	capacityMust(t, err)
	if err := h.bookings.Assign(h.ctx, p.ID, &trip, h.get(p.ID).UpdatedAt); !errors.Is(err, ErrPickupTime) {
		t.Fatalf("pickup outside trip: %v", err)
	}
	result, err := h.dispatches.AutoAllocate(h.ctx, other)
	capacityMust(t, err)
	if result.Assigned != 1 || result.Created != 1 || *h.get(p.ID).DispatchID == trip {
		t.Fatalf("pickup must use a different compatible trip: %+v", result)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

func TestRouteReorderingVersions(t *testing.T) {
	h := newCapacityFixture(t)
	id, _ := h.dispatch(8)
	a, b := h.booking(1, &id), h.booking(1, &id)
	d, err := h.dispatches.Get(h.ctx, id)
	capacityMust(t, err)
	capacityMust(t, h.dispatches.MoveStop(h.ctx, id, b.ID, -1, d.UpdatedAt))
	if h.get(b.ID).RoutePosition != 1 || h.get(a.ID).RoutePosition != 2 {
		t.Fatal("order not stored")
	}
	if err := h.dispatches.MoveStop(h.ctx, id, b.ID, 1, d.UpdatedAt); !errors.Is(err, ErrBookingConflict) {
		t.Fatalf("stale route: %v", err)
	}
	d, err = h.dispatches.Get(h.ctx, id)
	capacityMust(t, err)
	h.booking(1, &id)
	if err := h.dispatches.MoveStop(h.ctx, id, b.ID, 1, d.UpdatedAt); !errors.Is(err, ErrBookingConflict) {
		t.Fatalf("passengers changed: %v", err)
	}
	all, err := h.bookings.ListByFlight(h.ctx, h.flight)
	capacityMust(t, err)
	for _, b := range all {
		capacityMust(t, h.bookings.UpdateStatus(h.ctx, b.ID, models.StatusCompleted))
	}
	capacityMust(t, h.dispatches.UpdateStatus(h.ctx, id, models.DispatchCompleted, nil))
	d, err = h.dispatches.Get(h.ctx, id)
	capacityMust(t, err)
	if err := h.dispatches.MoveStop(h.ctx, id, b.ID, 1, d.UpdatedAt); !errors.Is(err, ErrDispatchClosed) {
		t.Fatalf("closed route: %v", err)
	}
}
