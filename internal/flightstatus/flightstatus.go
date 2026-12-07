// Package flightstatus подтягивает фактические статусы прилётов с онлайн-табло
// аэропорта на рейсы в БД. Табло — за интерфейсом Board (адаптер, длинный
// поводок, решение №17): недоступность деградирует в ручной режим, схему БД
// не трогает.
package flightstatus

import (
	"context"
	"strings"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
)

// krat — местное время Алыкеля (UTC+7): табло отдаёт локальное время.
var krat = time.FixedZone("KRAT", 7*3600)

// Arrival — строка прилёта с табло, уже нормализованная под нашу схему.
type Arrival struct {
	Airline      string              // нормализованный код перевозчика (С7 → S7)
	Number       string              // номер рейса
	Origin       string              // город вылета (для показа/диагностики)
	Status       models.FlightStatus // сопоставленный статус
	SourceStatus string              // исходный статус аэропорта, включая ещё неизвестные
	Scheduled    time.Time           // время рейса с табло (UTC)
	Estimated    *time.Time          // новое время при задержке; nil, если нет
}

// Board — источник прилётов (онлайн-табло аэропорта).
type Board interface {
	// Arrivals возвращает текущие прилёты с табло.
	Arrivals(ctx context.Context) ([]Arrival, error)
}

// Sync подтягивает статусы с табло на рейсы дня now (по местной дате) и
// возвращает число обновлённых рейсов. Рейс, которого нет на табло, не трогаем:
// отсутствие ≠ отмена (решение №17); выдумывать рейсы тоже нельзя.
func Sync(ctx context.Context, board Board, flights repositories.FlightRepository, now time.Time) (int, error) {
	arrivals, err := board.Arrivals(ctx)
	if err != nil {
		return 0, err
	}
	dayFlights, err := flights.ListByDate(ctx, now)
	if err != nil {
		return 0, err
	}

	index := make(map[string]models.Flight, len(dayFlights))
	for _, f := range dayFlights {
		if f.Direction.ToAirport() {
			continue
		}
		index[matchKey(f.Airline, f.Number)] = f
	}

	updated := 0
	for _, a := range arrivals {
		// На табло могут остаться вчерашние рейсы с тем же номером.
		if a.Status == "" || a.Scheduled.IsZero() || a.Scheduled.In(krat).Format("2006-01-02") != now.In(krat).Format("2006-01-02") {
			continue
		}
		f, ok := index[matchKey(a.Airline, a.Number)]
		if !ok {
			continue
		}
		var arrived *time.Time
		if a.Status == models.FlightLanded {
			// Табло не отдаёт отдельного фактического времени посадки.
			// Консервативно отсчитываем буфер с первого наблюдения «прилетел»,
			// не от плана; следующие опросы это время не сдвигают.
			arrived = f.ArrivedAt
			if arrived == nil {
				observed := now.UTC()
				arrived = &observed
			}
		}
		if err := flights.UpdateStatus(ctx, f.ID, a.Status, a.Estimated, arrived); err != nil {
			return updated, err
		}
		updated++
	}
	return updated, nil
}

// matchKey — ключ сопоставления рейса и строки табло по перевозчику и номеру.
func matchKey(airline, number string) string {
	return strings.ToUpper(strings.TrimSpace(airline)) + " " + strings.TrimSpace(number)
}
