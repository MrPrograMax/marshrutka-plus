package web

import (
	"bytes"
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
)

func TestNormalizeAirline(t *testing.T) {
	for _, tc := range []struct {
		input, code string
		valid       bool
	}{
		{" аЭрОфЛоТ ", "SU", true}, {"Aeroflot", "SU", true}, {"Аэрофлот · SU", "SU", true},
		{"su", "SU", true}, {"NordStar", "Y7", true}, {"сибирь", "S7", true},
		{"zz", "ZZ", true}, {"5n", "5N", true}, {"Аэ", "АЭ", false},
		{"Новая авиакомпания", "НОВАЯ АВИАКОМПАНИЯ", false}, {"", "", false}, {"<script>", "<SCRIPT>", false},
	} {
		t.Run(tc.input, func(t *testing.T) {
			code, valid := normalizeAirline(tc.input)
			if code != tc.code || valid != tc.valid {
				t.Fatalf("got %q, %v", code, valid)
			}
		})
	}
}

type airlineBookings struct {
	repositories.BookingRepository
	created bool
	saved   *models.Booking
	flight  *models.Flight
}

func (b *airlineBookings) CreateWithFlight(_ context.Context, flight *models.Flight, booking *models.Booking) (int64, int64, error) {
	b.created = true
	b.saved = booking
	b.flight = flight
	return 10, 42, nil
}

func TestCreateBookingNormalizesAirlineBeforePersistence(t *testing.T) {
	for _, tc := range []struct{ input, code string }{{"Аэрофлот · SU", "SU"}, {"аэрофлот", "SU"}, {"su", "SU"}, {"zz", "ZZ"}, {"Аэ", ""}} {
		t.Run(tc.input, func(t *testing.T) {
			bookings := &airlineBookings{}
			server, err := New(Deps{Bookings: bookings})
			if err != nil {
				t.Fatal(err)
			}
			values := url.Values{"request_key": {"ABCDEFGHIJKLMNOPQRSTUVWXYZ"}, "airline": {tc.input}, "number": {"1758"}, "flight_date": {"2026-10-29"}, "scheduled": {"10:00"}, "seats": {"1"}, "region": {"center"}, "customer_name": {"[test] Иван"}, "phone": {"+70000000001"}, "dropoff": {"[test] Адрес"}}
			req := httptest.NewRequest("POST", "/bookings", strings.NewReader(values.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			server.createBooking(w, req)
			if bookings.created != (tc.code != "") || bookings.created && bookings.flight.Airline != tc.code {
				t.Fatalf("unexpected persistence: flight=%+v, booking=%v", bookings.flight, bookings.created)
			}
			if tc.code != "" && w.Code != http.StatusSeeOther {
				t.Fatalf("status=%d", w.Code)
			}
			if tc.code == "" && (!strings.Contains(w.Body.String(), "Выберите авиакомпанию") || !strings.Contains(w.Body.String(), `id="airline-SU"`)) {
				t.Fatal("error form lost validation message or suggestions")
			}
		})
	}
}

func TestCreateBookingCustomerName(t *testing.T) {
	for _, tc := range []struct {
		name, seats, wantName, wantError string
	}{
		{"", "1", "", "Укажите, на чьё имя заявка"},
		{" \t\n ", "1", "", "Укажите, на чьё имя заявка"},
		{strings.Repeat("Я", 201), "1", "", "не длиннее 200 символов"},
		{"  Иван  ", "1", "Иван", ""},
		{"Анна-Мария О’Нил", "1", "Анна-Мария О’Нил", ""},
		{strings.Repeat("Я", 200), "1", strings.Repeat("Я", 200), ""},
		{"[test] Петров", "0", "", "Число мест должно быть положительным"},
	} {
		bookings := &airlineBookings{}
		server, err := New(Deps{Bookings: bookings})
		if err != nil {
			t.Fatal(err)
		}
		values := url.Values{"request_key": {"ABCDEFGHIJKLMNOPQRSTUVWXYZ"}, "airline": {"SU"}, "number": {"1758"}, "flight_date": {"2026-10-29"}, "scheduled": {"10:00"}, "seats": {tc.seats}, "region": {"center"}, "customer_name": {tc.name}, "phone": {"+70000000001"}, "dropoff": {"[test] Адрес"}}
		req := httptest.NewRequest("POST", "/bookings", strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		server.createBooking(w, req)
		if tc.wantError != "" {
			if bookings.created || !strings.Contains(w.Body.String(), tc.wantError) {
				t.Fatalf("invalid form persisted or lost error %q", tc.wantError)
			}
			formHTML := html.UnescapeString(w.Body.String())
			if !strings.Contains(formHTML, `value="`+strings.TrimSpace(tc.name)+`"`) || !strings.Contains(formHTML, `value="+70000000001"`) {
				t.Fatal("validation error lost contact details")
			}
		} else if w.Code != http.StatusSeeOther || bookings.saved == nil || bookings.saved.CustomerName != tc.wantName {
			t.Fatal("customer name was not saved or trimmed")
		}
	}
}

func TestCreateBookingRequiredFieldsAndBounds(t *testing.T) {
	for _, tc := range []struct{ field, value, wantError string }{
		{"number", " \t\u00a0 ", "Укажите номер авиарейса"}, {"phone", " \n ", "Укажите номер авиарейса"},
		{"dropoff", " \t ", "Укажите номер авиарейса"}, {"region", "invalid", "Выберите район"},
		{"seats", "2147483648", "Число мест"}, {"seats", "999999999999999999999", "Число мест"},
		{"seats", "2147483647", ""}, {"number", " 1758 ", ""},
	} {
		t.Run(tc.field+"/"+tc.value, func(t *testing.T) {
			bookings := &airlineBookings{}
			server, err := New(Deps{Bookings: bookings})
			if err != nil {
				t.Fatal(err)
			}
			values := url.Values{"request_key": {"ABCDEFGHIJKLMNOPQRSTUVWXYZ"}, "airline": {"SU"}, "number": {"1758"}, "flight_date": {"2026-10-29"}, "scheduled": {"10:00"}, "seats": {"1"}, "region": {"center"}, "customer_name": {"[test] Иван"}, "phone": {" +70000000001 "}, "dropoff": {" [test] Адрес "}}
			values.Set(tc.field, tc.value)
			req := httptest.NewRequest("POST", "/bookings", strings.NewReader(values.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			server.createBooking(w, req)
			if tc.wantError != "" {
				if bookings.created || !strings.Contains(w.Body.String(), tc.wantError) || !strings.Contains(w.Body.String(), `value="[test] Иван"`) {
					t.Fatal("invalid fields persisted or form lost")
				}
			} else if w.Code != 303 || bookings.saved == nil || bookings.saved.Phone != "+70000000001" || bookings.saved.DropoffAddr != "[test] Адрес" || bookings.flight.Number != "1758" {
				t.Fatal("valid fields not normalized")
			}
		})
	}
}

func TestBookingCustomerNameDisplay(t *testing.T) {
	server, err := New(Deps{})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "[test] Иван <script>alert(1)</script>"} {
		booking := models.Booking{ID: 1, CustomerName: name, Phone: "+70000000001", Region: models.RegionCenter, Status: models.StatusConfirmed}
		for _, tc := range []struct {
			template string
			data     any
		}{
			{"flight", flightData{Regions: groupByRegion([]models.Booking{booking})}},
			{"booking-row", bookingRow{B: booking}},
		} {
			var buf bytes.Buffer
			if err := server.tmpl.ExecuteTemplate(&buf, tc.template, tc.data); err != nil {
				t.Fatal(err)
			}
			want := html.EscapeString(name)
			if name == "" {
				want = "Имя не указано"
			}
			if !strings.Contains(buf.String(), want) || strings.Contains(buf.String(), "<script>alert(1)</script>") {
				t.Fatalf("%s: customer name missing or unescaped", tc.template)
			}
		}
	}
}

func TestBookingRowActionsAndAssignments(t *testing.T) {
	server, err := New(Deps{})
	if err != nil {
		t.Fatal(err)
	}
	id := int64(5)
	for _, status := range []models.BookingStatus{models.StatusNew, models.StatusConfirmed, models.StatusCompleted, models.StatusNoShow, models.StatusRejectedNoSeat} {
		t.Run(string(status), func(t *testing.T) {
			row := bookingRow{B: models.Booking{ID: 10, Status: status, DispatchID: &id}, Dispatches: []dispatchOption{
				{ID: 5, Label: "А001АА · Водитель", Status: models.DispatchCompleted},
				{ID: 6, Label: "А002АА", Status: models.DispatchPlanned},
				{ID: 7, Label: "Нельзя назначить", Status: models.DispatchCancelled},
			}}
			var buf bytes.Buffer
			if err := server.tmpl.ExecuteTemplate(&buf, "booking-row", row); err != nil {
				t.Fatal(err)
			}
			html := buf.String()
			if !strings.Contains(html, "А001АА") {
				t.Fatal("assigned completed dispatch disappeared")
			}
			if strings.Contains(html, "Нельзя назначить") {
				t.Fatal("cancelled dispatch is offered for assignment")
			}
			if strings.Contains(html, `name="dispatch_id"`) != bookingAssignable(status) {
				t.Fatal("terminal booking assignment must be read-only")
			}
			for _, next := range []models.BookingStatus{models.StatusConfirmed, models.StatusCompleted, models.StatusNoShow, models.StatusRejectedNoSeat} {
				action := `name="status" value="` + string(next) + `"`
				if strings.Contains(html, action) != status.CanTransitionTo(next) {
					t.Fatalf("wrong action %s → %s", status, next)
				}
				if status.CanTransitionTo(next) && !strings.Contains(html, `aria-label="`+bookingAction(next)+`"`) {
					t.Fatal("icon action must have an accessible name")
				}
			}
			if !strings.Contains(html, "help-booking-10") {
				t.Fatal("status explanation missing from partial render")
			}
		})
	}
}
