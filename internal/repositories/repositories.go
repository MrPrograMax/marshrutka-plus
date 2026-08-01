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
	// Assign распределяет заявку в подачу; dispatchID == nil снимает распределение.
	// Составной FK в БД гарантирует, что подача — того же рейса.
	Assign(ctx context.Context, id int64, dispatchID *int64) error
	// ListByFlight возвращает заявки рейса.
	ListByFlight(ctx context.Context, flightID int64) ([]models.Booking, error)
	// CountByFlight возвращает число заявок рейса.
	CountByFlight(ctx context.Context, flightID int64) (int, error)
}

// VehicleRepository — доступ к машинам парка.
type VehicleRepository interface {
	// Create сохраняет машину и возвращает её ID.
	Create(ctx context.Context, v *models.Vehicle) (int64, error)
	// Get возвращает машину по ID.
	Get(ctx context.Context, id int64) (*models.Vehicle, error)
	// List возвращает все машины, по гос-номеру.
	List(ctx context.Context) ([]models.Vehicle, error)
	// SetActive включает/выключает машину (вывод из парка без удаления истории).
	SetActive(ctx context.Context, id int64, active bool) error
}

// DriverRepository — доступ к водителям.
type DriverRepository interface {
	// Create сохраняет водителя и возвращает его ID.
	Create(ctx context.Context, d *models.Driver) (int64, error)
	// Get возвращает водителя по ID.
	Get(ctx context.Context, id int64) (*models.Driver, error)
	// List возвращает всех водителей, по имени.
	List(ctx context.Context) ([]models.Driver, error)
	// SetActive включает/выключает водителя.
	SetActive(ctx context.Context, id int64, active bool) error
}

// UserRepository — доступ к учётным записям сотрудников.
type UserRepository interface {
	// Create сохраняет пользователя и возвращает его ID.
	Create(ctx context.Context, u *models.User) (int64, error)
	// GetByLogin возвращает пользователя по логину (для входа).
	GetByLogin(ctx context.Context, login string) (*models.User, error)
	// GetByID возвращает пользователя по ID (для восстановления сессии).
	GetByID(ctx context.Context, id int64) (*models.User, error)
	// List возвращает всех пользователей, по логину.
	List(ctx context.Context) ([]models.User, error)
	// SetActive включает/выключает учётную запись.
	SetActive(ctx context.Context, id int64, active bool) error
	// UpdatePasswordHash задаёт новый хэш пароля (сброс пароля админом).
	UpdatePasswordHash(ctx context.Context, id int64, hash string) error
}

// NotificationRepository — доступ к уведомлениям «подана».
type NotificationRepository interface {
	// Create создаёт уведомление идемпотентно (UNIQUE(booking_id, dispatch_id)).
	// created == false, если запись уже была: планирование не дублируется.
	Create(ctx context.Context, n *models.Notification) (id int64, created bool, err error)
	// Get возвращает уведомление по ID.
	Get(ctx context.Context, id int64) (*models.Notification, error)
	// ListDue возвращает созревшие уведомления (незавершённые, scheduled_at <= at),
	// по времени, не более limit — очередь планировщика.
	ListDue(ctx context.Context, at time.Time, limit int) ([]models.Notification, error)
	// Update сохраняет состояние каскада (канал, статус, попытки, времена, ошибку).
	Update(ctx context.Context, n *models.Notification) error
	// ListByFlight возвращает уведомления всех броней рейса (для показа доставки оператору).
	ListByFlight(ctx context.Context, flightID int64) ([]models.Notification, error)
}

// DispatchRepository — доступ к подачам (машина+водитель на рейс).
type DispatchRepository interface {
	// Create сохраняет подачу (по умолчанию planned) и возвращает её ID.
	Create(ctx context.Context, d *models.Dispatch) (int64, error)
	// Get возвращает подачу по ID.
	Get(ctx context.Context, id int64) (*models.Dispatch, error)
	// ListByFlight возвращает подачи рейса, по времени создания.
	ListByFlight(ctx context.Context, flightID int64) ([]models.Dispatch, error)
	// UpdateStatus меняет статус подачи; при dispatchedAt != nil проставляет и время подачи.
	// Допустимость перехода проверяет сервис, не репозиторий.
	UpdateStatus(ctx context.Context, id int64, status models.DispatchStatus, dispatchedAt *time.Time) error
}

// FlightRepository — доступ к рейсам.
type FlightRepository interface {
	// Upsert создаёт или обновляет рейс и возвращает его ID.
	Upsert(ctx context.Context, f *models.Flight) (int64, error)
	// Get возвращает рейс по ID.
	Get(ctx context.Context, id int64) (*models.Flight, error)
	// ListByDate возвращает рейсы на дату, по времени прилёта.
	ListByDate(ctx context.Context, date time.Time) ([]models.Flight, error)
	// UpdateStatus обновляет статус и факт-времена рейса по ID (синк с табло).
	// estimatedAt/arrivedAt == nil сбрасывают соответствующее поле в NULL.
	UpdateStatus(ctx context.Context, id int64, status models.FlightStatus, estimatedAt, arrivedAt *time.Time) error
}
