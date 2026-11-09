package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
)

type fleetEditData struct {
	page
	DefaultDriverID                              *int64
	Drivers                                      []models.Driver
	ID                                           int64
	View, Query, BackURL                         string
	Archived, Active                             bool
	Plate, Name, Phone, Capacity, Error, Version string
}

func (s *Server) editVehicle(w http.ResponseWriter, r *http.Request) { s.editFleet(w, r, false) }
func (s *Server) editDriver(w http.ResponseWriter, r *http.Request)  { s.editFleet(w, r, true) }

func (s *Server) editFleet(w http.ResponseWriter, r *http.Request, driver bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	title, view := "Редактирование машины", "vehicles"
	if driver {
		title, view = "Редактирование водителя", "drivers"
	}
	form := fleetEditData{page: s.page(r, title, "fleet"), ID: id, View: view, Query: r.FormValue("q"), Archived: r.FormValue("archive") == "1"}
	form.BackURL = fleetURL(view, form.Query, form.Archived)
	if driver {
		d, getErr := s.d.Drivers.Get(r.Context(), id)
		if getErr != nil {
			s.fleetEditError(w, r, getErr)
			return
		}
		form.Name, form.Phone, form.Active = d.Name, d.Phone, d.Active
		form.Version = d.UpdatedAt.Format(time.RFC3339Nano)
	} else {
		v, getErr := s.d.Vehicles.Get(r.Context(), id)
		if getErr != nil {
			s.fleetEditError(w, r, getErr)
			return
		}
		form.Version = v.UpdatedAt.Format(time.RFC3339Nano)
		form.DefaultDriverID = v.DefaultDriverID
		if s.d.Drivers != nil {
			form.Drivers, err = s.d.Drivers.List(r.Context())
			if err != nil {
				s.fail(w, "водители", err)
				return
			}
		}
		form.Plate, form.Name, form.Capacity, form.Active = v.Plate, v.Name, strconv.Itoa(v.Capacity), v.Active
	}
	if r.Method == http.MethodGet {
		s.render(w, "fleet-edit", form)
		return
	}
	form.Version = r.FormValue("version")
	version, versionErr := time.Parse(time.RFC3339Nano, form.Version)
	if versionErr != nil {
		form.Error = "Форма устарела. Откройте карточку заново."
	}
	form.Name = strings.TrimSpace(r.FormValue("name"))
	if driver {
		form.Phone = strings.TrimSpace(r.FormValue("phone"))
		if form.Name == "" || form.Phone == "" {
			form.Error = "Укажите ФИО и телефон водителя."
		}
		if form.Error == "" {
			err = s.d.Drivers.Update(r.Context(), &models.Driver{ID: id, UpdatedAt: version, Name: form.Name, Phone: form.Phone})
		}
	} else {
		form.Plate, form.Capacity = strings.TrimSpace(r.FormValue("plate")), r.FormValue("capacity")
		capacity, convErr := strconv.Atoi(form.Capacity)
		form.DefaultDriverID = nil
		if raw := r.FormValue("default_driver_id"); raw != "" {
			driverID, e := strconv.ParseInt(raw, 10, 64)
			if e != nil || driverID <= 0 {
				form.Error = "Выберите водителя для автоподбора."
			} else {
				form.DefaultDriverID = &driverID
			}
		}
		if form.Plate == "" || convErr != nil || capacity < 1 || capacity > 2147483647 {
			form.Error = "Укажите госномер и положительное целое число мест."
		}
		if form.Error == "" {
			err = s.d.Vehicles.Update(r.Context(), &models.Vehicle{ID: id, UpdatedAt: version, Plate: form.Plate, Name: form.Name, Capacity: capacity, DefaultDriverID: form.DefaultDriverID})
		}
	}
	if errors.Is(err, repositories.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if errors.Is(err, repositories.ErrFleetConflict) {
		form.Error = "Карточка уже изменена другим сотрудником. Ваш ввод сохранён в форме. Откройте актуальную карточку и сравните изменения перед повторным сохранением."
	} else if errors.Is(err, repositories.ErrDuplicatePlate) {
		form.Error = "Машина с таким госномером уже есть в парке или архиве. Укажите другой госномер."
	} else if errors.Is(err, repositories.ErrCapacityExceeded) {
		form.Error = "Нельзя уменьшить вместимость: в одной из открытых подач уже назначено больше пассажиров. Сначала перераспределите заявки."
	} else if err != nil {
		form.Error = "Не удалось сохранить изменения. Попробуйте ещё раз."
	}
	if form.Error != "" {
		s.render(w, "fleet-edit", form)
		return
	}
	http.Redirect(w, r, form.BackURL, http.StatusSeeOther)
}

func (s *Server) fleetEditError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, repositories.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	s.fail(w, "карточка парка", err)
}
