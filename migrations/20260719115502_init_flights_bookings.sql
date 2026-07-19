-- +goose Up
-- Рейсы и заявки — ядро диспетчерской (веха 1).
-- Перечисления как TEXT+CHECK, ключи bigint IDENTITY, время timestamptz (решение №15).

CREATE TABLE flights (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    yandex_uid   text,                              -- thread.uid (Яндекс) для ре-синка; не ключ, nullable
    airline      text        NOT NULL,              -- нормализованный код перевозчика (IATA)
    number       text        NOT NULL,              -- номер рейса
    flight_date  date        NOT NULL,              -- плановая дата прилёта (неизменная идентичность)
    scheduled_at timestamptz NOT NULL,              -- план прилёта (Яндекс)
    estimated_at timestamptz,                        -- плывущий ETA (табло); nullable
    arrived_at   timestamptz,                        -- факт посадки (табло/оператор); nullable
    status       text        NOT NULL DEFAULT 'scheduled'
                 CHECK (status IN ('scheduled', 'delayed', 'landed', 'cancelled')),
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (airline, number, flight_date)
);

CREATE TABLE bookings (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    flight_id       bigint      NOT NULL REFERENCES flights (id),  -- рейс всегда существует (решение №16/№17)
    seats           int         NOT NULL CHECK (seats > 0),
    phone           text        NOT NULL,           -- ПД: только в БД, не в логи
    dropoff_address text        NOT NULL,           -- ПД: только в БД, не в логи
    region          text        NOT NULL CHECK (region  IN ('center', 'talnakh', 'kayerkan')),
    channel         text        NOT NULL CHECK (channel IN ('miniapp', 'phone')),
    status          text        NOT NULL DEFAULT 'new'
                    CHECK (status IN ('new', 'confirmed', 'completed', 'rejected_no_seats', 'no_show')),
    accepted_by     text,                           -- кто принял; users отложены (решение №16)
    created_at      timestamptz NOT NULL DEFAULT now(),  -- момент спроса
    updated_at      timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX idx_bookings_flight_id  ON bookings (flight_id);
CREATE INDEX idx_bookings_status     ON bookings (status);
CREATE INDEX idx_bookings_created_at ON bookings (created_at);

-- +goose Down
DROP TABLE bookings;
DROP TABLE flights;
