package repositories

import (
	"context"
	"testing"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

func TestNotificationRepository(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	flights := NewPostgresFlightRepository(db)
	bookings := NewPostgresBookingRepository(db)
	vehicles := NewPostgresVehicleRepository(db)
	drivers := NewPostgresDriverRepository(db)
	dispatches := NewPostgresDispatchRepository(db)
	notes := NewPostgresNotificationRepository(db)

	flightID, err := flights.Upsert(ctx, sampleFlight())
	if err != nil {
		t.Fatalf("flight: %v", err)
	}
	vID, _ := vehicles.Create(ctx, &models.Vehicle{Plate: "А001АА24", Capacity: 8})
	dID, _ := drivers.Create(ctx, &models.Driver{Name: "Петров", Phone: "+70000000000"})
	dispID, err := dispatches.Create(ctx, &models.Dispatch{FlightID: flightID, VehicleID: vID, DriverID: dID})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	bID, err := bookings.Create(ctx, &models.Booking{
		FlightID: flightID, Seats: 1, Phone: "+70000000001", DropoffAddr: "ул. Мира, 1",
		Region: models.RegionCenter, Channel: models.ChannelPhone, Status: models.StatusConfirmed,
	})
	if err != nil {
		t.Fatalf("booking: %v", err)
	}

	sched := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	id, created, err := notes.Create(ctx, &models.Notification{
		BookingID: bID, DispatchID: dispID, Channel: models.NotifyRobocall, ScheduledAt: sched,
	})
	if err != nil || !created || id == 0 {
		t.Fatalf("create: id=%d created=%v err=%v", id, created, err)
	}

	// Идемпотентность: та же (бронь, подача) второй раз не создаётся.
	if _, created2, err := notes.Create(ctx, &models.Notification{
		BookingID: bID, DispatchID: dispID, Channel: models.NotifyRobocall, ScheduledAt: sched,
	}); err != nil || created2 {
		t.Fatalf("повторный create должен быть no-op: created=%v err=%v", created2, err)
	}

	got, err := notes.Get(ctx, id)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Status != models.NotifyPending || got.Channel != models.NotifyRobocall || got.Attempts != 0 {
		t.Fatalf("новое уведомление неверно: %+v", got)
	}

	// Созревшее (scheduled в прошлом, pending) попадает в очередь.
	due, err := notes.ListDue(ctx, time.Now(), 10)
	if err != nil || len(due) != 1 || due[0].ID != id {
		t.Fatalf("ListDue должен вернуть 1: len=%d err=%v", len(due), err)
	}
	// До времени рассылки — очередь пуста.
	if early, _ := notes.ListDue(ctx, sched.Add(-time.Minute), 10); len(early) != 0 {
		t.Fatalf("до scheduled_at очередь должна быть пуста, got %d", len(early))
	}

	// Обновление состояния каскада: доставлено.
	got.Status = models.NotifyDelivered
	got.Attempts = 2
	now := time.Now().UTC().Truncate(time.Second)
	got.DeliveredAt = &now
	got.LastError = ""
	if err := notes.Update(ctx, got); err != nil {
		t.Fatalf("update: %v", err)
	}
	after, _ := notes.Get(ctx, id)
	if after.Status != models.NotifyDelivered || after.Attempts != 2 || after.DeliveredAt == nil {
		t.Fatalf("после update неверно: %+v", after)
	}
	// Доставленное больше не созревает.
	if due2, _ := notes.ListDue(ctx, time.Now(), 10); len(due2) != 0 {
		t.Fatalf("доставленное не должно быть в очереди, got %d", len(due2))
	}

	// По рейсу видно уведомление (через бронь).
	byFlight, err := notes.ListByFlight(ctx, flightID)
	if err != nil || len(byFlight) != 1 || byFlight[0].BookingID != bID {
		t.Fatalf("ListByFlight должен вернуть 1: len=%d err=%v", len(byFlight), err)
	}
}
