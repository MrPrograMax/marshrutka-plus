-- +goose Up
-- Один приём заявки на форму, даже при повторной отправке после сетевого сбоя.
ALTER TABLE bookings ADD COLUMN request_key text UNIQUE;

-- +goose Down
ALTER TABLE bookings DROP COLUMN request_key;
