-- +goose Up
ALTER TABLE flights ADD COLUMN direction text NOT NULL DEFAULT 'arrival'
    CHECK (direction IN ('arrival','departure'));
ALTER TABLE flights DROP CONSTRAINT flights_airline_number_flight_date_key;
ALTER TABLE flights ADD CONSTRAINT flights_identity UNIQUE (airline, number, flight_date, direction);
ALTER TABLE bookings ADD COLUMN pickup_at timestamptz;
ALTER TABLE bookings ADD COLUMN route_position integer NOT NULL DEFAULT 0 CHECK (route_position >= 0);
ALTER TABLE vehicles ADD COLUMN default_driver_id bigint REFERENCES drivers(id);
ALTER TABLE dispatches ADD COLUMN starts_at timestamptz;
ALTER TABLE dispatches ADD COLUMN ends_at timestamptz;
ALTER TABLE dispatches ADD COLUMN auto_region text CHECK (auto_region IN ('center','talnakh','kayerkan'));
ALTER TABLE dispatches ADD CONSTRAINT dispatch_window CHECK (
    (starts_at IS NULL AND ends_at IS NULL) OR
    (starts_at IS NOT NULL AND ends_at IS NOT NULL AND ends_at > starts_at));
CREATE INDEX dispatches_driver_idx ON dispatches(driver_id);

-- +goose Down
-- Не удаляем вылеты: если идентичности совпадут, откат остановится и сохранит данные.
ALTER TABLE flights DROP CONSTRAINT flights_identity;
ALTER TABLE flights ADD CONSTRAINT flights_airline_number_flight_date_key UNIQUE (airline,number,flight_date);
ALTER TABLE flights DROP COLUMN direction;
ALTER TABLE bookings DROP COLUMN pickup_at, DROP COLUMN route_position;
ALTER TABLE vehicles DROP COLUMN default_driver_id;
ALTER TABLE dispatches DROP CONSTRAINT dispatch_window;
ALTER TABLE dispatches DROP COLUMN starts_at, DROP COLUMN ends_at, DROP COLUMN auto_region;
DROP INDEX dispatches_driver_idx;
