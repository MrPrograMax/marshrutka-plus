package flightstatus

import (
	"context"
	"testing"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
)

// fakeBoard отдаёт заранее заданные прилёты.
type fakeBoard struct{ arrivals []Arrival }

func (b fakeBoard) Arrivals(context.Context) ([]Arrival, error) { return b.arrivals, nil }

// fakeFlights — подмена FlightRepository: рейсы дня и запись вызовов UpdateStatus.
type fakeFlights struct {
	repositories.FlightRepository
	day     []models.Flight
	updates map[int64]flightUpdate
}

type flightUpdate struct {
	status models.FlightStatus
	est    *time.Time
	arr    *time.Time
}

func (f *fakeFlights) Upsert(context.Context, *models.Flight) (int64, error) { return 0, nil }
func (f *fakeFlights) Get(context.Context, int64) (*models.Flight, error) {
	return nil, repositories.ErrNotFound
}
func (f *fakeFlights) ListByDate(context.Context, time.Time) ([]models.Flight, error) {
	return f.day, nil
}
func (f *fakeFlights) UpdateStatus(_ context.Context, id int64, status models.FlightStatus, est, arr *time.Time) error {
	f.updates[id] = flightUpdate{status: status, est: est, arr: arr}
	return nil
}

func TestSync(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 7, 19, 8, 0, 0, 0, krat)
	sched := time.Date(2026, 7, 19, 7, 25, 0, 0, krat)
	eta := time.Date(2026, 7, 19, 8, 30, 0, 0, krat)

	flights := &fakeFlights{
		day: []models.Flight{
			{ID: 1, Airline: "S7", Number: "2581"},
			{ID: 2, Airline: "Y7", Number: "103"},
			{ID: 3, Airline: "Y7", Number: "103", Direction: models.Departure},
		},
		updates: map[int64]flightUpdate{},
	}
	board := fakeBoard{arrivals: []Arrival{
		{Airline: "Y7", Number: "103", Scheduled: sched, SourceStatus: "Уточните позже"}, // неизвестный статус не записывается
		{Airline: "S7", Number: "2581", Status: models.FlightLanded, Scheduled: sched},
		{Airline: "Y7", Number: "103", Status: models.FlightDelayed, Scheduled: sched, Estimated: &eta},
		{Airline: "U6", Number: "999", Status: models.FlightLanded, Scheduled: sched},                   // нет такого рейса
		{Airline: "Y7", Number: "103", Status: models.FlightLanded, Scheduled: sched.AddDate(0, 0, -1)}, // вчерашний рейс
		{Airline: "Y7", Number: "103", Status: models.FlightLanded},                                     // неизвестная дата
	}}

	n, err := Sync(ctx, board, flights, now)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	// Обновлены только два известных рейса; строка без брони пропущена.
	if n != 2 || len(flights.updates) != 2 {
		t.Fatalf("ожидалось 2 обновления, получено n=%d, updates=%d", n, len(flights.updates))
	}

	// Прилетел → landed + факт посадки.
	u1 := flights.updates[1]
	if u1.status != models.FlightLanded || u1.arr == nil || !u1.arr.Equal(now) {
		t.Fatalf("рейс 1: ждём landed + arrived, получено %+v", u1)
	}
	// Задержка → delayed + ETA, факт посадки не проставлен.
	u2 := flights.updates[2]
	if u2.status != models.FlightDelayed || u2.est == nil || u2.arr != nil {
		t.Fatalf("рейс 2: ждём delayed + est без arrived, получено %+v", u2)
	}
	if _, ok := flights.updates[0]; ok {
		t.Error("несуществующий рейс не должен обновляться")
	}

	// Повторное наблюдение не отодвигает время посадки и буфер уведомлений.
	flights.day[0].ArrivedAt = u1.arr
	if _, err := Sync(ctx, board, flights, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := flights.updates[1].arr; got == nil || !got.Equal(now) {
		t.Fatalf("повторный опрос изменил время посадки: %v", got)
	}
}
