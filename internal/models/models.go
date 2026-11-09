// Package models содержит доменные типы marshrutka-plus.
//
// Статусы заявок и их переходы — зона построчного ревью (см. CLAUDE.md):
// менять конечный автомат статусов только осознанно.
package models

import "time"

// Region — район высадки. Задаёт порядок развозки по трассе от Алыкеля:
// Кайеркан → Центр → Талнах.
type Region string

const (
	RegionKayerkan Region = "kayerkan"
	RegionCenter   Region = "center"
	RegionTalnakh  Region = "talnakh"
)

// Channel — канал, по которому принята заявка. Определяет канал и стоимость уведомления.
type Channel string

const (
	ChannelMiniApp Channel = "miniapp" // чат бота, 0 ₽
	ChannelPhone   Channel = "phone"   // робозвонок → SMS
)

// BookingStatus — статус заявки.
type BookingStatus string

const (
	StatusNew            BookingStatus = "new"
	StatusConfirmed      BookingStatus = "confirmed"
	StatusCompleted      BookingStatus = "completed"
	StatusRejectedNoSeat BookingStatus = "rejected_no_seats"
	StatusNoShow         BookingStatus = "no_show"
)

// allowedTransitions описывает конечный автомат статусов заявки:
//
//	новая → подтверждена → выполнена | отказ «нет мест» | неявка
//
// Отказы и неявки — терминальные, но фиксируются всегда:
// спрос = принятые + отказанные. Ручное исправление выполняется отдельно с историей.
var allowedTransitions = map[BookingStatus][]BookingStatus{
	StatusNew:            {StatusConfirmed, StatusRejectedNoSeat},
	StatusConfirmed:      {StatusCompleted, StatusNoShow},
	StatusCompleted:      {},
	StatusRejectedNoSeat: {},
	StatusNoShow:         {},
}

// CanTransitionTo сообщает, допустим ли переход из текущего статуса в next.
func (s BookingStatus) CanTransitionTo(next BookingStatus) bool {
	for _, allowed := range allowedTransitions[s] {
		if allowed == next {
			return true
		}
	}
	return false
}

// NextStatuses возвращает статусы, в которые допустим переход из s (для кнопок в UI).
func (s BookingStatus) NextStatuses() []BookingStatus {
	return allowedTransitions[s]
}

// Valid сообщает, существует ли статус заявки.
func (s BookingStatus) Valid() bool {
	_, ok := allowedTransitions[s]
	return ok
}

// OccupiesSeats считает резерв и фактически выполненные места в одной подаче.
// Неявки и отказы освобождают места, не удаляя назначение из истории.
func (s BookingStatus) OccupiesSeats() bool {
	return s == StatusNew || s == StatusConfirmed || s == StatusCompleted
}

// BookingStatusCorrection — ручное исправление статуса с автором и причиной.
type BookingStatusCorrection struct {
	From, To      BookingStatus
	Actor, Reason string
	CreatedAt     time.Time
}

// Booking — заявка (бронь).
type Booking struct {
	Direction     FlightDirection // направление авиарейса, читается из flights
	PickupAt      *time.Time      // время забора от адреса, назначает оператор
	RoutePosition int             // ручной порядок остановок, 0 — порядок по району/времени
	RequestKey    string          // ключ формы для защиты от повторного создания; пустой у внутренних операций
	ID            int64
	FlightID      int64
	Seats         int
	CustomerName  string // имя контактного человека; ПД: только в БД, не в логи
	Phone         string // ПД: только в БД, не в логи
	DropoffAddr   string // ПД: только в БД, не в логи
	Region        Region
	Channel       Channel
	Status        BookingStatus
	AcceptedBy    string     // кто принял заявку (оператор)
	DispatchID    *int64     // подача, в которую распределена заявка; nil, пока не распределена
	BoardedAt     *time.Time // отметка «посадил» (водитель); nil, пока не сел в машину
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// FlightStatus — статус прилёта/подачи рейса.
type FlightStatus string

const (
	FlightScheduled FlightStatus = "scheduled"
	FlightLanded    FlightStatus = "landed"
	FlightDelayed   FlightStatus = "delayed"
	FlightCancelled FlightStatus = "cancelled"
)

// FlightDirection — прилёт в Норильск либо вылет из Норильска.
type FlightDirection string

const (
	Arrival   FlightDirection = "arrival"
	Departure FlightDirection = "departure"
)

// ToAirport сообщает, что пассажиров собирают в городе к вылету.
func (d FlightDirection) ToAirport() bool { return d == Departure }

// Flight — рейс: план прилёта из расписания и факт с табло.
// Назначение машин — в подачах (dispatches), не здесь: один прилёт обслуживают несколько машин.
type Flight struct {
	Direction   FlightDirection
	ID          int64
	YandexUID   *string    // thread.uid из Яндекс Расписаний; nil, если рейс не сверялся
	Airline     string     // нормализованный код перевозчика (IATA)
	Number      string     // номер рейса
	FlightDate  time.Time  // плановая дата прилёта (неизменная идентичность рейса)
	ScheduledAt time.Time  // план прилёта
	EstimatedAt *time.Time // плывущий ETA с табло; nil, пока нет
	ArrivedAt   *time.Time // факт посадки; nil, пока не сел
	Status      FlightStatus
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Vehicle — машина парка.
type Vehicle struct {
	DefaultDriverID *int64 // водитель для автоподбора, nil — только ручное назначение
	ID              int64
	Plate           string // гос-номер
	Name            string // марка/модель
	Capacity        int    // вместимость, мест
	Active          bool
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// Driver — водитель.
type Driver struct {
	ID        int64
	Name      string
	Phone     string // служебный телефон (ПД)
	Active    bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// DispatchStatus — статус подачи машины на рейс.
type DispatchStatus string

const (
	DispatchPlanned    DispatchStatus = "planned"
	DispatchDispatched DispatchStatus = "dispatched"
	DispatchCompleted  DispatchStatus = "completed"
	DispatchCancelled  DispatchStatus = "cancelled"
)

// allowedDispatchTransitions описывает конечный автомат статусов подачи:
//
//	запланирована → подана → завершена | отменена
//
// Переход в «подана» означает, что машина подъехала (решение №19): тогда же
// проставляется dispatched_at и позже запускается каскад уведомлений «подана».
// Отмена возможна из запланированной и поданной; завершена и отменена — терминальные.
var allowedDispatchTransitions = map[DispatchStatus][]DispatchStatus{
	DispatchPlanned:    {DispatchDispatched, DispatchCancelled},
	DispatchDispatched: {DispatchCompleted, DispatchCancelled},
	DispatchCompleted:  {},
	DispatchCancelled:  {},
}

// CanTransitionTo сообщает, допустим ли переход из текущего статуса подачи в next.
func (s DispatchStatus) CanTransitionTo(next DispatchStatus) bool {
	for _, allowed := range allowedDispatchTransitions[s] {
		if allowed == next {
			return true
		}
	}
	return false
}

// NextStatuses возвращает статусы, в которые допустим переход из s (для кнопок в UI).
func (s DispatchStatus) NextStatuses() []DispatchStatus {
	return allowedDispatchTransitions[s]
}

// Dispatch — подача: машина и водитель на рейс. Один прилёт обслуживают несколько подач.
type Dispatch struct {
	StartsAt, EndsAt *time.Time // интервал занятости с учётом подъезда и запаса
	AutoRegion       Region     // район, для которого автоматически подобрана машина
	ID               int64
	Capacity         int // текущая вместимость машины; после закрытия — зафиксированная
	FlightID         int64
	VehicleID        int64
	DriverID         int64
	Status           DispatchStatus
	DispatchedAt     *time.Time // машина подъехала → каскад «подана»; nil, пока не подана
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// Role — роль сотрудника (решение №18). Пассажир — не аккаунт, роли здесь нет.
type Role string

const (
	RoleSuper    Role = "super"    // разработчик/админ: система, ключи API, любые аккаунты
	RoleManager  Role = "manager"  // владелец: аналитика, диспетчерская, парк, операторы и водители
	RoleOperator Role = "operator" // диспетчерская без аналитики и управления аккаунтами
	RoleDriver   Role = "driver"   // свой манифест подачи (веха 3)
)

// User — учётная запись сотрудника. Пароль хранится только хэшем.
type User struct {
	SecurityVersion int64 // меняется при смене пароля, роли или доступа; отзывает старые сессии
	ID              int64
	Login           string
	PasswordHash    string // bcrypt-хэш; не логировать и не отдавать в шаблоны
	Role            Role
	Name            string
	Active          bool
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// NotificationChannel — канал доставки уведомления «подана» (решение №3).
type NotificationChannel string

const (
	NotifyBot      NotificationChannel = "bot"      // чат бота, 0 ₽ (бронь из мини-аппа)
	NotifyRobocall NotificationChannel = "robocall" // робозвонок
	NotifySMS      NotificationChannel = "sms"      // SMS — последний рубеж
)

// NotificationStatus — статус доставки уведомления.
type NotificationStatus string

const (
	NotifyPending   NotificationStatus = "pending"   // запланировано, ждёт времени/попытки
	NotifySent      NotificationStatus = "sent"      // отправлено в канал, ждём подтверждения
	NotifyDelivered NotificationStatus = "delivered" // доставлено (терминал, успех)
	NotifyFailed    NotificationStatus = "failed"    // каналы исчерпаны (терминал, неуспех)
)

// allowedNotifyTransitions — конечный автомат доставки уведомления:
//
//	pending → sent → delivered | failed
//
// Повтор недозвона и эскалация канала оставляют статус pending с новым
// scheduled_at (см. планировщик). Delivered и failed — терминальные.
var allowedNotifyTransitions = map[NotificationStatus][]NotificationStatus{
	NotifyPending:   {NotifySent, NotifyDelivered, NotifyFailed},
	NotifySent:      {NotifyDelivered, NotifyFailed, NotifyPending},
	NotifyDelivered: {},
	NotifyFailed:    {},
}

// CanTransitionTo сообщает, допустим ли переход статуса уведомления в next.
func (s NotificationStatus) CanTransitionTo(next NotificationStatus) bool {
	for _, allowed := range allowedNotifyTransitions[s] {
		if allowed == next {
			return true
		}
	}
	return false
}

// Notification — уведомление «подана» по одной броне в рамках подачи.
// ПД не хранит: телефон/адрес берутся из связанной брони при отправке.
type Notification struct {
	ID          int64
	BookingID   int64
	DispatchID  int64
	Channel     NotificationChannel
	Status      NotificationStatus
	Attempts    int
	ScheduledAt time.Time
	DeliveredAt *time.Time
	LastError   string // диагностика последней осечки; без ПД
	CreatedAt   time.Time
	UpdatedAt   time.Time
}
