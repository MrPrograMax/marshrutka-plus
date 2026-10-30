package web

import (
	"strconv"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

type helpText struct {
	ID, Label, Text string
}

// Available исключает завершённые и отменённые подачи из выбора машины.
func (d dispatchOption) Available() bool {
	return d.Status == models.DispatchPlanned || d.Status == models.DispatchDispatched
}

// HasAvailable сообщает, есть ли машина, на которую можно распределить заявку.
func (b bookingRow) HasAvailable() bool {
	for _, d := range b.Dispatches {
		if d.Available() {
			return true
		}
	}
	return false
}

// Assignment сохраняет видимость назначенной машины и после завершения подачи.
func (b bookingRow) Assignment() string {
	if b.B.DispatchID != nil {
		for _, d := range b.Dispatches {
			if d.ID == *b.B.DispatchID {
				return d.Label
			}
		}
		return "Назначение №" + strconv.FormatInt(*b.B.DispatchID, 10)
	}
	return "Не назначена"
}

func bookingAction(s models.BookingStatus) string {
	switch s {
	case models.StatusConfirmed:
		return "Подтвердить"
	case models.StatusCompleted:
		return "Завершить поездку"
	case models.StatusRejectedNoSeat:
		return "Отказать: нет мест"
	case models.StatusNoShow:
		return "Не явился"
	}
	return bookingStatusRu(s)
}

func bookingHelp(s models.BookingStatus) string {
	switch s {
	case models.StatusNew:
		return "Заявка принята, место ещё не подтверждено. Проверьте наличие мест и подтвердите заявку либо отметьте отказ."
	case models.StatusConfirmed:
		return "Место подтверждено пассажиру. После поездки отметьте выполнение, а если пассажир не пришёл — неявку."
	case models.StatusCompleted:
		return "Поездка выполнена. Заявка закрыта."
	case models.StatusRejectedNoSeat:
		return "Пассажиру отказано из-за отсутствия мест. Отказ учтён в сводке; заявка закрыта."
	case models.StatusNoShow:
		return "Пассажир не пришёл на подтверждённую поездку. Заявка закрыта."
	}
	return ""
}

func dispatchAction(s models.DispatchStatus) string {
	switch s {
	case models.DispatchDispatched:
		return "Машина прибыла"
	case models.DispatchCompleted:
		return "Завершить подачу"
	case models.DispatchCancelled:
		return "Отменить подачу"
	}
	return dispatchStatusRu(s)
}
