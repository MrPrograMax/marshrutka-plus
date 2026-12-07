package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"github.com/MrPrograMax/marshrutka-plus/internal/repositories"
)

type bookingEditData struct {
	page
	Direction                                                                            models.FlightDirection
	Pickup                                                                               string
	ID                                                                                   int64
	BackURL, CustomerName, Phone, Dropoff, Seats, Region, Status, Version, Reason, Error string
	Corrections                                                                          []models.BookingStatusCorrection
}

func (s *Server) editBooking(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	b, err := s.d.Bookings.Get(r.Context(), id)
	if errors.Is(err, repositories.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, "редактирование заявки", err)
		return
	}
	form := bookingEditData{page: s.page(r, "Редактирование заявки №"+strconv.FormatInt(id, 10), "board"), ID: id, Direction: b.Direction, Pickup: localInput(b.PickupAt),
		BackURL:      "/flights/" + strconv.FormatInt(b.FlightID, 10) + "#booking-" + strconv.FormatInt(id, 10),
		CustomerName: b.CustomerName, Phone: b.Phone, Dropoff: b.DropoffAddr, Seats: strconv.Itoa(b.Seats),
		Region: string(b.Region), Status: string(b.Status), Version: b.UpdatedAt.Format(time.RFC3339Nano)}
	form.Corrections, err = s.d.Bookings.StatusCorrections(r.Context(), id)
	if err != nil {
		s.fail(w, "исправления статуса", err)
		return
	}
	if r.Method == http.MethodGet {
		s.render(w, "booking-edit", form)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	form.CustomerName, form.Phone, form.Dropoff = strings.TrimSpace(r.FormValue("customer_name")), strings.TrimSpace(r.FormValue("phone")), strings.TrimSpace(r.FormValue("dropoff"))
	form.Seats, form.Region, form.Status = r.FormValue("seats"), r.FormValue("region"), r.FormValue("status")
	form.Pickup = r.FormValue("pickup_at")
	pickup, pickupErr := parsePickup(form.Pickup, b.Direction, time.Time{})
	form.Reason, form.Version = strings.TrimSpace(r.FormValue("reason")), r.FormValue("version")
	seats, seatsErr := strconv.Atoi(form.Seats)
	version, versionErr := time.Parse(time.RFC3339Nano, form.Version)
	switch {
	case form.CustomerName == "" || utf8.RuneCountInString(form.CustomerName) > 200:
		form.Error = "Укажите имя или фамилию заказчика (до 200 символов)."
	case form.Phone == "" || form.Dropoff == "":
		form.Error = "Укажите телефон и адрес."
	case pickupErr != nil:
		form.Error = planningError(pickupErr)
	case seatsErr != nil || seats < 1 || seats > 2147483647:
		form.Error = "Укажите положительное целое число мест."
	case form.Region != "center" && form.Region != "talnakh" && form.Region != "kayerkan":
		form.Error = "Выберите район."
	case !models.BookingStatus(form.Status).Valid():
		form.Error = "Выберите статус заявки."
	case models.BookingStatus(form.Status) != b.Status && (form.Reason == "" || utf8.RuneCountInString(form.Reason) > 500):
		form.Error = "Укажите причину исправления статуса (до 500 символов)."
	case versionErr != nil || !version.Equal(b.UpdatedAt):
		form.Error = "Заявка уже изменилась. Откройте её заново и проверьте актуальные данные."
	}
	if form.Error == "" {
		err = s.d.Bookings.Edit(r.Context(), &models.Booking{ID: id, CustomerName: form.CustomerName, Phone: form.Phone, DropoffAddr: form.Dropoff,
			Seats: seats, Region: models.Region(form.Region), Status: models.BookingStatus(form.Status), UpdatedAt: version, PickupAt: pickup}, userFrom(r.Context()).ID, form.Reason)
		switch {
		case errors.Is(err, repositories.ErrPickupTime):
			form.Error = planningError(err)
		case errors.Is(err, repositories.ErrBookingConflict):
			form.Error = "Заявка уже изменилась. Откройте её заново и проверьте актуальные данные."
		case errors.Is(err, repositories.ErrCapacityExceeded), errors.Is(err, repositories.ErrDispatchClosed):
			form.Error = bookingMutationError(err)
		case errors.Is(err, repositories.ErrCorrectionReason):
			form.Error = "Укажите причину исправления статуса (до 500 символов)."
		case errors.Is(err, repositories.ErrNotFound):
			http.NotFound(w, r)
			return
		case err != nil:
			form.Error = "Не удалось сохранить заявку. Попробуйте ещё раз."
		}
	}
	if form.Error != "" {
		s.render(w, "booking-edit", form)
		return
	}
	http.Redirect(w, r, form.BackURL, http.StatusSeeOther)
}

func bookingMutationError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, repositories.ErrCapacityExceeded):
		return "В машине недостаточно свободных мест. Изменения не сохранены. Выберите другую машину или уменьшите число пассажиров."
	case errors.Is(err, repositories.ErrResourceBusy), errors.Is(err, repositories.ErrResourceInactive), errors.Is(err, repositories.ErrInvalidWindow), errors.Is(err, repositories.ErrPickupTime), errors.Is(err, repositories.ErrFlightCancelled):
		return planningError(err)
	case errors.Is(err, repositories.ErrBookingConflict):
		return "Заявка или подача уже изменилась. Изменения не сохранены. Проверьте актуальные данные и повторите действие."
	case errors.Is(err, repositories.ErrDispatchClosed):
		return "Подача уже закрыта. Вернуть заявку в работу на этой машине нельзя."
	default:
		return "Не удалось сохранить изменения. Проверьте статус заявки и доступность подачи."
	}
}
