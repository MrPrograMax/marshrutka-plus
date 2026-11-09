package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
	"github.com/MrPrograMax/marshrutka-plus/internal/services"
)

type assignmentBookings struct {
	repositories.BookingRepository
	booking models.Booking
	err     error
}

func (b *assignmentBookings) Get(context.Context, int64) (*models.Booking, error) {
	copy := b.booking
	return &copy, nil
}
func (b *assignmentBookings) ListByFlight(context.Context, int64) ([]models.Booking, error) {
	return []models.Booking{b.booking}, nil
}
func (b *assignmentBookings) Assign(_ context.Context, _ int64, id *int64, version time.Time) error {
	if !version.Equal(b.booking.UpdatedAt) {
		return repositories.ErrBookingConflict
	}
	if b.err != nil {
		return b.err
	}
	b.booking.DispatchID = id
	return nil
}

type assignmentFlights struct{ repositories.FlightRepository }

func (assignmentFlights) Get(context.Context, int64) (*models.Flight, error) {
	return &models.Flight{ID: 1, Airline: "Y7", Number: "105"}, nil
}

type assignmentDispatches struct {
	repositories.DispatchRepository
}

func (assignmentDispatches) ListByFlight(context.Context, int64) ([]models.Dispatch, error) {
	return []models.Dispatch{{ID: 1, FlightID: 1, VehicleID: 1, DriverID: 1, Status: models.DispatchDispatched, Capacity: 8}, {ID: 2, FlightID: 1, VehicleID: 2, DriverID: 1, Status: models.DispatchDispatched, Capacity: 8}}, nil
}

type assignmentVehicles struct{ repositories.VehicleRepository }

func (assignmentVehicles) List(context.Context) ([]models.Vehicle, error) {
	return []models.Vehicle{{ID: 1, Plate: "[test] A1", Capacity: 8, Active: true}, {ID: 2, Plate: "[test] A2", Capacity: 8, Active: true}}, nil
}

type assignmentDrivers struct{ repositories.DriverRepository }

func (assignmentDrivers) List(context.Context) ([]models.Driver, error) {
	return []models.Driver{{ID: 1, Name: "[test] Водитель", Active: true}}, nil
}

func TestAssignmentResponsePreservesActionsAndRefreshesCounts(t *testing.T) {
	previous := int64(1)
	bookings := &assignmentBookings{booking: models.Booking{ID: 6, FlightID: 1, Status: models.StatusConfirmed, CustomerName: "[test] Елена", UpdatedAt: time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC), Seats: 3, Region: models.RegionCenter, DispatchID: &previous}}
	dispatches := assignmentDispatches{}
	server, err := New(Deps{Bookings: bookings, Flights: assignmentFlights{}, Dispatches: dispatches, Vehicles: assignmentVehicles{}, Drivers: assignmentDrivers{}, Dispatch: services.NewDispatchService(dispatches, bookings), Users: &editUsersRepo{role: models.RoleOperator}})
	if err != nil {
		t.Fatal(err)
	}
	token, err := server.sessions.create(1, 0)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server.Register(mux)
	req := httptest.NewRequest("POST", "/bookings/6/dispatch", strings.NewReader("dispatch_id=2&version="+bookings.booking.UpdatedAt.Format(time.RFC3339Nano)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 200 || bookings.booking.Status != models.StatusConfirmed || bookings.booking.DispatchID == nil || *bookings.booking.DispatchID != 2 {
		t.Fatal("assignment changed status or redirected partial request")
	}
	for _, want := range []string{`id="flight-workspace"`, `value="2" selected`, `aria-label="Завершить поездку"`, `aria-label="Не явился"`, `/bookings/6/edit`, "Назначение машины сохранено", `0 / 8`, `3 / 8`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("assignment response missing %s", want)
		}
	}
}

func TestAssignmentRejectsCapacityAndStaleFormsForAllOperators(t *testing.T) {
	for _, role := range []models.Role{models.RoleOperator, models.RoleManager, models.RoleSuper} {
		for _, tc := range []struct {
			version string
			err     error
			want    string
		}{
			{"2026-10-29T12:00:00Z", repositories.ErrCapacityExceeded, "недостаточно свободных мест"},
			{"2026-10-29T11:00:00Z", nil, "уже изменилась"},
			{"", nil, "уже изменилась"},
		} {
			bookings := &assignmentBookings{booking: models.Booking{ID: 6, FlightID: 1, Status: models.StatusConfirmed, Seats: 1, Region: models.RegionCenter, UpdatedAt: time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)}, err: tc.err}
			ds := assignmentDispatches{}
			server, err := New(Deps{Bookings: bookings, Flights: assignmentFlights{}, Dispatches: ds, Vehicles: assignmentVehicles{}, Drivers: assignmentDrivers{}, Dispatch: services.NewDispatchService(ds, bookings), Users: &editUsersRepo{role: role}})
			if err != nil {
				t.Fatal(err)
			}
			token, err := server.sessions.create(1, 0)
			if err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			server.Register(mux)
			req := httptest.NewRequest("POST", "/bookings/6/dispatch", strings.NewReader("dispatch_id=2&version="+tc.version))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("HX-Request", "true")
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != 200 || bookings.booking.DispatchID != nil || !strings.Contains(w.Body.String(), tc.want) || !strings.Contains(w.Body.String(), `role="alert"`) {
				t.Fatalf("%s: missing rejection %s", role, tc.want)
			}
		}
	}
}
