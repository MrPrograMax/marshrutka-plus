-- +goose Up
-- Пока подача открыта, вместимость берётся из машины. При закрытии фиксируется
-- для истории: изменение парка не переписывает загрузку завершённых поездок.
ALTER TABLE dispatches ADD COLUMN closed_capacity integer CHECK (closed_capacity > 0);
UPDATE dispatches d SET closed_capacity=v.capacity FROM vehicles v
WHERE v.id=d.vehicle_id AND d.status IN ('completed','cancelled');

-- +goose Down
ALTER TABLE dispatches DROP COLUMN closed_capacity;
