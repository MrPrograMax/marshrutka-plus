package repositories

import (
	"errors"
	"testing"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

func TestActualTripOccupancyIgnoresPlannedEnd(t *testing.T) {
	for _, shared := range []string{"vehicle", "driver"} {
		t.Run(shared, func(t *testing.T) {
			h := newCapacityFixture(t)
			vehicle, driver := h.car(8)
			trips := make([]*models.Dispatch, 10)
			start, end := planningWindow()
			for i := range trips {
				v, dr := h.car(8)
				if shared == "vehicle" {
					v = vehicle
				} else {
					dr = driver
				}
				f := sampleFlight()
				f.YandexUID = nil
				f.Number = "parallel-" + time.Duration(i).String()
				flight, err := NewPostgresFlightRepository(h.db).Upsert(h.ctx, f)
				capacityMust(t, err)
				a, b := start.Add(time.Duration(i)*24*time.Hour), end.Add(time.Duration(i)*24*time.Hour)
				id, err := h.dispatches.Create(h.ctx, &models.Dispatch{FlightID: flight, VehicleID: v, DriverID: dr, StartsAt: &a, EndsAt: &b})
				capacityMust(t, err)
				trips[i], err = h.dispatches.Get(h.ctx, id)
				capacityMust(t, err)
			}
			now := time.Now()
			expectConcurrent(t, concurrentCalls(10, func(i int) error {
				return h.dispatches.TransitionStatus(h.ctx, trips[i].ID, models.DispatchDispatched, &now, trips[i].UpdatedAt)
			}), 1, ErrResourceBusy)
			var running int
			capacityMust(t, h.db.QueryRow(`SELECT count(*) FROM dispatches WHERE status='dispatched'`).Scan(&running))
			if running != 1 {
				t.Fatalf("running=%d", running)
			}
		})
	}
}

func TestRunningResourceCheckedOnCreateAndEdit(t *testing.T) {
	h := newCapacityFixture(t)
	v, dr := h.car(8)
	v2, dr2 := h.car(8)
	start, end := planningWindow()
	a, b := end.Add(time.Hour), end.Add(2*time.Hour)
	first, err := h.dispatches.Create(h.ctx, &models.Dispatch{FlightID: h.flight, VehicleID: v, DriverID: dr, StartsAt: &start, EndsAt: &end, Status: models.DispatchDispatched})
	capacityMust(t, err)
	other := h.otherFlight(models.Arrival)
	_, err = h.dispatches.Create(h.ctx, &models.Dispatch{FlightID: other, VehicleID: v, DriverID: dr2, StartsAt: &a, EndsAt: &b, Status: models.DispatchDispatched})
	if !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("running create: %v", err)
	}
	second, err := h.dispatches.Create(h.ctx, &models.Dispatch{FlightID: other, VehicleID: v2, DriverID: dr2, StartsAt: &a, EndsAt: &b, Status: models.DispatchDispatched})
	capacityMust(t, err)
	d, err := h.dispatches.Get(h.ctx, second)
	capacityMust(t, err)
	d.VehicleID = v
	if err = h.dispatches.Edit(h.ctx, d); !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("running edit: %v", err)
	}
	d.VehicleID = v2
	d.DriverID = dr
	if err = h.dispatches.Edit(h.ctx, d); !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("driver edit: %v", err)
	}
	d1, err := h.dispatches.Get(h.ctx, first)
	capacityMust(t, err)
	capacityMust(t, h.dispatches.TransitionStatus(h.ctx, first, models.DispatchCompleted, nil, d1.UpdatedAt))
	capacityMust(t, h.dispatches.Edit(h.ctx, d))
}

func TestCancelReturnsActiveBookingsAndPreservesHistory(t *testing.T) {
	h := newCapacityFixture(t)
	v, dr := h.car(8)
	trip, err := h.dispatches.Create(h.ctx, &models.Dispatch{FlightID: h.flight, VehicleID: v, DriverID: dr})
	capacityMust(t, err)
	active := h.booking(2, &trip)
	completed := h.booking(1, &trip)
	noShow := h.booking(1, &trip)
	capacityMust(t, h.bookings.UpdateStatus(h.ctx, completed.ID, models.StatusCompleted))
	capacityMust(t, h.bookings.UpdateStatus(h.ctx, noShow.ID, models.StatusNoShow))
	d, err := h.dispatches.Get(h.ctx, trip)
	capacityMust(t, err)
	capacityMust(t, h.dispatches.TransitionStatus(WithActor(h.ctx, h.actor), trip, models.DispatchCancelled, nil, d.UpdatedAt))
	got := h.get(active.ID)
	if got.DispatchID != nil || got.Status != active.Status || got.UpdatedAt.Equal(active.UpdatedAt) {
		t.Fatal("active booking stranded")
	}
	for _, b := range []*models.Booking{completed, noShow} {
		if got := h.get(b.ID); got.DispatchID == nil || *got.DispatchID != trip {
			t.Fatal("historical booking moved")
		}
	}
	var history int
	capacityMust(t, h.db.QueryRow(`SELECT count(*) FROM audit_events WHERE entity_type='bookings' AND entity_id=$1 AND actor_id=$2 AND (before_data->>'dispatch_id')::bigint=$3 AND after_data->>'dispatch_id' IS NULL`, active.ID, h.actor, trip).Scan(&history))
	if history != 1 {
		t.Fatalf("cancellation history=%d", history)
	}
	result, err := h.dispatches.AutoAllocate(h.ctx, h.flight)
	capacityMust(t, err)
	if result.Assigned != 1 || result.Created != 1 || len(result.Pending) != 0 {
		t.Fatalf("reallocation: %+v", result)
	}
	got = h.get(active.ID)
	if got.DispatchID == nil || *got.DispatchID == trip {
		t.Fatal("cancelled assignment reused")
	}
	newTrip, err := h.dispatches.Get(h.ctx, *got.DispatchID)
	capacityMust(t, err)
	if newTrip.VehicleID != v {
		t.Fatal("freed vehicle cannot serve same flight again")
	}
	if err = h.bookings.Assign(h.ctx, active.ID, &trip, active.UpdatedAt); !errors.Is(err, ErrBookingConflict) {
		t.Fatalf("stale assignment restored cancelled trip: %v", err)
	}
}

func TestCancelRaceWithAssignment(t *testing.T) {
	h := newCapacityFixture(t)
	trip, _ := h.dispatch(8)
	b := h.booking(2, nil)
	d, err := h.dispatches.Get(h.ctx, trip)
	capacityMust(t, err)
	out := concurrentCalls(2, func(i int) error {
		if i == 0 {
			return h.dispatches.TransitionStatus(h.ctx, trip, models.DispatchCancelled, nil, d.UpdatedAt)
		}
		return h.bookings.Assign(h.ctx, b.ID, &trip, b.UpdatedAt)
	})
	for _, err := range out {
		if err != nil && !errors.Is(err, ErrBookingConflict) {
			t.Fatal(err)
		}
	}
	current, err := h.dispatches.Get(h.ctx, trip)
	capacityMust(t, err)
	if current.Status == models.DispatchCancelled && h.get(b.ID).DispatchID != nil {
		t.Fatal("race stranded active booking")
	}
	if out[0] != nil && out[1] != nil {
		t.Fatal("neither concurrent command succeeded")
	}
}

func TestFleetRejectsStaleEditsAndArchive(t *testing.T) {
	h := newCapacityFixture(t)
	v, dr := h.car(8)
	before, err := h.vehicles.Get(h.ctx, v)
	capacityMust(t, err)
	results := concurrentCalls(10, func(i int) error { copy := *before; copy.Capacity = 6; return h.vehicles.Update(h.ctx, &copy) })
	expectConcurrent(t, results, 1, ErrFleetConflict)
	before.Name = "stale name"
	if err = h.vehicles.Update(h.ctx, before); !errors.Is(err, ErrFleetConflict) {
		t.Fatalf("stale vehicle edit=%v", err)
	}
	if err = h.vehicles.TransitionActive(h.ctx, v, false, before.UpdatedAt); !errors.Is(err, ErrFleetConflict) {
		t.Fatalf("stale archive=%v", err)
	}
	current, err := h.vehicles.Get(h.ctx, v)
	capacityMust(t, err)
	if current.Capacity != 6 || !current.Active {
		t.Fatal("stale action overwrote vehicle")
	}
	drivers := NewPostgresDriverRepository(h.db)
	driver, err := drivers.Get(h.ctx, dr)
	capacityMust(t, err)
	copy := *driver
	copy.Phone = "changed"
	capacityMust(t, drivers.Update(h.ctx, &copy))
	driver.Name = "stale name"
	if err = drivers.Update(h.ctx, driver); !errors.Is(err, ErrFleetConflict) {
		t.Fatalf("stale driver edit=%v", err)
	}
	currentDriver, err := drivers.Get(h.ctx, dr)
	capacityMust(t, err)
	capacityMust(t, drivers.TransitionActive(h.ctx, dr, false, currentDriver.UpdatedAt))
	if err = drivers.Update(h.ctx, currentDriver); !errors.Is(err, ErrFleetConflict) {
		t.Fatalf("edit undid archive=%v", err)
	}
}

func TestScheduleEditChecksVersionAndDeparturePickup(t *testing.T) {
	h := newCapacityFixture(t)
	h.flight = h.otherFlight(models.Departure)
	repo := NewPostgresFlightRepository(h.db)
	f, err := repo.Get(h.ctx, h.flight)
	capacityMust(t, err)
	b := h.booking(2, nil)
	pickup := f.ScheduledAt.Add(-2 * time.Hour)
	b.PickupAt = &pickup
	capacityMust(t, h.bookings.Edit(h.ctx, b, h.actor, ""))
	if err = repo.EditSchedule(h.ctx, f.ID, pickup, f.UpdatedAt); !errors.Is(err, ErrInvalidWindow) {
		t.Fatalf("invalid pickup accepted: %v", err)
	}
	got, err := repo.Get(h.ctx, f.ID)
	capacityMust(t, err)
	if !got.ScheduledAt.Equal(f.ScheduledAt) || !got.UpdatedAt.Equal(f.UpdatedAt) {
		t.Fatal("failed schedule edit was not rolled back")
	}
	expectConcurrent(t, concurrentCalls(10, func(i int) error { return repo.EditSchedule(h.ctx, f.ID, f.ScheduledAt.Add(time.Hour), f.UpdatedAt) }), 1, ErrBookingConflict)
}

func TestCompleteTripRequiresPassengerOutcomes(t *testing.T) {
	h := newCapacityFixture(t)
	trip, _ := h.dispatch(8)
	active := h.booking(1, &trip)
	capacityMust(t, h.dispatches.UpdateStatus(h.ctx, trip, models.DispatchDispatched, ptrTime(time.Now())))
	d, err := h.dispatches.Get(h.ctx, trip)
	capacityMust(t, err)
	err = h.dispatches.TransitionStatus(h.ctx, trip, models.DispatchCompleted, nil, d.UpdatedAt)
	if !errors.Is(err, ErrPendingPassengers) {
		t.Fatalf("completed unresolved trip: %v", err)
	}
	current, err := h.dispatches.Get(h.ctx, trip)
	capacityMust(t, err)
	if current.Status != models.DispatchDispatched || !current.UpdatedAt.Equal(d.UpdatedAt) {
		t.Fatal("failed closure changed trip")
	}
	capacityMust(t, h.bookings.UpdateStatus(h.ctx, active.ID, models.StatusCompleted))
	current, err = h.dispatches.Get(h.ctx, trip)
	capacityMust(t, err)
	capacityMust(t, h.dispatches.TransitionStatus(h.ctx, trip, models.DispatchCompleted, nil, current.UpdatedAt))
}
