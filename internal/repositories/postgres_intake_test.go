package repositories

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

func intakeBooking() *models.Booking {
	return &models.Booking{RequestKey: "test-intake", Seats: 1, CustomerName: "[test] Имя", Phone: "+70000000001", DropoffAddr: "[test] Адрес", Region: models.RegionCenter, Channel: models.ChannelPhone}
}

func TestBookingIntakeRollsBackFlight(t *testing.T) {
	for _, existing := range []bool{false, true} {
		for _, failure := range []string{"seats overflow", "invalid region", "late pickup"} {
			t.Run(failure+map[bool]string{true: "/existing", false: "/new"}[existing], func(t *testing.T) {
				db := testDB(t)
				ctx := context.Background()
				bookings, flights := NewPostgresBookingRepository(db), NewPostgresFlightRepository(db)
				f, b := sampleFlight(), intakeBooking()
				f.Direction = models.Departure
				var before *models.Flight
				if existing {
					id, err := flights.Upsert(ctx, f)
					capacityMust(t, err)
					before, err = flights.Get(ctx, id)
					capacityMust(t, err)
				}
				f.ScheduledAt = f.ScheduledAt.Add(time.Hour)
				switch failure {
				case "seats overflow":
					b.Seats = 2147483648
				case "invalid region":
					b.Region = "invalid"
				case "late pickup":
					b.PickupAt = &f.ScheduledAt
				}
				if _, _, err := bookings.CreateWithFlight(ctx, f, b); err == nil {
					t.Fatal("invalid booking saved")
				}
				var count int
				capacityMust(t, db.QueryRow(`SELECT count(*) FROM bookings`).Scan(&count))
				if count != 0 {
					t.Fatal("failed intake created booking")
				}
				if existing {
					after, err := flights.Get(ctx, before.ID)
					capacityMust(t, err)
					if !after.ScheduledAt.Equal(before.ScheduledAt) || !after.UpdatedAt.Equal(before.UpdatedAt) {
						t.Fatal("failed intake changed existing flight")
					}
				} else {
					capacityMust(t, db.QueryRow(`SELECT count(*) FROM flights`).Scan(&count))
					if count != 0 {
						t.Fatal("failed intake left orphan flight")
					}
				}
			})
		}
	}
}

func TestBookingIntakeConcurrentReplay(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	bookings, flights := NewPostgresBookingRepository(db), NewPostgresFlightRepository(db)
	f, b := sampleFlight(), intakeBooking()
	ids, flightIDs := make([]int64, 10), make([]int64, 10)
	out := concurrentCalls(10, func(i int) error {
		var err error
		ids[i], flightIDs[i], err = bookings.CreateWithFlight(ctx, f, b)
		return err
	})
	expectConcurrent(t, out, 10, nil)
	for i := range ids {
		if ids[i] != ids[0] || flightIDs[i] != flightIDs[0] {
			t.Fatal("concurrent form created duplicates")
		}
	}
	if b.FlightID != 0 || f.ID != 0 {
		t.Fatal("input objects mutated")
	}
	before, err := flights.Get(ctx, flightIDs[0])
	capacityMust(t, err)
	for _, change := range []string{"schedule", "number", "direction", "date", "seats", "phone", "pickup"} {
		t.Run(change, func(t *testing.T) {
			fc, bc := *f, *b
			switch change {
			case "schedule":
				fc.ScheduledAt = fc.ScheduledAt.Add(time.Hour)
			case "number":
				fc.Number = "9999"
			case "direction":
				fc.Direction = models.Departure
			case "date":
				fc.FlightDate = fc.FlightDate.AddDate(0, 0, 1)
			case "seats":
				bc.Seats++
			case "phone":
				bc.Phone = "another"
			case "pickup":
				bc.PickupAt = &fc.ScheduledAt
			}
			if _, _, err := bookings.CreateWithFlight(ctx, &fc, &bc); !errors.Is(err, ErrRequestReused) {
				t.Fatalf("changed replay: %v", err)
			}
		})
	}
	// Повтор не должен ни сбрасывать статус, ни трогать время обновления рейса.
	capacityMust(t, bookings.UpdateStatus(ctx, ids[0], models.StatusNoShow))
	id, fid, err := bookings.CreateWithFlight(ctx, f, b)
	capacityMust(t, err)
	got, err := bookings.Get(ctx, id)
	capacityMust(t, err)
	after, err := flights.Get(ctx, fid)
	capacityMust(t, err)
	if got.Status != models.StatusNoShow || !after.ScheduledAt.Equal(before.ScheduledAt) || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatal("replay rewrote persisted data")
	}
	var bookingCount, flightCount int
	capacityMust(t, db.QueryRow(`SELECT (SELECT count(*) FROM bookings), (SELECT count(*) FROM flights)`).Scan(&bookingCount, &flightCount))
	if bookingCount != 1 || flightCount != 1 {
		t.Fatalf("unexpected rows: %d bookings, %d flights", bookingCount, flightCount)
	}
}

func TestBookingIntakeNewFormCannotOverwriteSharedSchedule(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	bookings, flights := NewPostgresBookingRepository(db), NewPostgresFlightRepository(db)
	f, b := sampleFlight(), intakeBooking()
	bid, fid, err := bookings.CreateWithFlight(ctx, f, b)
	capacityMust(t, err)
	live := f.ScheduledAt.Add(20 * time.Minute)
	capacityMust(t, flights.UpdateStatus(ctx, fid, models.FlightLanded, &live, &live))
	original := *f
	f.ScheduledAt = f.ScheduledAt.Add(time.Hour)
	b2 := *b
	b2.RequestKey = "different-form"
	_, _, err = bookings.CreateWithFlight(ctx, f, &b2)
	var conflict *FlightScheduleConflict
	if !errors.As(err, &conflict) || conflict.FlightID != fid || !conflict.ScheduledAt.Equal(original.ScheduledAt) {
		t.Fatalf("schedule conflict: %v", err)
	}
	got, err := flights.Get(ctx, fid)
	capacityMust(t, err)
	if !got.ScheduledAt.Equal(original.ScheduledAt) || got.Status != models.FlightLanded || !sameTime(got.EstimatedAt, &live) || !sameTime(got.ArrivedAt, &live) {
		t.Fatal("intake overwrote flight")
	}
	capacityMust(t, flights.EditSchedule(ctx, fid, f.ScheduledAt, got.UpdatedAt))
	edited, err := bookings.Get(ctx, bid)
	capacityMust(t, err)
	edited.CustomerName = "[test] corrected"
	// Internal correction simulates edits after a successful response was lost.
	_, err = db.ExecContext(ctx, `UPDATE bookings SET customer_name=$2 WHERE id=$1`, bid, edited.CustomerName)
	capacityMust(t, err)
	replay, rf, err := bookings.CreateWithFlight(ctx, &original, b)
	capacityMust(t, err)
	if replay != bid || rf != fid {
		t.Fatal("retry lost receipt")
	}
	changed, err := bookings.Get(ctx, bid)
	capacityMust(t, err)
	if changed.CustomerName != edited.CustomerName {
		t.Fatal("retry undid later edit")
	}
	_, _, err = bookings.CreateWithFlight(ctx, f, &b2)
	capacityMust(t, err)
}

func TestVehiclePlateNormalizationAndUniqueness(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewPostgresVehicleRepository(db)
	out := concurrentCalls(10, func(i int) error {
		plate := "М001ММ"
		if i%2 == 0 {
			plate = " \t\u00a0" + plate + " \n"
		}
		_, err := repo.Create(ctx, &models.Vehicle{Plate: plate, Capacity: 8})
		return err
	})
	expectConcurrent(t, out, 1, ErrDuplicatePlate)
	vehicles, err := repo.List(ctx)
	capacityMust(t, err)
	if len(vehicles) != 1 || vehicles[0].Plate != "М001ММ" {
		t.Fatalf("unexpected vehicles: %+v", vehicles)
	}
	capacityMust(t, repo.SetActive(ctx, vehicles[0].ID, false))
	if _, err := repo.Create(ctx, &models.Vehicle{Plate: "М001ММ ", Capacity: 8}); !errors.Is(err, ErrDuplicatePlate) {
		t.Fatalf("archived duplicate: %v", err)
	}
	id, err := repo.Create(ctx, &models.Vehicle{Plate: "М002ММ", Capacity: 8})
	capacityMust(t, err)
	before, e := repo.Get(ctx, id)
	capacityMust(t, e)
	if err := repo.Update(ctx, &models.Vehicle{ID: id, UpdatedAt: before.UpdatedAt, Plate: " М001ММ ", Capacity: 8}); !errors.Is(err, ErrDuplicatePlate) {
		t.Fatalf("update duplicate: %v", err)
	}
	// Проверяем старую запись с пробелами, которую могли сохранить до нормализации.
	_, err = db.Exec(`INSERT INTO vehicles (plate, capacity) VALUES (' М003ММ ', 8)`)
	capacityMust(t, err)
	if _, err := repo.Create(ctx, &models.Vehicle{Plate: "М003ММ", Capacity: 8}); !errors.Is(err, ErrDuplicatePlate) {
		t.Fatalf("legacy duplicate: %v", err)
	}
}
