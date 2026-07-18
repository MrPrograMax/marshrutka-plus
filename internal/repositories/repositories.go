// Package repositories определяет контракты доступа к данным и их реализации.
//
// Схема БД, миграции и репозитории — зона построчного ревью (см. CLAUDE.md).
package repositories

import (
	"context"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

// BookingRepository — доступ к заявкам.
type BookingRepository interface {
	Create(ctx context.Context, b *models.Booking) (int64, error)
	Get(ctx context.Context, id int64) (*models.Booking, error)
	UpdateStatus(ctx context.Context, id int64, status models.BookingStatus) error
	ListByFlight(ctx context.Context, flightID int64) ([]models.Booking, error)
}

// FlightRepository — доступ к рейсам.
type FlightRepository interface {
	Upsert(ctx context.Context, f *models.Flight) (int64, error)
	Get(ctx context.Context, id int64) (*models.Flight, error)
}
