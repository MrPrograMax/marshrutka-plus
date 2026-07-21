// Package web — серверные HTML-интерфейсы диспетчерской (шаблоны + HTMX позже).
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

// Server — HTTP-обработчики панели оператора поверх репозиториев и сервисов.
type Server struct {
	flights  repositories.FlightRepository
	bookings repositories.BookingRepository
	booking  *services.BookingService
	tmpl     *template.Template
}

// New создаёт сервер панели и разбирает шаблоны.
func New(flights repositories.FlightRepository, bookings repositories.BookingRepository, booking *services.BookingService) (*Server, error) {
	tmpl, err := template.New("").Funcs(funcs()).ParseFS(templatesFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	return &Server{flights: flights, bookings: bookings, booking: booking, tmpl: tmpl}, nil
}

// Register монтирует маршруты панели на mux.
func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /", s.board)
	mux.HandleFunc("GET /flights/{id}", s.flightDetail)
	mux.HandleFunc("GET /bookings/new", s.newForm)
	mux.HandleFunc("POST /bookings", s.createBooking)
	mux.HandleFunc("POST /bookings/{id}/status", s.changeStatus)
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

type flightData struct {
	page
	F       models.Flight
	Regions []regionGroup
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
	flights, err := s.flights.ListByDate(r.Context(), date)
	if err != nil {
		s.fail(w, "список рейсов", err)
		return
	}
	rows := make([]boardFlight, 0, len(flights))
	for _, f := range flights {
		n, err := s.bookings.CountByFlight(r.Context(), f.ID)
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
	f, err := s.flights.Get(r.Context(), id)
	if errors.Is(err, repositories.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, "рейс", err)
		return
	}
	bookings, err := s.bookings.ListByFlight(r.Context(), id)
	if err != nil {
		s.fail(w, "заявки рейса", err)
		return
	}
	s.render(w, "flight", flightData{page: page{f.Airline + " " + f.Number, "board"}, F: *f, Regions: groupByRegion(bookings)})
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

	flightID, err := s.flights.Upsert(r.Context(), &models.Flight{
		Airline:     form.Airline,
		Number:      form.Number,
		FlightDate:  date,
		ScheduledAt: scheduledAt,
	})
	if err != nil {
		s.renderErr(w, form, "Не удалось сохранить рейс: "+err.Error())
		return
	}
	if _, err := s.bookings.Create(r.Context(), &models.Booking{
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
	b, err := s.bookings.Get(r.Context(), id)
	if errors.Is(err, repositories.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, "заявка", err)
		return
	}
	// Недопустимый переход сервис отклонит; кнопки и так показывают только допустимые.
	if err := s.booking.SetStatus(r.Context(), id, models.BookingStatus(r.FormValue("status"))); err != nil {
		slog.Warn("смена статуса заявки отклонена", "booking", id, "err", err)
	}

	// HTMX-запрос → возвращаем обновлённую строку заявки для partial-swap.
	if r.Header.Get("HX-Request") == "true" {
		updated, err := s.bookings.Get(r.Context(), id)
		if err != nil {
			updated = b
		}
		s.render(w, "booking-row", *updated)
		return
	}
	// Без JS — обычный редирект на карточку рейса.
	http.Redirect(w, r, "/flights/"+strconv.FormatInt(b.FlightID, 10), http.StatusSeeOther)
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
		"flDate": func(t time.Time) string { return t.Format("02.01.2006") },
		"bkRu":   bookingStatusRu,
		"bkCls":  bookingStatusCls,
		"flRu":   flightStatusRu,
		"flCls":  flightStatusCls,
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
