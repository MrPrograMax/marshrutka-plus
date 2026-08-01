package repositories

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	sq "github.com/Masterminds/squirrel"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

// ErrNotFound возвращается, когда запись не найдена.
var ErrNotFound = errors.New("not found")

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
	"id", "flight_id", "seats", "phone", "dropoff_address", "region", "channel",
	"status", "accepted_by", "dispatch_id", "boarded_at", "created_at", "updated_at",
}

func (r *PostgresBookingRepository) Create(ctx context.Context, b *models.Booking) (int64, error) {
	status := b.Status
	if status == "" {
		status = models.StatusNew
	}
	query, args, err := builder.Insert("bookings").
		Columns("flight_id", "seats", "phone", "dropoff_address", "region", "channel", "status", "accepted_by").
		Values(b.FlightID, b.Seats, b.Phone, b.DropoffAddr, b.Region, b.Channel, status, nullableStr(b.AcceptedBy)).
		Suffix("RETURNING id").
		ToSql()
	if err != nil {
		return 0, err
	}
	var id int64
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&id); err != nil {
		return 0, fmt.Errorf("create booking: %w", err)
	}
	return id, nil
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

// UpdateStatus меняет статус заявки. Допустимость перехода проверяет сервис, не репозиторий.
func (r *PostgresBookingRepository) UpdateStatus(ctx context.Context, id int64, status models.BookingStatus) error {
	query, args, err := builder.Update("bookings").
		Set("status", status).
		Set("updated_at", sq.Expr("now()")).
		Where(sq.Eq{"id": id}).
		ToSql()
	if err != nil {
		return err
	}
	res, err := r.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("update booking status: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Assign распределяет заявку в подачу; dispatchID == nil снимает распределение.
// Составной FK (dispatch_id, flight_id) в БД отклонит подачу чужого рейса.
func (r *PostgresBookingRepository) Assign(ctx context.Context, id int64, dispatchID *int64) error {
	query, args, err := builder.Update("bookings").
		Set("dispatch_id", dispatchID).
		Set("updated_at", sq.Expr("now()")).
		Where(sq.Eq{"id": id}).
		ToSql()
	if err != nil {
		return err
	}
	res, err := r.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("assign booking: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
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
	)
	if err := s.Scan(&b.ID, &b.FlightID, &b.Seats, &b.Phone, &b.DropoffAddr,
		&region, &channel, &status, &acceptedBy, &dispatchID, &boardedAt,
		&b.CreatedAt, &b.UpdatedAt); err != nil {
		return nil, err
	}
	b.Region = models.Region(region)
	b.Channel = models.Channel(channel)
	b.Status = models.BookingStatus(status)
	b.AcceptedBy = acceptedBy.String
	b.DispatchID = nullInt(dispatchID)
	b.BoardedAt = nullTime(boardedAt)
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
	"estimated_at", "arrived_at", "status", "created_at", "updated_at",
}

// Upsert создаёт или обновляет рейс по natural key (airline, number, flight_date)
// и возвращает его ID. Ключ неизменен, поэтому UPSERT попадает в ту же строку.
func (r *PostgresFlightRepository) Upsert(ctx context.Context, f *models.Flight) (int64, error) {
	status := f.Status
	if status == "" {
		status = models.FlightScheduled
	}
	query, args, err := builder.Insert("flights").
		Columns("yandex_uid", "airline", "number", "flight_date", "scheduled_at", "estimated_at", "arrived_at", "status").
		Values(f.YandexUID, f.Airline, f.Number, f.FlightDate, f.ScheduledAt, f.EstimatedAt, f.ArrivedAt, status).
		Suffix(`ON CONFLICT (airline, number, flight_date) DO UPDATE SET
			scheduled_at = EXCLUDED.scheduled_at,
			estimated_at = EXCLUDED.estimated_at,
			arrived_at   = EXCLUDED.arrived_at,
			status       = EXCLUDED.status,
			yandex_uid   = COALESCE(EXCLUDED.yandex_uid, flights.yandex_uid),
			updated_at   = now()
		RETURNING id`).
		ToSql()
	if err != nil {
		return 0, err
	}
	var id int64
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&id); err != nil {
		return 0, fmt.Errorf("upsert flight: %w", err)
	}
	return id, nil
}

// UpdateStatus обновляет статус и факт-времена рейса по ID.
func (r *PostgresFlightRepository) UpdateStatus(ctx context.Context, id int64, status models.FlightStatus, estimatedAt, arrivedAt *time.Time) error {
	query, args, err := builder.Update("flights").
		Set("status", status).
		Set("estimated_at", estimatedAt).
		Set("arrived_at", arrivedAt).
		Set("updated_at", sq.Expr("now()")).
		Where(sq.Eq{"id": id}).
		ToSql()
	if err != nil {
		return err
	}
	res, err := r.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("update flight status: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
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
		&est, &arr, &status, &f.CreatedAt, &f.UpdatedAt); err != nil {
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
