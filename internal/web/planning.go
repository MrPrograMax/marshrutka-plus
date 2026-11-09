package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
)

func parseDirection(raw string) models.FlightDirection {
	if raw == "departure" {
		return models.Departure
	}
	return models.Arrival
}
func localInput(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.In(krat).Format("2006-01-02T15:04")
}
func parseWindow(r *http.Request) (*time.Time, *time.Time, error) {
	if r.FormValue("starts_at") == "" && r.FormValue("ends_at") == "" {
		return nil, nil, nil
	}
	start, e1 := time.ParseInLocation("2006-01-02T15:04", r.FormValue("starts_at"), krat)
	end, e2 := time.ParseInLocation("2006-01-02T15:04", r.FormValue("ends_at"), krat)
	if e1 != nil || e2 != nil || !end.After(start) {
		return nil, nil, repositories.ErrInvalidWindow
	}
	return &start, &end, nil
}
func parsePickup(raw string, direction models.FlightDirection, departure time.Time) (*time.Time, error) {
	if raw == "" || !direction.ToAirport() {
		return nil, nil
	}
	pickup, err := time.ParseInLocation("2006-01-02T15:04", raw, krat)
	if err != nil || (!departure.IsZero() && !pickup.Before(departure)) {
		return nil, repositories.ErrPickupTime
	}
	return &pickup, nil
}
func planningError(err error) string {
	switch {
	case errors.Is(err, repositories.ErrRequestReused):
		return commandReusedMessage
	case errors.Is(err, repositories.ErrPendingPassengers):
		return "В подаче остались активные заявки. Сначала отметьте результат поездки каждого пассажира или перенесите его в другую машину."
	case errors.Is(err, repositories.ErrInvalidWindow):
		return "Заполните оба поля времени либо оставьте оба пустыми. Конец должен быть позже начала, а для поездки в аэропорт — раньше вылета."
	case errors.Is(err, repositories.ErrResourceBusy):
		return "Машина или водитель уже закреплены за другой поездкой. Выберите свободных или завершите предыдущую поездку, если она закончилась."
	case errors.Is(err, repositories.ErrResourceInactive):
		return "Машина или водитель находятся в архиве. Выберите действующих."
	case errors.Is(err, repositories.ErrPickupTime):
		return "Время забора должно быть до вылета и попадать в интервал назначенной поездки. Проверьте дату и время."
	case errors.Is(err, repositories.ErrFlightCancelled):
		return "Авиарейс отменён. Новые назначения для него недоступны."
	default:
		return bookingMutationError(err)
	}
}
func (s *Server) createDispatch(w http.ResponseWriter, r *http.Request) {
	flight, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	start, end, err := parseWindow(r)
	vehicle, e1 := strconv.ParseInt(r.FormValue("vehicle_id"), 10, 64)
	driver, e2 := strconv.ParseInt(r.FormValue("driver_id"), 10, 64)
	if err == nil && (e1 != nil || e2 != nil) {
		err = repositories.ErrResourceInactive
	}
	if err == nil {
		_, err = s.d.Dispatches.Create(r.Context(), &models.Dispatch{FlightID: flight, VehicleID: vehicle, DriverID: driver, StartsAt: start, EndsAt: end})
	}
	if err != nil {
		s.renderFlight(w, r, flight, 0, "", planningError(err))
		return
	}
	http.Redirect(w, r, "/flights/"+strconv.FormatInt(flight, 10), http.StatusSeeOther)
}
func (s *Server) autoAllocate(w http.ResponseWriter, r *http.Request) {
	flight, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	result, err := s.d.Dispatches.AutoAllocate(r.Context(), flight)
	if err != nil {
		s.renderFlight(w, r, flight, 0, "", planningError(err))
		return
	}
	msg := fmt.Sprintf("Распределено заявок: %d. Добавлено машин: %d. Ручные назначения сохранены.", result.Assigned, result.Created)
	if result.Assigned == 0 && len(result.Pending) == 0 {
		msg = "Заявок без машины нет. Текущие назначения сохранены."
	}
	if len(result.Pending) > 0 {
		ids := make([]string, len(result.Pending))
		for i, id := range result.Pending {
			ids[i] = "№" + strconv.FormatInt(id, 10)
		}
		msg += " Без машины: " + strings.Join(ids, ", ") + ". Не найдена подходящая свободная машина с водителем. Занятые машины освобождаются после завершения или отмены поездки."
	}
	if result.SearchLimited {
		msg += " Выбран лучший найденный вариант; минимальное число машин для этого набора заявок не гарантировано."
	}
	s.renderFlight(w, r, flight, 0, msg, "")
}

type tripEditData struct {
	page
	D                          models.Dispatch
	F                          models.Flight
	Vehicles                   []models.Vehicle
	Drivers                    []models.Driver
	Start, End, Version, Error string
}

func (s *Server) editDispatch(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	d, err := s.d.Dispatches.Get(r.Context(), id)
	if err != nil {
		s.fleetEditError(w, r, err)
		return
	}
	f, err := s.d.Flights.Get(r.Context(), d.FlightID)
	if err != nil {
		s.fail(w, "рейс", err)
		return
	}
	data := tripEditData{page: s.page(r, "Машина и время поездки", "board"), D: *d, F: *f, Start: localInput(d.StartsAt), End: localInput(d.EndsAt), Version: d.UpdatedAt.Format(time.RFC3339Nano)}
	data.Vehicles, err = s.d.Vehicles.List(r.Context())
	if err != nil {
		s.fail(w, "парк", err)
		return
	}
	data.Drivers, err = s.d.Drivers.List(r.Context())
	if err != nil {
		s.fail(w, "водители", err)
		return
	}
	if r.Method == http.MethodPost {
		data.Start, data.End, data.Version = r.FormValue("starts_at"), r.FormValue("ends_at"), r.FormValue("version")
		start, end, e := parseWindow(r)
		version, e1 := time.Parse(time.RFC3339Nano, data.Version)
		vehicle, e2 := strconv.ParseInt(r.FormValue("vehicle_id"), 10, 64)
		driver, e3 := strconv.ParseInt(r.FormValue("driver_id"), 10, 64)
		data.D.VehicleID, data.D.DriverID = vehicle, driver
		switch {
		case e != nil:
			err = e
		case e1 != nil:
			err = repositories.ErrBookingConflict
		case e2 != nil || e3 != nil:
			err = repositories.ErrResourceInactive
		default:
			err = s.d.Dispatches.Edit(r.Context(), &models.Dispatch{ID: id, VehicleID: vehicle, DriverID: driver, StartsAt: start, EndsAt: end, UpdatedAt: version})
		}
		if err != nil {
			data.Error = planningError(err)
		} else {
			http.Redirect(w, r, "/flights/"+strconv.FormatInt(d.FlightID, 10), http.StatusSeeOther)
			return
		}
	}
	s.render(w, "trip-edit", data)
}

type manifestData struct {
	page
	D       models.Dispatch
	F       models.Flight
	Vehicle models.Vehicle
	Driver  models.Driver
	Stops   []models.Booking
	MapURL  string
	Error   string
}

func (s *Server) tripManifest(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	d, err := s.d.Dispatches.Get(r.Context(), id)
	if err != nil {
		s.fleetEditError(w, r, err)
		return
	}
	f, err := s.d.Flights.Get(r.Context(), d.FlightID)
	if err != nil {
		s.fail(w, "рейс", err)
		return
	}
	v, err := s.d.Vehicles.Get(r.Context(), d.VehicleID)
	if err != nil {
		s.fail(w, "машина", err)
		return
	}
	driver, err := s.d.Drivers.Get(r.Context(), d.DriverID)
	if err != nil {
		s.fail(w, "водитель", err)
		return
	}
	bookings, err := s.d.Bookings.ListByFlight(r.Context(), d.FlightID)
	if err != nil {
		s.fail(w, "заявки", err)
		return
	}
	var stops []models.Booking
	for _, b := range bookings {
		if b.DispatchID != nil && *b.DispatchID == id && b.Status.OccupiesSeats() {
			stops = append(stops, b)
		}
	}
	models.SortStops(stops, f.Direction)
	data := manifestData{page: s.page(r, "Маршрут поездки", "board"), D: *d, F: *f, Vehicle: *v, Driver: *driver, Stops: stops, MapURL: routeURL(stops, f.Direction)}
	if r.URL.Query().Get("conflict") == "1" {
		data.Error = "Маршрут изменился или поездка закрыта. Проверьте актуальные данные."
	}
	s.render(w, "manifest", data)
}
func routeURL(stops []models.Booking, direction models.FlightDirection) string {
	if len(stops) == 0 {
		return ""
	}
	points := []string{}
	airport := "Аэропорт Норильск Алыкель"
	if !direction.ToAirport() {
		points = append(points, airport)
	}
	for _, b := range stops {
		points = append(points, "Россия, Норильск, "+regionRu(b.Region)+", "+b.DropoffAddr)
	}
	if direction.ToAirport() {
		points = append(points, airport)
	}
	q := url.Values{"rtext": {strings.Join(points, "~")}, "rtt": {"auto"}}
	return "https://yandex.ru/maps/?" + q.Encode()
}

func (s *Server) moveStop(w http.ResponseWriter, r *http.Request) {
	id, e1 := strconv.ParseInt(r.PathValue("id"), 10, 64)
	booking, e2 := strconv.ParseInt(r.FormValue("booking_id"), 10, 64)
	step, e3 := strconv.Atoi(r.FormValue("step"))
	version, e4 := time.Parse(time.RFC3339Nano, r.FormValue("version"))
	if e1 != nil {
		http.NotFound(w, r)
		return
	}
	path := "/dispatches/" + strconv.FormatInt(id, 10)
	if e2 != nil || e3 != nil || e4 != nil {
		path += "?conflict=1"
	} else if err := s.d.Dispatches.MoveStop(r.Context(), id, booking, step, version); err != nil {
		path += "?conflict=1"
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
}
