package repositories

import (
	"context"
	"database/sql"
	"errors"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

// ErrNotImplemented — заглушка методов репозитория на время каркаса.
var ErrNotImplemented = errors.New("not implemented")

// Compile-time проверка, что реализация удовлетворяет контракту.
var _ BookingRepository = (*PostgresBookingRepository)(nil)

// PostgresBookingRepository — реализация BookingRepository поверх database/sql.
// Конкретный драйвер PostgreSQL подключается отдельно (первая зависимость на согласование).
type PostgresBookingRepository struct {
	db *sql.DB
}

// NewPostgresBookingRepository создаёт репозиторий заявок над готовым *sql.DB.
func NewPostgresBookingRepository(db *sql.DB) *PostgresBookingRepository {
	return &PostgresBookingRepository{db: db}
}

func (r *PostgresBookingRepository) Create(ctx context.Context, b *models.Booking) (int64, error) {
	return 0, ErrNotImplemented
}

func (r *PostgresBookingRepository) Get(ctx context.Context, id int64) (*models.Booking, error) {
	return nil, ErrNotImplemented
}

func (r *PostgresBookingRepository) UpdateStatus(ctx context.Context, id int64, status models.BookingStatus) error {
	return ErrNotImplemented
}

func (r *PostgresBookingRepository) ListByFlight(ctx context.Context, flightID int64) ([]models.Booking, error) {
	return nil, ErrNotImplemented
}
