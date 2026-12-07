package repositories

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

type capacityFixture struct {
	t                     *testing.T
	ctx                   context.Context
	db                    *sql.DB
	bookings              *PostgresBookingRepository
	vehicles              *PostgresVehicleRepository
	dispatches            *PostgresDispatchRepository
	flight, driver, actor int64
}

func newCapacityFixture(t *testing.T) *capacityFixture {
	t.Helper()
	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	h := &capacityFixture{t: t, ctx: ctx, db: db, bookings: NewPostgresBookingRepository(db), vehicles: NewPostgresVehicleRepository(db), dispatches: NewPostgresDispatchRepository(db)}
	var err error
	h.flight, err = NewPostgresFlightRepository(db).Upsert(ctx, sampleFlight())
	capacityMust(t, err)
	h.driver, err = NewPostgresDriverRepository(db).Create(ctx, &models.Driver{Name: "[test] Водитель", Phone: "+70000000000"})
	capacityMust(t, err)
	capacityMust(t, db.QueryRowContext(ctx, `INSERT INTO users(login,password_hash,role) VALUES ('capacity-test','unused','operator') RETURNING id`).Scan(&h.actor))
	return h
}

func capacityMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (h *capacityFixture) dispatch(capacity int) (int64, int64) {
	h.t.Helper()
	vid, err := h.vehicles.Create(h.ctx, &models.Vehicle{Plate: fmt.Sprintf("[test] %d", time.Now().UnixNano()), Capacity: capacity})
	capacityMust(h.t, err)
	driver, err := NewPostgresDriverRepository(h.db).Create(h.ctx, &models.Driver{Name: "[test] capacity driver", Phone: "test"})
	capacityMust(h.t, err)
	did, err := h.dispatches.Create(h.ctx, &models.Dispatch{FlightID: h.flight, VehicleID: vid, DriverID: driver})
	capacityMust(h.t, err)
	return did, vid
}
func (h *capacityFixture) booking(seats int, dispatch *int64) *models.Booking {
	h.t.Helper()
	id, err := h.bookings.Create(h.ctx, &models.Booking{FlightID: h.flight, Seats: seats, CustomerName: "[test] Пассажир", Phone: "+70000000000", DropoffAddr: "[test] Адрес", Region: models.RegionCenter, Channel: models.ChannelPhone, Status: models.StatusConfirmed})
	capacityMust(h.t, err)
	b := h.get(id)
	if dispatch != nil {
		capacityMust(h.t, h.bookings.Assign(h.ctx, id, dispatch, b.UpdatedAt))
		b = h.get(id)
	}
	return b
}
func (h *capacityFixture) get(id int64) *models.Booking {
	h.t.Helper()
	b, err := h.bookings.Get(h.ctx, id)
	capacityMust(h.t, err)
	return b
}
func (h *capacityFixture) used(did int64) int {
	h.t.Helper()
	var n int
	capacityMust(h.t, h.db.QueryRowContext(h.ctx, `SELECT coalesce(sum(seats),0) FROM bookings WHERE dispatch_id=$1 AND status IN ('new','confirmed','completed')`, did).Scan(&n))
	return n
}
func concurrentCalls(n int, call func(int) error) []error {
	start := make(chan struct{})
	out := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) { defer wg.Done(); <-start; out[i] = call(i) }(i)
	}
	close(start)
	wg.Wait()
	return out
}
func expectConcurrent(t *testing.T, out []error, successes int, rejected error) {
	t.Helper()
	accepted := 0
	for _, err := range out {
		if err == nil {
			accepted++
		} else if !errors.Is(err, rejected) {
			t.Fatalf("unexpected concurrent error: %v", err)
		}
	}
	if accepted != successes {
		t.Fatalf("accepted=%d, want %d; results=%v", accepted, successes, out)
	}
}

func TestConcurrentCapacityAssignments(t *testing.T) {
	h := newCapacityFixture(t)
	did, _ := h.dispatch(8)
	bookings := make([]*models.Booking, 10)
	for i := range bookings {
		bookings[i] = h.booking(1, nil)
	}
	out := concurrentCalls(10, func(i int) error { b := bookings[i]; return h.bookings.Assign(h.ctx, b.ID, &did, b.UpdatedAt) })
	expectConcurrent(t, out, 8, ErrCapacityExceeded)
	if n := h.used(did); n != 8 {
		t.Fatalf("used=%d, want 8", n)
	}
}

func TestConcurrentBookingAssignmentVersion(t *testing.T) {
	h := newCapacityFixture(t)
	d1, _ := h.dispatch(8)
	d2, _ := h.dispatch(8)
	ds := []int64{d1, d2}
	b := h.booking(2, nil)
	out := concurrentCalls(2, func(i int) error { return h.bookings.Assign(h.ctx, b.ID, &ds[i], b.UpdatedAt) })
	expectConcurrent(t, out, 1, ErrBookingConflict)
	if h.used(d1)+h.used(d2) != 2 {
		t.Fatal("booking counted twice")
	}
	if err := h.bookings.Assign(h.ctx, b.ID, nil, b.UpdatedAt); !errors.Is(err, ErrBookingConflict) {
		t.Fatalf("stale unassign: %v", err)
	}
}

func TestConcurrentGroupAssignments(t *testing.T) {
	h := newCapacityFixture(t)
	did, _ := h.dispatch(3)
	bs := []*models.Booking{h.booking(2, nil), h.booking(2, nil)}
	expectConcurrent(t, concurrentCalls(2, func(i int) error { return h.bookings.Assign(h.ctx, bs[i].ID, &did, bs[i].UpdatedAt) }), 1, ErrCapacityExceeded)
	if h.used(did) != 2 {
		t.Fatal("partial group assignment")
	}
}

func TestConcurrentSeatEdits(t *testing.T) {
	h := newCapacityFixture(t)
	did, _ := h.dispatch(3)
	bs := []*models.Booking{h.booking(1, &did), h.booking(1, &did)}
	for _, b := range bs {
		b.Seats = 2
	}
	expectConcurrent(t, concurrentCalls(2, func(i int) error { return h.bookings.Edit(h.ctx, bs[i], h.actor, "") }), 1, ErrCapacityExceeded)
	if h.used(did) != 3 {
		t.Fatal("seat edits overbooked dispatch")
	}
}

func TestCapacityReleaseAndCorrectionRollback(t *testing.T) {
	h := newCapacityFixture(t)
	did, _ := h.dispatch(2)
	b := h.booking(2, &did)
	capacityMust(t, h.bookings.TransitionStatus(h.ctx, b.ID, b.Status, models.StatusNoShow, b.UpdatedAt))
	replacement := h.booking(2, &did)
	b = h.get(b.ID)
	b.Status = models.StatusConfirmed
	if err := h.bookings.Edit(h.ctx, b, h.actor, "Пассажир подошёл"); !errors.Is(err, ErrCapacityExceeded) {
		t.Fatalf("reopen full dispatch: %v", err)
	}
	history, err := h.bookings.StatusCorrections(h.ctx, b.ID)
	capacityMust(t, err)
	if len(history) != 0 || h.get(b.ID).Status != models.StatusNoShow {
		t.Fatal("rejected correction persisted")
	}
	capacityMust(t, h.bookings.Assign(h.ctx, replacement.ID, nil, replacement.UpdatedAt))
	capacityMust(t, h.bookings.Edit(h.ctx, b, h.actor, "Пассажир подошёл"))
	b = h.get(b.ID)
	capacityMust(t, h.bookings.TransitionStatus(h.ctx, b.ID, b.Status, models.StatusCompleted, b.UpdatedAt))
	if h.used(did) != 2 {
		t.Fatal("completion released historical seats")
	}
	if err := h.bookings.Assign(h.ctx, replacement.ID, &did, h.get(replacement.ID).UpdatedAt); !errors.Is(err, ErrCapacityExceeded) {
		t.Fatalf("completed capacity lost: %v", err)
	}
	// Даже внутренний путь смены статуса обязан проверять места.
	capacityMust(t, h.bookings.UpdateStatus(h.ctx, b.ID, models.StatusNoShow))
	capacityMust(t, h.bookings.Assign(h.ctx, replacement.ID, &did, h.get(replacement.ID).UpdatedAt))
	if err := h.bookings.UpdateStatus(h.ctx, b.ID, models.StatusConfirmed); !errors.Is(err, ErrCapacityExceeded) {
		t.Fatalf("internal status bypass: %v", err)
	}
}

func TestConcurrentVehicleReductionAndAssignment(t *testing.T) {
	h := newCapacityFixture(t)
	did, vid := h.dispatch(8)
	h.booking(7, &did)
	b := h.booking(1, nil)
	vehicle, err := h.vehicles.Get(h.ctx, vid)
	capacityMust(t, err)
	vehicle.Capacity = 7
	out := concurrentCalls(2, func(i int) error {
		if i == 0 {
			return h.vehicles.Update(h.ctx, vehicle)
		}
		return h.bookings.Assign(h.ctx, b.ID, &did, b.UpdatedAt)
	})
	expectConcurrent(t, out, 1, ErrCapacityExceeded)
	vehicle, err = h.vehicles.Get(h.ctx, vid)
	capacityMust(t, err)
	if h.used(did) > vehicle.Capacity {
		t.Fatal("capacity reduction raced with reservation")
	}
}

func TestCapacityReassignmentRollbackAndLockOrder(t *testing.T) {
	h := newCapacityFixture(t)
	d1, _ := h.dispatch(2)
	d2, _ := h.dispatch(2)
	b1 := h.booking(2, &d1)
	b2 := h.booking(2, &d2)
	if err := h.bookings.Assign(h.ctx, b1.ID, &d2, b1.UpdatedAt); !errors.Is(err, ErrCapacityExceeded) {
		t.Fatalf("move into full vehicle: %v", err)
	}
	if *h.get(b1.ID).DispatchID != d1 {
		t.Fatal("failed move lost old reservation")
	}
	// Два встречных переноса должны завершиться без взаимной блокировки.
	b1.Seats = 1
	b2.Seats = 1
	capacityMust(t, h.bookings.Edit(h.ctx, b1, h.actor, ""))
	capacityMust(t, h.bookings.Edit(h.ctx, b2, h.actor, ""))
	bs := []*models.Booking{h.get(b1.ID), h.get(b2.ID)}
	dest := []int64{d2, d1}
	expectConcurrent(t, concurrentCalls(2, func(i int) error { return h.bookings.Assign(h.ctx, bs[i].ID, &dest[i], bs[i].UpdatedAt) }), 2, nil)
	if h.used(d1) != 1 || h.used(d2) != 1 {
		t.Fatal("reassignment lost seats")
	}
}

func TestClosedDispatchCapacityHistory(t *testing.T) {
	h := newCapacityFixture(t)
	did, vid := h.dispatch(8)
	b := h.booking(8, &did)
	capacityMust(t, h.bookings.TransitionStatus(h.ctx, b.ID, b.Status, models.StatusCompleted, b.UpdatedAt))
	capacityMust(t, h.dispatches.UpdateStatus(h.ctx, did, models.DispatchCompleted, nil))
	v, err := h.vehicles.Get(h.ctx, vid)
	capacityMust(t, err)
	v.Capacity = 4
	capacityMust(t, h.vehicles.Update(h.ctx, v))
	d, err := h.dispatches.Get(h.ctx, did)
	capacityMust(t, err)
	if d.Capacity != 8 {
		t.Fatalf("historical capacity=%d, want 8", d.Capacity)
	}
	b = h.get(b.ID)
	b.Seats = 9
	if err := h.bookings.Edit(h.ctx, b, h.actor, ""); !errors.Is(err, ErrCapacityExceeded) {
		t.Fatalf("historical overflow: %v", err)
	}
	b.Seats = 8
	b.Status = models.StatusConfirmed
	if err := h.bookings.Edit(h.ctx, b, h.actor, "Повторно открыть"); !errors.Is(err, ErrDispatchClosed) {
		t.Fatalf("reopened closed trip: %v", err)
	}
	b.Status = models.StatusCompleted
	b.Phone = "+70000000001"
	capacityMust(t, h.bookings.Edit(h.ctx, b, h.actor, ""))
}

func TestStaleStatusActionAfterAssignment(t *testing.T) {
	h := newCapacityFixture(t)
	did, _ := h.dispatch(8)
	b := h.booking(1, nil)
	capacityMust(t, h.bookings.Assign(h.ctx, b.ID, &did, b.UpdatedAt))
	if err := h.bookings.TransitionStatus(h.ctx, b.ID, b.Status, models.StatusNoShow, b.UpdatedAt); !errors.Is(err, ErrBookingConflict) {
		t.Fatalf("stale action: %v", err)
	}
}

func TestConcurrentDispatchCloseAndAssignment(t *testing.T) {
	h := newCapacityFixture(t)
	did, _ := h.dispatch(8)
	b := h.booking(1, nil)
	out := concurrentCalls(2, func(i int) error {
		if i == 0 {
			return h.dispatches.UpdateStatus(h.ctx, did, models.DispatchCompleted, nil)
		}
		return h.bookings.Assign(h.ctx, b.ID, &did, b.UpdatedAt)
	})
	if out[0] != nil && !errors.Is(out[0], ErrPendingPassengers) {
		t.Fatal(out[0])
	}
	if out[0] != nil && out[1] != nil {
		t.Fatal("neither command succeeded")
	}
	d, err := h.dispatches.Get(h.ctx, did)
	capacityMust(t, err)
	if d.Status == models.DispatchCompleted && h.get(b.ID).DispatchID != nil {
		t.Fatal("closure stranded active booking")
	}
	if out[0] != nil {
		capacityMust(t, h.bookings.UpdateStatus(h.ctx, b.ID, models.StatusCompleted))
		capacityMust(t, h.dispatches.UpdateStatus(h.ctx, did, models.DispatchCompleted, nil))
	}
	if out[1] != nil && !errors.Is(out[1], ErrBookingConflict) {
		t.Fatal(out[1])
	}
	late := h.booking(1, nil)
	if err := h.bookings.Assign(h.ctx, late.ID, &did, late.UpdatedAt); !errors.Is(err, ErrBookingConflict) {
		t.Fatalf("assignment after closure: %v", err)
	}
}

func TestConcurrentBookingCreationIsIdempotent(t *testing.T) {
	h := newCapacityFixture(t)
	b := &models.Booking{FlightID: h.flight, RequestKey: "test-form-creation", Seats: 1, CustomerName: "[test] Контакт", Phone: "test", DropoffAddr: "test", Region: models.RegionCenter, Channel: models.ChannelPhone, Status: models.StatusNew}
	ids := make([]int64, 10)
	out := concurrentCalls(10, func(i int) error { var err error; ids[i], err = h.bookings.Create(h.ctx, b); return err })
	expectConcurrent(t, out, 10, nil)
	for _, id := range ids {
		if id != ids[0] {
			t.Fatal("repeated form created duplicate booking")
		}
	}
	b.Seats = 2
	if _, err := h.bookings.Create(h.ctx, b); !errors.Is(err, ErrRequestReused) {
		t.Fatalf("changed replay: %v", err)
	}
	if h.get(ids[0]).Seats != 1 {
		t.Fatal("replayed create overwrote booking")
	}
	b.RequestKey = "another-form"
	id, err := h.bookings.Create(h.ctx, b)
	capacityMust(t, err)
	if id == ids[0] {
		t.Fatal("independent form must create another booking")
	}
}
