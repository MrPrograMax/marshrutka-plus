package models

import "testing"

// Переходы статусов — контракт диспетчерской. Тест фиксирует конечный автомат:
// новая → подтверждена → выполнена | отказ «нет мест» | неявка.
func TestBookingStatusTransitions(t *testing.T) {
	allowed := []struct{ from, to BookingStatus }{
		{StatusNew, StatusConfirmed},
		{StatusNew, StatusRejectedNoSeat},
		{StatusConfirmed, StatusCompleted},
		{StatusConfirmed, StatusNoShow},
	}
	for _, c := range allowed {
		if !c.from.CanTransitionTo(c.to) {
			t.Errorf("переход %s → %s должен быть разрешён", c.from, c.to)
		}
	}

	rejected := []struct{ from, to BookingStatus }{
		{StatusNew, StatusCompleted},            // нельзя выполнить, минуя подтверждение
		{StatusNew, StatusNoShow},               // неявка только после подтверждения
		{StatusConfirmed, StatusNew},            // назад нельзя
		{StatusConfirmed, StatusRejectedNoSeat}, // отказ «нет мест» — только у новой
		{StatusCompleted, StatusConfirmed},      // терминальный
		{StatusRejectedNoSeat, StatusConfirmed}, // терминальный
		{StatusNoShow, StatusCompleted},         // терминальный
	}
	for _, c := range rejected {
		if c.from.CanTransitionTo(c.to) {
			t.Errorf("переход %s → %s должен быть запрещён", c.from, c.to)
		}
	}
}
