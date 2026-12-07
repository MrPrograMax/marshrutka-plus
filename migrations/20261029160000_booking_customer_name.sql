-- +goose Up
-- Старые заявки сохраняются без имени; для новых обязательность проверяет форма.
ALTER TABLE bookings ADD COLUMN customer_name text NOT NULL DEFAULT ''
    CHECK (char_length(customer_name) <= 200);

-- +goose Down
ALTER TABLE bookings DROP COLUMN customer_name;
