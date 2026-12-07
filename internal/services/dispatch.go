package services

import (
	"context"
	"fmt"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

// dispatchRepository — что DispatchService требует от хранилища подач.
type dispatchRepository interface {
	Create(ctx context.Context, d *models.Dispatch) (int64, error)
	Get(ctx context.Context, id int64) (*models.Dispatch, error)
	TransitionStatus(ctx context.Context, id int64, status models.DispatchStatus, dispatchedAt *time.Time, version time.Time) error
}

// bookingAssigner — единственное, что DispatchService требует от заявок:
// распределить/снять распределение.
type bookingAssigner interface {
	Assign(ctx context.Context, id int64, dispatchID *int64, version time.Time) error
}

// DispatchService — операции над подачами: создание, переходы статуса и
// распределение заявок. Допустимость переходов проверяется здесь поверх
// конечного автомата из models; целостность «подача того же рейса» — составным
// FK в БД (см. BookingRepository.Assign).
type DispatchService struct {
	dispatches dispatchRepository
	bookings   bookingAssigner
}

// NewDispatchService создаёт сервис подач.
func NewDispatchService(dispatches dispatchRepository, bookings bookingAssigner) *DispatchService {
	return &DispatchService{dispatches: dispatches, bookings: bookings}
}

// Create подаёт машину с водителем на рейс. Новая подача — planned.
func (s *DispatchService) Create(ctx context.Context, flightID, vehicleID, driverID int64) (int64, error) {
	return s.dispatches.Create(ctx, &models.Dispatch{
		FlightID:  flightID,
		VehicleID: vehicleID,
		DriverID:  driverID,
		Status:    models.DispatchPlanned,
	})
}

// SetStatus переводит подачу в новый статус, проверяя допустимость перехода.
// Переход в «подана» означает, что машина подъехала: тогда же проставляется
// dispatched_at (решение №19). Недопустимый переход — ошибка, БД не трогаем.
func (s *DispatchService) SetStatus(ctx context.Context, id int64, next models.DispatchStatus, version time.Time) error {
	current, err := s.dispatches.Get(ctx, id)
	if err != nil {
		return err
	}
	if !current.Status.CanTransitionTo(next) {
		return fmt.Errorf("недопустимый переход статуса подачи: %s → %s", current.Status, next)
	}
	var dispatchedAt *time.Time
	if next == models.DispatchDispatched {
		now := time.Now()
		dispatchedAt = &now
	}
	return s.dispatches.TransitionStatus(ctx, id, next, dispatchedAt, version)
}

// Assign распределяет заявку в подачу. Подачу чужого рейса отклонит составной FK.
func (s *DispatchService) Assign(ctx context.Context, bookingID, dispatchID int64, version time.Time) error {
	return s.bookings.Assign(ctx, bookingID, &dispatchID, version)
}

// Unassign снимает распределение заявки.
func (s *DispatchService) Unassign(ctx context.Context, bookingID int64, version time.Time) error {
	return s.bookings.Assign(ctx, bookingID, nil, version)
}
