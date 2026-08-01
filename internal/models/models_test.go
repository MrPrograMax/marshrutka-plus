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

// Переходы статусов подачи: запланирована → подана → завершена | отменена.
func TestDispatchStatusTransitions(t *testing.T) {
	allowed := []struct{ from, to DispatchStatus }{
		{DispatchPlanned, DispatchDispatched},
		{DispatchPlanned, DispatchCancelled},
		{DispatchDispatched, DispatchCompleted},
		{DispatchDispatched, DispatchCancelled},
	}
	for _, c := range allowed {
		if !c.from.CanTransitionTo(c.to) {
			t.Errorf("переход %s → %s должен быть разрешён", c.from, c.to)
		}
	}

	rejected := []struct{ from, to DispatchStatus }{
		{DispatchPlanned, DispatchCompleted},    // завершить, минуя подачу, нельзя
		{DispatchDispatched, DispatchPlanned},   // назад нельзя
		{DispatchCompleted, DispatchDispatched}, // терминальный
		{DispatchCancelled, DispatchPlanned},    // терминальный
	}
	for _, c := range rejected {
		if c.from.CanTransitionTo(c.to) {
			t.Errorf("переход %s → %s должен быть запрещён", c.from, c.to)
		}
	}
}

// Переходы доставки уведомления: pending → sent → delivered | failed;
// повтор/эскалация возвращают в pending; delivered/failed — терминальные.
func TestNotificationStatusTransitions(t *testing.T) {
	allowed := []struct{ from, to NotificationStatus }{
		{NotifyPending, NotifySent},
		{NotifyPending, NotifyDelivered},
		{NotifyPending, NotifyFailed},
		{NotifySent, NotifyDelivered},
		{NotifySent, NotifyFailed},
		{NotifySent, NotifyPending}, // назначен повтор
	}
	for _, c := range allowed {
		if !c.from.CanTransitionTo(c.to) {
			t.Errorf("переход %s → %s должен быть разрешён", c.from, c.to)
		}
	}

	rejected := []struct{ from, to NotificationStatus }{
		{NotifyDelivered, NotifyPending}, // терминальный
		{NotifyDelivered, NotifySent},    // терминальный
		{NotifyFailed, NotifyPending},    // терминальный
		{NotifyPending, NotifyPending},   // не переход
	}
	for _, c := range rejected {
		if c.from.CanTransitionTo(c.to) {
			t.Errorf("переход %s → %s должен быть запрещён", c.from, c.to)
		}
	}
}
