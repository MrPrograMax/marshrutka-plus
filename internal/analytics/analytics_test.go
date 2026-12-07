package analytics

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// testDB подключается к TEST_DATABASE_URL и чистит таблицы; без переменной — skip.
func testDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL не задан — тест сводки пропущен")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	lockIntegrationTests(t, db)
	if _, err := db.Exec("TRUNCATE flights, bookings, dispatches, vehicles, drivers RESTART IDENTITY CASCADE"); err != nil {
		t.Fatalf("truncate: %v (миграции применены?)", err)
	}
	return db
}

// integrationLockKey совпадает с ключом в internal/repositories: тесты обоих
// пакетов сериализуются на общей БД.
const integrationLockKey = 918273

// lockIntegrationTests берёт advisory-lock на выделенном соединении на время теста,
// чтобы параллельные TRUNCATE из разных пакетов не ловили дедлок.
func lockIntegrationTests(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("lock conn: %v", err)
	}
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", integrationLockKey); err != nil {
		t.Fatalf("advisory lock: %v", err)
	}
	t.Cleanup(func() {
		_, _ = conn.ExecContext(ctx, "SELECT pg_advisory_unlock($1)", integrationLockKey)
		_ = conn.Close()
		_ = db.Close()
	})
}

func TestSummarize(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	// Рейс A — 21.07, прилёт 07:45 местного (00:45 UTC). Рейс B — 22.07, 10:00 местного.
	var flightA, flightB int64
	must(t, db.QueryRowContext(ctx, `INSERT INTO flights (airline, number, flight_date, scheduled_at, status)
		VALUES ('Y7','103','2026-07-21','2026-07-21 00:45:00+00','scheduled') RETURNING id`).Scan(&flightA))
	must(t, db.QueryRowContext(ctx, `INSERT INTO flights (airline, number, flight_date, scheduled_at, status)
		VALUES ('S7','200','2026-07-22','2026-07-22 03:00:00+00','scheduled') RETURNING id`).Scan(&flightB))

	var veh, drv, disp int64
	must(t, db.QueryRowContext(ctx, `INSERT INTO vehicles (plate, capacity) VALUES ('А001АА24', 8) RETURNING id`).Scan(&veh))
	must(t, db.QueryRowContext(ctx, `INSERT INTO drivers (name, phone) VALUES ('Петров','+70000000000') RETURNING id`).Scan(&drv))
	must(t, db.QueryRowContext(ctx, `INSERT INTO dispatches (flight_id, vehicle_id, driver_id, status)
		VALUES ($1,$2,$3,'planned') RETURNING id`, flightA, veh, drv).Scan(&disp))

	insBooking(t, db, flightA, 2, "completed", &disp) // распределена в подачу
	insBooking(t, db, flightA, 1, "rejected_no_seats", &disp)
	insBooking(t, db, flightA, 1, "no_show", &disp)
	insBooking(t, db, flightA, 3, "new", nil)
	insBooking(t, db, flightB, 2, "completed", nil)

	sum, err := New(db).Summarize(ctx,
		time.Date(2026, 7, 20, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 7, 23, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("summarize: %v", err)
	}

	c := sum.Counts
	if c.Total != 5 || c.Completed != 2 || c.RejectedNoSeats != 1 || c.NoShow != 1 || c.New != 1 || c.Seats != 9 {
		t.Fatalf("счётчики статусов неверны: %+v", c)
	}
	// Доля отказов = 1 / (2 выполнено + 1 отказ) = 33.3%.
	if r := c.RefusalRate(); r < 33.0 || r > 33.7 {
		t.Fatalf("доля отказов ≈33%%, получено %.2f", r)
	}

	if sum.Fill.Dispatches != 1 || sum.Fill.Capacity != 8 || sum.Fill.Assigned != 2 || sum.Fill.Percent() != 25 {
		t.Fatalf("заполняемость неверна: %+v (percent=%d)", sum.Fill, sum.Fill.Percent())
	}

	if len(sum.ByDay) != 2 {
		t.Fatalf("ожидалось 2 дня, получено %d", len(sum.ByDay))
	}
	d1 := sum.ByDay[0]
	if d1.Total != 4 || d1.Completed != 1 || d1.Rejected != 1 || d1.NoShow != 1 {
		t.Fatalf("день 1 неверен: %+v", d1)
	}
	if sum.ByDay[1].Total != 1 || sum.ByDay[1].Completed != 1 {
		t.Fatalf("день 2 неверен: %+v", sum.ByDay[1])
	}

	byHour := map[int]int{}
	for _, h := range sum.ByHour {
		byHour[h.Hour] = h.Total
	}
	if byHour[7] != 4 || byHour[10] != 1 {
		t.Fatalf("пики по часам неверны (ждём 7→4, 10→1): %+v", sum.ByHour)
	}

	// Пустой период — нули, доля отказов 0, без паники.
	// Фильтры должны одинаково ограничивать карточки, графики и занятые места.
	_, err = db.ExecContext(ctx, `INSERT INTO bookings (flight_id,seats,phone,dropoff_address,region,channel,status,dispatch_id)
		VALUES ($1,3,'test','test','talnakh','miniapp','completed',$2),
		       ($1,2,'test','test','talnakh','phone','confirmed',$2),
		       ($3,1,'test','test','talnakh','miniapp','new',NULL)`, flightA, disp, flightB)
	must(t, err)
	filtered, err := New(db).SummarizeFiltered(ctx, sum.From, sum.To, Filter{Region: "talnakh", Channel: "miniapp"})
	must(t, err)
	if filtered.Counts.Total != 2 || filtered.Counts.Seats != 4 || filtered.Counts.Completed != 1 || filtered.Counts.New != 1 {
		t.Fatalf("filtered counts: %+v", filtered.Counts)
	}
	if filtered.Fill.Dispatches != 1 || filtered.Fill.Capacity != 8 || filtered.Fill.Assigned != 3 || filtered.Fill.Percent() != 37 {
		t.Fatalf("filtered capacity must count each matching dispatch once: %+v", filtered.Fill)
	}
	if len(filtered.ByDay) != 2 || filtered.ByDay[0].Total != 1 || len(filtered.ByHour) != 2 || filtered.ByHour[0].Total != 1 {
		t.Fatalf("charts disagree with filtered counts: days=%+v, hours=%+v", filtered.ByDay, filtered.ByHour)
	}
	noMatch, err := New(db).SummarizeFiltered(ctx, sum.From, sum.To, Filter{Region: "kayerkan"})
	must(t, err)
	if noMatch.Counts.Total != 0 || noMatch.Fill.Dispatches != 0 || len(noMatch.ByDay) != 0 || len(noMatch.ByHour) != 0 {
		t.Fatalf("empty filter returned unrelated data: %+v", noMatch)
	}

	// Смена вместимости парка не переписывает завершённую поездку.
	_, err = db.ExecContext(ctx, `UPDATE dispatches SET status='completed',closed_capacity=8 WHERE id=$1`, disp)
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE vehicles SET capacity=4 WHERE id=$1`, veh)
	must(t, err)
	historical, err := New(db).Summarize(ctx, sum.From, sum.To)
	must(t, err)
	if historical.Fill.Capacity != 8 || historical.Fill.Assigned != 7 {
		t.Fatalf("historical fill: %+v", historical.Fill)
	}

	// Пустой период — нули, доля отказов 0, без паники.
	empty, err := New(db).Summarize(ctx,
		time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("summarize пустой: %v", err)
	}
	if empty.Counts.Total != 0 || empty.Counts.RefusalRate() != 0 || empty.Fill.Percent() != 0 {
		t.Fatalf("пустой период должен давать нули: %+v", empty.Counts)
	}
}

func insBooking(t *testing.T, db *sql.DB, flightID int64, seats int, status string, dispatch *int64) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO bookings (flight_id, seats, phone, dropoff_address, region, channel, status, dispatch_id)
		VALUES ($1,$2,'x','y','center','phone',$3,$4)`, flightID, seats, status, dispatch)
	if err != nil {
		t.Fatalf("insert booking (%s): %v", status, err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
}

func TestSummaryDirectionFilter(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	from := time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC)
	for i, direction := range []string{"arrival", "departure"} {
		var flight, vehicle, driver, dispatch int64
		must(t, db.QueryRow(`INSERT INTO flights(airline,number,flight_date,scheduled_at,direction) VALUES('Y7','105','2026-10-30','2026-10-30 04:00:00Z',$1) RETURNING id`, direction).Scan(&flight))
		must(t, db.QueryRow(`INSERT INTO vehicles(plate,capacity) VALUES($1,8) RETURNING id`, direction).Scan(&vehicle))
		must(t, db.QueryRow(`INSERT INTO drivers(name,phone) VALUES('test','test') RETURNING id`).Scan(&driver))
		must(t, db.QueryRow(`INSERT INTO dispatches(flight_id,vehicle_id,driver_id) VALUES($1,$2,$3) RETURNING id`, flight, vehicle, driver).Scan(&dispatch))
		for range i + 1 {
			insBooking(t, db, flight, 2, "confirmed", &dispatch)
		}
	}
	for i, direction := range []string{"arrival", "departure"} {
		s, err := New(db).SummarizeFiltered(ctx, from, from, Filter{Direction: direction})
		must(t, err)
		if s.Counts.Total != i+1 || s.Fill.Dispatches != 1 || s.Fill.Assigned != 2*(i+1) || len(s.ByDay) != 1 || s.ByDay[0].Total != i+1 || len(s.ByHour) != 1 || s.ByHour[0].Total != i+1 {
			t.Fatalf("direction %s: %+v", direction, s)
		}
	}
}
