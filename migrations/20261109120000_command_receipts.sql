-- +goose Up
CREATE TABLE command_receipts (
    command_key text PRIMARY KEY,
    request_hash text NOT NULL,
    result jsonb NOT NULL,
    actor_id bigint REFERENCES users(id),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- +goose Down
DROP TABLE command_receipts;
