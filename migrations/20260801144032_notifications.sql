-- +goose Up
-- Уведомления «подана»: одна запись на бронь в рамках подачи (решение №19).
-- Каскад по каналам (чат бота → робозвонок → SMS, решение №3) и статус доставки
-- по каждому пассажиру ведёт планировщик — зона построчного ревью.
-- ПД (телефон/адрес) здесь не дублируются: они на брони, отправитель берёт их оттуда.

CREATE TABLE notifications (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    booking_id   bigint      NOT NULL REFERENCES bookings (id),
    dispatch_id  bigint      NOT NULL REFERENCES dispatches (id),
    channel      text        NOT NULL                       -- текущий канал каскада
                 CHECK (channel IN ('bot', 'robocall', 'sms')),
    status       text        NOT NULL DEFAULT 'pending'
                 CHECK (status IN ('pending', 'sent', 'delivered', 'failed')),
    attempts     int         NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    scheduled_at timestamptz NOT NULL,                       -- когда слать / следующая попытка
    delivered_at timestamptz,                                -- факт доставки
    last_error   text        NOT NULL DEFAULT '',            -- диагностика последней осечки (без ПД)
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (booking_id, dispatch_id)                         -- идемпотентность планирования
);

-- Планировщик берёт «созревшие» уведомления: незавершённые и с наступившим временем.
CREATE INDEX idx_notifications_due ON notifications (scheduled_at)
    WHERE status IN ('pending', 'sent');

-- +goose Down
DROP TABLE notifications;
