package web

import (
	"bytes"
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

type noTimeAllocationDispatches struct {
	assignmentDispatches
	calls  int
	result repositories.AllocationResult
}

func (d *noTimeAllocationDispatches) AutoAllocate(context.Context, int64) (repositories.AllocationResult, error) {
	d.calls++
	return d.result, nil
}

func TestAutoAllocateWithEmptyForm(t *testing.T) {
	for _, tc := range []struct {
		result repositories.AllocationResult
		want   string
	}{
		{repositories.AllocationResult{Assigned: 2, Created: 1}, "Распределено заявок: 2. Добавлено машин: 1."},
		{repositories.AllocationResult{}, "Заявок без машины нет"},
		{repositories.AllocationResult{Pending: []int64{7}}, "Без машины: №7"},
	} {
		d := &noTimeAllocationDispatches{result: tc.result}
		s, err := New(Deps{Users: &editUsersRepo{role: models.RoleOperator}, Flights: assignmentFlights{}, Bookings: &assignmentBookings{}, Dispatches: d, Vehicles: assignmentVehicles{}, Drivers: assignmentDrivers{}})
		if err != nil {
			t.Fatal(err)
		}
		token, err := s.sessions.create(1, 0)
		if err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		s.Register(mux)
		r := httptest.NewRequest("POST", "/flights/1/allocate", strings.NewReader("command_key=ABCDEFGHIJKLMNOPQRSTUVWXYZ"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		r.Header.Set("HX-Request", "true")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != 200 || d.calls != 1 || !strings.Contains(w.Body.String(), tc.want) {
			t.Fatalf("empty form failed: %d %s", w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), `id="auto-start"`) || strings.Contains(w.Body.String(), `id="auto-end"`) {
			t.Fatal("auto still asks for a time")
		}
	}
}

func TestOptionalPlanningWindow(t *testing.T) {
	for _, tc := range []struct {
		start, end   string
		valid, empty bool
	}{
		{"", "", true, true},
		{"2026-10-30T19:00", "2026-10-30T21:00", true, false},
		{"2026-10-30T19:00", "", false, false},
		{"", "2026-10-30T21:00", false, false},
		{"2026-10-30T21:00", "2026-10-30T19:00", false, false},
	} {
		r := httptest.NewRequest("POST", "/", strings.NewReader(url.Values{"starts_at": {tc.start}, "ends_at": {tc.end}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		start, end, err := parseWindow(r)
		if (err == nil) != tc.valid {
			t.Fatalf("window %v: %v", tc, err)
		}
		if tc.empty && (start != nil || end != nil) {
			t.Fatal("empty window got invented times")
		}
	}
}

func TestPlanningRoutesRequireOperator(t *testing.T) {
	for _, role := range []models.Role{"", models.RoleDriver} {
		s, err := New(Deps{Users: &editUsersRepo{role: role}})
		if err != nil {
			t.Fatal(err)
		}
		token, err := s.sessions.create(1, 0)
		if err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		s.Register(mux)
		for _, route := range []string{"POST /flights/1/allocate", "GET /dispatches/1/edit", "POST /dispatches/1/edit", "GET /dispatches/1", "POST /dispatches/1/route"} {
			parts := strings.Split(route, " ")
			r := httptest.NewRequest(parts[0], parts[1], nil)
			if role != "" {
				r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if role == "" && w.Code != 303 || role != "" && w.Code != 403 {
				t.Fatalf("%s %s: %d", role, route, w.Code)
			}
		}
	}
}

func TestDepartureTemplatesAndRoute(t *testing.T) {
	s, err := New(Deps{})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 30, 10, 0, 0, 0, krat)
	f := models.Flight{ID: 3, Direction: models.Departure, Airline: "Y7", Number: "105", ScheduledAt: at}
	stops := []models.Booking{{ID: 1, DropoffAddr: "Ленинский проспект, 26", Region: models.RegionCenter, CustomerName: "[test] Иван", Phone: "+70000000000", Seats: 2}}
	mapURL := routeURL(stops, models.Departure)
	u, err := url.Parse(mapURL)
	if err != nil {
		t.Fatal(err)
	}
	points := strings.Split(u.Query().Get("rtext"), "~")
	if len(points) != 2 || !strings.Contains(points[0], stops[0].DropoffAddr) || points[1] != "Аэропорт Норильск Алыкель" || u.Query().Get("rtt") != "auto" {
		t.Fatal("invalid outbound route")
	}
	if strings.Contains(mapURL, url.QueryEscape(stops[0].CustomerName)) || strings.Contains(mapURL, url.QueryEscape(stops[0].Phone)) {
		t.Fatal("contact data leaked into route")
	}
	u, err = url.Parse(routeURL(stops, models.Arrival))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(u.Query().Get("rtext"), "Аэропорт Норильск Алыкель~") {
		t.Fatal("invalid inbound route")
	}
	for _, tc := range []struct {
		name string
		data any
		want []string
	}{
		{"new", newData{Direction: models.Departure}, []string{"План вылета", "Адрес забора", "name=\"pickup_at\""}},
		{"flight", flightData{F: f}, []string{"План вылета", "Автоподбор машин"}},
		{"trip-edit", tripEditData{F: f}, []string{"Сохранить поездку"}},
		{"manifest", manifestData{F: f, D: models.Dispatch{ID: 1, Status: models.DispatchPlanned, UpdatedAt: at}, Stops: stops, MapURL: mapURL}, []string{"[test] Иван", "Яндекс Картах", "Вылет Y7 105", "/dispatches/1/route"}},
	} {
		var b bytes.Buffer
		if err := s.tmpl.ExecuteTemplate(&b, tc.name, tc.data); err != nil {
			t.Fatal(err)
		}
		for _, want := range tc.want {
			if !strings.Contains(b.String(), want) {
				t.Fatalf("%s missing %s", tc.name, want)
			}
		}
	}
}
