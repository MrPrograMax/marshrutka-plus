package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
)

type bookingEditRepo struct {
	repositories.BookingRepository
	saved  *models.Booking
	actor  int64
	reason string
}

func (b *bookingEditRepo) Get(_ context.Context, id int64) (*models.Booking, error) {
	if id != 6 {
		return nil, repositories.ErrNotFound
	}
	return &models.Booking{ID: 6, FlightID: 1, CustomerName: "[test] Елена", Phone: "+70000000006", DropoffAddr: "[test] Адрес", Seats: 3, Region: models.RegionKayerkan, Status: models.StatusNoShow, UpdatedAt: time.Date(2026, 10, 29, 10, 0, 0, 0, time.UTC)}, nil
}
func (b *bookingEditRepo) Edit(_ context.Context, booking *models.Booking, actor int64, reason string) error {
	b.saved, b.actor, b.reason = booking, actor, reason
	return nil
}
func (b *bookingEditRepo) StatusCorrections(context.Context, int64) ([]models.BookingStatusCorrection, error) {
	return nil, nil
}

func bookingEditRequest(t *testing.T, repo *bookingEditRepo, role models.Role, method, path string, values url.Values) *httptest.ResponseRecorder {
	t.Helper()
	server, err := New(Deps{Bookings: repo, Users: &editUsersRepo{role: role}})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server.Register(mux)
	req := httptest.NewRequest(method, path, strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if role != "" {
		token, err := server.sessions.create(1, 0)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

func TestBookingEditAccessAndCorrection(t *testing.T) {
	values := url.Values{"customer_name": {"[test] Елена Волкова"}, "phone": {"+70000000006"}, "dropoff": {"[test] Адрес"}, "seats": {"3"}, "region": {"kayerkan"}, "status": {"confirmed"}, "version": {"2026-10-29T10:00:00Z"}, "reason": {"Пассажир подошёл позже"}, "actor_id": {"999"}}
	for _, role := range []models.Role{models.RoleOperator, models.RoleManager, models.RoleSuper, models.RoleDriver, ""} {
		for _, method := range []string{"GET", "POST"} {
			repo := &bookingEditRepo{}
			w := bookingEditRequest(t, repo, role, method, "/bookings/6/edit", values)
			switch role {
			case "":
				if w.Code != 303 || repo.saved != nil {
					t.Fatal("anonymous edit accepted")
				}
			case models.RoleDriver:
				if w.Code != 403 || repo.saved != nil {
					t.Fatal("driver edit accepted")
				}
			default:
				if method == "GET" && (w.Code != 200 || !strings.Contains(w.Body.String(), "Причина исправления")) {
					t.Fatal("edit form missing")
				}
				if method == "POST" && (w.Code != 303 || repo.saved == nil || repo.saved.Status != models.StatusConfirmed || repo.actor != 1 || repo.reason != "Пассажир подошёл позже" || w.Header().Get("Location") != "/flights/1#booking-6") {
					t.Fatal("correction did not save with authenticated actor")
				}
			}
		}
	}
	for _, tc := range []struct{ field, value, want string }{
		{"reason", " ", "Укажите причину"}, {"version", "2026-10-29T09:00:00Z", "Заявка уже изменилась"},
		{"status", "unknown", "Выберите статус"}, {"customer_name", " ", "Укажите имя"}, {"seats", "0", "целое число мест"},
	} {
		v := url.Values{}
		for k, vs := range values {
			v[k] = append([]string{}, vs...)
		}
		v.Set(tc.field, tc.value)
		repo := &bookingEditRepo{}
		w := bookingEditRequest(t, repo, models.RoleOperator, "POST", "/bookings/6/edit", v)
		if repo.saved != nil || !strings.Contains(w.Body.String(), tc.want) {
			t.Fatalf("invalid %s accepted", tc.field)
		}
	}
	for _, path := range []string{"/bookings/999/edit", "/bookings/no-id/edit"} {
		if w := bookingEditRequest(t, &bookingEditRepo{}, models.RoleOperator, "GET", path, nil); w.Code != 404 {
			t.Fatal("missing booking not rejected")
		}
	}
}
