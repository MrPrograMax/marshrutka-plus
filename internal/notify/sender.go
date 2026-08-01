// Package notify — каскад уведомлений «подана»: чат бота → робозвонок → SMS
// (решение №3), с повторами недозвона и статусом доставки по пассажиру.
// Каналы — за интерфейсом Sender (адаптеры провайдеров); в MVP заглушки,
// реальные ключи у заказчика.
package notify

import (
	"context"
	"log/slog"
)

// Outcome — исход попытки доставки в канал.
type Outcome int

const (
	// Delivered — доставлено: дозвон принят, бот прочитал, SMS ушла.
	Delivered Outcome = iota
	// NoAnswer — недозвон: повторить или эскалировать канал.
	NoAnswer
	// Failed — канал отказал (ошибка провайдера).
	Failed
)

// Message — что доставить пассажиру. Phone — ПД, не логировать.
type Message struct {
	Phone string
	Text  string
}

// Sender — канал доставки уведомления (робозвонок, SMS, бот).
type Sender interface {
	// Send доставляет сообщение и возвращает исход попытки.
	Send(ctx context.Context, m Message) (Outcome, error)
}

// LogSender — заглушка канала: пишет факт отправки без ПД и возвращает заданный
// исход. Реальные адаптеры провайдеров придут по ключам заказчика.
type LogSender struct {
	Channel string  // имя канала для лога
	Result  Outcome // что возвращать (для dev и тестов)
}

// Send логирует попытку (без телефона и текста) и отдаёт заданный исход.
func (s LogSender) Send(_ context.Context, _ Message) (Outcome, error) {
	slog.Info("уведомление (заглушка канала)", "канал", s.Channel, "исход", s.Result)
	return s.Result, nil
}
