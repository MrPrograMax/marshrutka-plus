-- +goose Up
-- Отпечаток отправленной формы не зависит от последующих правок заявки и рейса.
CREATE TABLE booking_requests (
    request_key text PRIMARY KEY,
    request_hash text NOT NULL,
    booking_id bigint NOT NULL REFERENCES bookings(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE booking_requests;
