package web

import (
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"time"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

type auditChange struct{ Field, Before, After string }
type auditRow struct {
	Title, Actor, Time string
	Changes            []auditChange
}
type auditData struct {
	page
	Rows             []auditRow
	BackURL, NextURL string
}

func auditValue(entity, key string, value any) string {
	if value == nil {
		return "—"
	}
	if key == "active" {
		if value == true {
			return "Активен"
		}
		if entity == "users" {
			return "Отключён"
		}
		return "В архиве"
	}
	if text, ok := value.(string); ok {
		if text == "" {
			return "—"
		}
		if parsed, err := time.Parse(time.RFC3339Nano, text); err == nil {
			return parsed.In(krat).Format("02.01.2006 15:04")
		}
		if key == "role" {
			return roleRu(models.Role(text))
		}
		if key == "region" {
			return regionRu(models.Region(text))
		}
		if key == "status" {
			switch entity {
			case "bookings":
				return bookingStatusRu(models.BookingStatus(text))
			case "dispatches":
				return dispatchStatusRu(models.DispatchStatus(text))
			case "flights":
				return flightStatusRu(models.FlightStatus(text))
			}
		}
		return text
	}
	return fmt.Sprint(value)
}

func (s *Server) auditHistory(entity string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, e1 := strconv.ParseInt(r.PathValue("id"), 10, 64)
		before := int64(0)
		var e2 error
		if raw := r.URL.Query().Get("before"); raw != "" {
			before, e2 = strconv.ParseInt(raw, 10, 64)
		}
		if e1 != nil || id < 1 || e2 != nil || before < 0 {
			http.NotFound(w, r)
			return
		}
		data := auditData{page: s.page(r, "История изменений", "board"), BackURL: "/flights/" + strconv.FormatInt(id, 10)}
		if entity != "flights" {
			data.BackURL = "/" + entity + "/" + strconv.FormatInt(id, 10) + "/edit"
		}
		if entity == "users" {
			data.BackURL = "/users"
			data.Nav = "users"
		}
		if s.d.Audit == nil {
			http.NotFound(w, r)
			return
		}
		events, err := s.d.Audit.List(r.Context(), entity, id, before)
		if err != nil {
			s.fail(w, "история изменений", err)
			return
		}
		if len(events) > 50 {
			events = events[:50]
			data.NextURL = r.URL.Path + "?before=" + strconv.FormatInt(events[49].ID, 10)
		}
		for _, e := range events {
			name := map[string]string{"bookings": "Заявка", "dispatches": "Подача", "vehicles": "Машина", "drivers": "Водитель", "flights": "Авиарейс", "users": "Сотрудник"}[e.Entity]
			action := map[string]string{"INSERT": "создана запись", "UPDATE": "изменена запись", "DELETE": "удалена запись", "PASSWORD_RESET": "сменён пароль; прежние сессии отозваны"}[e.Operation]
			row := auditRow{Title: fmt.Sprintf("%s №%d · %s", name, e.EntityID, action), Actor: e.Actor, Time: e.CreatedAt.In(krat).Format("02.01.2006 15:04:05")}
			for _, f := range []struct{ key, title string }{
				{"status", "Статус"}, {"dispatch_id", "Подача №"}, {"vehicle_id", "Машина №"}, {"driver_id", "Водитель №"},
				{"scheduled_at", "Расписание"}, {"estimated_at", "Ожидаемое время"}, {"arrived_at", "Факт посадки"}, {"dispatched_at", "Машина прибыла"}, {"starts_at", "Начало поездки"}, {"ends_at", "Конец поездки"},
				{"customer_name", "Заказчик"}, {"phone", "Телефон"}, {"dropoff_address", "Адрес"}, {"seats", "Мест"}, {"region", "Район"}, {"pickup_at", "Время забора"}, {"route_position", "Порядок остановки"},
				{"login", "Логин"}, {"role", "Роль"}, {"plate", "Госномер"}, {"name", "Имя / марка"}, {"capacity", "Вместимость"}, {"default_driver_id", "Водитель для автоподбора №"}, {"active", "Доступность"},
			} {
				if !reflect.DeepEqual(e.Before[f.key], e.After[f.key]) {
					row.Changes = append(row.Changes, auditChange{f.title, auditValue(e.Entity, f.key, e.Before[f.key]), auditValue(e.Entity, f.key, e.After[f.key])})
				}
			}
			data.Rows = append(data.Rows, row)
		}
		s.render(w, "audit", data)
	}
}
