// Package web — серверные HTML-интерфейсы диспетчерской (шаблоны + HTMX).
package web

import (
	"bytes"
	"embed"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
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
	Flights    repositories.FlightRepository
	Bookings   repositories.BookingRepository
	Vehicles   repositories.VehicleRepository
	Drivers    repositories.DriverRepository
	Dispatches repositories.DispatchRepository
	Booking    *services.BookingService
	Dispatch   *services.DispatchService
}

// Server — HTTP-обработчики панели оператора поверх репозиториев и сервисов.
type Server struct {
	d    Deps
	tmpl *template.Template
}

// New создаёт сервер панели и разбирает шаблоны.
func New(d Deps) (*Server, error) {
	tmpl, err := template.New("").Funcs(funcs()).ParseFS(templatesFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	return &Server{d: d, tmpl: tmpl}, nil
}

// Register монтирует маршруты панели на mux.
func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /", s.board)
	mux.HandleFunc("GET /flights/{id}", s.flightDetail)
	mux.HandleFunc("GET /bookings/new", s.newForm)
	mux.HandleFunc("POST /bookings", s.createBooking)
	mux.HandleFunc("POST /bookings/{id}/status", s.changeStatus)
	mux.HandleFunc("POST /bookings/{id}/dispatch", s.assignBooking)
	mux.HandleFunc("GET /fleet", s.fleet)
	mux.HandleFunc("POST /vehicles", s.createVehicle)
	mux.HandleFunc("POST /vehicles/{id}/active", s.toggleVehicle)
	mux.HandleFunc("POST /drivers", s.createDriver)
	mux.HandleFunc("POST /drivers/{id}/active", s.toggleDriver)
	mux.HandleFunc("POST /flights/{id}/dispatches", s.createDispatch)
	mux.HandleFunc("POST /dispatches/{id}/status", s.changeDispatchStatus)
	mux.Handle("GET /static/", http.FileServerFS(staticFS))
}

type page struct {
	Title string
	Nav   string
}

type boardFlight struct {
	F        models.Flight
	Bookings int
}

type boardData struct {
	page
	Date    string
	Flights []boardFlight
}

type regionGroup struct {
	Name  string
	Items []models.Booking
}

// dispatchOption — подача как вариант распределения заявки (для селекта).
type dispatchOption struct {
	ID    int64
	Label string
}

// dispatchView — подача рейса с раскрытыми машиной, водителем и заполненностью.
type dispatchView struct {
	D        models.Dispatch
	Vehicle  models.Vehicle
	Driver   models.Driver
	Assigned int // сумма мест распределённых заявок
}

// bookingRow — данные строки заявки: сама заявка и подачи рейса для распределения.
type bookingRow struct {
	B          models.Booking
	Dispatches []dispatchOption
}

type flightData struct {
	page
	F             models.Flight
	Regions       []regionGroup
	Dispatches    []dispatchView   // блок подач рейса
	Options       []dispatchOption // подачи-варианты для распределения заявок
	AvailVehicles []models.Vehicle // активные машины, ещё не поданные на рейс
	Drivers       []models.Driver  // активные водители
}

type newData struct {
	page
	DateISO    string
	Scheduled  string
	Airline    string
	Number     string
	Seats      string
	Region     string
	Phone      string
	Dropoff    string
	AcceptedBy string
	Error      string
}

type fleetData struct {
	page
	Vehicles []models.Vehicle
	Drivers  []models.Driver
	Error    string
}

func (s *Server) board(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	date := time.Now().In(krat)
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
	rows := make([]boardFlight, 0, len(flights))
	for _, f := range flights {
		n, err := s.d.Bookings.CountByFlight(r.Context(), f.ID)
		if err != nil {
			s.fail(w, "счётчик заявок", err)
			return
		}
		rows = append(rows, boardFlight{F: f, Bookings: n})
	}
	s.render(w, "board", boardData{page: page{"Доска", "board"}, Date: date.Format("02.01.2006"), Flights: rows})
}

func (s *Server) flightDetail(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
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
	data := flightData{page: page{f.Airline + " " + f.Number, "board"}, F: *f, Regions: groupByRegion(bookings)}
	if err := s.fillDispatchData(r, &data, id, bookings); err != nil {
		s.fail(w, "подачи рейса", err)
		return
	}
	s.render(w, "flight", data)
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
		if b.DispatchID != nil {
			assigned[*b.DispatchID] += b.Seats
		}
	}

	usedVehicles := make(map[int64]bool, len(dispatches))
	for _, d := range dispatches {
		usedVehicles[d.VehicleID] = true
		data.Dispatches = append(data.Dispatches, dispatchView{
			D: d, Vehicle: vehByID[d.VehicleID], Driver: drvByID[d.DriverID], Assigned: assigned[d.ID],
		})
		// Распределять можно только в ещё живые подачи (не завершённые/отменённые).
		if d.Status == models.DispatchPlanned || d.Status == models.DispatchDispatched {
			data.Options = append(data.Options, dispatchOption{ID: d.ID, Label: dispatchLabel(vehByID[d.VehicleID], drvByID[d.DriverID])})
		}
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
		page:       page{"Приём заявки", "new"},
		DateISO:    time.Now().In(krat).Format("2006-01-02"),
		Scheduled:  "07:45",
		Seats:      "1",
		Region:     "center",
		AcceptedBy: "смена",
	})
}

func (s *Server) createBooking(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	form := newData{
		page:       page{"Приём заявки", "new"},
		DateISO:    r.FormValue("flight_date"),
		Scheduled:  r.FormValue("scheduled"),
		Airline:    r.FormValue("airline"),
		Number:     r.FormValue("number"),
		Seats:      r.FormValue("seats"),
		Region:     r.FormValue("region"),
		Phone:      r.FormValue("phone"),
		Dropoff:    r.FormValue("dropoff"),
		AcceptedBy: r.FormValue("accepted_by"),
	}

	seats, err := strconv.Atoi(form.Seats)
	if err != nil || seats < 1 {
		s.renderErr(w, form, "Число мест должно быть положительным.")
		return
	}
	date, err := time.ParseInLocation("2006-01-02", form.DateISO, time.UTC)
	if err != nil {
		s.renderErr(w, form, "Неверная дата рейса.")
		return
	}
	hm, err := time.Parse("15:04", form.Scheduled)
	if err != nil {
		s.renderErr(w, form, "Неверное время прилёта.")
		return
	}
	scheduledAt := time.Date(date.Year(), date.Month(), date.Day(), hm.Hour(), hm.Minute(), 0, 0, krat)

	flightID, err := s.d.Flights.Upsert(r.Context(), &models.Flight{
		Airline:     form.Airline,
		Number:      form.Number,
		FlightDate:  date,
		ScheduledAt: scheduledAt,
	})
	if err != nil {
		s.renderErr(w, form, "Не удалось сохранить рейс: "+err.Error())
		return
	}
	if _, err := s.d.Bookings.Create(r.Context(), &models.Booking{
		FlightID:    flightID,
		Seats:       seats,
		Phone:       form.Phone,
		DropoffAddr: form.Dropoff,
		Region:      models.Region(form.Region),
		Channel:     models.ChannelPhone,
		Status:      models.StatusNew,
		AcceptedBy:  form.AcceptedBy,
	}); err != nil {
		s.renderErr(w, form, "Не удалось сохранить заявку: "+err.Error())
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
	// Недопустимый переход сервис отклонит; кнопки и так показывают только допустимые.
	if err := s.d.Booking.SetStatus(r.Context(), id, models.BookingStatus(r.FormValue("status"))); err != nil {
		slog.Warn("смена статуса заявки отклонена", "booking", id, "err", err)
	}

	// HTMX-запрос → возвращаем обновлённую строку заявки для partial-swap.
	if r.Header.Get("HX-Request") == "true" {
		updated, err := s.d.Bookings.Get(r.Context(), id)
		if err != nil {
			updated = b
		}
		s.render(w, "booking-row", bookingRow{B: *updated, Dispatches: s.dispatchOptions(r, updated.FlightID)})
		return
	}
	// Без JS — обычный редирект на карточку рейса.
	http.Redirect(w, r, "/flights/"+strconv.FormatInt(b.FlightID, 10), http.StatusSeeOther)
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
	raw := r.FormValue("dispatch_id")
	if raw == "" {
		if err := s.d.Dispatch.Unassign(r.Context(), id); err != nil {
			slog.Warn("снятие распределения отклонено", "booking", id, "err", err)
		}
	} else if dispatchID, convErr := strconv.ParseInt(raw, 10, 64); convErr == nil {
		if err := s.d.Dispatch.Assign(r.Context(), id, dispatchID); err != nil {
			slog.Warn("распределение заявки отклонено", "booking", id, "dispatch", dispatchID, "err", err)
		}
	}
	http.Redirect(w, r, "/flights/"+strconv.FormatInt(b.FlightID, 10), http.StatusSeeOther)
}

func (s *Server) fleet(w http.ResponseWriter, r *http.Request) {
	s.renderFleet(w, r, "")
}

// renderFleet собирает и рисует страницу парка; msg — необязательная ошибка формы.
func (s *Server) renderFleet(w http.ResponseWriter, r *http.Request, msg string) {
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
	s.render(w, "fleet", fleetData{page: page{"Парк", "fleet"}, Vehicles: vehicles, Drivers: drivers, Error: msg})
}

func (s *Server) createVehicle(w http.ResponseWriter, r *http.Request) {
	plate := r.FormValue("plate")
	capacity, err := strconv.Atoi(r.FormValue("capacity"))
	if plate == "" || err != nil || capacity < 1 {
		s.renderFleet(w, r, "Укажите гос-номер и вместимость (целое ≥ 1).")
		return
	}
	if _, err := s.d.Vehicles.Create(r.Context(), &models.Vehicle{Plate: plate, Name: r.FormValue("name"), Capacity: capacity}); err != nil {
		s.renderFleet(w, r, "Не удалось добавить машину: "+err.Error())
		return
	}
	http.Redirect(w, r, "/fleet", http.StatusSeeOther)
}

func (s *Server) createDriver(w http.ResponseWriter, r *http.Request) {
	name := r.FormValue("name")
	phone := r.FormValue("phone")
	if name == "" || phone == "" {
		s.renderFleet(w, r, "Укажите имя и телефон водителя.")
		return
	}
	if _, err := s.d.Drivers.Create(r.Context(), &models.Driver{Name: name, Phone: phone}); err != nil {
		s.renderFleet(w, r, "Не удалось добавить водителя: "+err.Error())
		return
	}
	http.Redirect(w, r, "/fleet", http.StatusSeeOther)
}

func (s *Server) toggleVehicle(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.d.Vehicles.SetActive(r.Context(), id, r.FormValue("active") == "true"); err != nil {
		slog.Warn("переключение машины отклонено", "vehicle", id, "err", err)
	}
	http.Redirect(w, r, "/fleet", http.StatusSeeOther)
}

func (s *Server) toggleDriver(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.d.Drivers.SetActive(r.Context(), id, r.FormValue("active") == "true"); err != nil {
		slog.Warn("переключение водителя отклонено", "driver", id, "err", err)
	}
	http.Redirect(w, r, "/fleet", http.StatusSeeOther)
}

func (s *Server) createDispatch(w http.ResponseWriter, r *http.Request) {
	flightID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	vehicleID, err1 := strconv.ParseInt(r.FormValue("vehicle_id"), 10, 64)
	driverID, err2 := strconv.ParseInt(r.FormValue("driver_id"), 10, 64)
	if err1 == nil && err2 == nil {
		if _, err := s.d.Dispatch.Create(r.Context(), flightID, vehicleID, driverID); err != nil {
			slog.Warn("подача машины отклонена", "flight", flightID, "vehicle", vehicleID, "err", err)
		}
	}
	http.Redirect(w, r, "/flights/"+strconv.FormatInt(flightID, 10), http.StatusSeeOther)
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
	if err := s.d.Dispatch.SetStatus(r.Context(), id, models.DispatchStatus(r.FormValue("status"))); err != nil {
		slog.Warn("смена статуса подачи отклонена", "dispatch", id, "err", err)
	}
	http.Redirect(w, r, "/flights/"+strconv.FormatInt(d.FlightID, 10), http.StatusSeeOther)
}

// dispatchOptions возвращает живые подачи рейса как варианты распределения.
// Используется при HTMX-перерисовке строки заявки.
func (s *Server) dispatchOptions(r *http.Request, flightID int64) []dispatchOption {
	dispatches, err := s.d.Dispatches.ListByFlight(r.Context(), flightID)
	if err != nil {
		return nil
	}
	var opts []dispatchOption
	for _, d := range dispatches {
		if d.Status != models.DispatchPlanned && d.Status != models.DispatchDispatched {
			continue
		}
		v, _ := s.d.Vehicles.Get(r.Context(), d.VehicleID)
		dr, _ := s.d.Drivers.Get(r.Context(), d.DriverID)
		opts = append(opts, dispatchOption{ID: d.ID, Label: dispatchLabel(deref(v), deref(dr))})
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
		"row":          func(b models.Booking, opts []dispatchOption) bookingRow { return bookingRow{B: b, Dispatches: opts} },
		"isAssigned":   func(cur *int64, id int64) bool { return cur != nil && *cur == id },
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
