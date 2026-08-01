// Package analytics — сводка для владельца: агрегаты спроса и заполняемости
// поверх той же БД. Отдельный модуль (решение №6): read-only, диспетчерскую
// не трогает, в фазе 2 вырастает в кабинет владельца.
package analytics

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// krasnoyarsk — местное время (UTC+7) для разреза пиков по часам прилёта.
const krasnoyarsk = "Asia/Krasnoyarsk"

// Service — источник агрегатов над *sql.DB.
type Service struct {
	db *sql.DB
}

// New создаёт сервис сводки над готовым *sql.DB.
func New(db *sql.DB) *Service {
	return &Service{db: db}
}

// StatusCounts — заявки за период в разрезе статусов. Спрос = выполненные +
// отказы «нет мест»: именно отказы отвечают владельцу, хватает ли машин.
type StatusCounts struct {
	Total           int
	New             int
	Confirmed       int
	Completed       int
	RejectedNoSeats int
	NoShow          int
	Seats           int // суммарно запрошенных мест
}

// RefusalRate — доля отказов «нет мест» среди решённых по вместимости заявок
// (выполнено + отказано). 0, если таких заявок ещё нет.
func (c StatusCounts) RefusalRate() float64 {
	decided := c.Completed + c.RejectedNoSeats
	if decided == 0 {
		return 0
	}
	return float64(c.RejectedNoSeats) / float64(decided) * 100
}

// FillStats — заполняемость поданных машин за период.
type FillStats struct {
	Dispatches int // число подач (без отменённых)
	Assigned   int // распределено мест
	Capacity   int // суммарная вместимость
}

// Percent — заполняемость в процентах; 0 при нулевой вместимости.
func (f FillStats) Percent() int {
	if f.Capacity == 0 {
		return 0
	}
	return f.Assigned * 100 / f.Capacity
}

// DayStat — заявки за один день прилёта (пики по дням).
type DayStat struct {
	Date      time.Time
	Total     int
	Completed int
	Rejected  int
	NoShow    int
}

// HourStat — заявки по часу прилёта в местном времени (пики по часам).
type HourStat struct {
	Hour  int
	Total int
}

// Summary — сводка за период [From, To] по дате прилёта.
type Summary struct {
	From, To time.Time
	Counts   StatusCounts
	Fill     FillStats
	ByDay    []DayStat
	ByHour   []HourStat
}

// Summarize собирает сводку за период по дате прилёта (границы включительно).
func (s *Service) Summarize(ctx context.Context, from, to time.Time) (*Summary, error) {
	f := from.Format("2006-01-02")
	t := to.Format("2006-01-02")
	out := &Summary{From: from, To: to}

	counts, err := s.counts(ctx, f, t)
	if err != nil {
		return nil, err
	}
	out.Counts = counts

	fill, err := s.fill(ctx, f, t)
	if err != nil {
		return nil, err
	}
	out.Fill = fill

	byDay, err := s.byDay(ctx, f, t)
	if err != nil {
		return nil, err
	}
	out.ByDay = byDay

	byHour, err := s.byHour(ctx, f, t)
	if err != nil {
		return nil, err
	}
	out.ByHour = byHour

	return out, nil
}

func (s *Service) counts(ctx context.Context, from, to string) (StatusCounts, error) {
	const q = `
SELECT
  count(*),
  count(*) FILTER (WHERE b.status = 'new'),
  count(*) FILTER (WHERE b.status = 'confirmed'),
  count(*) FILTER (WHERE b.status = 'completed'),
  count(*) FILTER (WHERE b.status = 'rejected_no_seats'),
  count(*) FILTER (WHERE b.status = 'no_show'),
  coalesce(sum(b.seats), 0)
FROM bookings b
JOIN flights f ON f.id = b.flight_id
WHERE f.flight_date BETWEEN $1::date AND $2::date`
	var c StatusCounts
	err := s.db.QueryRowContext(ctx, q, from, to).Scan(
		&c.Total, &c.New, &c.Confirmed, &c.Completed, &c.RejectedNoSeats, &c.NoShow, &c.Seats)
	if err != nil {
		return c, fmt.Errorf("analytics counts: %w", err)
	}
	return c, nil
}

func (s *Service) fill(ctx context.Context, from, to string) (FillStats, error) {
	// Вместимость и число поданных (не отменённых) машин за период.
	const capQ = `
SELECT count(*), coalesce(sum(v.capacity), 0)
FROM dispatches d
JOIN flights f  ON f.id = d.flight_id
JOIN vehicles v ON v.id = d.vehicle_id
WHERE f.flight_date BETWEEN $1::date AND $2::date
  AND d.status <> 'cancelled'`
	var f FillStats
	if err := s.db.QueryRowContext(ctx, capQ, from, to).Scan(&f.Dispatches, &f.Capacity); err != nil {
		return f, fmt.Errorf("analytics fill capacity: %w", err)
	}
	// Распределённые места в эти же подачи.
	const asgQ = `
SELECT coalesce(sum(b.seats), 0)
FROM bookings b
JOIN dispatches d ON d.id = b.dispatch_id
JOIN flights f    ON f.id = d.flight_id
WHERE f.flight_date BETWEEN $1::date AND $2::date
  AND d.status <> 'cancelled'`
	if err := s.db.QueryRowContext(ctx, asgQ, from, to).Scan(&f.Assigned); err != nil {
		return f, fmt.Errorf("analytics fill assigned: %w", err)
	}
	return f, nil
}

func (s *Service) byDay(ctx context.Context, from, to string) ([]DayStat, error) {
	const q = `
SELECT f.flight_date,
  count(*),
  count(*) FILTER (WHERE b.status = 'completed'),
  count(*) FILTER (WHERE b.status = 'rejected_no_seats'),
  count(*) FILTER (WHERE b.status = 'no_show')
FROM bookings b
JOIN flights f ON f.id = b.flight_id
WHERE f.flight_date BETWEEN $1::date AND $2::date
GROUP BY f.flight_date
ORDER BY f.flight_date`
	rows, err := s.db.QueryContext(ctx, q, from, to)
	if err != nil {
		return nil, fmt.Errorf("analytics by day: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []DayStat
	for rows.Next() {
		var d DayStat
		if err := rows.Scan(&d.Date, &d.Total, &d.Completed, &d.Rejected, &d.NoShow); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Service) byHour(ctx context.Context, from, to string) ([]HourStat, error) {
	// Час прилёта — по местному времени (UTC+7), не по UTC.
	const q = `
SELECT extract(hour FROM (f.scheduled_at AT TIME ZONE $3))::int AS hour, count(*)
FROM bookings b
JOIN flights f ON f.id = b.flight_id
WHERE f.flight_date BETWEEN $1::date AND $2::date
GROUP BY hour
ORDER BY hour`
	rows, err := s.db.QueryContext(ctx, q, from, to, krasnoyarsk)
	if err != nil {
		return nil, fmt.Errorf("analytics by hour: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []HourStat
	for rows.Next() {
		var h HourStat
		if err := rows.Scan(&h.Hour, &h.Total); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
