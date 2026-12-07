package repositories

import (
	"context"
	"errors"
	"testing"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

func TestBookingCorrectionAndAssignment(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	bookings := NewPostgresBookingRepository(db)
	fid, err := NewPostgresFlightRepository(db).Upsert(ctx, sampleFlight())
	if err != nil {
		t.Fatal(err)
	}
	var actor int64
	if err := db.QueryRow(`INSERT INTO users(login,password_hash,role,name) VALUES ('test','unused','operator','[test] Оператор') RETURNING id`).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	vid, err := NewPostgresVehicleRepository(db).Create(ctx, &models.Vehicle{Plate: "[test] A1", Capacity: 8})
	if err != nil {
		t.Fatal(err)
	}
	drid, err := NewPostgresDriverRepository(db).Create(ctx, &models.Driver{Name: "[test] Водитель", Phone: "+70000000000"})
	if err != nil {
		t.Fatal(err)
	}
	dispatches := NewPostgresDispatchRepository(db)
	did, err := dispatches.Create(ctx, &models.Dispatch{FlightID: fid, VehicleID: vid, DriverID: drid})
	if err != nil {
		t.Fatal(err)
	}
	bid, err := bookings.Create(ctx, &models.Booking{FlightID: fid, CustomerName: "[test] Петров", Phone: "+70000000001", DropoffAddr: "[test] Адрес", Seats: 2, Region: models.RegionCenter, Channel: models.ChannelPhone, Status: models.StatusConfirmed})
	if err != nil {
		t.Fatal(err)
	}
	if err := bookings.Assign(ctx, bid, &did, bookingVersion(t, bookings, bid)); err != nil {
		t.Fatal(err)
	}
	b, err := bookings.Get(ctx, bid)
	if err != nil {
		t.Fatal(err)
	}
	if b.Status != models.StatusConfirmed {
		t.Fatal("assigning vehicle changed booking status")
	}
	if err := bookings.UpdateStatus(ctx, bid, models.StatusNoShow); err != nil {
		t.Fatal(err)
	}
	if err := bookings.Assign(ctx, bid, nil, bookingVersion(t, bookings, bid)); !errors.Is(err, ErrBookingConflict) {
		t.Fatal("closed booking accepted assignment from a stale form")
	}
	b, err = bookings.Get(ctx, bid)
	if err != nil {
		t.Fatal(err)
	}
	b.Status, b.CustomerName = models.StatusConfirmed, "[test] Иван Петров"
	if err := bookings.Edit(ctx, b, actor, ""); !errors.Is(err, ErrCorrectionReason) {
		t.Fatal("correction without reason accepted")
	}
	if err := bookings.Edit(ctx, b, actor, "Пассажир подошёл позже"); err != nil {
		t.Fatal(err)
	}
	got, err := bookings.Get(ctx, bid)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != models.StatusConfirmed || got.CustomerName != b.CustomerName || got.FlightID != fid || got.DispatchID == nil || *got.DispatchID != did {
		t.Fatal("correction lost booking data or assignment")
	}
	history, err := bookings.StatusCorrections(ctx, bid)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].From != models.StatusNoShow || history[0].To != models.StatusConfirmed || history[0].Actor != "[test] Оператор" || history[0].Reason != "Пассажир подошёл позже" {
		t.Fatal("correction history missing")
	}
	if err := bookings.Edit(ctx, b, actor, "Старая форма"); !errors.Is(err, ErrBookingConflict) {
		t.Fatal("stale form overwrote correction")
	}
	// Ошибка сохранения реквизитов не должна оставлять запись в истории.
	got.Status, got.Seats = models.StatusCompleted, -1
	if err := bookings.Edit(ctx, got, actor, "Ошибка ввода"); err == nil {
		t.Fatal("invalid capacity accepted")
	}
	history, err = bookings.StatusCorrections(ctx, bid)
	if err != nil || len(history) != 1 {
		t.Fatal("failed save wrote a correction")
	}
	got, err = bookings.Get(ctx, bid)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != models.StatusConfirmed || got.Seats != 2 {
		t.Fatal("failed edit changed booking")
	}
	if err := bookings.TransitionStatus(ctx, bid, models.StatusNew, models.StatusRejectedNoSeat, got.UpdatedAt); !errors.Is(err, ErrBookingConflict) {
		t.Fatal("stale status action overwrote correction")
	}
	got.Phone = "+70000000002"
	if err := bookings.Edit(ctx, got, actor, ""); err != nil {
		t.Fatal(err)
	}
	history, err = bookings.StatusCorrections(ctx, bid)
	if err != nil || len(history) != 1 {
		t.Fatal("contact edit must not fabricate a status correction")
	}
	if err := bookings.UpdateStatus(ctx, bid, models.StatusCompleted); err != nil {
		t.Fatal(err)
	}
	if err := dispatches.UpdateStatus(ctx, did, models.DispatchCompleted, nil); err != nil {
		t.Fatal(err)
	}
	if err := bookings.Assign(ctx, bid, &did, bookingVersion(t, bookings, bid)); !errors.Is(err, ErrBookingConflict) {
		t.Fatal("closed dispatch accepted")
	}
}
