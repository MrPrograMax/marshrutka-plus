#!/usr/bin/env python3
"""Проверяемые копии Compose-пилота и восстановление только в отдельную базу."""

import argparse
import contextlib
import datetime as dt
import fcntl
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import re
import secrets
import selectors
import subprocess
import sys
import tempfile
from urllib.parse import urlparse


DATABASE = "marshrutka"
OWNER = "marshrutka_owner"
APP_USER = "marshrutka_app"
ARCHIVE_NAME = re.compile(r"[0-9]{8}T[0-9]{6}Z-[0-9a-f]{12}\.dump")
SNAPSHOT = re.compile(r"[0-9A-Fa-f]+-[0-9A-Fa-f]+-[0-9]+")
RESTIC_ID = re.compile(r"[0-9a-f]{8,64}")


def backup_mode(value="offsite"):
    if value not in ("offsite", "local"):
        raise RuntimeError("BACKUP_MODE должен быть offsite или local; пустое значение недопустимо.")
    return value


def read_backup_mode(path):
    # pilot.env/active.env is canonical; a later EnvironmentFile or ambient env cannot change the mode.
    value = "offsite"
    found = False
    with path.open(encoding="utf-8") as stream:
        for line in stream:
            key, separator, candidate = line.rstrip("\r\n").partition("=")
            if key != "BACKUP_MODE":
                continue
            if found or not separator:
                raise RuntimeError("BACKUP_MODE должен быть задан одной строкой KEY=value.")
            found = True
            if candidate[:1] in ("'", '"'):
                if len(candidate) < 2 or candidate[-1] != candidate[0]:
                    raise RuntimeError("Незавершённые кавычки BACKUP_MODE.")
                candidate = candidate[1:-1]
            value = candidate
    return backup_mode(value)


def stamp():
    return dt.datetime.now(dt.timezone.utc).strftime("%Y%m%dT%H%M%SZ")


def digest(path):
    value = hashlib.sha256()
    with path.open("rb") as stream:
        for block in iter(lambda: stream.read(1024 * 1024), b""):
            value.update(block)
    return value.hexdigest()


def write_json(path, data):
    temporary = None
    try:
        with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=path.parent,
                                         prefix=path.name + ".", suffix=".partial", delete=False) as stream:
            temporary = Path(stream.name)
            json.dump(data, stream, ensure_ascii=False, indent=2)
            stream.write("\n")
            stream.flush()
            os.fsync(stream.fileno())
        temporary.replace(path)
    finally:
        if temporary:
            temporary.unlink(missing_ok=True)


def manifest(release, revision):
    if not re.fullmatch(r"[0-9a-f]{40}", revision):
        raise RuntimeError("RELEASE_SHA должен содержать полный проверенный SHA Git.")
    source = hashlib.sha256()
    files = [release / "go.mod", release / "go.sum"]
    for directory in (release / "cmd", release / "internal"):
        files.extend(path for path in directory.rglob("*") if path.is_file())
    for path in sorted(files):
        if path.is_symlink() or not path.is_file():
            raise RuntimeError("В версии отсутствует обычный файл исходного кода.")
        source.update(str(path.relative_to(release)).encode() + b"\0" + path.read_bytes())
    schema = hashlib.sha256()
    migrations = sorted((release / "migrations").glob("*.sql"))
    if not migrations:
        raise RuntimeError("В версии нет миграций.")
    for path in migrations:
        if path.is_symlink():
            raise RuntimeError("Миграция не должна быть символической ссылкой.")
        schema.update(path.name.encode() + b"\0" + path.read_bytes())
    return {"revision": revision, "source_sha256": source.hexdigest(),
            "schema_sha256": schema.hexdigest(),
            "schema_versions": sorted(int(path.name.split("_")[0]) for path in migrations)}


def require_private_file(path):
    if not path.is_absolute() or path.is_symlink() or not path.is_file():
        raise RuntimeError("Нужен абсолютный путь к обычному приватному файлу пароля Restic.")
    if path.stat().st_mode & 0o077 or path.stat().st_size == 0 or path.stat().st_uid != os.geteuid():
        raise RuntimeError("Файл пароля Restic должен быть непустым и доступным только владельцу.")


class Backup:
    def __init__(self, release, env_file, directory, project_name="marshrutka-pilot"):
        if not re.fullmatch(r"[a-z0-9][a-z0-9_-]{0,62}", project_name):
            raise RuntimeError("Некорректное имя проекта Compose.")
        self.release = Path(release).resolve(strict=True)
        self.env_file = Path(env_file).resolve(strict=True)
        self.storage_mode = read_backup_mode(self.env_file)
        self.directory = Path(directory).resolve()
        if self.directory == Path("/") or self.directory == self.release or self.release in self.directory.parents:
            raise RuntimeError("Копии должны находиться вне каталога версии приложения.")
        self.directory.mkdir(mode=0o700, parents=True, exist_ok=True)
        if self.directory.stat().st_mode & 0o077:
            raise RuntimeError("Каталог резервных копий должен иметь права 0700.")
        self.compose = ["docker", "compose", "--project-name", project_name, "--env-file", str(self.env_file),
                        "-f", str(self.release / "deploy/pilot/compose.yaml")]
        self.lock = (self.directory / ".backup.lock").open("a")
        try:
            fcntl.flock(self.lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise RuntimeError("Другая операция резервного копирования ещё выполняется.") from None
        self.env = os.environ.copy()
        for key in ("PGSERVICE", "PGSERVICEFILE", "PGOPTIONS", "PGPASSWORD", "PGPASSFILE", "DATABASE_URL"):
            self.env.pop(key, None)
        password = os.environ.get("OWNER_DB_PASSWORD", "")
        if not re.fullmatch(r"[0-9a-f]{48,128}", password):
            raise RuntimeError("OWNER_DB_PASSWORD отсутствует или имеет неверный формат.")
        self.env.update(PGPASSWORD=password, PGTZ="UTC", PGDATESTYLE="ISO,YMD")
        self.release_manifest = manifest(self.release, os.environ.get("RELEASE_SHA", ""))

    def run(self, args, *, input=None, stdout=None, timeout=600, env=None):
        try:
            result = subprocess.run(args, cwd=self.release, env=env or self.env, input=input,
                                    stdout=stdout or subprocess.PIPE, stderr=subprocess.PIPE, timeout=timeout)
        except subprocess.TimeoutExpired:
            raise RuntimeError("Время операции резервного копирования истекло.") from None
        if result.returncode:
            # stderr PostgreSQL/Restic может содержать DSN или ПД. В журнал уходит только стадия и код.
            raise RuntimeError(f"Операция {Path(args[0]).name} завершилась с кодом {result.returncode}.")
        return result.stdout or b""

    def pg(self, executable, *arguments, database=DATABASE):
        if not re.fullmatch(r"[a-z][a-z0-9_]{0,62}", database):
            raise RuntimeError("Некорректное имя базы.")
        return self.compose + ["exec", "-T", "-e", "PGPASSWORD", "-e", "PGUSER=" + OWNER,
                               "-e", "PGHOST=127.0.0.1", "-e", "PGDATABASE=" + database,
                               "-e", "PGTZ=UTC", "-e", "PGDATESTYLE=ISO,YMD", "db", executable, *arguments]

    def sql(self, query, database=DATABASE, snapshot=None):
        if snapshot:
            if not SNAPSHOT.fullmatch(snapshot):
                raise RuntimeError("Некорректный ID снимка PostgreSQL.")
            query = "BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY; SET TRANSACTION SNAPSHOT '" + snapshot + "';\n" + query + "\nCOMMIT;"
        return self.run(self.pg("psql", "-XqAt", "-v", "ON_ERROR_STOP=1", database=database),
                        input=query.encode()).decode().strip()

    @contextlib.contextmanager
    def snapshot(self):
        with tempfile.TemporaryFile() as errors:
            holder = subprocess.Popen(self.pg("psql", "-XqAt", "-v", "ON_ERROR_STOP=1"), cwd=self.release,
                                      env=self.env, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                      stderr=errors, text=True, start_new_session=True)
            try:
                holder.stdin.write("BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY; SELECT pg_export_snapshot();\n")
                holder.stdin.flush()
                with selectors.DefaultSelector() as selector:
                    selector.register(holder.stdout, selectors.EVENT_READ)
                    if not selector.select(timeout=30):
                        raise RuntimeError("Не удалось вовремя открыть снимок PostgreSQL.")
                snapshot = holder.stdout.readline().strip()
                if not SNAPSHOT.fullmatch(snapshot):
                    raise RuntimeError("PostgreSQL не вернул ID экспортированного снимка.")
                yield snapshot
                holder.stdin.write("COMMIT;\n")
                holder.stdin.close()
                if holder.wait(timeout=15):
                    raise RuntimeError("Держатель снимка PostgreSQL завершился с ошибкой.")
            finally:
                if holder.poll() is None:
                    holder.terminate()
                    try:
                        holder.wait(timeout=10)
                    except subprocess.TimeoutExpired:
                        holder.kill()
                        holder.wait(timeout=10)
                holder.stdout.close()
                if not holder.stdin.closed:
                    holder.stdin.close()

    def fingerprints(self, database=DATABASE, snapshot=None):
        tables = self.sql("SELECT tablename FROM pg_tables WHERE schemaname='public' ORDER BY tablename;", database, snapshot).splitlines()
        result = {}
        for table in tables:
            quoted = '"' + table.replace('"', '""') + '"'
            result[table] = self.sql("SELECT count(*),md5(coalesce(string_agg(row_to_json(t)::text,E'\\n' "
                                     "ORDER BY row_to_json(t)::text),'')) FROM " + quoted + " t;", database, snapshot)
        return result

    def checks(self, database=DATABASE, snapshot=None):
        rows = self.sql((self.release / "scripts/pilot-check.sql").read_text(), database, snapshot)
        result = dict(line.split("|") for line in rows.splitlines())
        return {key: int(value) for key, value in result.items()}

    def require_schema(self, expected, database=DATABASE, snapshot=None):
        rows = self.sql("SELECT version_id FROM (SELECT DISTINCT ON(version_id) version_id,is_applied "
                        "FROM goose_db_version WHERE version_id>0 ORDER BY version_id,id DESC) latest "
                        "WHERE is_applied ORDER BY version_id;", database, snapshot)
        if [int(row) for row in rows.splitlines()] != expected:
            raise RuntimeError("Применённые миграции не соответствуют версии приложения.")

    def offsite_config(self):
        repository = os.environ.get("RESTIC_REPOSITORY", "")
        if not repository.startswith("s3:https://"):
            raise RuntimeError("Для независимых копий нужен Restic S3 repository с HTTPS.")
        parsed = urlparse(repository[3:])
        if not parsed.hostname or parsed.username or parsed.password or parsed.query or parsed.fragment or not parsed.path.strip("/"):
            raise RuntimeError("Некорректный адрес независимого хранилища.")
        try:
            if not ipaddress.ip_address(parsed.hostname).is_global:
                raise RuntimeError("Независимое хранилище не должно быть локальным адресом.")
        except ValueError:
            if parsed.hostname == "localhost" or parsed.hostname.endswith(".localhost"):
                raise RuntimeError("Независимое хранилище не должно быть localhost.")
        if os.environ.get("BACKUP_OFFSITE_CONFIRMED") != "1":
            raise RuntimeError("Независимость хранилища должна быть подтверждена в BACKUP_OFFSITE_CONFIRMED.")
        require_private_file(Path(os.environ.get("RESTIC_PASSWORD_FILE", "")))
        for key in ("AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"):
            if not os.environ.get(key):
                raise RuntimeError("Не настроены учётные данные независимого S3-хранилища.")

    def restic(self, *args, stdout=None):
        self.offsite_config()
        return self.run(["restic", *args], stdout=stdout, env=os.environ.copy(), timeout=1800)

    def offsite_check(self):
        self.restic("cat", "config")
        print("Зашифрованный независимый repository Restic доступен.")

    def backup(self):
        if self.storage_mode == "offsite":
            self.offsite_config()  # Отсутствие storage не означает согласие на локальный режим.
        archive = self.directory / (stamp() + "-" + secrets.token_hex(6) + ".dump")
        partial = archive.with_suffix(".dump.partial")
        try:
            with self.snapshot() as snapshot:
                self.require_schema(self.release_manifest["schema_versions"], snapshot=snapshot)
                with partial.open("xb") as stream:
                    self.run(self.pg("pg_dump", "--format=custom", "--no-owner", "--no-acl", "--snapshot=" + snapshot), stdout=stream)
                    stream.flush()
                    os.fsync(stream.fileno())
                tables = self.fingerprints(snapshot=snapshot)
                checks = self.checks(snapshot=snapshot)
            partial.replace(archive)
            metadata = {"format": 2, "created_at": stamp(), "database": DATABASE, "sha256": digest(archive),
                        "storage_mode": self.storage_mode,
                        "tables": tables, "checks": checks, "release_manifest": self.release_manifest}
            write_json(archive.with_suffix(".json"), metadata)
            snapshot_id = None
            if self.storage_mode == "offsite":
                output = self.restic("backup", "--json", "--tag", "marshrutka-plus", str(archive), str(archive.with_suffix(".json")))
                summaries = [json.loads(line) for line in output.decode().splitlines()]
                snapshot_id = next((row.get("snapshot_id") for row in summaries if row.get("message_type") == "summary"), None)
                if not snapshot_id or not RESTIC_ID.fullmatch(snapshot_id):
                    raise RuntimeError("Restic не подтвердил ID сохранённой независимой копии.")
            if any(checks.values()):
                raise RuntimeError("Копия сохранена, но бизнес-инварианты требуют сверки; успех не зафиксирован.")
            report = {"archive": archive.name, "created_at": metadata["created_at"], "storage_mode": self.storage_mode,
                      "offsite_snapshot": snapshot_id,
                      "revision": self.release_manifest["revision"]}
            write_json(self.directory / "last-success.json", report)
            print(json.dumps(report, ensure_ascii=False))
            return archive
        finally:
            partial.unlink(missing_ok=True)

    def archive_path(self, value):
        candidate = Path(value)
        if candidate.name != str(candidate) and not candidate.is_absolute():
            raise RuntimeError("Укажите имя копии или абсолютный путь внутри каталога копий.")
        if not candidate.is_absolute():
            candidate = self.directory / candidate
        if not ARCHIVE_NAME.fullmatch(candidate.name) or candidate.is_symlink():
            raise RuntimeError("Некорректное имя файла копии.")
        if candidate.resolve().parent != self.directory:
            raise RuntimeError("Копия находится вне разрешённого каталога.")
        return candidate

    def fetch(self, snapshot_id, filename, source_directory=None):
        if not RESTIC_ID.fullmatch(snapshot_id):
            raise RuntimeError("Некорректный ID снимка Restic.")
        archive = self.archive_path(filename)
        source = Path(source_directory) if source_directory is not None else self.directory
        if (not source.is_absolute() or str(source) != os.path.normpath(str(source))
                or any(character in str(source) for character in ("\x00", "\r", "\n"))):
            raise RuntimeError("Исходный каталог внутри снимка должен быть абсолютным нормальным путём.")
        if archive.exists() or archive.with_suffix(".json").exists():
            raise RuntimeError("Локальные файлы с таким именем уже существуют; они не перезаписаны.")
        temporary = []
        try:
            for path in (archive, archive.with_suffix(".json")):
                part = path.with_suffix(path.suffix + ".partial")
                temporary.append(part)
                with part.open("xb") as stream:
                    self.restic("dump", snapshot_id, str(source / path.name), stdout=stream)
            metadata = json.loads(temporary[1].read_text())
            self.verify_metadata(temporary[0], metadata)
            for part, path in zip(temporary, (archive, archive.with_suffix(".json"))):
                part.replace(path)
            print("Независимая копия загружена; восстановление рабочей базы не выполнялось.")
        finally:
            for path in temporary:
                path.unlink(missing_ok=True)

    def verify_metadata(self, archive, metadata):
        if metadata.get("format") != 2 or not re.fullmatch(r"[0-9a-f]{64}", metadata.get("sha256", "")):
            raise RuntimeError("Неизвестный или повреждённый манифест копии.")
        if digest(archive) != metadata["sha256"]:
            raise RuntimeError("Контрольная сумма копии не совпала; база не создавалась.")
        recorded = metadata.get("release_manifest")
        if recorded != self.release_manifest:
            raise RuntimeError("Для проверки копии нужны тот же SHA, исходный код и миграции приложения.")
        if not isinstance(metadata.get("tables"), dict) or not metadata["tables"]:
            raise RuntimeError("В манифесте нет контрольных сумм таблиц.")

    def smoke(self, database):
        password = os.environ.get("APP_DB_PASSWORD", "")
        if not re.fullmatch(r"[0-9a-f]{48,128}", password):
            raise RuntimeError("Не задан APP_DB_PASSWORD для проверки восстановления.")
        env = self.env.copy()
        env["DATABASE_URL"] = f"postgres://{APP_USER}:{password}@db:5432/{database}?sslmode=disable"
        # Проверяем внутри одноразового контейнера, не публикуя порт восстановленной БД/приложения.
        script = """/app/app >/dev/null 2>&1 & app_pid=$!
trap 'kill "$app_pid" 2>/dev/null || true' EXIT
for attempt in $(seq 1 30); do
    if wget -q -O /dev/null http://127.0.0.1:8080/healthz; then exit 0; fi
    kill -0 "$app_pid" 2>/dev/null || exit 1
    sleep 1
done
exit 1
"""
        self.run(self.compose + ["run", "--rm", "--no-deps", "-T", "-e", "DATABASE_URL",
                 "-e", "APP_ADDR=127.0.0.1:8080", "-e", "BOARD_URL=", "-e", "APP_NOTIFY_DEMO=false",
                 "--entrypoint", "/bin/sh", "app", "-ec", script], env=env, timeout=60)

    def restore(self, value):
        archive = self.archive_path(value)
        metadata_path = archive.with_suffix(".json")
        if metadata_path.is_symlink():
            raise RuntimeError("Манифест не должен быть символической ссылкой.")
        metadata = json.loads(metadata_path.read_text())
        self.verify_metadata(archive, metadata)
        database = "vps_restore_" + stamp().lower() + "_" + secrets.token_hex(6)
        self.run(self.pg("createdb", "--owner=" + OWNER, database, database="postgres"))
        try:
            with archive.open("rb") as stream:
                result = subprocess.run(self.pg("pg_restore", "--exit-on-error", "--single-transaction", "--no-owner", "--no-acl", "--dbname=" + database, database=database),
                                        cwd=self.release, env=self.env, stdin=stream, stdout=subprocess.PIPE,
                                        stderr=subprocess.PIPE, timeout=600)
            if result.returncode:
                raise RuntimeError("pg_restore не завершил восстановление транзакционно.")
            if self.fingerprints(database) != metadata["tables"]:
                raise RuntimeError("Контрольные суммы таблиц восстановленной базы не совпали.")
            checks = self.checks(database)
            if any(checks.values()):
                raise RuntimeError("Восстановленные данные нарушают бизнес-инварианты.")
            self.require_schema(self.release_manifest["schema_versions"], database)
            self.sql("GRANT CONNECT ON DATABASE " + database + " TO " + APP_USER + "; "
                     "GRANT USAGE ON SCHEMA public TO " + APP_USER + "; "
                     "GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO " + APP_USER + "; "
                     "GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO " + APP_USER + ";", database)
            self.smoke(database)
            report = {"archive": archive.name, "database": database, "verified_at": stamp(), "tables_match": True,
                      "checks": checks, "application_health": "ok", "revision": self.release_manifest["revision"]}
            write_json(self.directory / (database + ".json"), report)
            print(json.dumps(report, ensure_ascii=False))
            print("Рабочая база не переключена; отдельная восстановленная база оставлена для приёмки.")
            return report
        except BaseException:
            print("Восстановление не прошло; рабочая база не изменена. Диагностическая база: " + database, file=sys.stderr)
            raise

    def retention(self, accept_prune):
        if not accept_prune:
            raise RuntimeError("Удаление старых независимых копий требует --accept-prune.")
        # Имена файлов меняются при каждой копии; grouping by paths отключён намеренно.
        self.restic("forget", "--tag", "marshrutka-plus", "--group-by", "host,tags",
                    "--keep-hourly", "24", "--keep-daily", "14", "--prune")
        print("Политика хранения применена к независимым копиям; локальные файлы не удалялись.")


def main():
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--release", default="/opt/marshrutka-plus/current")
    parser.add_argument("--env-file", default="/etc/marshrutka-plus/pilot.env")
    parser.add_argument("--backup-dir", default="/var/backups/marshrutka-plus")
    parser.add_argument("--project-name", default="marshrutka-pilot")
    commands = parser.add_subparsers(dest="command", required=True)
    for name in ("backup", "offsite-check"):
        commands.add_parser(name)
    commands.add_parser("restore").add_argument("archive")
    fetch = commands.add_parser("fetch")
    fetch.add_argument("--source-dir", help="исходный абсолютный каталог внутри снимка Restic; по умолчанию --backup-dir")
    fetch.add_argument("snapshot_id")
    fetch.add_argument("archive_name")
    commands.add_parser("retention").add_argument("--accept-prune", action="store_true")
    args = parser.parse_args()
    backup = Backup(args.release, args.env_file, args.backup_dir, args.project_name)
    if args.command == "backup":
        backup.backup()
    elif args.command == "restore":
        backup.restore(args.archive)
    elif args.command == "fetch":
        backup.fetch(args.snapshot_id, args.archive_name, args.source_dir)
    elif args.command == "offsite-check":
        backup.offsite_check()
    elif args.command == "retention":
        backup.retention(args.accept_prune)


if __name__ == "__main__":
    try:
        main()
    except (RuntimeError, OSError, ValueError, KeyError, subprocess.SubprocessError) as error:
        # Exception messages from external programs/URLs are intentionally not forwarded.
        message = str(error) if isinstance(error, RuntimeError) else "Ошибка файлов, формата или внешней команды резервного копирования."
        print("Ошибка: " + message, file=sys.stderr)
        sys.exit(1)
