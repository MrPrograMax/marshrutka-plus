#!/usr/bin/env bash
set -euo pipefail
umask 077

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$repo_root"
test_state=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/marshrutka-vps-runtime.XXXXXX")
test_project="marshrutka-ci-$(date +%s)-${RANDOM}"
test_sha=$(git rev-parse HEAD)
test_image="marshrutka-vps-ci:${test_project}"
test_env="$test_state/pilot.env"
compose_file="$repo_root/deploy/pilot/compose.yaml"
compose=(docker compose --project-name "$test_project" --env-file "$test_env" -f "$compose_file")

cleanup() {
    result=$?
    trap - EXIT
    if [ "$result" -ne 0 ]; then
        # Container state is sufficient here; raw logs/config may contain secrets.
        "${compose[@]}" ps --format json || true
    fi
    "${compose[@]}" --profile tools down --volumes --remove-orphans >/dev/null 2>&1 || true
    rm -rf "$test_state"
    exit "$result"
}
trap cleanup EXIT

python3 - "$test_env" "$test_sha" "$test_image" <<'PY'
from pathlib import Path
import secrets, sys

values = {
    "DOMAIN": "pilot.invalid",
    "ACME_EMAIL": "ci@example.invalid",
    "RELEASE_SHA": sys.argv[2],
    "APP_IMAGE": sys.argv[3],
    "POSTGRES_PASSWORD": secrets.token_hex(24),
    "OWNER_DB_PASSWORD": secrets.token_hex(24),
    "APP_DB_PASSWORD": secrets.token_hex(24),
    "ADDUSER_PASSWORD": secrets.token_hex(24),
    "BOARD_URL": "",
    "LOG_LEVEL": "info",
}
path = Path(sys.argv[1])
path.write_text("".join(f"{key}={value}\n" for key, value in values.items()))
path.chmod(0o600)
PY

"${compose[@]}" config --quiet
python3 - "$test_env" "$compose_file" "$test_project" <<'PY'
import json, subprocess, sys

command = ["docker", "compose", "--project-name", sys.argv[3], "--env-file", sys.argv[1], "-f", sys.argv[2]]
config = json.loads(subprocess.check_output(command + ["--profile", "tools", "config", "--format", "json"], text=True))
services = config["services"]
for name in ("app", "db", "migrate", "adduser"):
    if services[name].get("ports"):
        raise SystemExit(f"{name} must not publish host ports")
app = services["app"]
if app["environment"]["APP_SECURE_COOKIES"] != "true" or app["environment"]["APP_NOTIFY_DEMO"] != "false":
    raise SystemExit("secure cookies and disabled notifications are required")
if app["deploy"]["replicas"] != 1:
    raise SystemExit("the pilot requires one application replica")
for name in ("app", "caddy"):
    if services[name].get("restart") != "on-failure":
        raise SystemExit(f"{name} must wait for systemd gates after Docker daemon restart")
ports = {(str(port["published"]), int(port["target"])) for port in services["caddy"]["ports"]}
if ports != {("80", 80), ("443", 443)}:
    raise SystemExit("only Caddy HTTP/HTTPS ports may be published")
print("Compose topology, one replica, boot restart gates and secure runtime configuration: passed")
PY

# No application or database starts before this build completes.
"${compose[@]}" build app
revision=$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$test_image")
test "$revision" = "$test_sha"

"${compose[@]}" up -d --no-build --pull missing --wait --wait-timeout 120 db
"${compose[@]}" --profile tools run --rm migrate
"${compose[@]}" --profile tools run --rm adduser -login=ci-admin -role=super '-name=[test] CI administrator'

PYTHONDONTWRITEBYTECODE=1 python3 - "$test_env" "$compose_file" "$test_project" <<'PY'
from pathlib import Path
import importlib.util, os, subprocess, sys

values = dict(line.split("=", 1) for line in Path(sys.argv[1]).read_text().splitlines())
command = ["docker", "compose", "--project-name", sys.argv[3], "--env-file", sys.argv[1], "-f", sys.argv[2]]

def query(sql, role="marshrutka_owner", denied=False):
    env = os.environ.copy()
    env["PGPASSWORD"] = values["APP_DB_PASSWORD" if role == "marshrutka_app" else "OWNER_DB_PASSWORD"]
    args = command + ["exec", "-T", "-e", "PGPASSWORD", "-e", "PGHOST=127.0.0.1", "-e", "PGDATABASE=marshrutka", "-e", "PGUSER=" + role,
                      "db", "psql", "-XAt", "-v", "ON_ERROR_STOP=1"]
    result = subprocess.run(args, input="\\set VERBOSITY sqlstate\n" + sql, text=True, capture_output=True, env=env)
    if denied:
        if result.returncode == 0 or "42501" not in result.stderr:
            raise SystemExit("App DDL must fail specifically with insufficient_privilege")
    elif result.returncode:
        raise SystemExit("Database verification failed; output withheld to protect credentials")
    return result.stdout.strip()

if query("SELECT (current_setting('server_version_num')::int BETWEEN 160000 AND 169999)::int;") != "1":
    raise SystemExit("Expected PostgreSQL 16")
if query("SELECT (NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole)::int FROM pg_roles WHERE rolname='marshrutka_app';") != "1":
    raise SystemExit("Runtime role has excessive cluster privileges")
if query("SELECT (NOT rolsuper AND rolcreatedb AND NOT rolcreaterole)::int FROM pg_roles WHERE rolname='marshrutka_owner';") != "1":
    raise SystemExit("Migration/restore role privileges differ from the contract")
if query("SELECT count(*) FROM users WHERE login='admin';") != "0":
    raise SystemExit("The development administrator must not be seeded")
if query("SELECT count(*) FROM users WHERE login='ci-admin' AND role='super' AND active;") != "1":
    raise SystemExit("One-off administrator creation failed")

query("CREATE TABLE public.runtime_permission_probe (id bigserial PRIMARY KEY, value text);")
if query("INSERT INTO runtime_permission_probe(value) VALUES ('probe'); SELECT value FROM runtime_permission_probe;", role="marshrutka_app").splitlines()[-1] != "probe":
    raise SystemExit("Default table/sequence grants did not apply")
for statement in ("CREATE TABLE public.forbidden_probe (id int);", "CREATE SCHEMA forbidden_probe;", "CREATE DATABASE forbidden_probe;", "CREATE ROLE forbidden_probe;"):
    query(statement, role="marshrutka_app", denied=True)
query("DROP TABLE public.runtime_permission_probe;")

checks = query(Path("scripts/pilot-check.sql").read_text()).splitlines()
if len(checks) != 6 or any(line.rsplit("|", 1)[-1] != "0" for line in checks):
    raise SystemExit("Pilot database invariants are not satisfied")

# Goose records history, including repeated down/up events for one version.
# Only event history changes here; the migrated application schema stays intact.
version = query("SELECT min(version_id) FROM goose_db_version WHERE version_id>0;")
if not version.isdigit():
    raise SystemExit("No applied migration is available for the history regression")
query(f"INSERT INTO goose_db_version(version_id,is_applied) VALUES ({version},false),({version},true);")
specification = importlib.util.spec_from_file_location("ci_vps_control", Path("deploy/pilot/control.py"))
control = importlib.util.module_from_spec(specification)
specification.loader.exec_module(control)
controller = control.Control.__new__(control.Control)
controller.release = Path.cwd()
controller.config = {"RELEASE_SHA": values["RELEASE_SHA"]}
controller.sql = query
checked = controller.check_database()
if len(checked) != 6 or any(checked.values()):
    raise SystemExit("Control must accept a canonically applied schema with down/up event history")
print("Real PostgreSQL initialization, migrations, administrator, runtime grants and denied DDL: passed")
print("Six pilot database invariants: passed")
print("Real PostgreSQL canonical Goose down/up history and Control.check_database: passed")
PY

"${compose[@]}" up -d --no-build --pull never --wait --wait-timeout 120 app
"${compose[@]}" exec -T app wget -q -O /dev/null http://127.0.0.1:8080/healthz
"${compose[@]}" exec -T app sh -c 'wget -q -O - http://127.0.0.1:8080/login | grep -q "Вход в диспетчерскую"'
"${compose[@]}" run --rm --no-deps --entrypoint caddy caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile
echo "Application readiness/login page and offline Caddy configuration validation: passed"
PYTHONDONTWRITEBYTECODE=1 python3 scripts/test-vps-backup-runtime.py \
    --state "$test_state" --env-file "$test_env" --project-name "$test_project" \
    --image "$test_image" --release "$repo_root"
echo "Public DNS/TLS issuance and independent offsite restore were not exercised by this isolated check."
