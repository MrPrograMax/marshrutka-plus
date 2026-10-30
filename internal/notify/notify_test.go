package notify

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
)

const integrationLockKey = 918273

// testDB подключается к TEST_DATABASE_URL, сериализует тесты advisory-lock'ом и чистит таблицы.
func testDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL не задан — тест каскада пропущен")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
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
	if _, err := db.Exec("TRUNCATE flights, bookings, dispatches, vehicles, drivers, users, notifications RESTART IDENTITY CASCADE"); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return db
}

// fixedSender — заглушка канала с заданным исходом и счётчиком вызовов.
type fixedSender struct {
	result Outcome
	calls  int
}

func (s *fixedSender) Send(context.Context, Message) (Outcome, error) {
	s.calls++
	return s.result, nil
}

// harness — репозитории и id для сценариев каскада.
type harness struct {
	db         *sql.DB
	notes      repositories.NotificationRepository
	bookings   repositories.BookingRepository
	dispatches repositories.DispatchRepository
	vehicles   repositories.VehicleRepository
	flights    repositories.FlightRepository
	flightID   int64
	dispatchID int64
	bookingID  int64
	arrived    time.Time
}

// setup создаёт рейс (с фактом посадки), машину, водителя, подачу и подтверждённую бронь.
func setup(t *testing.T, db *sql.DB, arrived time.Time) *harness {
	t.Helper()
	ctx := context.Background()
	h := &harness{
		db:         db,
		notes:      repositories.NewPostgresNotificationRepository(db),
		bookings:   repositories.NewPostgresBookingRepository(db),
		dispatches: repositories.NewPostgresDispatchRepository(db),
		vehicles:   repositories.NewPostgresVehicleRepository(db),
		flights:    repositories.NewPostgresFlightRepository(db),
		arrived:    arrived,
	}
	fid, err := h.flights.Upsert(ctx, &models.Flight{
		Airline: "Y7", Number: "103",
		FlightDate:  time.Date(2026, 7, 21, 0, 0, 0, 0, time.UTC),
		ScheduledAt: arrived,
	})
	if err != nil {
		t.Fatalf("flight: %v", err)
	}
	h.flightID = fid
	if err := h.flights.UpdateStatus(ctx, fid, models.FlightLanded, nil, &arrived); err != nil {
		t.Fatalf("landed: %v", err)
	}
	vID, _ := h.vehicles.Create(ctx, &models.Vehicle{Plate: "А001АА24", Capacity: 8})
	drID, _ := h.drivers().Create(ctx, &models.Driver{Name: "Петров", Phone: "+70000000000"})
	did, err := h.dispatches.Create(ctx, &models.Dispatch{FlightID: fid, VehicleID: vID, DriverID: drID})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	h.dispatchID = did
	bid, err := h.bookings.Create(ctx, &models.Booking{
		FlightID: fid, Seats: 1, Phone: "+70000000001", DropoffAddr: "ул. Мира, 1",
		Region: models.RegionCenter, Channel: models.ChannelPhone, Status: models.StatusConfirmed,
	})
	if err != nil {
		t.Fatalf("booking: %v", err)
	}
	h.bookingID = bid
	booking, err := h.bookings.Get(ctx, bid)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bookings.Assign(ctx, bid, &did, booking.UpdatedAt); err != nil {
		t.Fatalf("assign: %v", err)
	}
	return h
}

func (h *harness) drivers() *repositories.PostgresDriverRepository {
	return repositories.NewPostgresDriverRepository(h.db)
}

func (h *harness) service(senders map[models.NotificationChannel]Sender, cfg Config, now *time.Time) *Service {
	s := NewService(h.notes, h.bookings, h.dispatches, h.vehicles, h.flights, senders, cfg)
	s.now = func() time.Time { return *now }
	return s
}

func TestScheduleTimingAndDeliver(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	base := time.Date(2026, 7, 21, 8, 0, 0, 0, time.UTC)
	h := setup(t, db, base) // рейс сел в base

	cfg := DefaultConfig()
	now := base
	robo := &fixedSender{result: Delivered}
	svc := h.service(map[models.NotificationChannel]Sender{models.NotifyRobocall: robo}, cfg, &now)

	created, err := svc.ScheduleForDispatch(ctx, h.dispatchID)
	if err != nil || created != 1 {
		t.Fatalf("schedule: created=%d err=%v", created, err)
	}
	// Идемпотентность: повтор не задваивает.
	if c2, _ := svc.ScheduleForDispatch(ctx, h.dispatchID); c2 != 0 {
		t.Fatalf("повторное планирование не должно создавать, got %d", c2)
	}

	// Не раньше факта посадки + буфер: до base+буфер ничего не отправляется.
	if n, _ := svc.Tick(ctx); n != 0 {
		t.Fatalf("до буфера не должно быть отправок, got %d", n)
	}
	if robo.calls != 0 {
		t.Fatalf("робозвонок не должен звонить раньше времени, calls=%d", robo.calls)
	}

	// Двигаем время за буфер — уведомление созревает и доставляется.
	now = base.Add(cfg.Buffer + time.Minute)
	if n, _ := svc.Tick(ctx); n != 1 {
		t.Fatalf("после буфера ожидалась 1 отправка, got %d", n)
	}
	list, _ := h.notes.ListByFlight(ctx, h.flightID)
	if len(list) != 1 || list[0].Status != models.NotifyDelivered || list[0].DeliveredAt == nil {
		t.Fatalf("уведомление должно быть доставлено: %+v", list)
	}
}

func TestDepartureDoesNotScheduleArrivalNotifications(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 30, 8, 0, 0, 0, time.UTC)
	h := setup(t, db, now)
	if _, err := db.Exec(`UPDATE flights SET direction='departure' WHERE id=$1`, h.flightID); err != nil {
		t.Fatal(err)
	}
	svc := h.service(nil, DefaultConfig(), &now)
	n, err := svc.ScheduleForDispatch(ctx, h.dispatchID)
	if err != nil || n != 0 {
		t.Fatalf("arrival notification for departure: n=%d err=%v", n, err)
	}
}

func TestWaitForLandingIncludingManualRetry(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 7, 21, 8, 0, 0, 0, time.UTC)
	h := setup(t, db, now)
	if err := h.flights.UpdateStatus(ctx, h.flightID, models.FlightScheduled, nil, nil); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	robo := &fixedSender{result: Delivered}
	svc := h.service(map[models.NotificationChannel]Sender{models.NotifyRobocall: robo}, cfg, &now)
	if _, err := svc.ScheduleForDispatch(ctx, h.dispatchID); err != nil {
		t.Fatal(err)
	}
	id := mustFirstID(t, h)
	if _, err := svc.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	n, err := h.notes.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if robo.calls != 0 || n.Status != models.NotifyPending || n.Attempts != 0 || !n.ScheduledAt.After(now) {
		t.Fatalf("без посадки нужно отложить, не отправлять: calls=%d note=%+v", robo.calls, n)
	}

	// Оператор не может обойти ожидание повторной отправкой.
	if err := svc.Retry(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if robo.calls != 0 {
		t.Fatal("ручной повтор обошёл ожидание посадки")
	}

	now = now.Add(cfg.RetryInterval)
	arrived := now
	if err := h.flights.UpdateStatus(ctx, h.flightID, models.FlightLanded, nil, &arrived); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if robo.calls != 0 {
		t.Fatal("отправка до истечения буфера")
	}
	if err := svc.Retry(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if robo.calls != 0 {
		t.Fatal("ручной повтор обошёл буфер")
	}
	now = arrived.Add(cfg.Buffer)
	if _, err := svc.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	n, err = h.notes.Get(ctx, id)
	if err != nil || robo.calls != 1 || n.Status != models.NotifyDelivered {
		t.Fatalf("после посадки и буфера ждём доставку: calls=%d note=%+v err=%v", robo.calls, n, err)
	}
}

func TestCascadeRetryThenEscalateToSMS(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	base := time.Date(2026, 7, 21, 8, 0, 0, 0, time.UTC)
	h := setup(t, db, base.Add(-time.Hour)) // сел давно → рассылка сразу

	cfg := Config{Buffer: 5 * time.Minute, RobocallRetries: 3, RetryInterval: 3 * time.Minute, BatchSize: 50}
	now := base
	robo := &fixedSender{result: NoAnswer}
	sms := &fixedSender{result: Delivered}
	svc := h.service(map[models.NotificationChannel]Sender{
		models.NotifyRobocall: robo, models.NotifySMS: sms,
	}, cfg, &now)

	if _, err := svc.ScheduleForDispatch(ctx, h.dispatchID); err != nil {
		t.Fatalf("schedule: %v", err)
	}

	// Три недозвона робозвонка (с продвижением времени за интервал повтора), затем SMS.
	for i := 0; i < 4; i++ {
		if _, err := svc.Tick(ctx); err != nil {
			t.Fatalf("tick %d: %v", i, err)
		}
		now = now.Add(cfg.RetryInterval + time.Minute)
	}
	if robo.calls != cfg.RobocallRetries {
		t.Fatalf("ожидалось %d попыток робозвонка, got %d", cfg.RobocallRetries, robo.calls)
	}
	if sms.calls != 1 {
		t.Fatalf("ожидалась 1 SMS после эскалации, got %d", sms.calls)
	}
	n, _ := h.notes.Get(ctx, mustFirstID(t, h))
	if n.Channel != models.NotifySMS || n.Status != models.NotifyDelivered {
		t.Fatalf("после эскалации ждём sms+delivered: %+v", n)
	}
}

func TestCascadeAllChannelsFail(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	base := time.Date(2026, 7, 21, 8, 0, 0, 0, time.UTC)
	h := setup(t, db, base.Add(-time.Hour))

	cfg := Config{Buffer: 5 * time.Minute, RobocallRetries: 2, RetryInterval: time.Minute, BatchSize: 50}
	now := base
	robo := &fixedSender{result: NoAnswer}
	sms := &fixedSender{result: Failed}
	svc := h.service(map[models.NotificationChannel]Sender{
		models.NotifyRobocall: robo, models.NotifySMS: sms,
	}, cfg, &now)

	if _, err := svc.ScheduleForDispatch(ctx, h.dispatchID); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	for i := 0; i < 5; i++ {
		if _, err := svc.Tick(ctx); err != nil {
			t.Fatalf("tick %d: %v", i, err)
		}
		now = now.Add(cfg.RetryInterval + time.Minute)
	}
	n, _ := h.notes.Get(ctx, mustFirstID(t, h))
	if n.Status != models.NotifyFailed {
		t.Fatalf("все каналы отказали — ждём failed: %+v", n)
	}
}

func mustFirstID(t *testing.T, h *harness) int64 {
	t.Helper()
	list, err := h.notes.ListByFlight(context.Background(), h.flightID)
	if err != nil || len(list) == 0 {
		t.Fatalf("нет уведомлений: %v", err)
	}
	return list[0].ID
}
