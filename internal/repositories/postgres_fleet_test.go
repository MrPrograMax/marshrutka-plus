package repositories

import (
	"context"
	"testing"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

func TestVehicleAndDriverCRUD(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	vehicles := NewPostgresVehicleRepository(db)
	drivers := NewPostgresDriverRepository(db)

	vID, err := vehicles.Create(ctx, &models.Vehicle{Plate: "Х123ХХ24", Name: "Ford Transit", Capacity: 18})
	if err != nil {
		t.Fatalf("create vehicle: %v", err)
	}
	v, err := vehicles.Get(ctx, vID)
	if err != nil {
		t.Fatalf("get vehicle: %v", err)
	}
	if v.Plate != "Х123ХХ24" || v.Capacity != 18 || !v.Active {
		t.Fatalf("новая машина должна быть активной с верными данными: %+v", v)
	}

	if err := vehicles.SetActive(ctx, vID, false); err != nil {
		t.Fatalf("set inactive: %v", err)
	}
	if v, _ = vehicles.Get(ctx, vID); v.Active {
		t.Fatal("машина должна была стать неактивной")
	}

	dID, err := drivers.Create(ctx, &models.Driver{Name: "Иванов И.", Phone: "+70000000001"})
	if err != nil {
		t.Fatalf("create driver: %v", err)
	}
	d, err := drivers.Get(ctx, dID)
	if err != nil {
		t.Fatalf("get driver: %v", err)
	}
	if d.Name != "Иванов И." || !d.Active {
		t.Fatalf("новый водитель должен быть активным: %+v", d)
	}

	vs, err := vehicles.List(ctx)
	if err != nil || len(vs) != 1 {
		t.Fatalf("список машин: %v, len=%d", err, len(vs))
	}
	ds, err := drivers.List(ctx)
	if err != nil || len(ds) != 1 {
		t.Fatalf("список водителей: %v, len=%d", err, len(ds))
	}
}

func TestDispatchLifecycleAndAssignment(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	flights := NewPostgresFlightRepository(db)
	bookings := NewPostgresBookingRepository(db)
	vehicles := NewPostgresVehicleRepository(db)
	drivers := NewPostgresDriverRepository(db)
	dispatches := NewPostgresDispatchRepository(db)

	flightID, err := flights.Upsert(ctx, sampleFlight())
	if err != nil {
		t.Fatalf("upsert flight: %v", err)
	}
	vID, err := vehicles.Create(ctx, &models.Vehicle{Plate: "А001АА24", Capacity: 8})
	if err != nil {
		t.Fatalf("create vehicle: %v", err)
	}
	dID, err := drivers.Create(ctx, &models.Driver{Name: "Петров П.", Phone: "+70000000002"})
	if err != nil {
		t.Fatalf("create driver: %v", err)
	}

	dispID, err := dispatches.Create(ctx, &models.Dispatch{FlightID: flightID, VehicleID: vID, DriverID: dID})
	if err != nil {
		t.Fatalf("create dispatch: %v", err)
	}
	disp, err := dispatches.Get(ctx, dispID)
	if err != nil {
		t.Fatalf("get dispatch: %v", err)
	}
	if disp.Status != models.DispatchPlanned || disp.DispatchedAt != nil {
		t.Fatalf("новая подача должна быть planned без времени подачи: %+v", disp)
	}

	// Перевод в «подана» проставляет dispatched_at.
	now := time.Now().UTC().Truncate(time.Second)
	if err := dispatches.UpdateStatus(ctx, dispID, models.DispatchDispatched, &now); err != nil {
		t.Fatalf("update dispatch status: %v", err)
	}
	if disp, _ = dispatches.Get(ctx, dispID); disp.Status != models.DispatchDispatched || disp.DispatchedAt == nil {
		t.Fatalf("подача должна иметь статус dispatched и время подачи: %+v", disp)
	}

	list, err := dispatches.ListByFlight(ctx, flightID)
	if err != nil || len(list) != 1 || list[0].ID != dispID {
		t.Fatalf("список подач рейса: %v, len=%d", err, len(list))
	}

	// Распределение заявки в подачу того же рейса — успех.
	bID, err := bookings.Create(ctx, &models.Booking{
		FlightID: flightID, Seats: 2, Phone: "+70000000003",
		DropoffAddr: "Ленинский пр., 26", Region: models.RegionCenter,
		Channel: models.ChannelPhone, Status: models.StatusConfirmed,
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}
	if err := bookings.Assign(ctx, bID, &dispID); err != nil {
		t.Fatalf("assign booking: %v", err)
	}
	if b, _ := bookings.Get(ctx, bID); b.DispatchID == nil || *b.DispatchID != dispID {
		t.Fatalf("заявка должна быть распределена в подачу %d", dispID)
	}

	// Снятие распределения.
	if err := bookings.Assign(ctx, bID, nil); err != nil {
		t.Fatalf("unassign booking: %v", err)
	}
	if b, _ := bookings.Get(ctx, bID); b.DispatchID != nil {
		t.Fatal("распределение должно было сняться")
	}
}

// Составной FK (dispatch_id, flight_id) должен отклонить распределение
// заявки в подачу другого рейса — ключевая гарантия целостности.
func TestAssignCrossFlightRejected(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	flights := NewPostgresFlightRepository(db)
	bookings := NewPostgresBookingRepository(db)
	vehicles := NewPostgresVehicleRepository(db)
	drivers := NewPostgresDriverRepository(db)
	dispatches := NewPostgresDispatchRepository(db)

	flightA, err := flights.Upsert(ctx, sampleFlight())
	if err != nil {
		t.Fatalf("upsert flight A: %v", err)
	}
	other := sampleFlight()
	other.Number = "999"
	other.YandexUID = nil
	flightB, err := flights.Upsert(ctx, other)
	if err != nil {
		t.Fatalf("upsert flight B: %v", err)
	}

	vID, _ := vehicles.Create(ctx, &models.Vehicle{Plate: "В002ВВ24", Capacity: 8})
	drID, _ := drivers.Create(ctx, &models.Driver{Name: "Сидоров С.", Phone: "+70000000004"})
	// Подача — на рейс B.
	dispB, err := dispatches.Create(ctx, &models.Dispatch{FlightID: flightB, VehicleID: vID, DriverID: drID})
	if err != nil {
		t.Fatalf("create dispatch B: %v", err)
	}
	// Заявка — на рейс A.
	bA, err := bookings.Create(ctx, &models.Booking{
		FlightID: flightA, Seats: 1, Phone: "+70000000005",
		DropoffAddr: "ул. Мира, 1", Region: models.RegionCenter,
		Channel: models.ChannelPhone, Status: models.StatusConfirmed,
	})
	if err != nil {
		t.Fatalf("create booking A: %v", err)
	}

	if err := bookings.Assign(ctx, bA, &dispB); err == nil {
		t.Fatal("распределение заявки рейса A в подачу рейса B должно быть отклонено составным FK")
	}
}
