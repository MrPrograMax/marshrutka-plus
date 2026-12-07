-- +goose Up
CREATE TABLE booking_status_corrections (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    booking_id bigint NOT NULL REFERENCES bookings(id) ON DELETE CASCADE,
    actor_id bigint NOT NULL REFERENCES users(id),
    from_status text NOT NULL,
    to_status text NOT NULL,
    reason text NOT NULL CHECK (char_length(btrim(reason)) BETWEEN 1 AND 500),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_booking_status_corrections_booking ON booking_status_corrections(booking_id, id);

-- +goose Down
DROP TABLE booking_status_corrections;
