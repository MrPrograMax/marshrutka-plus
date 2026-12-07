package repositories

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	sq "github.com/Masterminds/squirrel"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

// ErrNotFound возвращается, когда запись не найдена.
var ErrNotFound = errors.New("not found")

// ErrRequestReused означает повторную отправку уже сохранённой формы с другими данными.
var ErrRequestReused = errors.New("booking form already submitted with different data")

// FlightScheduleConflict сообщает актуальное расписание уже существующего рейса.
type FlightScheduleConflict struct {
	FlightID    int64
	ScheduledAt time.Time
}

func (e *FlightScheduleConflict) Error() string {
	return "flight schedule differs from existing flight"
}

// builder собирает запросы с плейсхолдерами PostgreSQL ($1, $2, …).
var builder = sq.StatementBuilder.PlaceholderFormat(sq.Dollar)

// Compile-time проверки соответствия контрактам.
var (
	_ BookingRepository = (*PostgresBookingRepository)(nil)
	_ FlightRepository  = (*PostgresFlightRepository)(nil)
)

// rowScanner — общий интерфейс для *sql.Row и *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

// --- заявки ---

// PostgresBookingRepository — заявки поверх database/sql (+ squirrel).
type PostgresBookingRepository struct {
	db *sql.DB
}

// NewPostgresBookingRepository создаёт репозиторий заявок над готовым *sql.DB.
func NewPostgresBookingRepository(db *sql.DB) *PostgresBookingRepository {
	return &PostgresBookingRepository{db: db}
}

var bookingColumns = []string{
	"id", "flight_id", "seats", "customer_name", "phone", "dropoff_address", "region", "channel",
	"status", "accepted_by", "dispatch_id", "boarded_at", "created_at", "updated_at", "pickup_at", "route_position",
	"(SELECT direction FROM flights WHERE id=bookings.flight_id)",
}

func (r *PostgresBookingRepository) Create(ctx context.Context, b *models.Booking) (int64, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return 0, err
	}
	id, err := createBookingTx(ctx, tx, b)
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func createBookingTx(ctx context.Context, tx *sql.Tx, b *models.Booking) (int64, error) {
	if err := checkPickup(ctx, tx, b.FlightID, nil, b.PickupAt); err != nil {
		return 0, err
	}
	status := b.Status
	if status == "" {
		status = models.StatusNew
	}
	query, args, err := builder.Insert("bookings").
		Columns("flight_id", "seats", "customer_name", "phone", "dropoff_address", "region", "channel", "status", "accepted_by", "request_key", "pickup_at").
		Values(b.FlightID, b.Seats, b.CustomerName, b.Phone, b.DropoffAddr, b.Region, b.Channel, status, nullableStr(b.AcceptedBy), nullableStr(b.RequestKey), b.PickupAt).
		Suffix(`ON CONFLICT (request_key) DO UPDATE SET request_key=excluded.request_key
		WHERE bookings.flight_id=excluded.flight_id AND bookings.seats=excluded.seats
		AND bookings.customer_name=excluded.customer_name AND bookings.phone=excluded.phone
		AND bookings.dropoff_address=excluded.dropoff_address AND bookings.region=excluded.region
		AND bookings.pickup_at IS NOT DISTINCT FROM excluded.pickup_at
		AND bookings.channel=excluded.channel AND bookings.accepted_by IS NOT DISTINCT FROM excluded.accepted_by
		RETURNING id`).
		ToSql()
	if err != nil {
		return 0, err
	}
	var id int64
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrRequestReused
		}
		return 0, fmt.Errorf("create booking: %w", err)
	}
	return id, nil
}

// CreateWithFlight принимает заявку без неявной правки расписания существующего рейса.
// Квитанция повторной отправки не зависит от последующих изменений заявки.
func (r *PostgresBookingRepository) CreateWithFlight(ctx context.Context, f *models.Flight, b *models.Booking) (int64, int64, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return 0, 0, err
	}
	direction := f.Direction
	if direction == "" {
		direction = models.Arrival
	}
	payload, err := json.Marshal(struct {
		Airline, Number, Date string
		Direction             models.FlightDirection
		Scheduled             time.Time
		Seats                 int
		Name, Phone, Address  string
		Region                models.Region
		Channel               models.Channel
		AcceptedBy            string
		Pickup                *time.Time
	}{f.Airline, f.Number, f.FlightDate.Format("2006-01-02"), direction, f.ScheduledAt.UTC(), b.Seats, b.CustomerName, b.Phone, b.DropoffAddr, b.Region, b.Channel, b.AcceptedBy, b.PickupAt})
	if err != nil {
		return 0, 0, err
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(payload))
	if b.RequestKey != "" {
		var saved string
		var bookingID, flightID int64
		err := tx.QueryRowContext(ctx, `SELECT r.request_hash,b.id,b.flight_id FROM booking_requests r JOIN bookings b ON b.id=r.booking_id WHERE r.request_key=$1`, b.RequestKey).Scan(&saved, &bookingID, &flightID)
		if err == nil {
			if saved != fingerprint {
				return 0, 0, ErrRequestReused
			}
			return bookingID, flightID, tx.Commit()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, 0, err
		}
	}
	if b.RequestKey != "" {
		var bookingID, flightID int64
		var same bool
		err := tx.QueryRowContext(ctx, `SELECT b.id, b.flight_id,
			f.airline=$2 AND f.number=$3 AND f.flight_date=$4::date AND f.direction=$5 AND f.scheduled_at=$6
			AND b.seats=$7 AND b.customer_name=$8 AND b.phone=$9 AND b.dropoff_address=$10
			AND b.region=$11 AND b.channel=$12 AND b.accepted_by IS NOT DISTINCT FROM $13::text
			AND b.pickup_at IS NOT DISTINCT FROM $14::timestamptz
			FROM bookings b JOIN flights f ON f.id=b.flight_id WHERE b.request_key=$1`,
			b.RequestKey, f.Airline, f.Number, f.FlightDate.Format("2006-01-02"), direction, f.ScheduledAt,
			b.Seats, b.CustomerName, b.Phone, b.DropoffAddr, b.Region, b.Channel, nullableStr(b.AcceptedBy), b.PickupAt).
			Scan(&bookingID, &flightID, &same)
		if err == nil {
			if !same {
				return 0, 0, ErrRequestReused
			}
			return bookingID, flightID, tx.Commit()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, 0, fmt.Errorf("check booking request: %w", err)
		}
	}
	var flightID int64
	var scheduled time.Time
	err = tx.QueryRowContext(ctx, `SELECT id,scheduled_at FROM flights WHERE airline=$1 AND number=$2 AND flight_date=$3::date AND direction=$4`, f.Airline, f.Number, f.FlightDate.Format("2006-01-02"), direction).Scan(&flightID, &scheduled)
	if err == nil && !scheduled.Equal(f.ScheduledAt) {
		return 0, 0, &FlightScheduleConflict{FlightID: flightID, ScheduledAt: scheduled}
	}
	if errors.Is(err, sql.ErrNoRows) {
		flightID, err = upsertFlightTx(ctx, tx, f)
	}
	if err != nil {
		return 0, 0, err
	}
	if err := checkFlightWindow(ctx, tx, flightID, nil, nil); err != nil {
		return 0, 0, err
	}
	if err := checkDuplicates(ctx, tx, flightID, b, fingerprint); err != nil {
		return 0, 0, err
	}
	booking := *b
	booking.FlightID = flightID
	bookingID, err := createBookingTx(ctx, tx, &booking)
	if err != nil {
		return 0, 0, err
	}
	if b.RequestKey != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO booking_requests(request_key,request_hash,booking_id) VALUES($1,$2,$3)`, b.RequestKey, fingerprint, bookingID); err != nil {
			return 0, 0, err
		}
	}
	return bookingID, flightID, tx.Commit()
}

func (r *PostgresBookingRepository) Get(ctx context.Context, id int64) (*models.Booking, error) {
	query, args, err := builder.Select(bookingColumns...).From("bookings").Where(sq.Eq{"id": id}).ToSql()
	if err != nil {
		return nil, err
	}
	b, err := scanBooking(r.db.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get booking: %w", err)
	}
	return b, nil
}

// UpdateStatus используется для внутренних исправлений; проверка мест обязательна.
func (r *PostgresBookingRepository) UpdateStatus(ctx context.Context, id int64, status models.BookingStatus) error {
	return r.updateStatus(ctx, id, nil, "", status)
}

func (r *PostgresBookingRepository) ListByFlight(ctx context.Context, flightID int64) ([]models.Booking, error) {
	query, args, err := builder.Select(bookingColumns...).From("bookings").
		Where(sq.Eq{"flight_id": flightID}).OrderBy("id").ToSql()
	if err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list bookings: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []models.Booking
	for rows.Next() {
		b, err := scanBooking(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

// CountByFlight возвращает число заявок рейса.
func (r *PostgresBookingRepository) CountByFlight(ctx context.Context, flightID int64) (int, error) {
	query, args, err := builder.Select("count(*)").From("bookings").Where(sq.Eq{"flight_id": flightID}).ToSql()
	if err != nil {
		return 0, err
	}
	var n int
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count bookings: %w", err)
	}
	return n, nil
}

func scanBooking(s rowScanner) (*models.Booking, error) {
	var (
		b          models.Booking
		region     string
		channel    string
		status     string
		acceptedBy sql.NullString
		dispatchID sql.NullInt64
		boardedAt  sql.NullTime
		pickupAt   sql.NullTime
	)
	if err := s.Scan(&b.ID, &b.FlightID, &b.Seats, &b.CustomerName, &b.Phone, &b.DropoffAddr,
		&region, &channel, &status, &acceptedBy, &dispatchID, &boardedAt,
		&b.CreatedAt, &b.UpdatedAt, &pickupAt, &b.RoutePosition, &b.Direction); err != nil {
		return nil, err
	}
	b.Region = models.Region(region)
	b.Channel = models.Channel(channel)
	b.Status = models.BookingStatus(status)
	b.AcceptedBy = acceptedBy.String
	b.DispatchID = nullInt(dispatchID)
	b.BoardedAt = nullTime(boardedAt)
	b.PickupAt = nullTime(pickupAt)
	return &b, nil
}

// --- рейсы ---

// PostgresFlightRepository — рейсы поверх database/sql (+ squirrel).
type PostgresFlightRepository struct {
	db *sql.DB
}

// NewPostgresFlightRepository создаёт репозиторий рейсов над готовым *sql.DB.
func NewPostgresFlightRepository(db *sql.DB) *PostgresFlightRepository {
	return &PostgresFlightRepository{db: db}
}

var flightColumns = []string{
	"id", "yandex_uid", "airline", "number", "flight_date", "scheduled_at",
	"estimated_at", "arrived_at", "status", "created_at", "updated_at", "direction",
}

// Upsert создаёт или обновляет рейс по natural key (airline, number, flight_date, direction)
// и возвращает его ID. У существующего рейса меняется только расписание:
// статус, ETA и факт посадки обновляет UpdateStatus, а не приём новой заявки.
func (r *PostgresFlightRepository) Upsert(ctx context.Context, f *models.Flight) (int64, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return 0, err
	}
	id, err := upsertFlightTx(ctx, tx, f)
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func upsertFlightTx(ctx context.Context, tx *sql.Tx, f *models.Flight) (int64, error) {
	direction := f.Direction
	if direction == "" {
		direction = models.Arrival
	}
	status := f.Status
	if status == "" {
		status = models.FlightScheduled
	}
	query, args, err := builder.Insert("flights").
		Columns("yandex_uid", "airline", "number", "flight_date", "scheduled_at", "estimated_at", "arrived_at", "status", "direction").
		Values(f.YandexUID, f.Airline, f.Number, f.FlightDate, f.ScheduledAt, f.EstimatedAt, f.ArrivedAt, status, direction).
		Suffix(`ON CONFLICT (airline, number, flight_date, direction) DO UPDATE SET
			scheduled_at = EXCLUDED.scheduled_at,
			yandex_uid   = COALESCE(EXCLUDED.yandex_uid, flights.yandex_uid),
			updated_at   = now()
		RETURNING id`).
		ToSql()
	if err != nil {
		return 0, err
	}
	var id int64
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&id); err != nil {
		return 0, fmt.Errorf("upsert flight: %w", err)
	}
	if direction.ToAirport() {
		var outside bool
		err := tx.QueryRowContext(ctx, `SELECT
			EXISTS(SELECT 1 FROM bookings WHERE flight_id=$1 AND status IN ('new','confirmed') AND pickup_at >= $2)
			OR EXISTS(SELECT 1 FROM dispatches WHERE flight_id=$1 AND status IN ('planned','dispatched') AND ends_at >= $2)`, id, f.ScheduledAt).Scan(&outside)
		if err != nil {
			return 0, err
		}
		if outside {
			return 0, ErrInvalidWindow
		}
	}
	return id, nil
}

// UpdateStatus обновляет статус и факт-времена рейса по ID.
func (r *PostgresFlightRepository) UpdateStatus(ctx context.Context, id int64, status models.FlightStatus, estimatedAt, arrivedAt *time.Time) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM flights WHERE id=$1)`, id).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	_, err = tx.ExecContext(ctx, `UPDATE flights SET status=$2,estimated_at=$3,arrived_at=$4,updated_at=greatest(clock_timestamp(),updated_at+interval '1 microsecond') WHERE id=$1 AND (status IS DISTINCT FROM $2 OR estimated_at IS DISTINCT FROM $3 OR arrived_at IS DISTINCT FROM $4)`, id, status, estimatedAt, arrivedAt)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// EditSchedule меняет время явно, проверяя версию рейса и уже назначенный забор.
func (r *PostgresFlightRepository) EditSchedule(ctx context.Context, id int64, scheduled, version time.Time) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPlanning(ctx, tx); err != nil {
		return err
	}
	if err := checkFleetVersion(ctx, tx, "flights", id, version); err != nil {
		if errors.Is(err, ErrFleetConflict) {
			return ErrBookingConflict
		}
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE flights SET scheduled_at=$2,updated_at=greatest(clock_timestamp(),updated_at+interval '1 microsecond') WHERE id=$1`, id, scheduled)
	if err != nil {
		return err
	}
	var invalid bool
	err = tx.QueryRowContext(ctx, `SELECT direction='departure' AND (
        EXISTS(SELECT 1 FROM bookings WHERE flight_id=$1 AND status IN ('new','confirmed') AND pickup_at >=$2) OR
        EXISTS(SELECT 1 FROM dispatches WHERE flight_id=$1 AND status IN ('planned','dispatched') AND ends_at >=$2)) FROM flights WHERE id=$1`, id, scheduled).Scan(&invalid)
	if err != nil {
		return err
	}
	if invalid {
		return ErrInvalidWindow
	}
	return tx.Commit()
}

func (r *PostgresFlightRepository) Get(ctx context.Context, id int64) (*models.Flight, error) {
	query, args, err := builder.Select(flightColumns...).From("flights").Where(sq.Eq{"id": id}).ToSql()
	if err != nil {
		return nil, err
	}
	f, err := scanFlight(r.db.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get flight: %w", err)
	}
	return f, nil
}

// ListByDate возвращает рейсы на указанную дату, отсортированные по времени прилёта.
func (r *PostgresFlightRepository) ListByDate(ctx context.Context, date time.Time) ([]models.Flight, error) {
	query, args, err := builder.Select(flightColumns...).From("flights").
		Where(sq.Expr("flight_date = ?::date", date.Format("2006-01-02"))).
		OrderBy("scheduled_at").
		ToSql()
	if err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list flights: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []models.Flight
	for rows.Next() {
		f, err := scanFlight(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *f)
	}
	return out, rows.Err()
}

func scanFlight(s rowScanner) (*models.Flight, error) {
	var (
		f      models.Flight
		uid    sql.NullString
		est    sql.NullTime
		arr    sql.NullTime
		status string
	)
	if err := s.Scan(&f.ID, &uid, &f.Airline, &f.Number, &f.FlightDate, &f.ScheduledAt,
		&est, &arr, &status, &f.CreatedAt, &f.UpdatedAt, &f.Direction); err != nil {
		return nil, err
	}
	f.YandexUID = nullStr(uid)
	f.EstimatedAt = nullTime(est)
	f.ArrivedAt = nullTime(arr)
	f.Status = models.FlightStatus(status)
	return &f, nil
}

// --- помощники для nullable-колонок ---

func nullStr(n sql.NullString) *string {
	if n.Valid {
		return &n.String
	}
	return nil
}

func nullTime(n sql.NullTime) *time.Time {
	if n.Valid {
		return &n.Time
	}
	return nil
}

func nullInt(n sql.NullInt64) *int64 {
	if n.Valid {
		return &n.Int64
	}
	return nil
}

// nullableStr превращает пустую строку в NULL при вставке.
func nullableStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}
