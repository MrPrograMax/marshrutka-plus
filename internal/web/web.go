// Package web — серверные HTML-интерфейсы диспетчерской (шаблоны + HTMX).
package web

import (
	"bytes"
	"crypto/rand"
	"embed"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MrPrograMax/marshrutka-plus/internal/analytics"
	"github.com/MrPrograMax/marshrutka-plus/internal/flightstatus"
	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/notify"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
	"github.com/MrPrograMax/marshrutka-plus/internal/services"
)

//go:embed templates/*.html
var templatesFS embed.FS

//go:embed static/*
var staticFS embed.FS

// krat — местное время Норильска (UTC+7) для показа операторам.
var krat = time.FixedZone("KRAT", 7*3600)

// regionOrder — порядок развозки от Алыкеля.
var regionOrder = []models.Region{models.RegionKayerkan, models.RegionCenter, models.RegionTalnakh}

// Deps — зависимости панели: репозитории для чтения и сервисы для мутаций.
type Deps struct {
	Audit         repositories.AuditRepository
	Flights       repositories.FlightRepository
	Bookings      repositories.BookingRepository
	Vehicles      repositories.VehicleRepository
	Drivers       repositories.DriverRepository
	Dispatches    repositories.DispatchRepository
	Users         repositories.UserRepository
	Notifications repositories.NotificationRepository
	Booking       *services.BookingService
	Dispatch      *services.DispatchService
	Auth          *services.AuthService
	Analytics     *analytics.Service
	Notify        *notify.Service
	NotifyDemo    bool
	BoardViews    map[flightstatus.BoardMode]*flightstatus.Feed

	SessionTTL    time.Duration // время жизни сессии
	SecureCookies bool          // Secure на куки сессии (true за TLS-прокси)
}

// Server — HTTP-обработчики панели оператора поверх репозиториев и сервисов.
type Server struct {
	d             Deps
	tmpl          *template.Template
	sessions      *sessionStore
	secureCookies bool
}

// New создаёт сервер панели и разбирает шаблоны.
func New(d Deps) (*Server, error) {
	tmpl, err := template.New("").Funcs(funcs()).ParseFS(templatesFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	ttl := d.SessionTTL
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	return &Server{d: d, tmpl: tmpl, sessions: newSessionStore(ttl), secureCookies: d.SecureCookies}, nil
}

// Роли доступа: диспетчерская — оператор и выше; парк, учётки и сводка — менеджер и выше.
var (
	dispatchRoles   = []models.Role{models.RoleOperator, models.RoleManager, models.RoleSuper}
	fleetRoles      = []models.Role{models.RoleManager, models.RoleSuper}
	userManageRoles = []models.Role{models.RoleManager, models.RoleSuper}
	analyticsRoles  = []models.Role{models.RoleManager, models.RoleSuper}
)

// Register монтирует маршруты панели на mux. Всё, кроме входа и статики,
// закрыто guard'ом по ролям.
func (s *Server) Register(mux *http.ServeMux) {
	// Публичные маршруты.
	mux.HandleFunc("GET /login", s.loginForm)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /logout", s.logout)
	mux.Handle("GET /static/", http.FileServerFS(staticFS))

	// Диспетчерская — оператор/менеджер/супер.
	mux.HandleFunc("GET /flights/{id}/history", s.guard(dispatchRoles, s.auditHistory("flights")))
	mux.HandleFunc("GET /vehicles/{id}/history", s.guard(fleetRoles, s.auditHistory("vehicles")))
	mux.HandleFunc("GET /drivers/{id}/history", s.guard(fleetRoles, s.auditHistory("drivers")))
	mux.HandleFunc("GET /", s.guard(dispatchRoles, s.board))
	mux.HandleFunc("GET /airport", s.guard(dispatchRoles, s.airport))
	mux.HandleFunc("GET /help", s.guard(dispatchRoles, s.guide))
	mux.HandleFunc("GET /flights/{id}/schedule", s.guard(dispatchRoles, s.editFlightSchedule))
	mux.HandleFunc("POST /flights/{id}/schedule", s.guard(dispatchRoles, s.editFlightSchedule))
	mux.HandleFunc("GET /flights/{id}", s.guard(dispatchRoles, s.flightDetail))
	mux.HandleFunc("GET /bookings/new", s.guard(dispatchRoles, s.newForm))
	mux.HandleFunc("POST /bookings", s.guard(dispatchRoles, s.createBooking))
	mux.HandleFunc("GET /bookings/{id}/edit", s.guard(dispatchRoles, s.editBooking))
	mux.HandleFunc("POST /bookings/{id}/edit", s.guard(dispatchRoles, s.editBooking))
	mux.HandleFunc("POST /bookings/{id}/status", s.guard(dispatchRoles, s.changeStatus))
	mux.HandleFunc("POST /bookings/{id}/dispatch", s.guard(dispatchRoles, s.assignBooking))
	mux.HandleFunc("POST /flights/{id}/dispatches", s.guard(dispatchRoles, s.command(s.createDispatch)))
	mux.HandleFunc("POST /flights/{id}/allocate", s.guard(dispatchRoles, s.command(s.autoAllocate)))
	mux.HandleFunc("GET /dispatches/{id}/edit", s.guard(dispatchRoles, s.editDispatch))
	mux.HandleFunc("POST /dispatches/{id}/edit", s.guard(dispatchRoles, s.editDispatch))
	mux.HandleFunc("POST /dispatches/{id}/route", s.guard(dispatchRoles, s.moveStop))
	mux.HandleFunc("GET /dispatches/{id}", s.guard(dispatchRoles, s.tripManifest))
	mux.HandleFunc("POST /dispatches/{id}/status", s.guard(dispatchRoles, s.changeDispatchStatus))
	mux.HandleFunc("POST /notifications/{id}/retry", s.guard(dispatchRoles, s.retryNotification))

	// Управление парком — менеджер/супер.
	mux.HandleFunc("GET /fleet", s.guard(fleetRoles, s.fleet))
	mux.HandleFunc("POST /vehicles", s.guard(fleetRoles, s.command(s.createVehicle)))
	mux.HandleFunc("GET /vehicles/{id}/edit", s.guard(fleetRoles, s.editVehicle))
	mux.HandleFunc("POST /vehicles/{id}/edit", s.guard(fleetRoles, s.editVehicle))
	mux.HandleFunc("POST /vehicles/{id}/active", s.guard(fleetRoles, s.toggleVehicle))
	mux.HandleFunc("POST /drivers", s.guard(fleetRoles, s.command(s.createDriver)))
	mux.HandleFunc("GET /drivers/{id}/edit", s.guard(fleetRoles, s.editDriver))
	mux.HandleFunc("POST /drivers/{id}/edit", s.guard(fleetRoles, s.editDriver))
	mux.HandleFunc("POST /drivers/{id}/active", s.guard(fleetRoles, s.toggleDriver))

	// Управление учётками — менеджер/супер (тонкая иерархия — в самих обработчиках).
	mux.HandleFunc("GET /users/{id}/history", s.guard(userManageRoles, s.userHistory))
	mux.HandleFunc("GET /users", s.guard(userManageRoles, s.users))
	mux.HandleFunc("POST /users", s.guard(userManageRoles, s.createUser))
	mux.HandleFunc("POST /users/{id}/active", s.guard(userManageRoles, s.toggleUser))
	mux.HandleFunc("POST /users/{id}/password", s.guard(userManageRoles, s.resetUserPassword))

	// Сводка владельца — менеджер/супер.
	mux.HandleFunc("GET /summary", s.guard(analyticsRoles, s.summary))
}

type page struct {
	Title              string
	Nav                string
	UserName           string
	UserRole           models.Role
	NotificationNotice string
}

// CanFleet сообщает шаблону, показывать ли раздел «Парк» (менеджер и выше).
func (p page) CanFleet() bool { return hasRole(p.UserRole, fleetRoles) }

// CanManageUsers сообщает шаблону, показывать ли раздел «Сотрудники» (менеджер и выше).
func (p page) CanManageUsers() bool { return hasRole(p.UserRole, userManageRoles) }

// CanAnalytics сообщает шаблону, показывать ли раздел «Сводка» (менеджер и выше).
func (p page) CanAnalytics() bool { return hasRole(p.UserRole, analyticsRoles) }

// pageForUser собирает шапку страницы с данными вошедшего пользователя.
func pageForUser(u *models.User, title, nav string) page {
	pg := page{Title: title, Nav: nav}
	if u != nil {
		name := u.Name
		if name == "" {
			name = u.Login
		}
		pg.UserName = name
		pg.UserRole = u.Role
	}
	return pg
}

// page строит шапку для текущего запроса, беря пользователя из контекста.
func (s *Server) page(r *http.Request, title, nav string) page {
	p := pageForUser(userFrom(r.Context()), title, nav)
	if s.d.Notify == nil {
		p.NotificationNotice = "Звонки и сообщения отключены. Уведомляйте пассажиров вручную."
	} else if s.d.NotifyDemo {
		p.NotificationNotice = "Демонстрационный режим: звонки и сообщения не отправляются. Статусы доставки — учебные."
	}
	return p
}

// loginData — данные страницы входа.
type loginData struct {
	Next  string
	Login string
	Error string
}

// forbiddenData — страница «нет доступа».
type forbiddenData struct {
	page
}

type boardFlight struct {
	F        models.Flight
	Bookings int
}

type boardData struct {
	page
	Direction             models.FlightDirection
	DateISO               string
	TodayISO, TomorrowISO string
	Date                  string
	Flights               []boardFlight
}

type airportData struct {
	page
	View         string
	ViewLabel    string
	AirportLabel string
	Enabled      bool
	UpdatedAt    string
	Failed       bool
	Arrivals     []flightstatus.Arrival
}

func (s *Server) airport(w http.ResponseWriter, r *http.Request) {
	mode := flightstatus.BoardMode(r.URL.Query().Get("view"))
	label, airportLabel := "Прилёты", "Откуда"
	switch mode {
	case flightstatus.BoardDepartures:
		label, airportLabel = "Вылеты", "Куда"
	case flightstatus.BoardAll:
		label, airportLabel = "Все рейсы", "Аэропорт"
	default:
		mode = flightstatus.BoardArrivals
	}
	feed := s.d.BoardViews[mode]
	data := airportData{page: s.page(r, "Табло Алыкеля", "airport"), Enabled: feed != nil,
		View: string(mode), ViewLabel: label, AirportLabel: airportLabel}
	if feed != nil {
		snapshot := feed.Snapshot()
		data.Arrivals = snapshot.Arrivals
		data.Failed = snapshot.Failed
		if !snapshot.UpdatedAt.IsZero() {
			data.UpdatedAt = snapshot.UpdatedAt.In(krat).Format("02.01.2006 15:04:05")
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	s.render(w, "airport", data)
}

type regionGroup struct {
	Name  string
	Items []models.Booking
}

// dispatchOption — подача как вариант распределения заявки (для селекта).
type dispatchOption struct {
	ID     int64
	Label  string
	Status models.DispatchStatus
}

// dispatchView — подача рейса с раскрытыми машиной, водителем и заполненностью.
type dispatchView struct {
	D        models.Dispatch
	Vehicle  models.Vehicle
	Driver   models.Driver
	Assigned int // сумма мест распределённых заявок
}

// bookingRow — данные строки заявки: сама заявка, подачи рейса для распределения
// и статус доставки уведомления «подана» (nil, если не планировалось).
type bookingRow struct {
	B              models.Booking
	Dispatches     []dispatchOption
	Notify         *models.Notification
	Message, Error string
}

type flightData struct {
	page
	WindowStart, WindowEnd string
	FocusID                int64
	Message, Error         string
	F                      models.Flight
	Regions                []regionGroup
	Dispatches             []dispatchView                 // блок подач рейса
	Options                []dispatchOption               // подачи-варианты для распределения заявок
	AvailVehicles          []models.Vehicle               // активные машины, ещё не поданные на рейс
	Drivers                []models.Driver                // активные водители
	Notes                  map[int64]*models.Notification // статус доставки по booking_id
}

type newData struct {
	Duplicates     []models.Booking
	DuplicateToken string
	page
	Direction        models.FlightDirection
	Pickup           string
	RequestKey       string
	DateISO          string
	Scheduled        string
	Airline          string
	Number           string
	Seats            string
	Region           string
	CustomerName     string
	Phone            string
	Dropoff          string
	AcceptedBy       string
	Error            string
	ExistingFlightID int64
}

type fleetData struct {
	page
	Form         fleetCreateForm
	Vehicles     []models.Vehicle
	Drivers      []models.Driver
	Error        string
	View         string
	Query        string
	Total        int
	Archived     bool
	ArchiveCount int
}

func (s *Server) board(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	today := time.Now().In(krat)
	date := today
	if q := r.URL.Query().Get("date"); q != "" {
		if d, err := time.ParseInLocation("2006-01-02", q, krat); err == nil {
			date = d
		}
	}
	flights, err := s.d.Flights.ListByDate(r.Context(), date)
	if err != nil {
		s.fail(w, "список рейсов", err)
		return
	}
	direction := parseDirection(r.URL.Query().Get("direction"))
	rows := make([]boardFlight, 0, len(flights))
	for _, f := range flights {
		if f.Direction.ToAirport() != direction.ToAirport() {
			continue
		}
		n, err := s.d.Bookings.CountByFlight(r.Context(), f.ID)
		if err != nil {
			s.fail(w, "счётчик заявок", err)
			return
		}
		rows = append(rows, boardFlight{F: f, Bookings: n})
	}
	s.render(w, "board", boardData{page: s.page(r, "Доска", "board"), Date: date.Format("02.01.2006"), DateISO: date.Format("2006-01-02"), TodayISO: today.Format("2006-01-02"), TomorrowISO: today.AddDate(0, 0, 1).Format("2006-01-02"), Direction: direction, Flights: rows})
}

func (s *Server) flightDetail(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	focusID, _ := strconv.ParseInt(r.URL.Query().Get("assigned"), 10, 64)
	msg := ""
	if focusID > 0 {
		msg = "Назначение машины сохранено. Статус заявки не изменён."
	}
	s.renderFlight(w, r, id, focusID, msg, "")
}

func (s *Server) renderFlight(w http.ResponseWriter, r *http.Request, id, focusID int64, message, errorMessage string) {
	f, err := s.d.Flights.Get(r.Context(), id)
	if errors.Is(err, repositories.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, "рейс", err)
		return
	}
	bookings, err := s.d.Bookings.ListByFlight(r.Context(), id)
	if err != nil {
		s.fail(w, "заявки рейса", err)
		return
	}
	data := flightData{page: s.page(r, f.Airline+" "+f.Number, "board"), F: *f, Regions: groupByRegion(bookings), FocusID: focusID, Message: message, Error: errorMessage}
	if err := s.fillDispatchData(r, &data, id, bookings); err != nil {
		s.fail(w, "подачи рейса", err)
		return
	}
	data.WindowStart, data.WindowEnd = r.FormValue("starts_at"), r.FormValue("ends_at")
	if f.Direction.ToAirport() {
		for i, j := 0, len(data.Regions)-1; i < j; i, j = i+1, j-1 {
			data.Regions[i], data.Regions[j] = data.Regions[j], data.Regions[i]
		}
	}
	data.Notes = s.notesByFlight(r, id)
	s.render(w, "flight", data)
}

// Row добавляет результат последнего действия к нужной заявке.
func (f flightData) Row(b models.Booking) bookingRow {
	row := bookingRow{B: b, Dispatches: f.Options, Notify: f.Notes[b.ID]}
	if b.ID == f.FocusID {
		row.Message, row.Error = f.Message, f.Error
	}
	return row
}

// notesByFlight собирает статус доставки уведомлений по booking_id (последнее
// уведомление на бронь). nil, если модуль уведомлений не подключён.
func (s *Server) notesByFlight(r *http.Request, flightID int64) map[int64]*models.Notification {
	if s.d.Notifications == nil {
		return nil
	}
	list, err := s.d.Notifications.ListByFlight(r.Context(), flightID)
	if err != nil {
		slog.Warn("статус доставки", "flight", flightID, "err", err)
		return nil
	}
	out := make(map[int64]*models.Notification, len(list))
	for i := range list {
		n := list[i]
		out[n.BookingID] = &n // список по возрастанию id → остаётся последнее
	}
	return out
}

// fillDispatchData дополняет карточку рейса подачами: раскрывает машины и
// водителей, считает заполненность из заявок и готовит списки для форм.
func (s *Server) fillDispatchData(r *http.Request, data *flightData, flightID int64, bookings []models.Booking) error {
	dispatches, err := s.d.Dispatches.ListByFlight(r.Context(), flightID)
	if err != nil {
		return err
	}
	vehicles, err := s.d.Vehicles.List(r.Context())
	if err != nil {
		return err
	}
	drivers, err := s.d.Drivers.List(r.Context())
	if err != nil {
		return err
	}

	vehByID := make(map[int64]models.Vehicle, len(vehicles))
	for _, v := range vehicles {
		vehByID[v.ID] = v
	}
	drvByID := make(map[int64]models.Driver, len(drivers))
	for _, d := range drivers {
		drvByID[d.ID] = d
	}

	// Заполненность подачи = сумма мест распределённых в неё заявок.
	assigned := make(map[int64]int)
	for _, b := range bookings {
		if b.DispatchID != nil && b.Status.OccupiesSeats() {
			assigned[*b.DispatchID] += b.Seats
		}
	}

	usedVehicles := make(map[int64]bool, len(dispatches))
	for _, d := range dispatches {
		if d.Status == models.DispatchPlanned || d.Status == models.DispatchDispatched {
			usedVehicles[d.VehicleID] = true
		}
		data.Dispatches = append(data.Dispatches, dispatchView{
			D: d, Vehicle: vehByID[d.VehicleID], Driver: drvByID[d.DriverID], Assigned: assigned[d.ID],
		})
		data.Options = append(data.Options, dispatchOption{ID: d.ID, Label: dispatchLabel(vehByID[d.VehicleID], drvByID[d.DriverID]), Status: d.Status})
	}

	for _, v := range vehicles {
		if v.Active && !usedVehicles[v.ID] {
			data.AvailVehicles = append(data.AvailVehicles, v)
		}
	}
	for _, d := range drivers {
		if d.Active {
			data.Drivers = append(data.Drivers, d)
		}
	}
	return nil
}

// dispatchLabel — короткая подпись подачи для селектов: «А001АА24 · Петров».
func dispatchLabel(v models.Vehicle, d models.Driver) string {
	label := v.Plate
	if d.Name != "" {
		label += " · " + d.Name
	}
	return label
}

func (s *Server) newForm(w http.ResponseWriter, r *http.Request) {
	s.render(w, "new", newData{
		RequestKey: rand.Text(), Direction: parseDirection(r.URL.Query().Get("direction")),
		page:       s.page(r, "Приём заявки", "new"),
		DateISO:    time.Now().In(krat).Format("2006-01-02"),
		Scheduled:  "07:45",
		Seats:      "1",
		Region:     "center",
		AcceptedBy: acceptedName(r),
	})
}

// acceptedName — имя вошедшего оператора для поля «кто принял» (fallback — логин).
func acceptedName(r *http.Request) string {
	if u := userFrom(r.Context()); u != nil {
		if u.Name != "" {
			return u.Name
		}
		return u.Login
	}
	return ""
}

func (s *Server) createBooking(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	form := newData{
		RequestKey: r.FormValue("request_key"),
		Direction:  parseDirection(r.FormValue("direction")), Pickup: r.FormValue("pickup_at"),
		page:         s.page(r, "Приём заявки", "new"),
		DateISO:      r.FormValue("flight_date"),
		Scheduled:    r.FormValue("scheduled"),
		Airline:      r.FormValue("airline"),
		Number:       strings.TrimSpace(r.FormValue("number")),
		Seats:        r.FormValue("seats"),
		Region:       r.FormValue("region"),
		CustomerName: strings.TrimSpace(r.FormValue("customer_name")),
		Phone:        strings.TrimSpace(r.FormValue("phone")),
		Dropoff:      strings.TrimSpace(r.FormValue("dropoff")),
		AcceptedBy:   acceptedName(r), // кто принял — вошедший оператор, не поле формы
	}

	if !validRequestKey(form.RequestKey) {
		form.RequestKey = rand.Text()
		s.renderErr(w, form, "Форма устарела. Проверьте данные и отправьте заявку ещё раз.")
		return
	}
	if form.CustomerName == "" {
		s.renderErr(w, form, "Укажите, на чьё имя заявка: достаточно имени или фамилии.")
		return
	}
	if utf8.RuneCountInString(form.CustomerName) > 200 {
		s.renderErr(w, form, "Имя заказчика должно быть не длиннее 200 символов.")
		return
	}
	seats, err := strconv.Atoi(form.Seats)
	if err != nil || seats < 1 || seats > 2147483647 {
		s.renderErr(w, form, "Число мест должно быть положительным целым числом не больше 2147483647.")
		return
	}
	if form.Number == "" || form.Phone == "" || form.Dropoff == "" {
		s.renderErr(w, form, "Укажите номер авиарейса, телефон и адрес пассажира.")
		return
	}
	if form.Region != string(models.RegionCenter) && form.Region != string(models.RegionTalnakh) && form.Region != string(models.RegionKayerkan) {
		s.renderErr(w, form, "Выберите район из списка.")
		return
	}
	date, err := time.ParseInLocation("2006-01-02", form.DateISO, time.UTC)
	if err != nil {
		s.renderErr(w, form, "Неверная дата рейса.")
		return
	}
	hm, err := time.Parse("15:04", form.Scheduled)
	if err != nil {
		s.renderErr(w, form, "Неверное время авиарейса.")
		return
	}
	scheduledAt := time.Date(date.Year(), date.Month(), date.Day(), hm.Hour(), hm.Minute(), 0, 0, krat)
	airline, valid := normalizeAirline(form.Airline)
	if !valid {
		s.renderErr(w, form, "Выберите авиакомпанию из подсказок или введите её код из двух латинских букв или цифр, например Y7.")
		return
	}

	if raw := r.FormValue("direction"); raw != "" && raw != "arrival" && raw != "departure" {
		s.renderErr(w, form, "Выберите направление поездки.")
		return
	}
	pickup, err := parsePickup(form.Pickup, form.Direction, scheduledAt)
	if err != nil {
		s.renderErr(w, form, planningError(err))
		return
	}
	_, flightID, err := s.d.Bookings.CreateWithFlight(repositories.WithDuplicateCheck(r.Context(), r.PostForm.Get("duplicate_ack")), &models.Flight{
		Direction:   form.Direction,
		Airline:     airline,
		Number:      form.Number,
		FlightDate:  date,
		ScheduledAt: scheduledAt,
	}, &models.Booking{
		RequestKey:   form.RequestKey,
		PickupAt:     pickup,
		Seats:        seats,
		CustomerName: form.CustomerName,
		Phone:        form.Phone,
		DropoffAddr:  form.Dropoff,
		Region:       models.Region(form.Region),
		Channel:      models.ChannelPhone,
		Status:       models.StatusNew,
		AcceptedBy:   form.AcceptedBy,
	})
	if err != nil {
		var conflict *repositories.FlightScheduleConflict
		var duplicates *repositories.PossibleDuplicates
		if errors.As(err, &duplicates) {
			form.Duplicates, form.DuplicateToken = duplicates.Bookings, duplicates.Token
			s.render(w, "new", form)
		} else if errors.As(err, &conflict) {
			form.ExistingFlightID = conflict.FlightID
			s.renderErr(w, form, "У этого рейса уже указано время "+conflict.ScheduledAt.In(krat).Format("02.01 15:04")+" (UTC+7). Проверьте время в заявке. Расписание рейса меняется отдельно.")
		} else if errors.Is(err, repositories.ErrFlightCancelled) {
			s.renderErr(w, form, planningError(err))
		} else if errors.Is(err, repositories.ErrRequestReused) {
			s.renderErr(w, form, "Эта форма уже отправлена. Проверьте заявку на доске. Для ещё одной заявки откройте раздел «Принять заявку» заново.")
		} else if errors.Is(err, repositories.ErrInvalidWindow) {
			s.renderErr(w, form, "Это время вылета конфликтует с уже назначенным забором или поездкой. Проверьте время рейса.")
		} else {
			s.renderErr(w, form, "Не удалось сохранить заявку. Попробуйте ещё раз.")
		}
		return
	}
	http.Redirect(w, r, "/flights/"+strconv.FormatInt(flightID, 10), http.StatusSeeOther)
}

func (s *Server) changeStatus(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	b, err := s.d.Bookings.Get(r.Context(), id)
	if errors.Is(err, repositories.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, "заявка", err)
		return
	}
	version, parseErr := time.Parse(time.RFC3339Nano, r.FormValue("version"))
	var changeErr error
	if parseErr != nil {
		changeErr = repositories.ErrBookingConflict
	} else {
		changeErr = s.d.Booking.SetStatus(r.Context(), id, models.BookingStatus(r.FormValue("status")), version)
	}
	if r.Header.Get("HX-Request") == "true" || changeErr != nil {
		s.renderFlight(w, r, b.FlightID, id, "", bookingMutationError(changeErr))
		return
	}
	// Без JS — обычный редирект на карточку рейса.
	http.Redirect(w, r, "/flights/"+strconv.FormatInt(b.FlightID, 10)+"#booking-"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

// assignBooking распределяет заявку в подачу или снимает распределение
// (пустое поле dispatch_id). Целостность «подача того же рейса» — за составным FK.
func (s *Server) assignBooking(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	b, err := s.d.Bookings.Get(r.Context(), id)
	if errors.Is(err, repositories.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, "заявка", err)
		return
	}
	version, versionErr := time.Parse(time.RFC3339Nano, r.FormValue("version"))
	var assignErr error
	raw := r.FormValue("dispatch_id")
	if versionErr != nil {
		assignErr = repositories.ErrBookingConflict
	} else if raw == "" {
		assignErr = s.d.Dispatch.Unassign(r.Context(), id, version)
	} else if dispatchID, convErr := strconv.ParseInt(raw, 10, 64); convErr == nil {
		assignErr = s.d.Dispatch.Assign(r.Context(), id, dispatchID, version)
	} else {
		assignErr = convErr
	}
	if assignErr != nil {
		s.renderFlight(w, r, b.FlightID, id, "", bookingMutationError(assignErr))
		return
	}
	if r.Header.Get("HX-Request") == "true" {
		s.renderFlight(w, r, b.FlightID, id, "Назначение машины сохранено. Статус заявки не изменён.", "")
		return
	}
	http.Redirect(w, r, "/flights/"+strconv.FormatInt(b.FlightID, 10)+"?assigned="+strconv.FormatInt(id, 10)+"#booking-"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

// retryNotification повторно арминует уведомление (оператор «добивает тишину»,
// решение №4): каскад стартует заново, планировщик подхватит на следующем тике.
func (s *Server) retryNotification(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	n, err := s.d.Notifications.Get(r.Context(), id)
	if errors.Is(err, repositories.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, "уведомление", err)
		return
	}
	if s.d.Notify != nil {
		if err := s.d.Notify.Retry(r.Context(), id); err != nil {
			slog.Warn("повтор уведомления отклонён", "notification", id, "err", err)
		}
	}
	b, err := s.d.Bookings.Get(r.Context(), n.BookingID)
	if err != nil {
		s.fail(w, "заявка уведомления", err)
		return
	}
	http.Redirect(w, r, "/flights/"+strconv.FormatInt(b.FlightID, 10), http.StatusSeeOther)
}

func (s *Server) fleet(w http.ResponseWriter, r *http.Request) {
	s.renderFleet(w, r, "")
}

// renderFleet собирает и рисует страницу парка; msg — необязательная ошибка формы.
func (s *Server) renderFleet(w http.ResponseWriter, r *http.Request, msg string) {
	s.renderFleetForm(w, r, msg, fleetCreateForm{Capacity: "8"})
}

type fleetCreateForm struct {
	Plate, Name, Phone, Capacity string
}

func (s *Server) renderFleetForm(w http.ResponseWriter, r *http.Request, msg string, form fleetCreateForm) {
	vehicles, err := s.d.Vehicles.List(r.Context())
	if err != nil {
		s.fail(w, "список машин", err)
		return
	}
	drivers, err := s.d.Drivers.List(r.Context())
	if err != nil {
		s.fail(w, "список водителей", err)
		return
	}
	data := filterFleet(vehicles, drivers, r.FormValue("view"), r.FormValue("q"), r.FormValue("archive") == "1")
	data.page = s.page(r, "Парк", "fleet")
	data.Error = msg
	data.Form = form
	s.render(w, "fleet", data)
}

func (s *Server) createVehicle(w http.ResponseWriter, r *http.Request) {
	form := fleetCreateForm{Plate: strings.TrimSpace(r.FormValue("plate")), Name: strings.TrimSpace(r.FormValue("name")), Capacity: r.FormValue("capacity")}
	r.Form.Set("view", "vehicles")
	r.Form.Set("archive", "0")
	capacity, err := strconv.Atoi(form.Capacity)
	if form.Plate == "" || err != nil || capacity < 1 || capacity > 2147483647 {
		s.renderFleetForm(w, r, "Укажите госномер и положительное целое число мест не больше 2147483647.", form)
		return
	}
	if _, err := s.d.Vehicles.Create(r.Context(), &models.Vehicle{Plate: form.Plate, Name: form.Name, Capacity: capacity}); err != nil {
		msg := "Не удалось добавить машину. Попробуйте ещё раз."
		if errors.Is(err, repositories.ErrRequestReused) {
			msg = commandReusedMessage
		} else if errors.Is(err, repositories.ErrDuplicatePlate) {
			msg = "Машина с таким госномером уже есть в парке или архиве. Укажите другой госномер."
		}
		s.renderFleetForm(w, r, msg, form)
		return
	}
	http.Redirect(w, r, fleetURL("vehicles", r.FormValue("q"), r.FormValue("archive") == "1"), http.StatusSeeOther)
}

func (s *Server) createDriver(w http.ResponseWriter, r *http.Request) {
	form := fleetCreateForm{Name: strings.TrimSpace(r.FormValue("name")), Phone: strings.TrimSpace(r.FormValue("phone"))}
	r.Form.Set("view", "drivers")
	r.Form.Set("archive", "0")
	if form.Name == "" || form.Phone == "" {
		s.renderFleetForm(w, r, "Укажите ФИО и телефон водителя.", form)
		return
	}
	if _, err := s.d.Drivers.Create(r.Context(), &models.Driver{Name: form.Name, Phone: form.Phone}); err != nil {
		msg := "Не удалось добавить водителя. Попробуйте ещё раз."
		if errors.Is(err, repositories.ErrRequestReused) {
			msg = commandReusedMessage
		}
		s.renderFleetForm(w, r, msg, form)
		return
	}
	http.Redirect(w, r, fleetURL("drivers", r.FormValue("q"), r.FormValue("archive") == "1"), http.StatusSeeOther)
}

func (s *Server) toggleVehicle(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	version, e := time.Parse(time.RFC3339Nano, r.FormValue("version"))
	if e != nil {
		s.renderFleet(w, r, "Форма устарела. Проверьте актуальные данные и повторите действие.")
		return
	}
	if err := s.d.Vehicles.TransitionActive(r.Context(), id, r.FormValue("active") == "true", version); err != nil {
		if errors.Is(err, repositories.ErrFleetConflict) {
			s.renderFleet(w, r, "Карточка изменена другим сотрудником. Проверьте актуальные данные и повторите действие.")
			return
		}
		if errors.Is(err, repositories.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		s.renderFleet(w, r, "Не удалось изменить состояние машины. Попробуйте ещё раз.")
		return
	}
	http.Redirect(w, r, fleetURL("vehicles", r.FormValue("q"), r.FormValue("archive") == "1"), http.StatusSeeOther)
}

func (s *Server) toggleDriver(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	version, e := time.Parse(time.RFC3339Nano, r.FormValue("version"))
	if e != nil {
		s.renderFleet(w, r, "Форма устарела. Проверьте актуальные данные и повторите действие.")
		return
	}
	if err := s.d.Drivers.TransitionActive(r.Context(), id, r.FormValue("active") == "true", version); err != nil {
		if errors.Is(err, repositories.ErrFleetConflict) {
			s.renderFleet(w, r, "Карточка изменена другим сотрудником. Проверьте актуальные данные и повторите действие.")
			return
		}
		if errors.Is(err, repositories.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		s.renderFleet(w, r, "Не удалось изменить состояние водителя. Попробуйте ещё раз.")
		return
	}
	http.Redirect(w, r, fleetURL("drivers", r.FormValue("q"), r.FormValue("archive") == "1"), http.StatusSeeOther)
}

func (s *Server) changeDispatchStatus(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	d, err := s.d.Dispatches.Get(r.Context(), id)
	if errors.Is(err, repositories.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, "подача", err)
		return
	}
	newStatus := models.DispatchStatus(r.FormValue("status"))
	version, versionErr := time.Parse(time.RFC3339Nano, r.FormValue("version"))
	if versionErr != nil {
		s.renderFlight(w, r, d.FlightID, 0, "", "Подача изменилась. Проверьте актуальные данные и повторите действие.")
		return
	}
	if err := s.d.Dispatch.SetStatus(r.Context(), id, newStatus, version); err != nil {
		s.renderFlight(w, r, d.FlightID, 0, "", planningError(err))
		return
	} else if newStatus == models.DispatchDispatched && s.d.Notify != nil {
		// Машина подъехала → планируем каскад «подана» пассажирам этой подачи.
		if n, err := s.d.Notify.ScheduleForDispatch(r.Context(), id); err != nil {
			slog.Warn("планирование уведомлений", "dispatch", id, "err", err)
		} else if n > 0 {
			slog.Info("запланированы уведомления «подана»", "dispatch", id, "n", n)
		}
	}
	http.Redirect(w, r, "/flights/"+strconv.FormatInt(d.FlightID, 10), http.StatusSeeOther)
}

// dispatchOptions возвращает подачи рейса, включая завершённые для показа назначения.
// Используется при HTMX-перерисовке строки заявки.
func (s *Server) dispatchOptions(r *http.Request, flightID int64) []dispatchOption {
	dispatches, err := s.d.Dispatches.ListByFlight(r.Context(), flightID)
	if err != nil {
		return nil
	}
	var opts []dispatchOption
	for _, d := range dispatches {
		v, _ := s.d.Vehicles.Get(r.Context(), d.VehicleID)
		dr, _ := s.d.Drivers.Get(r.Context(), d.DriverID)
		opts = append(opts, dispatchOption{ID: d.ID, Label: dispatchLabel(deref(v), deref(dr)), Status: d.Status})
	}
	return opts
}

// deref разыменовывает указатель, возвращая нулевое значение для nil.
func deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// groupByRegion раскладывает заявки по районам в порядке развозки Кайеркан → Центр → Талнах.
func groupByRegion(bookings []models.Booking) []regionGroup {
	var groups []regionGroup
	for _, reg := range regionOrder {
		var items []models.Booking
		for _, b := range bookings {
			if b.Region == reg {
				items = append(items, b)
			}
		}
		if len(items) > 0 {
			groups = append(groups, regionGroup{Name: regionRu(reg), Items: items})
		}
	}
	return groups
}

func (s *Server) render(w http.ResponseWriter, name string, data any) {
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		slog.Error("шаблон", "name", name, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}

func (s *Server) renderErr(w http.ResponseWriter, form newData, msg string) {
	form.Error = msg
	s.render(w, "new", form)
}

func (s *Server) fail(w http.ResponseWriter, what string, err error) {
	slog.Error("панель оператора", "what", what, "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func funcs() template.FuncMap {
	return template.FuncMap{
		"commandKey": rand.Text,
		"dtInput":    localInput,
		"dt": func(t *time.Time) string {
			if t == nil {
				return "Не задано"
			}
			return t.In(krat).Format("02.01 15:04")
		},
		"directionRu": func(d models.FlightDirection) string {
			if d.ToAirport() {
				return "В аэропорт"
			}
			return "Из аэропорта"
		},
		"help":       func(id, label, text string) helpText { return helpText{ID: id, Label: label, Text: text} },
		"bkHelp":     bookingHelp,
		"bkAction":   bookingAction,
		"dispAction": dispatchAction,
		"boardTime": func(t time.Time) string {
			if t.IsZero() {
				return "—"
			}
			return t.In(krat).Format("02.01 15:04")
		},
		"hm": func(t time.Time) string { return t.In(krat).Format("15:04") },
		"hmp": func(t *time.Time) string {
			if t == nil {
				return "—"
			}
			return t.In(krat).Format("15:04")
		},
		"flDate":       func(t time.Time) string { return t.Format("02.01.2006") },
		"bkRu":         bookingStatusRu,
		"bkCls":        bookingStatusCls,
		"bkAssignable": bookingAssignable,
		"flRu":         flightStatusRu,
		"flCls":        flightStatusCls,
		"dispRu":       dispatchStatusRu,
		"dispCls":      dispatchStatusCls,
		"regionRu":     regionRu,
		"roleRu":       roleRu,
		"row": func(b models.Booking, opts []dispatchOption, note *models.Notification) bookingRow {
			return bookingRow{B: b, Dispatches: opts, Notify: note}
		},
		"isAssigned":     func(cur *int64, id int64) bool { return cur != nil && *cur == id },
		"notifyStatusRu": notifyStatusRu,
		"notifyCls":      notifyStatusCls,
		"notifyChanRu":   notifyChannelRu,
	}
}

func bookingStatusRu(s models.BookingStatus) string {
	switch s {
	case models.StatusNew:
		return "новая"
	case models.StatusConfirmed:
		return "подтверждена"
	case models.StatusCompleted:
		return "выполнена"
	case models.StatusRejectedNoSeat:
		return "отказ · нет мест"
	case models.StatusNoShow:
		return "неявка"
	}
	return string(s)
}

func bookingStatusCls(s models.BookingStatus) string {
	switch s {
	case models.StatusNew:
		return "b-info"
	case models.StatusConfirmed:
		return "b-accent"
	case models.StatusCompleted:
		return "b-good"
	case models.StatusRejectedNoSeat:
		return "b-crit"
	case models.StatusNoShow:
		return "b-warn"
	}
	return ""
}

// bookingAssignable сообщает, можно ли распределять заявку по машинам:
// только пока она не в терминальном статусе (новая или подтверждена).
func bookingAssignable(s models.BookingStatus) bool {
	return s == models.StatusNew || s == models.StatusConfirmed
}

func flightStatusRu(s models.FlightStatus) string {
	switch s {
	case models.FlightScheduled:
		return "по расписанию"
	case models.FlightDelayed:
		return "задержка"
	case models.FlightLanded:
		return "прилетел"
	case models.FlightCancelled:
		return "отменён"
	}
	return string(s)
}

func flightStatusCls(s models.FlightStatus) string {
	switch s {
	case models.FlightScheduled:
		return "b-info"
	case models.FlightDelayed:
		return "b-warn"
	case models.FlightLanded:
		return "b-good"
	case models.FlightCancelled:
		return "b-crit"
	}
	return ""
}

func dispatchStatusRu(s models.DispatchStatus) string {
	switch s {
	case models.DispatchPlanned:
		return "запланирована"
	case models.DispatchDispatched:
		return "подана"
	case models.DispatchCompleted:
		return "завершена"
	case models.DispatchCancelled:
		return "отменена"
	}
	return string(s)
}

func dispatchStatusCls(s models.DispatchStatus) string {
	switch s {
	case models.DispatchPlanned:
		return "b-info"
	case models.DispatchDispatched:
		return "b-accent"
	case models.DispatchCompleted:
		return "b-good"
	case models.DispatchCancelled:
		return "b-crit"
	}
	return ""
}

func regionRu(r models.Region) string {
	switch r {
	case models.RegionKayerkan:
		return "Кайеркан"
	case models.RegionCenter:
		return "Центр"
	case models.RegionTalnakh:
		return "Талнах"
	}
	return string(r)
}

func roleRu(r models.Role) string {
	switch r {
	case models.RoleSuper:
		return "Супер"
	case models.RoleManager:
		return "Менеджер"
	case models.RoleOperator:
		return "Оператор"
	case models.RoleDriver:
		return "Водитель"
	}
	return string(r)
}

func notifyStatusRu(s models.NotificationStatus) string {
	switch s {
	case models.NotifyPending:
		return "в очереди"
	case models.NotifySent:
		return "отправлено"
	case models.NotifyDelivered:
		return "доставлено"
	case models.NotifyFailed:
		return "не доставлено"
	}
	return string(s)
}

func notifyStatusCls(s models.NotificationStatus) string {
	switch s {
	case models.NotifyPending:
		return "b-info"
	case models.NotifySent:
		return "b-warn"
	case models.NotifyDelivered:
		return "b-good"
	case models.NotifyFailed:
		return "b-crit"
	}
	return ""
}

func notifyChannelRu(c models.NotificationChannel) string {
	switch c {
	case models.NotifyBot:
		return "чат"
	case models.NotifyRobocall:
		return "звонок"
	case models.NotifySMS:
		return "SMS"
	}
	return string(c)
}
