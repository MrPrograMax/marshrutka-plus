-- +goose Up
CREATE TABLE audit_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_type text NOT NULL,
    entity_id bigint NOT NULL,
    flight_id bigint,
    actor_id bigint REFERENCES users(id),
    operation text NOT NULL,
    before_data jsonb,
    after_data jsonb,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX audit_entity_idx ON audit_events(entity_type,entity_id,id DESC);
CREATE INDEX audit_flight_idx ON audit_events(flight_id,id DESC);

-- Снимки хранятся только в БД. Изменение одной версии без изменения данных не засоряет журнал.
-- +goose StatementBegin
CREATE FUNCTION record_audit_event() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    before_row jsonb;
    after_row jsonb;
    record_row jsonb;
    flight bigint;
BEGIN
    IF TG_OP <> 'INSERT' THEN before_row := to_jsonb(OLD) - 'updated_at' - 'request_key'; END IF;
    IF TG_OP <> 'DELETE' THEN after_row := to_jsonb(NEW) - 'updated_at' - 'request_key'; END IF;
    IF before_row IS NOT DISTINCT FROM after_row THEN RETURN NULL; END IF;
    record_row := coalesce(after_row,before_row);
    IF TG_TABLE_NAME = 'flights' THEN flight := (record_row->>'id')::bigint;
    ELSE flight := (record_row->>'flight_id')::bigint; END IF;
    INSERT INTO audit_events(entity_type,entity_id,flight_id,actor_id,operation,before_data,after_data)
    VALUES(TG_TABLE_NAME,(record_row->>'id')::bigint,flight,
        nullif(current_setting('app.actor_id',true),'')::bigint,TG_OP,before_row,after_row);
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER bookings_audit AFTER INSERT OR UPDATE OR DELETE ON bookings FOR EACH ROW EXECUTE FUNCTION record_audit_event();
CREATE TRIGGER dispatches_audit AFTER INSERT OR UPDATE OR DELETE ON dispatches FOR EACH ROW EXECUTE FUNCTION record_audit_event();
CREATE TRIGGER flights_audit AFTER INSERT OR UPDATE OR DELETE ON flights FOR EACH ROW EXECUTE FUNCTION record_audit_event();
CREATE TRIGGER vehicles_audit AFTER INSERT OR UPDATE OR DELETE ON vehicles FOR EACH ROW EXECUTE FUNCTION record_audit_event();
CREATE TRIGGER drivers_audit AFTER INSERT OR UPDATE OR DELETE ON drivers FOR EACH ROW EXECUTE FUNCTION record_audit_event();

-- Исправляем прежние отмены, сохраняя назначение в журнале. Завершённые заявки остаются в подаче.
UPDATE bookings b SET dispatch_id=NULL,route_position=0,
    updated_at=greatest(clock_timestamp(),b.updated_at+interval '1 microsecond')
FROM dispatches d WHERE b.dispatch_id=d.id AND d.status='cancelled' AND b.status IN ('new','confirmed');

ALTER TABLE dispatches DROP CONSTRAINT dispatches_flight_id_vehicle_id_key;
CREATE UNIQUE INDEX dispatches_open_vehicle_flight ON dispatches(flight_id,vehicle_id) WHERE status IN ('planned','dispatched');
-- Плановые окна не заменяют фактическую занятость машины и водителя.
CREATE UNIQUE INDEX dispatches_running_vehicle ON dispatches(vehicle_id) WHERE status='dispatched';
CREATE UNIQUE INDEX dispatches_running_driver ON dispatches(driver_id) WHERE status='dispatched';

-- +goose Down
-- Если машина уже использована повторно, откат остановится без потери истории.
ALTER TABLE dispatches ADD CONSTRAINT dispatches_flight_id_vehicle_id_key UNIQUE(flight_id,vehicle_id);
DROP INDEX dispatches_open_vehicle_flight;
DROP INDEX dispatches_running_vehicle;
DROP INDEX dispatches_running_driver;
DROP TRIGGER bookings_audit ON bookings;
DROP TRIGGER dispatches_audit ON dispatches;
DROP TRIGGER flights_audit ON flights;
DROP TRIGGER vehicles_audit ON vehicles;
DROP TRIGGER drivers_audit ON drivers;
DROP FUNCTION record_audit_event();
DROP TABLE audit_events;
