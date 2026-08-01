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

// Compile-time проверка соответствия контракту.
var _ NotificationRepository = (*PostgresNotificationRepository)(nil)

// PostgresNotificationRepository — уведомления поверх database/sql (+ squirrel).
type PostgresNotificationRepository struct {
	db *sql.DB
}

// NewPostgresNotificationRepository создаёт репозиторий уведомлений над готовым *sql.DB.
func NewPostgresNotificationRepository(db *sql.DB) *PostgresNotificationRepository {
	return &PostgresNotificationRepository{db: db}
}

var notificationColumns = []string{
	"id", "booking_id", "dispatch_id", "channel", "status", "attempts",
	"scheduled_at", "delivered_at", "last_error", "created_at", "updated_at",
}

// Create вставляет уведомление идемпотентно: повторное планирование той же
// брони в рамках подачи (UNIQUE) ничего не создаёт и возвращает created == false.
func (r *PostgresNotificationRepository) Create(ctx context.Context, n *models.Notification) (int64, bool, error) {
	status := n.Status
	if status == "" {
		status = models.NotifyPending
	}
	query, args, err := builder.Insert("notifications").
		Columns("booking_id", "dispatch_id", "channel", "status", "scheduled_at").
		Values(n.BookingID, n.DispatchID, n.Channel, status, n.ScheduledAt).
		Suffix("ON CONFLICT (booking_id, dispatch_id) DO NOTHING RETURNING id").
		ToSql()
	if err != nil {
		return 0, false, err
	}
	var id int64
	err = r.db.QueryRowContext(ctx, query, args...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil // уже запланировано
	}
	if err != nil {
		return 0, false, fmt.Errorf("create notification: %w", err)
	}
	return id, true, nil
}

func (r *PostgresNotificationRepository) Get(ctx context.Context, id int64) (*models.Notification, error) {
	query, args, err := builder.Select(notificationColumns...).From("notifications").Where(sq.Eq{"id": id}).ToSql()
	if err != nil {
		return nil, err
	}
	n, err := scanNotification(r.db.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get notification: %w", err)
	}
	return n, nil
}

// ListDue возвращает незавершённые уведомления с наступившим временем — очередь планировщика.
func (r *PostgresNotificationRepository) ListDue(ctx context.Context, at time.Time, limit int) ([]models.Notification, error) {
	query, args, err := builder.Select(notificationColumns...).From("notifications").
		Where(sq.Eq{"status": []models.NotificationStatus{models.NotifyPending, models.NotifySent}}).
		Where(sq.LtOrEq{"scheduled_at": at}).
		OrderBy("scheduled_at").
		Limit(uint64(limit)).
		ToSql()
	if err != nil {
		return nil, err
	}
	return r.query(ctx, query, args)
}

// Update сохраняет состояние каскада уведомления.
func (r *PostgresNotificationRepository) Update(ctx context.Context, n *models.Notification) error {
	query, args, err := builder.Update("notifications").
		Set("channel", n.Channel).
		Set("status", n.Status).
		Set("attempts", n.Attempts).
		Set("scheduled_at", n.ScheduledAt).
		Set("delivered_at", n.DeliveredAt).
		Set("last_error", n.LastError).
		Set("updated_at", sq.Expr("now()")).
		Where(sq.Eq{"id": n.ID}).
		ToSql()
	if err != nil {
		return err
	}
	res, err := r.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("update notification: %w", err)
	}
	if k, _ := res.RowsAffected(); k == 0 {
		return ErrNotFound
	}
	return nil
}

// ListByFlight возвращает уведомления всех броней рейса — для показа доставки оператору.
func (r *PostgresNotificationRepository) ListByFlight(ctx context.Context, flightID int64) ([]models.Notification, error) {
	query, args, err := builder.Select(prefixed("n", notificationColumns)...).
		From("notifications n").
		Join("bookings b ON b.id = n.booking_id").
		Where(sq.Eq{"b.flight_id": flightID}).
		OrderBy("n.id").
		ToSql()
	if err != nil {
		return nil, err
	}
	return r.query(ctx, query, args)
}

func (r *PostgresNotificationRepository) query(ctx context.Context, query string, args []any) ([]models.Notification, error) {
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list notifications: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []models.Notification
	for rows.Next() {
		n, err := scanNotification(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *n)
	}
	return out, rows.Err()
}

func scanNotification(s rowScanner) (*models.Notification, error) {
	var (
		n         models.Notification
		channel   string
		status    string
		delivered sql.NullTime
	)
	if err := s.Scan(&n.ID, &n.BookingID, &n.DispatchID, &channel, &status, &n.Attempts,
		&n.ScheduledAt, &delivered, &n.LastError, &n.CreatedAt, &n.UpdatedAt); err != nil {
		return nil, err
	}
	n.Channel = models.NotificationChannel(channel)
	n.Status = models.NotificationStatus(status)
	n.DeliveredAt = nullTime(delivered)
	return &n, nil
}

// prefixed возвращает колонки с префиксом таблицы (для запросов с JOIN).
func prefixed(alias string, cols []string) []string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = alias + "." + c
	}
	return out
}
