#!/bin/sh
set -eu

# URI passwords use a restricted alphabet so Compose never changes DSN meaning.
for password in "${POSTGRES_PASSWORD:?}" "${OWNER_DB_PASSWORD:?}" "${APP_DB_PASSWORD:?}"; do
    case "$password" in
        *[!0-9a-f]*) echo "Database passwords must be lowercase hex." >&2; exit 1 ;;
    esac
    if [ "${#password}" -lt 48 ]; then
        echo "Database passwords must contain at least 48 hex characters." >&2
        exit 1
    fi
done
if [ "$POSTGRES_PASSWORD" = "$OWNER_DB_PASSWORD" ] || [ "$POSTGRES_PASSWORD" = "$APP_DB_PASSWORD" ] || [ "$OWNER_DB_PASSWORD" = "$APP_DB_PASSWORD" ]; then
    echo "Use different passwords for bootstrap, owner and application roles." >&2
    exit 1
fi

psql -X --set=ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" <<'SQL'
\getenv owner_password OWNER_DB_PASSWORD
\getenv app_password APP_DB_PASSWORD
CREATE ROLE marshrutka_owner LOGIN NOSUPERUSER CREATEDB NOCREATEROLE NOREPLICATION PASSWORD :'owner_password';
CREATE ROLE marshrutka_app LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION PASSWORD :'app_password';
ALTER DATABASE marshrutka OWNER TO marshrutka_owner;
REVOKE ALL ON DATABASE marshrutka FROM PUBLIC;
GRANT CONNECT ON DATABASE marshrutka TO marshrutka_app;
REVOKE ALL ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO marshrutka_app;
ALTER DEFAULT PRIVILEGES FOR ROLE marshrutka_owner IN SCHEMA public
    GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO marshrutka_app;
ALTER DEFAULT PRIVILEGES FOR ROLE marshrutka_owner IN SCHEMA public
    GRANT USAGE, SELECT ON SEQUENCES TO marshrutka_app;
SQL
