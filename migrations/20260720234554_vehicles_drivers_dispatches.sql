-- +goose Up
-- Машины, водители и подачи (dispatches): один прилёт обслуживают несколько машин.
-- Заявки распределяются по подачам; составной FK гарантирует, что подача — того же рейса.

CREATE TABLE vehicles (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    plate      text        NOT NULL UNIQUE,               -- гос-номер
    name       text        NOT NULL DEFAULT '',           -- марка/модель, напр. «Ford Transit»
    capacity   int         NOT NULL CHECK (capacity > 0), -- вместимость, мест
    active     boolean     NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE drivers (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name       text        NOT NULL,
    phone      text        NOT NULL,                       -- служебный телефон (ПД)
    active     boolean     NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE dispatches (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    flight_id     bigint      NOT NULL REFERENCES flights (id),
    vehicle_id    bigint      NOT NULL REFERENCES vehicles (id),
    driver_id     bigint      NOT NULL REFERENCES drivers (id),
    status        text        NOT NULL DEFAULT 'planned'
                  CHECK (status IN ('planned', 'dispatched', 'completed', 'cancelled')),
    dispatched_at timestamptz,                             -- машина подъехала → запуск каскада «подана»
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    UNIQUE (flight_id, vehicle_id),                        -- машина назначается на рейс один раз
    UNIQUE (id, flight_id)                                 -- цель составного FK из bookings
);

CREATE INDEX idx_dispatches_flight_id ON dispatches (flight_id);

ALTER TABLE bookings
    ADD COLUMN dispatch_id bigint,
    ADD COLUMN boarded_at  timestamptz,                    -- «посадил» (водитель): флаг, не статус (решение №19)
    ADD CONSTRAINT bookings_dispatch_fk
        FOREIGN KEY (dispatch_id, flight_id)
        REFERENCES dispatches (id, flight_id)
        ON DELETE SET NULL (dispatch_id);

CREATE INDEX idx_bookings_dispatch_id ON bookings (dispatch_id);

-- +goose Down
ALTER TABLE bookings
    DROP CONSTRAINT bookings_dispatch_fk,
    DROP COLUMN boarded_at,
    DROP COLUMN dispatch_id;
DROP TABLE dispatches;
DROP TABLE drivers;
DROP TABLE vehicles;
