package repositories

import (
	"errors"
	"reflect"
	"testing"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

func TestCreateCommandReceipts(t *testing.T) {
	for _, kind := range []string{"driver", "vehicle", "dispatch"} {
		t.Run(kind, func(t *testing.T) {
			h := newCapacityFixture(t)
			ctx := WithCommand(WithActor(h.ctx, h.actor), "same-create")
			v, dr := h.car(8)
			create := func(changed bool) (int64, error) {
				suffix := ""
				if changed {
					suffix = " changed"
				}
				switch kind {
				case "driver":
					return NewPostgresDriverRepository(h.db).Create(ctx, &models.Driver{Name: "[test] Driver" + suffix, Phone: "123"})
				case "vehicle":
					return h.vehicles.Create(ctx, &models.Vehicle{Plate: "[test] A123" + suffix, Capacity: 8})
				default:
					status := models.DispatchPlanned
					if changed {
						status = models.DispatchDispatched
					}
					return h.dispatches.Create(ctx, &models.Dispatch{FlightID: h.flight, VehicleID: v, DriverID: dr, Status: status})
				}
			}
			ids := make([]int64, 10)
			expectConcurrent(t, concurrentCalls(10, func(i int) error {
				var err error
				ids[i], err = create(false)
				return err
			}), 10, nil)
			for _, id := range ids {
				if id != ids[0] || id == 0 {
					t.Fatalf("duplicate %s: %v", kind, ids)
				}
			}
			if _, err := create(true); !errors.Is(err, ErrRequestReused) {
				t.Fatalf("changed request accepted: %v", err)
			}
			if kind == "dispatch" {
				d, err := h.dispatches.Get(h.ctx, ids[0])
				capacityMust(t, err)
				capacityMust(t, h.dispatches.TransitionStatus(h.ctx, d.ID, models.DispatchCancelled, nil, d.UpdatedAt))
				id, err := create(false)
				capacityMust(t, err)
				if id != d.ID {
					t.Fatal("delayed replay created a new dispatch after cancellation")
				}
			}
			var count int
			capacityMust(t, h.db.QueryRow(`SELECT count(*) FROM command_receipts WHERE command_key='same-create'`).Scan(&count))
			if count != 1 {
				t.Fatalf("receipts=%d", count)
			}
			capacityMust(t, h.db.QueryRow(`SELECT count(*) FROM audit_events WHERE entity_type=$1 AND entity_id=$2 AND operation='INSERT' AND actor_id=$3`, map[string]string{"driver": "drivers", "vehicle": "vehicles", "dispatch": "dispatches"}[kind], ids[0], h.actor).Scan(&count))
			if count != 1 {
				t.Fatalf("audit inserts=%d", count)
			}
		})
	}
}

func TestAllocationReceiptSurvivesLaterChanges(t *testing.T) {
	h := newCapacityFixture(t)
	h.car(8)
	b := h.booking(2, nil)
	ctx := WithCommand(WithActor(h.ctx, h.actor), "allocation")
	first, err := h.dispatches.AutoAllocate(ctx, h.flight)
	capacityMust(t, err)
	if first.Assigned != 1 {
		t.Fatalf("allocation=%+v", first)
	}
	b = h.get(b.ID)
	capacityMust(t, h.bookings.Assign(h.ctx, b.ID, nil, b.UpdatedAt))
	before := h.get(b.ID)
	expectConcurrent(t, concurrentCalls(10, func(_ int) error {
		result, err := h.dispatches.AutoAllocate(ctx, h.flight)
		if err == nil && !reflect.DeepEqual(first, result) {
			return errors.New("receipt lost original result")
		}
		return err
	}), 10, nil)
	after := h.get(b.ID)
	if after.DispatchID != nil || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatal("replay undid later operator change")
	}
	_, err = h.dispatches.AutoAllocate(WithCommand(WithActor(h.ctx, h.actor+100), "allocation"), h.flight)
	if !errors.Is(err, ErrRequestReused) {
		t.Fatalf("receipt accepted another actor: %v", err)
	}
}

func TestFailedCommandCanBeCorrected(t *testing.T) {
	h := newCapacityFixture(t)
	ctx := WithCommand(h.ctx, "correctable")
	_, err := h.vehicles.Create(ctx, &models.Vehicle{Plate: "[test] invalid", Capacity: -1})
	if err == nil {
		t.Fatal("invalid command succeeded")
	}
	var receipts int
	capacityMust(t, h.db.QueryRow(`SELECT count(*) FROM command_receipts WHERE command_key='correctable'`).Scan(&receipts))
	if receipts != 0 {
		t.Fatal("failure left a receipt")
	}
	_, err = h.vehicles.Create(ctx, &models.Vehicle{Plate: "[test] valid", Capacity: 8})
	capacityMust(t, err)
}

func TestDuplicateWarningConcurrentConfirmation(t *testing.T) {
	h := newCapacityFixture(t)
	f := sampleFlight()
	b := intakeBooking()
	b.Phone = "+7 (900) 123-45-67"
	first, _, err := h.bookings.CreateWithFlight(WithDuplicateCheck(h.ctx, ""), f, b)
	capacityMust(t, err)
	b.RequestKey = "second"
	b.Phone = "89001234567"
	_, _, err = h.bookings.CreateWithFlight(WithDuplicateCheck(h.ctx, ""), f, b)
	var duplicate *PossibleDuplicates
	if !errors.As(err, &duplicate) || len(duplicate.Bookings) != 1 || duplicate.Bookings[0].ID != first {
		t.Fatalf("no normalized-phone warning: %v", err)
	}
	oldToken := duplicate.Token
	b.Seats++
	_, _, err = h.bookings.CreateWithFlight(WithDuplicateCheck(h.ctx, oldToken), f, b)
	if !errors.As(err, &duplicate) || duplicate.Token == oldToken {
		t.Fatal("confirmation survived form changes")
	}
	token := duplicate.Token
	second, _, err := h.bookings.CreateWithFlight(WithDuplicateCheck(h.ctx, token), f, b)
	capacityMust(t, err)
	// Replaying the confirmed request resolves the receipt before duplicate checking.
	replayed, _, err := h.bookings.CreateWithFlight(WithDuplicateCheck(h.ctx, ""), f, b)
	capacityMust(t, err)
	if replayed != second {
		t.Fatal("confirmed replay duplicated booking")
	}
	b.RequestKey = "third"
	_, _, err = h.bookings.CreateWithFlight(WithDuplicateCheck(h.ctx, ""), f, b)
	if !errors.As(err, &duplicate) || len(duplicate.Bookings) != 2 {
		t.Fatalf("expected two possible duplicates: %v", err)
	}
	token = duplicate.Token
	// Concurrent retries of one confirmation return the same booking.
	out := concurrentCalls(2, func(i int) error {
		copy := *b
		copy.RequestKey = "third" // same request replays safely, no extra row
		_, _, err := h.bookings.CreateWithFlight(WithDuplicateCheck(h.ctx, token), f, &copy)
		return err
	})
	expectConcurrent(t, out, 2, nil)
	b.RequestKey = "fourth"
	_, _, err = h.bookings.CreateWithFlight(WithDuplicateCheck(h.ctx, token), f, b)
	if !errors.As(err, &duplicate) || len(duplicate.Bookings) != 3 {
		t.Fatal("stale confirmation ignored another accepted booking")
	}
}

func TestDuplicateWarningScopesAndTenOperators(t *testing.T) {
	h := newCapacityFixture(t)
	results := concurrentCalls(10, func(i int) error {
		b := intakeBooking()
		b.RequestKey = "different-" + string(rune('A'+i))
		_, _, err := h.bookings.CreateWithFlight(WithDuplicateCheck(h.ctx, ""), sampleFlight(), b)
		return err
	})
	accepted, warned := 0, 0
	for _, err := range results {
		var duplicates *PossibleDuplicates
		if err == nil {
			accepted++
		} else if errors.As(err, &duplicates) {
			warned++
		} else {
			t.Fatal(err)
		}
	}
	if accepted != 1 || warned != 9 {
		t.Fatalf("accepted=%d warned=%d", accepted, warned)
	}
	for _, scope := range []string{"flight", "direction", "date"} {
		f, b := sampleFlight(), intakeBooking()
		f.YandexUID = nil
		b.RequestKey = scope
		switch scope {
		case "flight":
			f.Number = "999"
		case "direction":
			f.Direction = models.Departure
		case "date":
			f.FlightDate = f.FlightDate.AddDate(0, 0, 1)
			f.ScheduledAt = f.ScheduledAt.AddDate(0, 0, 1)
		}
		_, _, err := h.bookings.CreateWithFlight(WithDuplicateCheck(h.ctx, ""), f, b)
		capacityMust(t, err)
	}
}
