#!/usr/bin/env bash
# Отдельный локальный экземпляр: HTTP 127.0.0.1:8080, PostgreSQL 127.0.0.1:55432.
set -euo pipefail
umask 077

root=$(cd "$(dirname "$0")/.." && pwd)
state="$root/.local"
cd "$root"

if [[ -z "${PG_BIN:-}" ]]; then
    if command -v brew >/dev/null 2>&1; then
        PG_BIN="$(brew --prefix)/opt/postgresql@16/bin"
    else
        PG_BIN=$(dirname "$(command -v pg_ctl || true)")
    fi
fi
if [[ ! -x "$PG_BIN/postgres" ]] || [[ "$("$PG_BIN/postgres" --version)" != *" 16."* ]]; then
    echo 'Нужен PostgreSQL 16. На macOS: brew install postgresql@16; либо задай PG_BIN.' >&2
    exit 1
fi
export PATH="$PG_BIN:$PATH"

app_running() {
    [[ -f "$state/app.pid" ]] || return 1
    app_pid=$(cat "$state/app.pid")
    [[ "$app_pid" =~ ^[0-9]+$ ]] || return 1
    kill -0 "$app_pid" 2>/dev/null || return 1
    [[ "$(ps -p "$app_pid" -o args=)" == "$state/bin/app" ]]
}

db_running() {
    [[ -f "$state/pgdata/PG_VERSION" ]] && pg_ctl -D "$state/pgdata" status >/dev/null 2>&1
}

case "${1:-}" in
    up)
        command -v go >/dev/null || { echo 'Установи Go версии из go.mod.' >&2; exit 1; }
        command -v curl >/dev/null || { echo 'Нужен curl.' >&2; exit 1; }
        command -v python3 >/dev/null || { echo 'Нужен Python 3 для фонового запуска.' >&2; exit 1; }
        mkdir -p "$state/bin"
        chmod 700 "$state"
        if [[ ! -f "$state/db-password" ]]; then
            if [[ -f "$state/pgdata/PG_VERSION" ]]; then
                echo 'Потерян .local/db-password; существующая база оставлена без изменений.' >&2
                exit 1
            fi
            openssl rand -hex 24 > "$state/db-password"
        fi
        # Пароль остаётся локальным; не печатаем DSN и не передаём его аргументом CLI.
        export PGPASSWORD
        PGPASSWORD=$(cat "$state/db-password")
        export PGHOST=127.0.0.1 PGPORT=55432 PGUSER=marshrutka
        export DATABASE_URL="postgres://marshrutka:$PGPASSWORD@127.0.0.1:55432/marshrutka?sslmode=disable"

        if [[ ! -x "$state/bin/goose" ]]; then
            GOBIN="$state/bin" go install github.com/pressly/goose/v3/cmd/goose@v3.27.2
        fi
        if [[ ! -f "$state/pgdata/PG_VERSION" ]]; then
            initdb -D "$state/pgdata" -U marshrutka --encoding=UTF8 --locale=C \
                --auth=scram-sha-256 --pwfile="$state/db-password"
            # TCP только loopback; общий Unix-сокет не создаём.
            cat >> "$state/pgdata/postgresql.conf" <<'CONFIG'
listen_addresses = '127.0.0.1'
port = 55432
unix_socket_directories = ''
CONFIG
        fi
        if ! db_running; then
            pg_ctl -D "$state/pgdata" -l "$state/postgres.log" -w start
        fi
        if [[ "$(psql -X -d postgres -Atc "SELECT 1 FROM pg_database WHERE datname='marshrutka'")" != 1 ]]; then
            createdb marshrutka
        fi
        GOOSE_DRIVER=postgres GOOSE_DBSTRING="$DATABASE_URL" "$state/bin/goose" -dir migrations up
        if [[ "$(psql -X -d marshrutka -Atc "SELECT 1 FROM users WHERE login='admin'")" != 1 ]]; then
            ADDUSER_PASSWORD=admin12345 go run ./cmd/adduser -login=admin -role=super -name=Админ
        fi
        if ! app_running; then
            go build -trimpath -o "$state/bin/app" ./cmd
            # Явно локальные настройки; .env предназначен для Docker Compose.
            export APP_ADDR=127.0.0.1:8080 APP_SECURE_COOKIES=false
            export APP_NOTIFY_DEMO=false LOG_LEVEL=info
            export BOARD_URL="${BOARD_URL-https://www.airport-norilsk.ru/local/components/airport/info/templates/.default/ajax.php}"
            # Отдельная сессия сохраняет процесс после закрытия запускающего терминала.
            python3 - "$state" <<'PY'
import pathlib
import subprocess
import sys

state = pathlib.Path(sys.argv[1])
with (state / "app.log").open("ab") as log:
    process = subprocess.Popen(
        [str(state / "bin/app")], stdin=subprocess.DEVNULL,
        stdout=log, stderr=log, start_new_session=True,
    )
(state / "app.pid").write_text(str(process.pid) + "\n")
PY
        fi
        for ((attempt=0; attempt<30; attempt++)); do
            if app_running && curl --fail --silent --max-time 2 http://127.0.0.1:8080/healthz >/dev/null; then
                echo 'Панель: http://127.0.0.1:8080 — admin / admin12345 (локальная dev-учётка).'
                echo 'Остановить: make local-down. Данные сохраняются в .local/pgdata.'
                exit 0
            fi
            if ! app_running; then
                echo 'Приложение не запустилось; проверь .local/app.log (возможно, порт 8080 занят).' >&2
                exit 1
            fi
            sleep 1
        done
        echo 'Приложение не стало готово за 30 секунд. Логи: .local/app.log и .local/postgres.log.' >&2
        exit 1
        ;;
    down)
        if app_running; then
            kill -TERM "$app_pid"
            for ((attempt=0; attempt<30; attempt++)); do
                if ! app_running; then break; fi
                sleep 1
            done
            if app_running; then
                echo 'Приложение ещё завершает работу; БД оставлена запущенной.' >&2
                exit 1
            fi
        fi
        rm -f "$state/app.pid"
        if db_running; then pg_ctl -D "$state/pgdata" -m fast -w stop; fi
        echo 'Остановлено. Данные сохранены.'
        ;;
    status)
        if app_running; then echo 'Приложение: запущено'; else echo 'Приложение: остановлено'; fi
        if db_running; then echo 'PostgreSQL: запущен'; else echo 'PostgreSQL: остановлен'; fi
        if app_running && curl --fail --silent --max-time 3 http://127.0.0.1:8080/healthz >/dev/null; then
            echo 'Готово: http://127.0.0.1:8080'
        else
            echo 'Панель недоступна.'
            exit 1
        fi
        ;;
    *)
        echo 'Использование: bash scripts/local.sh {up|down|status}' >&2
        exit 1
        ;;
esac
