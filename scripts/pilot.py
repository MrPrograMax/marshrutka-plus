#!/usr/bin/env python3
"""Изолированный локальный пилот: PostgreSQL 16, версии приложения и проверка бэкапов."""

import argparse
import datetime as dt
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request


ROOT = Path(__file__).resolve().parents[1]
GOOSE_VERSION = "v3.27.2"


def stamp():
    return dt.datetime.now(dt.timezone.utc).strftime("%Y%m%dT%H%M%SZ")


def digest(path):
    h = hashlib.sha256()
    with path.open("rb") as stream:
        for block in iter(lambda: stream.read(1024 * 1024), b""):
            h.update(block)
    return h.hexdigest()


def write_json(path, data):
    temporary = path.with_suffix(path.suffix + ".tmp")
    temporary.write_text(json.dumps(data, ensure_ascii=False, indent=2) + "\n")
    temporary.replace(path)


class Pilot:
    def __init__(self, args):
        self.state = Path(args.state).resolve()
        if self.state in (ROOT, ROOT / ".local", ROOT / ".git"):
            raise RuntimeError("Выберите отдельный каталог пилота, не рабочую локалку или репозиторий.")
        marker = self.state / "instance.json"
        if not marker.exists() and args.command != "up":
            raise RuntimeError("Пилот ещё не создан; сначала выполните up.")
        if not marker.exists() and self.state.exists() and any(self.state.iterdir()):
            raise RuntimeError("В выбранном каталоге уже есть другие файлы; оставила его без изменений.")
        self.state.mkdir(parents=True, exist_ok=True, mode=0o700)
        self.state.chmod(0o700)
        self.lock = (self.state / "manage.lock").open("a")
        try:
            fcntl.flock(self.lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise RuntimeError("Другая команда управления пилотом ещё выполняется.") from None
        if not marker.exists():
            write_json(marker, {"format": 1, "db_port": args.db_port, "app_port": args.app_port,
                                "database": "pilot", "current": None, "previous": None})
        self.config = json.loads(marker.read_text())
        if self.config.get("format") != 1:
            raise RuntimeError("Неизвестный формат каталога пилота.")
        self.secrets = {}
        for name in ("owner-password", "app-password", "admin-password"):
            path = self.state / name
            if not path.exists():
                if (self.state / "pgdata" / "PG_VERSION").exists():
                    raise RuntimeError(f"Утрачен файл {name}. Существующая база не изменена.")
                path.write_text(secrets.token_hex(24) + "\n")
            path.chmod(0o600)
            self.secrets[name] = path.read_text().strip()
        pg_bin = args.pg_bin or os.environ.get("PG_BIN")
        if not pg_bin and Path("/opt/homebrew/opt/postgresql@16/bin/postgres").exists():
            pg_bin = "/opt/homebrew/opt/postgresql@16/bin"
        if not pg_bin and shutil.which("pg_ctl"):
            pg_bin = str(Path(shutil.which("pg_ctl")).parent)
        if not pg_bin:
            raise RuntimeError("Нужен PostgreSQL 16: задайте PG_BIN или --pg-bin.")
        self.pg = Path(pg_bin)
        for executable in ("postgres", "pg_dump", "pg_restore"):
            if " 16." not in self.run([str(self.pg / executable), "--version"]):
                raise RuntimeError("Для пилота и бэкапов нужны сервер и клиент PostgreSQL 16.")

    def env(self, database=None, app=False):
        env = os.environ.copy()
        for key in ("PGHOSTADDR", "PGSERVICE", "PGSERVICEFILE", "PGOPTIONS"):
            env.pop(key, None)
        user, password = ("pilot_app", self.secrets["app-password"]) if app else ("pilot_owner", self.secrets["owner-password"])
        database = database or self.config["database"]
        env.update(PGHOST="127.0.0.1", PGPORT=str(self.config["db_port"]), PGUSER=user,
                   PGPASSWORD=password, PGDATABASE=database, PGCONNECT_TIMEOUT="5",
                   PGTZ="UTC", PGDATESTYLE="ISO,YMD",
                   DATABASE_URL=f"postgres://{user}:{password}@127.0.0.1:{self.config['db_port']}/{database}?sslmode=disable")
        return env

    def redact(self, text):
        for value in self.secrets.values():
            text = text.replace(value, "[REDACTED]")
        return text

    def run(self, argv, *, env=None, input=None, timeout=300):
        result = subprocess.run(argv, cwd=ROOT, env=env, input=input, text=True,
                                capture_output=True, timeout=timeout)
        if result.returncode:
            raise RuntimeError(self.redact((result.stderr + result.stdout)[-6000:]))
        return result.stdout

    def sql(self, query, database=None, snapshot=None):
        if snapshot:
            query = f"BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY; SET TRANSACTION SNAPSHOT '{snapshot}';\n{query}\nCOMMIT;"
        return self.run([str(self.pg / "psql"), "-XqAt", "-v", "ON_ERROR_STOP=1"],
                        env=self.env(database), input=query).strip()

    def db_running(self):
        if not (self.state / "pgdata" / "PG_VERSION").exists():
            return False
        return subprocess.run([str(self.pg / "pg_ctl"), "-D", str(self.state / "pgdata"), "status"],
                              stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0

    def database_exists(self, name):
        # Все имена БД создаются скриптом, пользовательский SQL не подставляется.
        if not re.fullmatch(r"[a-z][a-z0-9_]+", name):
            raise RuntimeError("Некорректное имя базы пилота.")
        return self.sql(f"SELECT 1 FROM pg_database WHERE datname='{name}';", "postgres") == "1"

    def start_db(self):
        data = self.state / "pgdata"
        if not (data / "PG_VERSION").exists():
            self.run([str(self.pg / "initdb"), "-D", str(data), "-U", "pilot_owner", "--encoding=UTF8", "--locale=C",
                      "--auth=scram-sha-256", "--pwfile=" + str(self.state / "owner-password")])
            with (data / "postgresql.conf").open("a") as config:
                config.write(f"\nlisten_addresses='127.0.0.1'\nport={self.config['db_port']}\nunix_socket_directories=''\n")
        if not self.db_running():
            self.run([str(self.pg / "pg_ctl"), "-D", str(data), "-l", str(self.state / "postgres.log"), "-w", "start"])
        if self.sql("SELECT 1 FROM pg_roles WHERE rolname='pilot_app';", "postgres") != "1":
            password = self.secrets["app-password"]
            if not re.fullmatch(r"[0-9a-f]{48}", password):
                raise RuntimeError("Некорректный формат пароля роли пилота.")
            self.sql(f"CREATE ROLE pilot_app LOGIN PASSWORD '{password}';", "postgres")
        if not self.database_exists(self.config["database"]):
            self.run([str(self.pg / "createdb"), self.config["database"]], env=self.env("postgres"))

    def grant_app(self, database=None):
        self.sql("""GRANT USAGE ON SCHEMA public TO pilot_app;
            GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO pilot_app;
            GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO pilot_app;""", database)

    def release(self, relative):
        if not relative:
            raise RuntimeError("Ещё нет собранной версии приложения; выполните up.")
        path = (self.state / relative).resolve()
        if path.parent != self.state / "releases":
            raise RuntimeError("Версия приложения находится вне каталога releases.")
        manifest = json.loads((path / "release.json").read_text())
        if digest(path / "app") != manifest["app_sha256"]:
            raise RuntimeError("Контрольная сумма приложения не совпала.")
        return path, manifest

    def app_running(self):
        path = self.state / "app.json"
        if not path.exists():
            return False
        data = json.loads(path.read_text())
        result = subprocess.run(["ps", "-p", str(data["pid"]), "-o", "args="], capture_output=True, text=True)
        if result.returncode:
            return False
        if result.stdout.strip() != data["binary"]:
            raise RuntimeError("Сохранённый PID принадлежит другому процессу; он не остановлен.")
        return data

    def stop_app(self):
        running = self.app_running()
        if running:
            os.kill(running["pid"], signal.SIGTERM)
            for _ in range(150):
                if not self.app_running():
                    break
                time.sleep(0.1)
            else:
                raise RuntimeError("Приложение ещё завершает работу; база оставлена запущенной.")
        (self.state / "app.json").unlink(missing_ok=True)

    def status(self):
        running = bool(self.app_running())
        url = f"http://127.0.0.1:{self.config['app_port']}"
        healthy = False
        if running:
            try:
                with urllib.request.urlopen(url + "/healthz", timeout=3) as response:
                    healthy = response.status == 200
            except (OSError, urllib.error.URLError):
                pass
        return {"database_running": self.db_running(), "application_running": running,
                "application_healthy": healthy, "url": url, "database": self.config["database"],
                "release": self.config["current"]}

    def launch(self, release, database=None, port=None, smoke=False):
        binary = release / "app"
        port = port or self.config["app_port"]
        with socket.socket() as probe:
            probe.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            probe.bind(("127.0.0.1", port))
        env = self.env(database, app=True)
        env.update(APP_ADDR=f"127.0.0.1:{port}", APP_SECURE_COOKIES="false", APP_NOTIFY_DEMO="false", LOG_LEVEL="info",
                   BOARD_URL="" if smoke else "https://www.airport-norilsk.ru/local/components/airport/info/templates/.default/ajax.php")
        log_path = self.state / ("restore-smoke.log" if smoke else "app.log")
        with log_path.open("ab") as log:
            process = subprocess.Popen([str(binary)], env=env, stdin=subprocess.DEVNULL, stdout=log, stderr=log, start_new_session=True)
        if not smoke:
            write_json(self.state / "app.json", {"pid": process.pid, "binary": str(binary), "database": database or self.config["database"]})
        try:
            for _ in range(100):
                if process.poll() is not None:
                    raise RuntimeError(f"Приложение остановилось при запуске. Лог: {log_path}")
                try:
                    with urllib.request.urlopen(f"http://127.0.0.1:{port}/healthz", timeout=2) as response:
                        if response.status == 200:
                            return process
                except (OSError, urllib.error.URLError):
                    pass
                time.sleep(0.1)
            raise RuntimeError("Приложение не стало готово за отведённое время.")
        except BaseException:
            process.terminate()
            process.wait(timeout=15)
            raise

    def build(self):
        release = self.state / "releases" / (stamp() + "-" + secrets.token_hex(3))
        release.mkdir(parents=True)
        self.run(["go", "build", "-trimpath", "-o", str(release / "app"), "./cmd"])
        self.run(["go", "build", "-trimpath", "-o", str(release / "adduser"), "./cmd/adduser"])
        shutil.copytree(ROOT / "migrations", release / "migrations")
        schema = hashlib.sha256()
        for file in sorted((release / "migrations").glob("*.sql")):
            schema.update(file.name.encode() + b"\0" + file.read_bytes())
        source = hashlib.sha256()
        files = [ROOT / "go.mod", ROOT / "go.sum"]
        for directory in (ROOT / "cmd", ROOT / "internal"):
            files.extend(file for file in directory.rglob("*") if file.is_file())
        for file in sorted(files):
            source.update(str(file.relative_to(ROOT)).encode() + b"\0" + file.read_bytes())
        manifest = {"built_at": stamp(), "revision": self.run(["git", "rev-parse", "HEAD"]).strip(),
                    "source_sha256": source.hexdigest(), "app_sha256": digest(release / "app"), "schema_sha256": schema.hexdigest(),
                    "schema_versions": sorted(int(file.name.split("_")[0]) for file in (release / "migrations").glob("*.sql"))}
        write_json(release / "release.json", manifest)
        return release

    def migrate(self, release):
        goose = os.environ.get("GOOSE") or shutil.which("goose") or str(self.state / "tools" / "goose")
        if not Path(goose).is_file():
            if os.environ.get("GOOSE"):
                raise RuntimeError("Указанный GOOSE не найден.")
            (self.state / "tools").mkdir(exist_ok=True)
            env = os.environ.copy()
            env["GOBIN"] = str(self.state / "tools")
            self.run(["go", "install", "github.com/pressly/goose/v3/cmd/goose@" + GOOSE_VERSION], env=env, timeout=600)
        env = self.env()
        env.update(GOOSE_DRIVER="postgres", GOOSE_DBSTRING=env["DATABASE_URL"])
        self.run([goose, "-dir", str(release / "migrations"), "up"], env=env)
        self.grant_app()

    def fingerprints(self, database=None, snapshot=None):
        tables = self.sql("SELECT tablename FROM pg_tables WHERE schemaname='public' ORDER BY tablename;", database, snapshot).splitlines()
        result = {}
        for table in tables:
            quoted = '"' + table.replace('"', '""') + '"'
            value = self.sql(f"SELECT count(*),md5(coalesce(string_agg(row_to_json(t)::text,E'\\n' ORDER BY row_to_json(t)::text),'')) FROM {quoted} t;", database, snapshot)
            result[table] = value
        return result

    def backup(self):
        if not self.db_running():
            raise RuntimeError("PostgreSQL пилота остановлен; сначала выполните up.")
        directory = self.state / "backups"
        directory.mkdir(exist_ok=True)
        archive = directory / (stamp() + "-" + secrets.token_hex(3) + ".dump")
        # Экспортированный снимок связывает pg_dump и контрольные суммы при живых операторах.
        with tempfile.TemporaryFile(mode="w+") as error_log:
            holder = subprocess.Popen([str(self.pg / "psql"), "-XqAt", "-v", "ON_ERROR_STOP=1"], env=self.env(),
                                      stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=error_log, text=True)
            try:
                holder.stdin.write("BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY; SELECT pg_export_snapshot();\n")
                holder.stdin.flush()
                snapshot = holder.stdout.readline().strip()
                if not re.fullmatch(r"[0-9A-Fa-f]+-[0-9A-Fa-f]+-[0-9]+", snapshot):
                    error_log.seek(0)
                    raise RuntimeError("Не удалось открыть снимок бэкапа: " + self.redact(error_log.read()))
                temporary = archive.with_suffix(".partial")
                self.run([str(self.pg / "pg_dump"), "--format=custom", "--no-owner", "--no-acl", "--snapshot=" + snapshot,
                          "--file=" + str(temporary)], env=self.env())
                tables = self.fingerprints(snapshot=snapshot)
                holder.stdin.write("COMMIT;\n")
                holder.stdin.close()
                holder.wait(timeout=10)
                temporary.replace(archive)
            finally:
                if holder.poll() is None:
                    holder.terminate()
                    holder.wait(timeout=10)
        manifest = self.release(self.config["current"])[1] if self.config["current"] else None
        write_json(archive.with_suffix(".json"), {"format": 1, "created_at": stamp(), "database": self.config["database"],
                    "sha256": digest(archive), "tables": tables, "release": self.config["current"], "release_manifest": manifest})
        print(f"Бэкап: {archive}", flush=True)
        return archive

    def check(self, database=None):
        rows = self.sql((ROOT / "scripts" / "pilot-check.sql").read_text(), database)
        checks = []
        for row in rows.splitlines():
            name, count = row.split("|")
            checks.append({"check": name, "violations": int(count)})
        return checks

    def require_valid(self, database=None):
        checks = self.check(database)
        bad = [row for row in checks if row["violations"]]
        if bad:
            raise RuntimeError("Данные требуют проверки оператора: " + json.dumps(bad, ensure_ascii=False))
        return checks

    def require_schema(self, manifest, database=None):
        versions = self.sql("""SELECT version_id FROM
            (SELECT DISTINCT ON(version_id) version_id,is_applied FROM goose_db_version WHERE version_id>0 ORDER BY version_id,id DESC) latest
            WHERE is_applied ORDER BY version_id;""", database)
        if [int(value) for value in versions.splitlines()] != manifest["schema_versions"]:
            raise RuntimeError("Набор применённых миграций не соответствует версии приложения.")

    def up(self):
        release = self.build()  # не останавливаем работающую версию до успешной сборки
        self.start_db()
        self.stop_app()
        if self.sql("SELECT to_regclass('public.users') IS NOT NULL;") == "t":
            self.backup()
        self.migrate(release)
        self.require_schema(json.loads((release / "release.json").read_text()))
        if self.sql("SELECT count(*) FROM users;") == "0":
            env = self.env(app=True)
            env["ADDUSER_PASSWORD"] = self.secrets["admin-password"]
            self.run([str(release / "adduser"), "-login=pilot-admin", "-role=super", "-name=Администратор пилота"], env=env)
        self.require_valid()
        self.launch(release)
        self.config["previous"], self.config["current"] = self.config["current"], str(release.relative_to(self.state))
        write_json(self.state / "instance.json", self.config)
        print(f"Пилот: http://127.0.0.1:{self.config['app_port']}\nЛогин: pilot-admin. Начальный пароль: {self.state / 'admin-password'}")

    def restore(self, archive):
        archive = Path(archive).resolve()
        metadata = json.loads(archive.with_suffix(".json").read_text())
        if metadata.get("format") != 1 or digest(archive) != metadata["sha256"]:
            raise RuntimeError("Контрольная сумма бэкапа не совпала; восстановление не начато.")
        if not self.db_running():
            raise RuntimeError("PostgreSQL пилота остановлен; сначала выполните up.")
        database = "pilot_restore_" + stamp().lower() + "_" + secrets.token_hex(3)
        self.run([str(self.pg / "createdb"), database], env=self.env("postgres"))
        try:
            self.run([str(self.pg / "pg_restore"), "--exit-on-error", "--single-transaction", "--no-owner", "--no-acl",
                      "--dbname=" + database, str(archive)], env=self.env(database))
            if self.fingerprints(database) != metadata["tables"]:
                raise RuntimeError("Данные восстановленной базы не совпали со снимком бэкапа.")
            checks = self.require_valid(database)
            self.grant_app(database)
            recorded = metadata.get("release_manifest")
            relative = metadata.get("release")
            if not relative or not (self.state / relative / "release.json").is_file():
                relative = self.config["current"]
            release, manifest = self.release(relative)
            if recorded is None or any(recorded[key] != manifest[key] for key in ("source_sha256", "schema_sha256")):
                raise RuntimeError("Для проверки бэкапа нужна версия приложения с тем же исходным кодом и миграциями. Соберите её из Git.")
            self.require_schema(manifest, database)
            with socket.socket() as probe:
                probe.bind(("127.0.0.1", 0))
                port = probe.getsockname()[1]
            process = self.launch(release, database, port, smoke=True)
            process.terminate()
            process.wait(timeout=15)
            report = {"archive": str(archive), "database": database, "verified_at": stamp(), "tables_match": True,
                      "checks": checks, "application_health": "ok", "release": relative}
            write_json(self.state / (database + ".json"), report)
            print(json.dumps(report, ensure_ascii=False, indent=2))
            print("Рабочая база не переключена. Восстановленная база сохранена для проверки.")
        except BaseException:
            print(f"Восстановление не прошло проверку; рабочая база не изменена. Диагностическая база: {database}", file=sys.stderr)
            raise

    def rollback(self):
        if not self.config["previous"]:
            raise RuntimeError("Предыдущей версии приложения нет.")
        release, previous = self.release(self.config["previous"])
        _, current = self.release(self.config["current"])
        if previous["schema_sha256"] != current["schema_sha256"]:
            raise RuntimeError("Между версиями менялась схема. Автооткат запрещён: восстановите бэкап отдельно и проверьте данные по инструкции.")
        self.require_schema(previous)
        self.require_valid()
        self.backup()
        self.stop_app()
        self.launch(release)
        self.config["current"], self.config["previous"] = self.config["previous"], self.config["current"]
        write_json(self.state / "instance.json", self.config)
        print("Предыдущая версия приложения запущена. Данные и журнал сохранены.")

    def activate(self, database, accept_snapshot):
        if not re.fullmatch(r"pilot_restore_[a-z0-9_]+", database):
            raise RuntimeError("Можно выбрать только отдельную базу, созданную командой restore.")
        report = json.loads((self.state / (database + ".json")).read_text())
        if report["database"] != database or not report["tables_match"] or report["application_health"] != "ok":
            raise RuntimeError("Нет успешного отчёта восстановления этой базы.")
        release, manifest = self.release(report["release"])
        self.require_schema(manifest, database)
        self.require_valid(database)
        if not accept_snapshot:
            print(json.dumps({"current_database": self.config["database"], "restored_database": database,
                              "backup": report["archive"], "verified_at": report["verified_at"]}, ensure_ascii=False, indent=2))
            print("Переключение ещё не выполнено. В восстановленной базе нет изменений после снимка. "
                  "После сверки с операторами повторите команду с --accept-snapshot. Прежняя база будет сохранена.")
            return
        self.backup()
        self.stop_app()
        previous_database = self.config["database"]
        try:
            self.launch(release, database)
        except BaseException:
            old_release, _ = self.release(self.config["current"])
            self.launch(old_release, previous_database)
            raise
        self.config.update(database=database, previous_database=previous_database,
                           previous=self.config["current"], current=report["release"])
        write_json(self.state / "instance.json", self.config)
        print(f"Приложение переключено на {database}. Прежняя база {previous_database} сохранена.")


def main():
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--state", default=str(ROOT / ".pilot"), help="отдельный каталог данных пилота")
    parser.add_argument("--pg-bin", help="каталог PostgreSQL 16")
    parser.add_argument("--app-port", type=int, default=8082, help="HTTP-порт нового экземпляра")
    parser.add_argument("--db-port", type=int, default=55433, help="порт нового PostgreSQL")
    sub = parser.add_subparsers(dest="command", required=True)
    for command in ("up", "down", "status", "backup", "check", "rollback"):
        sub.add_parser(command)
    sub.add_parser("restore").add_argument("archive")
    activate = sub.add_parser("activate")
    activate.add_argument("database")
    activate.add_argument("--accept-snapshot", action="store_true", help="подтвердить переключение на проверенный снимок")
    args = parser.parse_args()
    if not 1024 <= args.app_port <= 65535 or not 1024 <= args.db_port <= 65535 or args.app_port == args.db_port:
        parser.error("нужны разные порты от 1024 до 65535")
    pilot = Pilot(args)
    if args.command == "up":
        pilot.up()
    elif args.command == "down":
        pilot.stop_app()
        if pilot.db_running():
            pilot.run([str(pilot.pg / "pg_ctl"), "-D", str(pilot.state / "pgdata"), "-m", "fast", "-w", "stop"])
        print("Пилот остановлен. База, версии приложения и бэкапы сохранены.")
    elif args.command == "status":
        print(json.dumps(pilot.status(), ensure_ascii=False))
    elif args.command == "backup":
        pilot.backup()
    elif args.command == "restore":
        pilot.restore(args.archive)
    elif args.command == "check":
        print(json.dumps(pilot.require_valid(), ensure_ascii=False, indent=2))
    elif args.command == "rollback":
        pilot.rollback()
    elif args.command == "activate":
        pilot.activate(args.database, args.accept_snapshot)


if __name__ == "__main__":
    try:
        main()
    except (RuntimeError, OSError, ValueError, subprocess.SubprocessError) as error:
        print("Ошибка: " + str(error), file=sys.stderr)
        sys.exit(1)
