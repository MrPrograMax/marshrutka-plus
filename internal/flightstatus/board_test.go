package flightstatus

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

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

	// Два «Прилетел»; строка «Вылетел» отсеяна.
	if len(arr) != 2 {
		t.Fatalf("ожидалось 2 прилёта (без «Вылетел»), получено %d: %+v", len(arr), arr)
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
	}
	for raw, want := range ok {
		got, valid := statusFromBoard(raw)
		if !valid || got != want {
			t.Errorf("statusFromBoard(%q) = %q,%v; ждём %q", raw, got, valid, want)
		}
	}
	if _, valid := statusFromBoard("Вылетел"); valid {
		t.Error("«Вылетел» не прилёт — должен отсеиваться")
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
