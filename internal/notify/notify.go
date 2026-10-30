package notify

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

// Узкие интерфейсы на стороне потребителя — Service требует от репозиториев
// только эти методы (интерфейс определяет потребитель, а не хранилище).

// notificationStore — хранилище уведомлений, нужное каскаду.
type notificationStore interface {
	Create(ctx context.Context, n *models.Notification) (id int64, created bool, err error)
	Get(ctx context.Context, id int64) (*models.Notification, error)
	ListDue(ctx context.Context, at time.Time, limit int) ([]models.Notification, error)
	Update(ctx context.Context, n *models.Notification) error
}

// bookingReader — чтение заявок: одна и все заявки рейса.
type bookingReader interface {
	Get(ctx context.Context, id int64) (*models.Booking, error)
	ListByFlight(ctx context.Context, flightID int64) ([]models.Booking, error)
}

// dispatchReader — чтение подачи (рейс, машина, водитель).
type dispatchReader interface {
	Get(ctx context.Context, id int64) (*models.Dispatch, error)
}

// vehicleReader — чтение машины (для номера в тексте уведомления).
type vehicleReader interface {
	Get(ctx context.Context, id int64) (*models.Vehicle, error)
}

// flightReader — чтение рейса (факт посадки для буфера).
type flightReader interface {
	Get(ctx context.Context, id int64) (*models.Flight, error)
}

// Config — параметры каскада. Буфер — «не раньше факта посадки + буфер» (решение №4).
type Config struct {
	Buffer          time.Duration // задержка после факта посадки рейса
	RobocallRetries int           // сколько попыток робозвонка до эскалации в SMS
	RetryInterval   time.Duration // пауза между повторами недозвона
	BatchSize       int           // сколько созревших уведомлений брать за тик
}

// DefaultConfig — разумные значения по умолчанию.
func DefaultConfig() Config {
	return Config{Buffer: 5 * time.Minute, RobocallRetries: 3, RetryInterval: 3 * time.Minute, BatchSize: 50}
}

// Service — планирование и обработка каскада уведомлений «подана».
type Service struct {
	notes      notificationStore
	bookings   bookingReader
	dispatches dispatchReader
	vehicles   vehicleReader
	flights    flightReader
	senders    map[models.NotificationChannel]Sender
	cfg        Config
	now        func() time.Time
}

// NewService создаёт сервис каскада. senders — адаптеры каналов по имени.
func NewService(
	notes notificationStore,
	bookings bookingReader,
	dispatches dispatchReader,
	vehicles vehicleReader,
	flights flightReader,
	senders map[models.NotificationChannel]Sender,
	cfg Config,
) *Service {
	return &Service{
		notes: notes, bookings: bookings, dispatches: dispatches,
		vehicles: vehicles, flights: flights, senders: senders, cfg: cfg,
		now: time.Now,
	}
}

// ScheduleForDispatch планирует уведомления «подана» для всех подтверждённых
// заявок подачи. Идемпотентно (UNIQUE в БД): повторная подача не задваивает.
// Время рассылки — не раньше факта посадки рейса + буфер (решение №4).
func (s *Service) ScheduleForDispatch(ctx context.Context, dispatchID int64) (int, error) {
	d, err := s.dispatches.Get(ctx, dispatchID)
	if err != nil {
		return 0, err
	}
	f, err := s.flights.Get(ctx, d.FlightID)
	if err != nil {
		return 0, err
	}
	if f.Direction.ToAirport() {
		return 0, nil
	}
	sendAt := s.now()
	if f.ArrivedAt != nil {
		if afterBuffer := f.ArrivedAt.Add(s.cfg.Buffer); afterBuffer.After(sendAt) {
			sendAt = afterBuffer
		}
	}

	bookings, err := s.bookings.ListByFlight(ctx, d.FlightID)
	if err != nil {
		return 0, err
	}
	created := 0
	for _, b := range bookings {
		if b.DispatchID == nil || *b.DispatchID != dispatchID {
			continue
		}
		if b.Status != models.StatusConfirmed { // уведомляем едущих пассажиров
			continue
		}
		_, ok, err := s.notes.Create(ctx, &models.Notification{
			BookingID:   b.ID,
			DispatchID:  dispatchID,
			Channel:     firstChannel(b.Channel),
			Status:      models.NotifyPending,
			ScheduledAt: sendAt,
		})
		if err != nil {
			return created, err
		}
		if ok {
			created++
		}
	}
	return created, nil
}

// Retry перезапускает каскад уведомления с первого канала прямо сейчас —
// ручная «дозвонка» оператором. Планировщик подхватит на следующем тике.
func (s *Service) Retry(ctx context.Context, id int64) error {
	n, err := s.notes.Get(ctx, id)
	if err != nil {
		return err
	}
	b, err := s.bookings.Get(ctx, n.BookingID)
	if err != nil {
		return err
	}
	n.Channel = firstChannel(b.Channel)
	n.Status = models.NotifyPending
	n.Attempts = 0
	n.ScheduledAt = s.now()
	n.DeliveredAt = nil
	n.LastError = ""
	return s.notes.Update(ctx, n)
}

// Tick обрабатывает партию созревших уведомлений: отправляет и продвигает каскад.
// Ошибка по одному уведомлению логируется (без ПД) и не рушит партию.
func (s *Service) Tick(ctx context.Context) (int, error) {
	due, err := s.notes.ListDue(ctx, s.now(), s.cfg.BatchSize)
	if err != nil {
		return 0, err
	}
	processed := 0
	for i := range due {
		if err := s.process(ctx, &due[i]); err != nil {
			slog.Warn("обработка уведомления", "id", due[i].ID, "err", err)
			continue
		}
		processed++
	}
	return processed, nil
}

func (s *Service) process(ctx context.Context, n *models.Notification) error {
	b, err := s.bookings.Get(ctx, n.BookingID)
	if err != nil {
		return err
	}
	f, err := s.flights.Get(ctx, b.FlightID)
	if err != nil {
		return err
	}
	// Факт посадки может появиться или измениться уже после планирования.
	// Повтор оператором тоже проходит этот гейт перед каждой попыткой доставки.
	if f.ArrivedAt == nil {
		n.ScheduledAt = s.now().Add(s.cfg.RetryInterval)
		n.LastError = "ожидаем подтверждения посадки"
		return s.notes.Update(ctx, n)
	}
	if afterBuffer := f.ArrivedAt.Add(s.cfg.Buffer); afterBuffer.After(s.now()) {
		n.ScheduledAt = afterBuffer
		n.LastError = "ожидаем окончания буфера после посадки"
		return s.notes.Update(ctx, n)
	}
	sender, ok := s.senders[n.Channel]
	if !ok {
		// Канал без адаптера (напр. бот без интеграции) — сразу эскалируем.
		s.escalate(n, b, "нет адаптера канала")
		return s.notes.Update(ctx, n)
	}
	msg, err := s.buildMessage(ctx, n, b)
	if err != nil {
		return err
	}
	outcome, sendErr := sender.Send(ctx, msg)
	if sendErr != nil {
		outcome = Failed
	}
	s.applyOutcome(n, b, outcome, sendErr)
	return s.notes.Update(ctx, n)
}

// applyOutcome продвигает уведомление по исходу попытки.
func (s *Service) applyOutcome(n *models.Notification, b *models.Booking, outcome Outcome, sendErr error) {
	now := s.now()
	switch outcome {
	case Delivered:
		n.Status = models.NotifyDelivered
		n.DeliveredAt = &now
		n.LastError = ""
	case NoAnswer:
		// Робозвонок повторяем до RobocallRetries, затем эскалация в следующий канал.
		if n.Channel == models.NotifyRobocall && n.Attempts+1 < s.cfg.RobocallRetries {
			n.Attempts++
			n.ScheduledAt = now.Add(s.cfg.RetryInterval)
			n.LastError = "недозвон"
		} else {
			s.escalate(n, b, "недозвон")
		}
	case Failed:
		reason := "канал недоступен"
		if sendErr != nil {
			reason = "ошибка канала"
		}
		s.escalate(n, b, reason)
	}
}

// escalate переводит на следующий канал каскада; если каналы исчерпаны — failed.
func (s *Service) escalate(n *models.Notification, b *models.Booking, reason string) {
	n.LastError = reason
	if next, ok := nextChannel(b.Channel, n.Channel); ok {
		n.Channel = next
		n.Attempts = 0
		n.ScheduledAt = s.now()
		return
	}
	n.Status = models.NotifyFailed
}

// buildMessage собирает текст с номером поданной машины (спека: «называют номер машины»).
func (s *Service) buildMessage(ctx context.Context, n *models.Notification, b *models.Booking) (Message, error) {
	d, err := s.dispatches.Get(ctx, n.DispatchID)
	if err != nil {
		return Message{}, err
	}
	v, err := s.vehicles.Get(ctx, d.VehicleID)
	if err != nil {
		return Message{}, err
	}
	text := fmt.Sprintf("Маршрутка %s подана, ожидает вас у выхода из аэропорта.", v.Plate)
	return Message{Phone: b.Phone, Text: text}, nil
}

// channelChain — порядок каналов каскада по каналу брони (решение №3).
func channelChain(bookingChannel models.Channel) []models.NotificationChannel {
	if bookingChannel == models.ChannelMiniApp {
		return []models.NotificationChannel{models.NotifyBot, models.NotifyRobocall, models.NotifySMS}
	}
	return []models.NotificationChannel{models.NotifyRobocall, models.NotifySMS}
}

// firstChannel — первый канал каскада для брони.
func firstChannel(bookingChannel models.Channel) models.NotificationChannel {
	return channelChain(bookingChannel)[0]
}

// nextChannel — следующий канал после current; ok == false, если каналы исчерпаны.
func nextChannel(bookingChannel models.Channel, current models.NotificationChannel) (models.NotificationChannel, bool) {
	chain := channelChain(bookingChannel)
	for i, c := range chain {
		if c == current && i+1 < len(chain) {
			return chain[i+1], true
		}
	}
	return "", false
}
