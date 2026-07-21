// Package repositories определяет контракты доступа к данным и их реализации.
//
// Схема БД, миграции и репозитории — зона построчного ревью (см. CLAUDE.md).
package repositories

import (
	"context"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

// BookingRepository — доступ к заявкам.
type BookingRepository interface {
	// Create сохраняет заявку и возвращает её ID.
	Create(ctx context.Context, b *models.Booking) (int64, error)
	// Get возвращает заявку по ID.
	Get(ctx context.Context, id int64) (*models.Booking, error)
	// UpdateStatus меняет статус заявки.
	UpdateStatus(ctx context.Context, id int64, status models.BookingStatus) error
	// ListByFlight возвращает заявки рейса.
	ListByFlight(ctx context.Context, flightID int64) ([]models.Booking, error)
	// CountByFlight возвращает число заявок рейса.
	CountByFlight(ctx context.Context, flightID int64) (int, error)
}

// FlightRepository — доступ к рейсам.
type FlightRepository interface {
	// Upsert создаёт или обновляет рейс и возвращает его ID.
	Upsert(ctx context.Context, f *models.Flight) (int64, error)
	// Get возвращает рейс по ID.
	Get(ctx context.Context, id int64) (*models.Flight, error)
	// ListByDate возвращает рейсы на дату, по времени прилёта.
	ListByDate(ctx context.Context, date time.Time) ([]models.Flight, error)
}
