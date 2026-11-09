-- +goose Up
-- Учитываем старые номера с крайними пробелами, включая машины в архиве.
-- Если дубли уже есть, миграция остановится: автоматически сливать историю нельзя.
CREATE UNIQUE INDEX vehicles_trimmed_plate_key ON vehicles (btrim(plate));

-- +goose Down
DROP INDEX vehicles_trimmed_plate_key;
