-- +goose Up
-- Учётные записи сотрудников (решение №18): супер/менеджер/оператор/водитель.
-- Пассажир — принципиально НЕ аккаунт, поэтому его роли здесь нет.
-- Саморегистрации нет: аккаунты заводит админ; в БД только хэш пароля.

CREATE TABLE users (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    login         text        NOT NULL UNIQUE,
    password_hash text        NOT NULL,                       -- bcrypt, не ПД в привычном смысле, но и не в логи
    role          text        NOT NULL
                  CHECK (role IN ('super', 'manager', 'operator', 'driver')),
    name          text        NOT NULL DEFAULT '',
    active        boolean     NOT NULL DEFAULT true,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE users;
