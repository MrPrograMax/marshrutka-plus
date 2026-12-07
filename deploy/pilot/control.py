#!/usr/bin/env python3
"""Manage a pinned VPS pilot release; never deploy implicitly."""
import argparse
import contextlib
import datetime as dt
import fcntl
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
import sys
import time
import urllib.error
import urllib.request

SHA = re.compile(r"[0-9a-f]{40}")
HEX_SECRET = re.compile(r"[0-9a-f]{48,128}")
CI_URL = re.compile(r"https://github\.com/MrPrograMax/marshrutka-plus/actions/runs/[0-9]+")
DEFAULT_RELEASE = Path(__file__).resolve().parents[2]
BACKUP_DIRECTORY = Path("/var/backups/marshrutka-plus")
REQUIRED_CHECKS = {"overfull_dispatches", "active_bookings_in_closed_dispatches", "duplicate_running_vehicle",
                   "duplicate_running_driver", "missing_active_super", "pickup_after_departure"}


def backup_mode(value="offsite"):
    if value not in ("offsite", "local"):
        raise RuntimeError("BACKUP_MODE должен быть offsite или local; пустое значение недопустимо.")
    return value


def private_file(path):
    path = Path(path).absolute()
    if path.is_symlink() or not path.is_file():
        raise RuntimeError("Нужен обычный приватный файл конфигурации или подтверждения.")
    info = path.stat()
    if info.st_uid != os.geteuid() or info.st_mode & 0o077:
        raise RuntimeError("Приватный файл должен принадлежать запускающему пользователю и иметь права 0600.")
    return path


def read_env(path):
    result = {}
    for line in private_file(path).read_text(encoding="utf-8").splitlines():
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        key, separator, value = line.partition("=")
        if not separator or not re.fullmatch(r"[A-Z][A-Z0-9_]*", key) or key in result:
            raise RuntimeError("Неверный формат env-файла; ожидаются уникальные строки KEY=value.")
        if any(character in value for character in ("\x00", "\r", "\n")):
            raise RuntimeError("Неверный формат значения env-файла.")
        if value[:1] in ("'", '"'):
            if len(value) < 2 or value[-1] != value[0]:
                raise RuntimeError("Незавершённые кавычки в env-файле.")
            value = value[1:-1]
        result[key] = value
    return result


def read_json(path):
    value = json.loads(private_file(path).read_text(encoding="utf-8"))
    if not isinstance(value, dict):
        raise RuntimeError("Неверный формат файла подтверждения.")
    return value


def atomic_write(path, data):
    path = Path(path)
    if path.is_symlink():
        raise RuntimeError("Служебный файл не должен быть символической ссылкой.")
    temporary = path.with_name(path.name + "." + secrets.token_hex(6) + ".partial")
    try:
        descriptor = os.open(temporary, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
        with os.fdopen(descriptor, "wb") as stream:
            stream.write(data)
            stream.flush()
            os.fsync(stream.fileno())
        temporary.replace(path)
    finally:
        temporary.unlink(missing_ok=True)


def write_json(path, value):
    atomic_write(path, (json.dumps(value, ensure_ascii=False, indent=2) + "\n").encode())


def release_manifest(release, revision):
    specification = importlib.util.spec_from_file_location("vps_backup_manifest", Path(__file__).with_name("backup.py"))
    module = importlib.util.module_from_spec(specification)
    specification.loader.exec_module(module)
    return module.manifest(release, revision)


class Control:
    def __init__(self, release, env_file, project_name="marshrutka-pilot"):
        if project_name != "marshrutka-pilot":
            raise RuntimeError("Серверный контур использует project-name marshrutka-pilot.")
        self.release = Path(release).resolve(strict=True)
        self.env_file = private_file(env_file)
        self.directory = self.env_file.parent
        if self.directory.stat().st_uid != os.geteuid() or self.directory.stat().st_mode & 0o022:
            raise RuntimeError("Каталог настроек не должен быть доступен другим пользователям для записи.")
        self.config = read_env(self.env_file)
        self.project_name = project_name
        self.env = os.environ.copy()
        for key in ("DATABASE_URL", "PGPASSWORD", "PGPASSFILE", "PGSERVICE", "PGSERVICEFILE", "PGOPTIONS", "ADDUSER_PASSWORD"):
            self.env.pop(key, None)
        self.env.update(self.config)
        self.compose = ["docker", "compose", "--project-name", project_name, "--env-file", str(self.env_file),
                        "-f", str(self.release / "deploy/pilot/compose.yaml")]

    def run(self, args, *, input=None, env=None, timeout=600):
        try:
            result = subprocess.run(args, cwd=self.release, input=input, env=env or self.env,
                                    stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=timeout)
        except subprocess.TimeoutExpired:
            raise RuntimeError("Время административной операции истекло.") from None
        if result.returncode:
            # External stderr may contain credentials, DSNs or passenger data.
            raise RuntimeError(f"Операция {Path(args[0]).name} завершилась с кодом {result.returncode}.")
        return result.stdout.decode().strip()

    def require_root(self):
        if os.geteuid() != 0:
            raise RuntimeError("Изменения серверного контура выполняются через sudo.")

    @contextlib.contextmanager
    def locked(self):
        path = self.directory / "control.lock"
        if path.is_symlink():
            raise RuntimeError("Некорректный файл блокировки управления.")
        with path.open("a") as lock:
            os.chmod(path, 0o600)
            try:
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                raise RuntimeError("Другая операция управления ещё выполняется.") from None
            yield

    @contextlib.contextmanager
    def database_guard(self):
        directory = BACKUP_DIRECTORY
        if directory.is_symlink():
            raise RuntimeError("Некорректный каталог резервных копий.")
        directory.mkdir(mode=0o700, parents=True, exist_ok=True)
        if directory.stat().st_uid != os.geteuid() or directory.stat().st_mode & 0o077:
            raise RuntimeError("Каталог резервных копий должен принадлежать root и иметь права 0700.")
        lock_path = directory / ".backup.lock"
        if lock_path.is_symlink():
            raise RuntimeError("Некорректный файл блокировки копирования.")
        with lock_path.open("a") as lock:
            os.chmod(lock_path, 0o600)
            try:
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                raise RuntimeError("Резервная копия или восстановление ещё выполняется; версия не переключалась.") from None
            yield

    @property
    def revision(self):
        value = self.config.get("RELEASE_SHA", "")
        if not SHA.fullmatch(value):
            raise RuntimeError("RELEASE_SHA должен быть полным SHA Git из 40 символов.")
        return value

    @property
    def backup_mode(self):
        return backup_mode(self.config.get("BACKUP_MODE", "offsite"))

    def verify_release(self):
        revision = self.revision
        if self.release.stat().st_uid != os.geteuid() or self.release.stat().st_mode & 0o022:
            raise RuntimeError("Checkout версии должен принадлежать администратору и быть закрыт для чужой записи.")
        if self.run(["git", "rev-parse", "--show-toplevel"]) != str(self.release):
            raise RuntimeError("Для версии нужен отдельный Git checkout, а не вложенный каталог.")
        if self.run(["git", "rev-parse", "HEAD"]) != revision:
            raise RuntimeError("SHA исходного кода не совпал с RELEASE_SHA.")
        if self.run(["git", "status", "--porcelain", "--untracked-files=normal"]):
            raise RuntimeError("Checkout версии содержит незакоммиченные файлы.")
        for relative in ("deploy/pilot/control.py", "deploy/pilot/backup.py", "deploy/pilot/compose.yaml"):
            if not (self.release / relative).is_file():
                raise RuntimeError("В проверенном SHA отсутствует серверная конфигурация.")
        image = self.config.get("APP_IMAGE", "")
        if image != "marshrutka-plus:" + revision:
            raise RuntimeError("APP_IMAGE должен быть marshrutka-plus:<полный RELEASE_SHA>.")

    def verify_ci(self, evidence=None):
        evidence = evidence if evidence is not None else read_json(self.directory / "release-evidence.json")
        if evidence.get("revision") != self.revision or not isinstance(evidence.get("ci"), list):
            raise RuntimeError("Нужно подтверждение CI именно выбранной ревизии.")
        events = set()
        for run in evidence["ci"]:
            if not isinstance(run, dict) or run.get("status") != "completed" or run.get("conclusion") != "success" or not CI_URL.fullmatch(run.get("url", "")):
                raise RuntimeError("Подтверждение CI должно содержать успешные завершённые GitHub Actions runs.")
            events.add(run.get("event"))
        if not {"push", "pull_request"}.issubset(events):
            raise RuntimeError("Нужны успешные push и pull_request CI выбранного SHA.")
        return evidence

    def verify_config(self):
        self.backup_mode  # Reject unknown/explicitly empty modes before any external action.
        domain = self.config.get("DOMAIN", "")
        if (len(domain) > 253 or not re.fullmatch(r"(?=.{1,253}$)(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}", domain)
                or domain.endswith((".localhost", ".local", ".invalid", ".test"))):
            raise RuntimeError("DOMAIN должен содержать выбранное публичное DNS-имя без схемы и порта.")
        if not re.fullmatch(r"[^\s@]+@[^\s@]+\.[^\s@]+", self.config.get("ACME_EMAIL", "")):
            raise RuntimeError("Нужен ACME_EMAIL для выпуска сертификата.")
        passwords = [self.config.get(key, "") for key in ("POSTGRES_PASSWORD", "OWNER_DB_PASSWORD", "APP_DB_PASSWORD")]
        if any(not HEX_SECRET.fullmatch(value) for value in passwords) or len(set(passwords)) != 3:
            raise RuntimeError("Нужны три разных пароля БД из 48–128 lowercase hex символов.")
        if self.config.get("ADDUSER_PASSWORD", ""):
            raise RuntimeError("ADDUSER_PASSWORD не хранится постоянно в pilot.env.")

    def offsite_env(self):
        return read_env(self.directory / "backup.env")

    def verify_offsite(self):
        config = self.offsite_env()
        evidence = read_json(self.directory / "offsite-verified.json")
        repository_hash = hashlib.sha256(config.get("RESTIC_REPOSITORY", "").encode()).hexdigest()
        if (config.get("BACKUP_OFFSITE_CONFIRMED") != "1" or evidence.get("repository_sha256") != repository_hash
                or any(evidence.get(key) is not True for key in ("encrypted", "independent", "restore_verified"))):
            raise RuntimeError("Нужно подтверждение независимого зашифрованного хранилища и проверки восстановления.")
        try:
            checked = dt.datetime.fromisoformat(evidence["verified_at"].replace("Z", "+00:00"))
            age = dt.datetime.now(dt.timezone.utc) - checked
            if checked.tzinfo is None or age < dt.timedelta(0) or age > dt.timedelta(days=31):
                raise ValueError
        except (KeyError, TypeError, ValueError):
            raise RuntimeError("Проверка внешнего восстановления должна быть датирована последними 31 днями.") from None
        self.run_backup("offsite-check")

    def run_backup(self, command, *, release=None, env_file=None):
        release = Path(release or self.release)
        env_file = Path(env_file or self.env_file)
        source = read_env(env_file)
        mode = backup_mode(source.get("BACKUP_MODE", "offsite"))
        env = self.env.copy()
        env.pop("BACKUP_MODE", None)
        env.update(source)
        if mode == "offsite" or command in ("offsite-check", "fetch", "retention"):
            env.update(self.offsite_env())
        # A target release, backup.env or inherited shell must not change the active release's choice.
        env["BACKUP_MODE"] = mode
        return self.run([sys.executable, str(release / "deploy/pilot/backup.py"), "--release", str(release),
                         "--env-file", str(env_file), "--backup-dir", str(BACKUP_DIRECTORY),
                         "--project-name", self.project_name, command], env=env, timeout=1800)

    def verify_image(self):
        label = self.run(["docker", "image", "inspect", "--format", '{{index .Config.Labels "org.opencontainers.image.revision"}}', self.config["APP_IMAGE"]])
        if label != self.revision:
            raise RuntimeError("OCI revision образа не совпала с проверенным SHA.")

    def sql(self, query):
        env = self.env.copy()
        env["PGPASSWORD"] = self.config["OWNER_DB_PASSWORD"]
        return self.run(self.compose + ["exec", "-T", "-e", "PGPASSWORD", "-e", "PGHOST=127.0.0.1",
                        "-e", "PGUSER=marshrutka_owner", "-e", "PGDATABASE=marshrutka", "db",
                        "psql", "-XqAt", "-v", "ON_ERROR_STOP=1"], input=query.encode(), env=env)

    def check_database(self):
        expected = release_manifest(self.release, self.revision)["schema_versions"]
        rows = self.sql("SELECT version_id FROM (SELECT DISTINCT ON(version_id) version_id,is_applied "
                        "FROM goose_db_version WHERE version_id>0 ORDER BY version_id,id DESC) latest "
                        "WHERE is_applied ORDER BY version_id;")
        if [int(row) for row in rows.splitlines()] != expected:
            raise RuntimeError("Применённые миграции не соответствуют выбранной версии.")
        role = self.sql("SELECT count(*) FROM pg_roles WHERE rolname='marshrutka_app' AND NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole AND NOT rolreplication;")
        ddl = self.sql("SELECT (has_schema_privilege('marshrutka_app','public','CREATE') OR has_database_privilege('marshrutka_app','marshrutka','CREATE') OR pg_has_role('marshrutka_app','marshrutka_owner','MEMBER'))::int;")
        if role != "1" or ddl != "0":
            raise RuntimeError("Прикладная роль имеет недопустимые административные права.")
        rows = self.sql((self.release / "scripts/pilot-check.sql").read_text())
        checks = dict(row.split("|") for row in rows.splitlines())
        if set(checks) != REQUIRED_CHECKS or any(not value.isdigit() or int(value) for value in checks.values()):
            raise RuntimeError("Проверка рабочих инвариантов не пройдена.")
        return {key: int(value) for key, value in checks.items()}

    def validate(self, for_start=False, *, accepted_only=False, evidence=None):
        self.verify_config()
        self.verify_release()
        ci = self.verify_ci(evidence)
        if for_start or accepted_only:
            marker = private_file(self.directory / "deployed.sha").read_text().strip()
            current = self.current_record()
            if marker != self.revision or not current or current.get("revision") != self.revision:
                raise RuntimeError("Первый запуск не принят или маркер не совпал с версией.")
            if backup_mode(current.get("backup_mode", "offsite")) != self.backup_mode:
                raise RuntimeError("Режим резервных копий изменился после приёмки; требуется управляемое обновление.")
            if hashlib.sha256(self.env_file.read_bytes()).hexdigest() != current["env_sha256"]:
                raise RuntimeError("Настройки изменились после приёмки; требуется управляемое обновление.")
            self.verify_image()
            if for_start:
                self.check_database()
        elif self.backup_mode == "offsite":
            self.verify_offsite()
        return ci

    def build(self):
        self.require_root()
        with self.locked():
            self.verify_config()
            self.verify_release()
            self.verify_ci()
            self.run(self.compose + ["pull", "db", "caddy"], timeout=1800)
            self.run(["docker", "build", "--file", str(self.release / "deploy/pilot/Dockerfile"),
                      "--build-arg", "RELEASE_SHA=" + self.revision, "--tag", self.config["APP_IMAGE"], str(self.release)], timeout=1800)
            self.verify_image()
        print("Образ собран и сверён с выбранным SHA.")

    def status(self):
        state_path = self.directory / "deployment.json"
        state = read_json(state_path) if state_path.exists() else {}
        current = state.get("current") or {}
        if not isinstance(current, dict):
            raise RuntimeError("Повреждён манифест активной версии.")
        configured_mode = self.backup_mode
        accepted_mode = backup_mode(current.get("backup_mode", "offsite")) if current else None
        marker = self.directory / "deployed.sha"
        accepted = bool(marker.exists() and current
                        and private_file(marker).read_text().strip() == self.revision
                        and current.get("revision") == self.revision
                        and accepted_mode == configured_mode
                        and current.get("env_sha256") == hashlib.sha256(self.env_file.read_bytes()).hexdigest()
                        and not (self.directory / "maintenance.json").exists())
        services = []
        try:
            output = self.run(self.compose + ["ps", "--all", "--format", "json"])
            items = json.loads(output) if output.startswith("[") else [json.loads(row) for row in output.splitlines()]
            services = [{key: item.get(key, "") for key in ("Service", "State", "Health")} for item in items]
        except (RuntimeError, ValueError):
            services = [{"State": "unavailable"}]
        return {"configured_revision": self.revision, "deployed_revision": current.get("revision"),
                "configured_backup_mode": configured_mode, "accepted_backup_mode": accepted_mode,
                "accepted": accepted,
                "maintenance": (self.directory / "maintenance.json").exists(), "services": services}

    def verify_layout(self):
        if self.release.parent.name != "releases" or self.release.name != self.revision:
            raise RuntimeError("Развёртывание использует /opt/marshrutka-plus/releases/<полный SHA>.")

    def current_record(self):
        path = self.directory / "deployment.json"
        if not path.exists():
            if (self.directory / "deployed.sha").exists():
                raise RuntimeError("Найден маркер без манифеста развёртывания.")
            return None
        record = read_json(path).get("current")
        if not isinstance(record, dict) or not SHA.fullmatch(record.get("revision", "")):
            raise RuntimeError("Повреждён манифест активной версии.")
        active = private_file(self.directory / "active.env")
        if hashlib.sha256(active.read_bytes()).hexdigest() != record.get("env_sha256"):
            raise RuntimeError("Сохранённая конфигурация активной версии не совпала с манифестом.")
        return record

    def ensure_admin(self):
        count = self.sql("SELECT count(*) FROM users WHERE active AND role='super';")
        if count == "0":
            password_file = self.directory / "initial-admin-password"
            if not password_file.exists():
                atomic_write(password_file, (secrets.token_urlsafe(24) + "\n").encode())
            env = self.env.copy()
            env["ADDUSER_PASSWORD"] = private_file(password_file).read_text().strip()
            self.run(self.compose + ["--profile", "tools", "run", "--rm", "-T", "-e", "ADDUSER_PASSWORD", "adduser",
                     "-login=pilot-admin", "-role=super", "-name=Администратор"], env=env)

    def probe_https(self):
        deadline = time.monotonic() + 180
        while True:
            try:
                with urllib.request.urlopen("https://" + self.config["DOMAIN"] + "/healthz", timeout=5) as response:
                    if response.status == 200 and response.geturl() == "https://" + self.config["DOMAIN"] + "/healthz":
                        return
            except (urllib.error.URLError, OSError):
                pass
            if time.monotonic() >= deadline:
                raise RuntimeError("HTTPS /healthz не прошёл проверку сертификата и готовности.")
            time.sleep(2)

    def activate(self, current, ci):
        data = self.env_file.read_bytes()
        record = {"revision": self.revision, "release": str(self.release), "image": self.config["APP_IMAGE"],
                  "backup_mode": self.backup_mode,
                  "schema_sha256": release_manifest(self.release, self.revision)["schema_sha256"],
                  "env_sha256": hashlib.sha256(data).hexdigest(), "ci_evidence": ci}
        if current:
            atomic_write(self.directory / "previous.env", private_file(self.directory / "active.env").read_bytes())
        atomic_write(self.directory / "active.env", data)
        link = self.release.parent.parent / "current"
        if link.exists() and not link.is_symlink():
            raise RuntimeError("Путь current должен быть ссылкой на каталог версии.")
        temporary = link.with_name("current." + secrets.token_hex(6) + ".partial")
        temporary.symlink_to(self.release, target_is_directory=True)
        temporary.replace(link)
        write_json(self.directory / "deployment.json", {"current": record, "previous": current})
        atomic_write(self.directory / "deployed.sha", (self.revision + "\n").encode())
        (self.directory / "maintenance.json").unlink(missing_ok=True)

    def maintenance(self):
        try:
            self.run(self.compose + ["stop", "--timeout", "20", "caddy", "app"], timeout=60)
        except RuntimeError:
            pass
        (self.directory / "deployed.sha").unlink(missing_ok=True)
        write_json(self.directory / "maintenance.json", {"revision": self.revision, "reason": "deployment_failed"})

    def deploy(self, accept_first=False):
        self.require_root()
        with self.locked():
            ci = self.validate()
            self.verify_layout()
            self.verify_image()
            current = self.current_record()
            if not current and not accept_first:
                raise RuntimeError("Первый запуск требует --accept-first-deploy после проверки всех условий готовности.")
            if current:
                old = Control(current["release"], self.directory / "active.env", self.project_name)
                if old.revision != current["revision"]:
                    raise RuntimeError("Конфигурация активной версии содержит другой SHA.")
                old.verify_release()
                self.run_backup("backup", release=old.release, env_file=old.env_file)
            with self.database_guard():
                try:
                    if current:
                        old.run(old.compose + ["stop", "--timeout", "30", "caddy", "app"])
                    self.run(self.compose + ["up", "-d", "--no-build", "--pull", "never", "--wait", "--wait-timeout", "120", "db"])
                    self.run(self.compose + ["--profile", "tools", "run", "--rm", "-T", "migrate", "up"])
                    self.sql("GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO marshrutka_app; GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO marshrutka_app;")
                    self.ensure_admin()
                    self.check_database()
                    self.run(self.compose + ["up", "-d", "--no-build", "--pull", "never", "--wait", "--wait-timeout", "180", "app", "caddy"])
                    self.probe_https()
                    self.activate(current, ci)
                except BaseException:
                    self.maintenance()
                    raise
        print("Версия принята: HTTPS и проверки БД пройдены. Включение systemd/timer выполняется после приёмки.")

    def rollback(self):
        self.require_root()
        with self.locked():
            current = self.current_record()
            state = read_json(self.directory / "deployment.json")
            previous = state.get("previous")
            if not current or not isinstance(previous, dict):
                raise RuntimeError("Нет сохранённой предыдущей версии для отката.")
            active = Control(current["release"], self.directory / "active.env", self.project_name)
            active.verify_release()
            target = Control(previous["release"], self.directory / "previous.env", self.project_name)
            if target.release.parent != self.release.parent or target.revision != previous.get("revision"):
                raise RuntimeError("Предыдущая версия не относится к этому контуру.")
            if release_manifest(target.release, target.revision)["schema_sha256"] != current["schema_sha256"]:
                raise RuntimeError("Схема изменилась: откат бинаря запрещён; требуется согласованное восстановление.")
            ci = target.validate(evidence=previous.get("ci_evidence"))
            target.verify_layout()
            target.verify_image()
            target.check_database()
            self.run_backup("backup", release=Path(current["release"]), env_file=self.directory / "active.env")
            target_data = private_file(self.directory / "previous.env").read_bytes()
            with self.database_guard():
                try:
                    self.run(self.compose + ["stop", "--timeout", "30", "caddy", "app"])
                    atomic_write(self.env_file, target_data)
                    target = Control(target.release, self.env_file, self.project_name)
                    target.run(target.compose + ["up", "-d", "--no-build", "--pull", "never", "--wait", "--wait-timeout", "180", "app", "caddy"])
                    target.probe_https()
                    write_json(self.directory / "release-evidence.json", ci)
                    target.activate(current, ci)
                except BaseException:
                    self.maintenance()
                    raise
        print("Предыдущий бинарь принят; схема и рабочие данные сохранены.")


def main():
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--release", default=str(DEFAULT_RELEASE))
    parser.add_argument("--env-file", default="/etc/marshrutka-plus/pilot.env")
    parser.add_argument("--project-name", default="marshrutka-pilot")
    commands = parser.add_subparsers(dest="command", required=True)
    validation = commands.add_parser("validate").add_mutually_exclusive_group()
    validation.add_argument("--for-start", action="store_true")
    validation.add_argument("--accepted-only", action="store_true")
    for name in ("status", "check", "build", "rollback"):
        commands.add_parser(name)
    commands.add_parser("deploy").add_argument("--accept-first-deploy", action="store_true")
    args = parser.parse_args()
    control = Control(args.release, args.env_file, args.project_name)
    if args.command == "validate":
        control.validate(args.for_start, accepted_only=args.accepted_only)
        print("Конфигурация и подтверждения готовы" + ("; запуск принят, БД проверена." if args.for_start else "."))
    elif args.command == "status":
        print(json.dumps(control.status(), ensure_ascii=False, indent=2))
    elif args.command == "check":
        control.validate()
        control.verify_image()
        print(json.dumps(control.check_database(), ensure_ascii=False, indent=2))
    elif args.command == "build":
        control.build()
    elif args.command == "deploy":
        control.deploy(args.accept_first_deploy)
    elif args.command == "rollback":
        control.rollback()


if __name__ == "__main__":
    try:
        main()
    except (RuntimeError, OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError) as error:
        message = str(error) if isinstance(error, RuntimeError) else "Ошибка файлов, формата или внешней команды управления."
        print("Ошибка: " + message, file=sys.stderr)
        sys.exit(1)
