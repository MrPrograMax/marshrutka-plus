package flightstatus

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"golang.org/x/text/encoding/charmap"
)

func TestArrivalsWindows1251(t *testing.T) {
	body, err := os.ReadFile("testdata/board_arrivals.html")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := charmap.Windows1251.NewEncoder().Bytes(body)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.FormValue("data") != "arr" {
			t.Error("expected POST data=arr")
		}
		w.Header().Set("Content-Type", "text/html; charset=windows-1251")
		_, _ = w.Write(encoded)
	}))
	defer srv.Close()
	arrivals, err := NewNorilskBoard(srv.URL, BoardArrivals).Arrivals(context.Background())
	if err != nil || len(arrivals) != 3 {
		t.Fatalf("Windows-1251 arrivals: count=%d, err=%v", len(arrivals), err)
	}
	if arrivals[0].Airline != "S7" || arrivals[0].Origin != "Москва" || arrivals[0].Status != models.FlightLanded {
		t.Fatalf("incorrect decoding: %+v", arrivals[0])
	}
}

func TestParseRejectsNonBoardResponse(t *testing.T) {
	if _, err := parseArrivals("<html>Service unavailable</html>", time.Now()); err == nil {
		t.Fatal("an error page must not replace the board with an empty list")
	}
	if rows, err := parseArrivals("<table></table>", time.Now()); err != nil || len(rows) != 0 {
		t.Fatalf("valid empty board: rows=%v, err=%v", rows, err)
	}
}

func TestBoardEmptyAndFailedResponses(t *testing.T) {
	const noArrivals = `<h3>В ближайшее время прибывающих рейсов не ожидается<br></h3>`
	const noDepartures = `<h3>В ближайшее время отправлений не ожидается<br></h3>`
	const flight = `<table><tr><td>Уточните позже</td><td>ЮТ 6162</td><td>Красноярск</td><td>2 ноября 20:00</td><td>&nbsp;</td></tr></table>`
	for _, tc := range []struct {
		name     string
		mode     BoardMode
		body     string
		status   int
		wantRows int
		wantErr  bool
	}{
		{"empty arrivals", BoardArrivals, noArrivals, http.StatusOK, 0, false},
		{"empty departures", BoardDepartures, noDepartures, http.StatusOK, 0, false},
		{"both empty", BoardAll, noArrivals + noDepartures, http.StatusOK, 0, false},
		{"empty with whitespace", BoardAll, "\n" + noArrivals + "\n\t" + noDepartures + "\n", http.StatusOK, 0, false},
		{"departures only", BoardAll, noArrivals + flight, http.StatusOK, 1, false},
		{"arrivals only", BoardAll, flight + noDepartures, http.StatusOK, 1, false},
		{"server error", BoardArrivals, noArrivals, http.StatusInternalServerError, 0, true},
		{"blank response", BoardArrivals, "", http.StatusOK, 0, true},
		{"unknown page", BoardArrivals, "<h3>Service unavailable</h3>", http.StatusOK, 0, true},
		{"partial failure", BoardAll, noArrivals + "<h3>Service unavailable</h3>", http.StatusOK, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Официальный источник использует Windows-1251.
			encoded, err := charmap.Windows1251.NewEncoder().Bytes([]byte(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.FormValue("data") != string(tc.mode) {
					t.Errorf("expected POST data=%s", tc.mode)
				}
				w.Header().Set("Content-Type", "text/html; charset=windows-1251")
				w.WriteHeader(tc.status)
				_, _ = w.Write(encoded)
			}))
			defer srv.Close()
			rows, err := NewNorilskBoard(srv.URL, tc.mode).Arrivals(context.Background())
			if (err != nil) != tc.wantErr || len(rows) != tc.wantRows {
				t.Fatalf("rows=%d, err=%v; want rows=%d, error=%v", len(rows), err, tc.wantRows, tc.wantErr)
			}
		})
	}
}

func TestEstimateDoesNotOverrideFinalStatus(t *testing.T) {
	now := time.Date(2026, 7, 19, 8, 0, 0, 0, krat)
	for _, tc := range []struct {
		label string
		want  models.FlightStatus
	}{
		{"Прилетел", models.FlightLanded},
		{"Отменён", models.FlightCancelled},
		{"Не прилетел", models.FlightDelayed},
	} {
		body := fmt.Sprintf(`<table><tr><td>%s</td><td>Y7 103</td><td>Москва</td><td>19 июля 07:25</td><td>19 июля 08:30</td></tr></table>`, tc.label)
		arr, err := parseArrivals(body, now)
		if err != nil || len(arr) != 1 {
			t.Fatalf("parse: %v, rows=%d", err, len(arr))
		}
		if arr[0].Status != tc.want {
			t.Errorf("%s с поздним ETA: got %s, want %s", tc.label, arr[0].Status, tc.want)
		}
	}
}

func TestParseArrivalsFixture(t *testing.T) {
	body, err := os.ReadFile("testdata/board_arrivals.html")
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	now := time.Date(2026, 7, 19, 8, 0, 0, 0, krat)
	arr, err := parseArrivals(string(body), now)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	// В ответе data=arr «Вылетел» — тоже прилёт, ещё в пути.
	if len(arr) != 3 {
		t.Fatalf("ожидалось 3 рейса, получено %d: %+v", len(arr), arr)
	}

	// Кириллическая «С7» нормализована в «S7» — иначе рейс не сошёлся бы.
	if arr[0].Airline != "S7" || arr[0].Number != "2581" || arr[0].Status != models.FlightLanded {
		t.Fatalf("строка 1 неверна: %+v", arr[0])
	}
	if arr[0].Origin != "Москва" {
		t.Fatalf("город вылета: %q", arr[0].Origin)
	}
	if got := arr[0].Scheduled.In(krat); got.Hour() != 7 || got.Minute() != 25 || got.Day() != 19 {
		t.Fatalf("время рейса 1: %s", got)
	}
	if arr[1].Airline != "Y7" || arr[1].Number != "103" || arr[1].Status != models.FlightLanded {
		t.Fatalf("строка 2 неверна: %+v", arr[1])
	}
	if arr[2].Status != models.FlightScheduled || arr[2].SourceStatus != "Вылетел" {
		t.Fatalf("рейс в пути потерян: %+v", arr[2])
	}
}

func TestNormalizeAirline(t *testing.T) {
	cases := map[string]string{
		"С7": "S7", // кириллическая С + 7 → S7 (явный алиас)
		"Y7": "Y7", // латиница без изменений
		"У7": "Y7", // кириллическая У + 7 → Y7 (гомоглиф)
		"u6": "U6", // регистр
	}
	for in, want := range cases {
		if got := normalizeAirline(in); got != want {
			t.Errorf("normalizeAirline(%q) = %q, ждём %q", in, got, want)
		}
	}
}

func TestStatusFromBoard(t *testing.T) {
	ok := map[string]models.FlightStatus{
		"Прилетел":      models.FlightLanded,
		"Не прилетел":   models.FlightScheduled, // ещё в пути, не отмена
		"Задерживается": models.FlightDelayed,
		"Отменён":       models.FlightCancelled,
		"Вылетел":       models.FlightScheduled,
		"Не вылетел":    models.FlightScheduled,
	}
	for raw, want := range ok {
		got, valid := statusFromBoard(raw)
		if !valid || got != want {
			t.Errorf("statusFromBoard(%q) = %q,%v; ждём %q", raw, got, valid, want)
		}
	}
	if _, valid := statusFromBoard("Уточните позже"); valid {
		t.Error("неизвестный статус нельзя записывать в БД")
	}
}

func TestKeepAllSourceStatuses(t *testing.T) {
	body := `<table>
<tr><td>Вылетел</td><td>А2 9772</td><td>Диксон</td><td>29 октября 18:45</td><td>&nbsp;</td></tr>
<tr><td>Не вылетел</td><td>А2 9764</td><td>Диксон</td><td>29 октября 20:50</td><td>&nbsp;</td></tr>
<tr><td>Уточните позже</td><td>Y7 4012</td><td>Уфа</td><td>29 октября 19:45</td><td>&nbsp;</td></tr>
</table>`
	rows, err := parseArrivals(body, time.Date(2026, 10, 29, 17, 0, 0, 0, krat))
	if err != nil || len(rows) != 3 {
		t.Fatalf("source rows disappeared: rows=%v, err=%v", rows, err)
	}
	if rows[0].Airline != "A2" || rows[0].SourceStatus != "Вылетел" || rows[1].SourceStatus != "Не вылетел" || rows[1].Scheduled.In(krat).Format("15:04") != "20:50" {
		t.Fatalf("source changed: %+v", rows)
	}
	if rows[2].Status != "" || rows[2].SourceStatus != "Уточните позже" {
		t.Fatalf("unknown status should be displayed verbatim: %+v", rows[2])
	}
}

func TestParseBoardTime(t *testing.T) {
	now := time.Date(2026, 7, 19, 8, 0, 0, 0, krat)
	got, err := parseBoardTime("19 июля 07:25", now)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if l := got.In(krat); l.Year() != 2026 || l.Month() != time.July || l.Day() != 19 || l.Hour() != 7 || l.Minute() != 25 {
		t.Fatalf("время: %s", l)
	}

	// Край года: конец декабря → январь = следующий год.
	dec := time.Date(2026, 12, 31, 20, 0, 0, 0, krat)
	jan, _ := parseBoardTime("2 января 05:00", dec)
	if y := jan.In(krat).Year(); y != 2027 {
		t.Errorf("2 января при 31.12.2026 → год %d, ждём 2027", y)
	}
	// И обратно: начало января → декабрь = прошлый год.
	janNow := time.Date(2027, 1, 2, 6, 0, 0, 0, krat)
	decT, _ := parseBoardTime("30 декабря 23:00", janNow)
	if y := decT.In(krat).Year(); y != 2026 {
		t.Errorf("30 декабря при 02.01.2027 → год %d, ждём 2026", y)
	}
}
