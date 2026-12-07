package repositories

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

// testDB подключается к тестовой БД из TEST_DATABASE_URL и чистит таблицы.
// Без переменной окружения интеграционные тесты пропускаются (например, локально без БД).
func testDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL не задан — интеграционные тесты репозиториев пропущены")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	lockIntegrationTests(t, db)
	if _, err := db.Exec("TRUNCATE flights, bookings, dispatches, vehicles, drivers, users, notifications RESTART IDENTITY CASCADE"); err != nil {
		t.Fatalf("truncate: %v (миграции применены?)", err)
	}
	return db
}

// integrationLockKey сериализует интеграционные тесты разных пакетов над общей БД.
// Ключ должен совпадать во всех пакетах, которые чистят общие таблицы.
const integrationLockKey = 918273

// lockIntegrationTests берёт advisory-lock на выделенном соединении на время теста.
// Без него параллельные (go test ./...) TRUNCATE из разных пакетов ловят дедлок.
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

func sampleFlight() *models.Flight {
	uid := "7303A_9600213_test"
	return &models.Flight{
		YandexUID:   &uid,
		Airline:     "Y7",
		Number:      "103",
		FlightDate:  time.Date(2026, 7, 21, 0, 0, 0, 0, time.UTC),
		ScheduledAt: time.Date(2026, 7, 21, 0, 45, 0, 0, time.UTC),
		Status:      models.FlightScheduled,
	}
}

func TestFlightUpsertGet(t *testing.T) {
	db := testDB(t)
	repo := NewPostgresFlightRepository(db)
	ctx := context.Background()

	id, err := repo.Upsert(ctx, sampleFlight())
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if id == 0 {
		t.Fatal("ожидался ненулевой id")
	}

	// Повторный upsert по тому же natural key — та же строка, не дубль.
	id2, err := repo.Upsert(ctx, sampleFlight())
	if err != nil {
		t.Fatalf("upsert повторно: %v", err)
	}
	if id2 != id {
		t.Fatalf("natural key должен вернуть тот же id: %d != %d", id2, id)
	}

	got, err := repo.Get(ctx, id)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Airline != "Y7" || got.Number != "103" {
		t.Fatalf("неверные данные рейса: %+v", got)
	}
	if got.YandexUID == nil || *got.YandexUID == "" {
		t.Fatal("yandex_uid должен сохраниться")
	}

	if _, err := repo.Get(ctx, 999999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ожидался ErrNotFound, получено: %v", err)
	}
}

func TestFlightUpdateStatus(t *testing.T) {
	db := testDB(t)
	repo := NewPostgresFlightRepository(db)
	ctx := context.Background()

	id, err := repo.Upsert(ctx, sampleFlight())
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}

	// Задержка: статус delayed + новое ETA.
	eta := time.Date(2026, 7, 21, 1, 30, 0, 0, time.UTC)
	if err := repo.UpdateStatus(ctx, id, models.FlightDelayed, &eta, nil); err != nil {
		t.Fatalf("update delayed: %v", err)
	}
	f, _ := repo.Get(ctx, id)
	if f.Status != models.FlightDelayed || f.EstimatedAt == nil || !f.EstimatedAt.Equal(eta) || f.ArrivedAt != nil {
		t.Fatalf("после задержки неверно: %+v", f)
	}

	// Прилетел: статус landed + факт посадки, ETA сброшено.
	arr := time.Date(2026, 7, 21, 1, 35, 0, 0, time.UTC)
	if err := repo.UpdateStatus(ctx, id, models.FlightLanded, nil, &arr); err != nil {
		t.Fatalf("update landed: %v", err)
	}
	f, _ = repo.Get(ctx, id)
	if f.Status != models.FlightLanded || f.ArrivedAt == nil || !f.ArrivedAt.Equal(arr) || f.EstimatedAt != nil {
		t.Fatalf("после посадки неверно: %+v", f)
	}

	if err := repo.UpdateStatus(ctx, 999999, models.FlightLanded, nil, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ожидался ErrNotFound, получено: %v", err)
	}
}

func TestFlightUpsertPreservesLiveStatus(t *testing.T) {
	db := testDB(t)
	repo := NewPostgresFlightRepository(db)
	ctx := context.Background()
	id, err := repo.Upsert(ctx, sampleFlight())
	if err != nil {
		t.Fatal(err)
	}
	eta := time.Date(2026, 7, 21, 1, 30, 0, 0, time.UTC)
	arrived := eta.Add(5 * time.Minute)
	for _, state := range []struct {
		status       models.FlightStatus
		eta, arrived *time.Time
	}{
		{models.FlightDelayed, &eta, nil},
		{models.FlightLanded, nil, &arrived},
	} {
		if err := repo.UpdateStatus(ctx, id, state.status, state.eta, state.arrived); err != nil {
			t.Fatal(err)
		}
		// Новая телефонная заявка знает только расписание, без live-полей и UID.
		input := sampleFlight()
		input.YandexUID = nil
		input.Status = ""
		input.ScheduledAt = input.ScheduledAt.Add(time.Minute)
		gotID, err := repo.Upsert(ctx, input)
		if err != nil || gotID != id {
			t.Fatalf("upsert: id=%d err=%v", gotID, err)
		}
		got, err := repo.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != state.status || !sameTime(got.EstimatedAt, state.eta) || !sameTime(got.ArrivedAt, state.arrived) {
			t.Fatalf("новая заявка изменила live-поля рейса: %+v", got)
		}
		if got.YandexUID == nil || *got.YandexUID != *sampleFlight().YandexUID || !got.ScheduledAt.Equal(input.ScheduledAt) {
			t.Fatalf("расписание/UID после upsert: %+v", got)
		}
	}
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func TestBookingLifecycle(t *testing.T) {
	db := testDB(t)
	flights := NewPostgresFlightRepository(db)
	bookings := NewPostgresBookingRepository(db)
	ctx := context.Background()

	flightID, err := flights.Upsert(ctx, sampleFlight())
	if err != nil {
		t.Fatalf("upsert flight: %v", err)
	}

	id, err := bookings.Create(ctx, &models.Booking{
		FlightID:     flightID,
		Seats:        2,
		CustomerName: "[test] Анна-Мария Петрова",
		Phone:        "+70000000000",
		DropoffAddr:  "ул. Первомайская, 5",
		Region:       models.RegionCenter,
		Channel:      models.ChannelPhone,
		Status:       models.StatusNew,
		AcceptedBy:   "operator",
	})
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}

	got, err := bookings.Get(ctx, id)
	if err != nil {
		t.Fatalf("get booking: %v", err)
	}
	if got.CustomerName != "[test] Анна-Мария Петрова" || got.Seats != 2 || got.Region != models.RegionCenter || got.Status != models.StatusNew || got.AcceptedBy != "operator" {
		t.Fatalf("неверные данные заявки: %+v", got)
	}

	if err := bookings.UpdateStatus(ctx, id, models.StatusConfirmed); err != nil {
		t.Fatalf("update status: %v", err)
	}
	got, err = bookings.Get(ctx, id)
	if err != nil {
		t.Fatalf("get after update: %v", err)
	}
	if got.Status != models.StatusConfirmed {
		t.Fatalf("статус не обновился: %s", got.Status)
	}

	list, err := bookings.ListByFlight(ctx, flightID)
	if err != nil {
		t.Fatalf("list by flight: %v", err)
	}
	if len(list) != 1 || list[0].ID != id || list[0].CustomerName != "[test] Анна-Мария Петрова" {
		t.Fatalf("ожидалась 1 заявка рейса, получено: %d", len(list))
	}

	if err := bookings.UpdateStatus(ctx, 999999, models.StatusConfirmed); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ожидался ErrNotFound для несуществующей заявки, получено: %v", err)
	}
}

func TestLegacyBookingWithoutCustomerName(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	flightID, err := NewPostgresFlightRepository(db).Upsert(ctx, sampleFlight())
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	err = db.QueryRow(`INSERT INTO bookings (flight_id, seats, phone, dropoff_address, region, channel)
		VALUES ($1, 2, '+70000000000', '[test] Адрес', 'center', 'phone') RETURNING id`, flightID).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	booking, err := NewPostgresBookingRepository(db).Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if booking.CustomerName != "" || booking.Seats != 2 || booking.FlightID != flightID {
		t.Fatal("legacy booking could not be read with an empty customer name")
	}
}

func bookingVersion(t *testing.T, repo *PostgresBookingRepository, id int64) time.Time {
	t.Helper()
	b, err := repo.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return b.UpdatedAt
}
