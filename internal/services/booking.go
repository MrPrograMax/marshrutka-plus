// Package services содержит прикладную логику поверх репозиториев.
package services

import (
	"context"
	"fmt"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

// bookingRepository — что BookingService требует от хранилища заявок.
// Узкий интерфейс на стороне потребителя (только используемые методы): мок
// генерируется здесь же, зависимость не тянет весь контракт репозитория.
type bookingRepository interface {
	Get(ctx context.Context, id int64) (*models.Booking, error)
	TransitionStatus(ctx context.Context, id int64, from, to models.BookingStatus, version time.Time) error
}

// BookingService — операции над заявками. Допустимость переходов статусов
// проверяется здесь поверх конечного автомата из models.
type BookingService struct {
	bookings bookingRepository
}

// NewBookingService создаёт сервис заявок.
func NewBookingService(bookings bookingRepository) *BookingService {
	return &BookingService{bookings: bookings}
}

// SetStatus переводит заявку в новый статус, проверяя допустимость перехода.
// Недопустимый переход — ошибка, БД не трогаем.
func (s *BookingService) SetStatus(ctx context.Context, id int64, next models.BookingStatus, version time.Time) error {
	current, err := s.bookings.Get(ctx, id)
	if err != nil {
		return err
	}
	if !current.Status.CanTransitionTo(next) {
		return fmt.Errorf("недопустимый переход статуса: %s → %s", current.Status, next)
	}
	return s.bookings.TransitionStatus(ctx, id, current.Status, next, version)
}
