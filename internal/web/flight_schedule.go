package web

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
)

type flightScheduleData struct {
	page
	F                         models.Flight
	Scheduled, Version, Error string
}

func (s *Server) editFlightSchedule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	f, err := s.d.Flights.Get(r.Context(), id)
	if errors.Is(err, repositories.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, "расписание рейса", err)
		return
	}
	form := flightScheduleData{page: s.page(r, "Расписание рейса", "board"), F: *f, Scheduled: f.ScheduledAt.In(krat).Format("15:04"), Version: f.UpdatedAt.Format(time.RFC3339Nano)}
	if r.Method == http.MethodPost {
		form.Scheduled, form.Version = r.FormValue("scheduled"), r.FormValue("version")
		version, e1 := time.Parse(time.RFC3339Nano, form.Version)
		scheduled, e2 := time.ParseInLocation("2006-01-02 15:04", f.FlightDate.Format("2006-01-02")+" "+form.Scheduled, krat)
		switch {
		case e1 != nil:
			form.Error = "Форма устарела. Откройте расписание заново."
		case e2 != nil:
			form.Error = "Укажите время рейса."
		default:
			err = s.d.Flights.EditSchedule(r.Context(), id, scheduled, version)
			if errors.Is(err, repositories.ErrInvalidWindow) {
				form.Error = "Новое время вылета раньше уже назначенного забора или конца поездки. Сначала скорректируйте поездки и время забора."
			} else if err != nil {
				form.Error = planningError(err)
			}
		}
		if form.Error == "" {
			http.Redirect(w, r, "/flights/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
			return
		}
	}
	s.render(w, "flight-schedule", form)
}
