package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/analytics"
	"github.com/MrPrograMax/marshrutka-plus/internal/flightstatus"
	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

// TestRenderTemplates исполняет каждый шаблон с примерными данными — без БД.
// Ловит ошибки разбора, отсутствующие функции и неверные ссылки на поля.
func TestRenderTemplates(t *testing.T) {
	s, err := New(Deps{})
	if err != nil {
		t.Fatalf("New (разбор шаблонов): %v", err)
	}

	at := time.Date(2026, 7, 21, 7, 45, 0, 0, time.UTC)
	flight := models.Flight{ID: 1, Airline: "Y7", Number: "103", FlightDate: at, ScheduledAt: at, Status: models.FlightScheduled}
	booking := models.Booking{ID: 10, FlightID: 1, Seats: 2, Phone: "+70000000000", DropoffAddr: "ул. Первомайская, 5", Region: models.RegionKayerkan, Channel: models.ChannelPhone, Status: models.StatusNew}

	cases := []struct {
		name string
		data any
		want string
	}{
		{"board", boardData{page: page{Title: "Доска", Nav: "board"}, Date: "21.07.2026", Flights: []boardFlight{{F: flight, Bookings: 3}}}, "Y7 103"},
		{"airport", airportData{page: page{Title: "Табло Алыкеля", Nav: "airport"}, Enabled: true, UpdatedAt: "21.07.2026 14:45:00", Arrivals: []flightstatus.Arrival{{Airline: "Y7", Number: "103", Origin: "Москва", Scheduled: at, Estimated: &at, Status: models.FlightScheduled}}}, "ожидается"},
		{"airport", airportData{Enabled: true, Failed: true, UpdatedAt: "21.07.2026 14:45:00"}, "Ниже последние полученные данные"},
		{"airport", airportData{}, "Обновление табло пока не включено"},
		{"flight", flightData{page: page{Title: "Y7 103", Nav: "board"}, F: flight, Regions: groupByRegion([]models.Booking{booking})}, "Кайеркан"},
		{"new", newData{page: page{Title: "Приём заявки", Nav: "new"}, DateISO: "2026-07-21", Region: "center"}, "Приём заявки"},
	}
	for _, c := range cases {
		var buf bytes.Buffer
		if err := s.tmpl.ExecuteTemplate(&buf, c.name, c.data); err != nil {
			t.Fatalf("исполнение %q: %v", c.name, err)
		}
		if !strings.Contains(buf.String(), c.want) {
			t.Errorf("шаблон %q не содержит %q", c.name, c.want)
		}
	}

	// В карточке рейса у заявки со статусом «новая» должны быть кнопки допустимых переходов.
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, "flight", flightData{page: page{Title: "x", Nav: "board"}, F: flight, Regions: groupByRegion([]models.Booking{booking})}); err != nil {
		t.Fatalf("flight: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "Подтвердить") || !strings.Contains(out, "нет мест") {
		t.Error("не отрендерились кнопки переходов из статуса «новая»")
	}
	if strings.Contains(out, "неявка") {
		t.Error("из «новой» не должно быть перехода в «неявку»")
	}
}

func TestAirportRequiresLogin(t *testing.T) {
	s, err := New(Deps{})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s.Register(mux)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/airport", nil))
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/login?") {
		t.Fatalf("airport route must require login: %d", w.Code)
	}
}

func TestAirportEmptyAndFailedStates(t *testing.T) {
	s, err := New(Deps{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		data   airportData
		want   string
		absent string
	}{
		{"empty", airportData{Enabled: true, UpdatedAt: "02.11.2026 17:10:00"}, "В этом разделе табло аэропорта сейчас нет рейсов.", "Не удалось обновить"},
		{"failed", airportData{Enabled: true, Failed: true}, "Не удалось обновить табло аэропорта.", "сейчас нет рейсов"},
		{"loading", airportData{Enabled: true}, "Загружаем табло аэропорта", "сейчас нет рейсов"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := s.tmpl.ExecuteTemplate(&buf, "airport", tc.data); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(buf.String(), tc.want) || strings.Contains(buf.String(), tc.absent) {
				t.Fatalf("expected %q without %q", tc.want, tc.absent)
			}
		})
	}
}

// TestRenderAuthTemplates исполняет страницы входа и «нет доступа» без БД.
func TestRenderAuthTemplates(t *testing.T) {
	s, err := New(Deps{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	var login bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&login, "login", loginData{Next: "/", Error: "Неверный логин или пароль."}); err != nil {
		t.Fatalf("login: %v", err)
	}
	if !strings.Contains(login.String(), "Вход") || !strings.Contains(login.String(), "Неверный") {
		t.Error("страница входа не отрендерилась")
	}

	var forbidden bytes.Buffer
	data := forbiddenData{page: pageForUser(&models.User{Login: "drv", Role: models.RoleDriver}, "Нет доступа", "")}
	if err := s.tmpl.ExecuteTemplate(&forbidden, "forbidden", data); err != nil {
		t.Fatalf("forbidden: %v", err)
	}
	if !strings.Contains(forbidden.String(), "Водитель") {
		t.Error("страница «нет доступа» не показала роль")
	}

	var users bytes.Buffer
	ud := usersData{
		page:            pageForUser(&models.User{Login: "owner", Role: models.RoleManager}, "Сотрудники", "users"),
		Users:           []userRow{{U: models.User{Login: "operator", Role: models.RoleOperator, Active: true}, CanToggle: true, CanResetPw: true}},
		AssignableRoles: []roleOption{{Value: models.RoleOperator, Label: "Оператор"}},
	}
	if err := s.tmpl.ExecuteTemplate(&users, "users", ud); err != nil {
		t.Fatalf("users: %v", err)
	}
	if !strings.Contains(users.String(), "operator") || !strings.Contains(users.String(), "Отключить") {
		t.Error("список учёток не отрендерился")
	}
}

// TestRenderSummary исполняет страницу сводки владельца без БД.
func TestRenderSummary(t *testing.T) {
	s, err := New(Deps{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	day := time.Date(2026, 7, 21, 0, 0, 0, 0, time.UTC)
	sum := &analytics.Summary{
		From:   day,
		To:     day,
		Counts: analytics.StatusCounts{Total: 5, Completed: 2, RejectedNoSeats: 1, NoShow: 1, New: 1, Seats: 9},
		Fill:   analytics.FillStats{Dispatches: 1, Assigned: 2, Capacity: 8},
		ByDay:  []analytics.DayStat{{Date: day, Total: 4, Completed: 1, Rejected: 1, NoShow: 1}},
		ByHour: []analytics.HourStat{{Hour: 7, Total: 4}},
	}
	var buf bytes.Buffer
	data := summaryData{page: pageForUser(&models.User{Login: "owner", Role: models.RoleManager}, "Сводка", "summary"), S: sum, FromISO: "2026-07-21", ToISO: "2026-07-21"}
	data.DayChart, data.HourChart = summaryCharts(sum)
	if err := s.tmpl.ExecuteTemplate(&buf, "summary", data); err != nil {
		t.Fatalf("summary: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "height:100%") || strings.Contains(out, "ZgotmplZ") {
		t.Error("chart values were not rendered as CSS percentages")
	}
	// Доля отказов = 1/(2+1) = 33.3%; заполняемость = 2/8 = 25%.
	if !strings.Contains(out, "Доля отказов") || !strings.Contains(out, "33.3") || !strings.Contains(out, "25%") {
		t.Error("сводка не показала ключевые числа")
	}
}
