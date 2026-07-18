// Package services содержит прикладную логику поверх репозиториев.
package services

import (
	"context"
	"fmt"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
)

// BookingService — операции над заявками. Допустимость переходов статусов
// проверяется здесь поверх конечного автомата из models.
type BookingService struct {
	bookings repositories.BookingRepository
}

// NewBookingService создаёт сервис заявок.
func NewBookingService(bookings repositories.BookingRepository) *BookingService {
	return &BookingService{bookings: bookings}
}

// SetStatus переводит заявку в новый статус, проверяя допустимость перехода.
// Недопустимый переход — ошибка, БД не трогаем.
func (s *BookingService) SetStatus(ctx context.Context, id int64, next models.BookingStatus) error {
	current, err := s.bookings.Get(ctx, id)
	if err != nil {
		return err
	}
	if !current.Status.CanTransitionTo(next) {
		return fmt.Errorf("недопустимый переход статуса: %s → %s", current.Status, next)
	}
	return s.bookings.UpdateStatus(ctx, id, next)
}
