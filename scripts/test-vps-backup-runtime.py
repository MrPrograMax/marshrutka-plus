#!/usr/bin/env python3
"""PG16/Compose integration in a disposable CI project; local encrypted Restic is not offsite."""

import argparse
import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import secrets
import sys


MODULE = Path(__file__).resolve().parents[1] / "deploy/pilot/backup.py"
spec = importlib.util.spec_from_file_location("vps_backup_runtime", MODULE)
backup = importlib.util.module_from_spec(spec)
spec.loader.exec_module(backup)


class LocalEncryptedTestBackup(backup.Backup):
    """Only this isolated test permits a local encrypted repository instead of S3."""

    def __init__(self, *args, test_state, **kwargs):
        self.test_state = test_state
        self.write_after_snapshot = False
        super().__init__(*args, **kwargs)

    def offsite_config(self):
        repository = Path(os.environ["RESTIC_REPOSITORY"]).resolve()
        if repository.parent != self.test_state or repository.name != "encrypted-test-repository":
            raise RuntimeError("Test repository must be inside the disposable CI directory.")
        backup.require_private_file(Path(os.environ["RESTIC_PASSWORD_FILE"]))

    def offsite_check(self):
        self.restic("cat", "config")
        print("LOCAL encrypted test repository is accessible; independent offsite is not being tested.")

    @contextlib.contextmanager
    def snapshot(self):
        with super().snapshot() as snapshot:
            if self.write_after_snapshot:
                # A second committed connection writes after the exported snapshot.
                self.sql("INSERT INTO public.backup_snapshot_probe VALUES (2,'[test] written after snapshot');")
            yield snapshot


def require_test_scope(args):
    state = Path(args.state).resolve(strict=True)
    env_file = Path(args.env_file).resolve(strict=True)
    release = Path(args.release).resolve(strict=True)
    if not state.name.startswith("marshrutka-vps-runtime.") or state.stat().st_mode & 0o077:
        raise RuntimeError("Use only the private temporary directory created by test-vps-runtime.sh.")
    if env_file.parent != state or env_file.name != "pilot.env" or env_file.stat().st_mode & 0o077:
        raise RuntimeError("Synthetic test env must be a private pilot.env inside the disposable directory.")
    if not re.fullmatch(r"marshrutka-ci-[a-z0-9][a-z0-9-]{0,48}", args.project_name):
        raise RuntimeError("Only the disposable marshrutka-ci Compose project is allowed.")
    if args.image != "marshrutka-vps-ci:" + args.project_name:
        raise RuntimeError("Only the disposable runtime test image is allowed.")
    values = {}
    for line in env_file.read_text().splitlines():
        key, value = line.split("=", 1)
        if key in values or not re.fullmatch(r"[A-Z_]+", key):
            raise RuntimeError("Invalid synthetic env format.")
        values[key] = value
    if values.get("DOMAIN") != "pilot.invalid" or values.get("APP_IMAGE") != args.image:
        raise RuntimeError("The runtime harness must use the synthetic pilot.invalid configuration.")
    if not re.fullmatch(r"[0-9a-f]{40}", values.get("RELEASE_SHA", "")):
        raise RuntimeError("A full test revision is required.")
    for key in ("POSTGRES_PASSWORD", "OWNER_DB_PASSWORD", "APP_DB_PASSWORD", "ADDUSER_PASSWORD"):
        if not re.fullmatch(r"[0-9a-f]{48}", values.get(key, "")):
            raise RuntimeError("Synthetic test credentials must contain 48 generated hex characters.")
    return state, env_file, release, values


def exercise_local_storage(state, release, values, project_name):
    """Use the production local-backup branch against the same disposable PG16."""
    local_env = state / "local-only.env"
    local_values = dict(values, BACKUP_MODE="local")
    local_env.write_text("".join(f"{key}={value}\n" for key, value in local_values.items()))
    local_env.chmod(0o600)
    os.environ.update(values)
    # The canonical env file must win even when the caller's mode disagrees.
    os.environ["BACKUP_MODE"] = "offsite"
    for key in ("RESTIC_REPOSITORY", "RESTIC_PASSWORD_FILE", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "BACKUP_OFFSITE_CONFIRMED"):
        os.environ.pop(key, None)
    manager = backup.Backup(release, local_env, state / "local-only-copies", project_name)
    try:
        if manager.storage_mode != "local":
            raise RuntimeError("Local backup mode must come from the canonical env file.")
        manager.sql("CREATE TABLE public.backup_local_probe (id integer PRIMARY KEY, label text NOT NULL); "
                    "INSERT INTO public.backup_local_probe VALUES (1,'[test] local-only backup');")
        source_before = manager.fingerprints()
        archive = manager.backup()
        metadata = json.loads(archive.with_suffix(".json").read_text())
        success = json.loads((manager.directory / "last-success.json").read_text())
        if (metadata.get("storage_mode") != "local" or success.get("storage_mode") != "local"
                or success.get("offsite_snapshot") is not None):
            raise RuntimeError("A local backup must not claim an independent copy.")
        if metadata["sha256"] != backup.digest(archive) or metadata["tables"] != source_before:
            raise RuntimeError("The local dump and metadata do not match the live source snapshot.")
        if (state / "backup.env").exists() or (state / "offsite-verified.json").exists():
            raise RuntimeError("The local test must not invent external storage configuration or evidence.")
        report = manager.restore(archive.name)
        restored = report["database"]
        if manager.sql("SELECT id FROM public.backup_local_probe ORDER BY id;", restored) != "1":
            raise RuntimeError("The local restore did not recover its passenger-data probe.")
        if manager.fingerprints() != source_before:
            raise RuntimeError("Local restoration modified the source database.")
        manager.run(manager.pg("dropdb", restored, database="postgres"))
        manager.sql("DROP TABLE public.backup_local_probe;")
        print("Native BACKUP_MODE=local without S3/Restic configuration, dump/JSON and separate PG16 restore: passed")
        print("Restored local application /healthz, unchanged source and no offsite success claim: passed")
    finally:
        manager.lock.close()


def main():
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    for key in ("state", "env-file", "project-name", "image", "release"):
        parser.add_argument("--" + key, required=True)
    args = parser.parse_args()
    state, env_file, release, values = require_test_scope(args)
    os.environ.update(values)
    repository = state / "encrypted-test-repository"
    password_file = state / "restic-password"
    wrong_password_file = state / "wrong-restic-password"
    for path in (password_file, wrong_password_file):
        path.write_text(secrets.token_urlsafe(48) + "\n")
        path.chmod(0o600)
    os.environ.update(RESTIC_REPOSITORY=str(repository), RESTIC_PASSWORD_FILE=str(password_file),
                      RESTIC_CACHE_DIR=str(state / "restic-cache"))
    manager = LocalEncryptedTestBackup(release, env_file, state / "copies", args.project_name, test_state=state)
    try:
        manager.restic("init")
        manager.offsite_check()
        wrong_env = os.environ.copy()
        wrong_env["RESTIC_PASSWORD_FILE"] = str(wrong_password_file)
        try:
            manager.run(["restic", "cat", "config"], env=wrong_env)
        except RuntimeError:
            pass
        else:
            raise RuntimeError("Encrypted test repository accepted an incorrect password.")
        manager.sql("CREATE TABLE public.backup_snapshot_probe (id integer PRIMARY KEY, label text NOT NULL); "
                    "INSERT INTO public.backup_snapshot_probe VALUES (1,'[test] before snapshot');")
        manager.write_after_snapshot = True
        archive = manager.backup()
        original_digest = backup.digest(archive)
        source_count = manager.sql("SELECT count(*) FROM public.backup_snapshot_probe;")
        if source_count != "2":
            raise RuntimeError("The concurrent post-snapshot write did not commit in the source database.")
        metadata = json.loads(archive.with_suffix(".json").read_text())
        probe_fingerprint = metadata["tables"]["backup_snapshot_probe"]
        if not probe_fingerprint.startswith("1|"):
            raise RuntimeError("Backup fingerprints did not use the exported transaction snapshot.")
        success = json.loads((manager.directory / "last-success.json").read_text())
        original_manifest_digest = backup.digest(archive.with_suffix(".json"))
        recovery = LocalEncryptedTestBackup(release, env_file, state / "recovery-copies", args.project_name, test_state=state)
        try:
            with contextlib.redirect_stdout(io.StringIO()):
                recovery.fetch(success["offsite_snapshot"], archive.name, source_directory=manager.directory)
            recovered_archive = recovery.directory / archive.name
            if backup.digest(recovered_archive) != original_digest:
                raise RuntimeError("Encrypted repository download into the recovery directory changed the archive.")
            if backup.digest(recovered_archive.with_suffix(".json")) != original_manifest_digest:
                raise RuntimeError("Encrypted repository download changed the recovery manifest.")
            if backup.digest(archive) != original_digest or backup.digest(archive.with_suffix(".json")) != original_manifest_digest:
                raise RuntimeError("Recovery download modified the original local pair.")
            report = recovery.restore(recovered_archive.name)
            restored = report["database"]
            restored_rows = recovery.sql("SELECT id FROM public.backup_snapshot_probe ORDER BY id;", restored)
            if restored_rows != "1":
                raise RuntimeError("Restored data differs from the exported pre-write snapshot.")
            if manager.sql("SELECT count(*) FROM public.backup_snapshot_probe;") != "2":
                raise RuntimeError("Restoration modified the working source database.")
            if backup.digest(archive) != original_digest or backup.digest(archive.with_suffix(".json")) != original_manifest_digest:
                raise RuntimeError("Restoration modified the original local pair.")
            manager.run(manager.pg("dropdb", restored, database="postgres"))
        finally:
            recovery.lock.close()
        manager.sql("DROP TABLE public.backup_snapshot_probe;")
        print("Real PostgreSQL 16 exported snapshot, concurrent write, dump, table fingerprints and restore: passed")
        print("Restored application /healthz and unchanged source database: passed")
        print("LOCAL encrypted Restic, wrong-key rejection, pair download and integrity: passed")
        print("Different recovery directory fetch/restore with preserved original pair: passed")
        print("This isolated local repository does NOT verify independent offsite storage or public HTTPS.")
    finally:
        manager.lock.close()
    exercise_local_storage(state, release, values, args.project_name)


if __name__ == "__main__":
    try:
        main()
    except (RuntimeError, OSError, ValueError, KeyError) as error:
        message = str(error) if isinstance(error, RuntimeError) else "Runtime backup integration failed; diagnostic output withheld."
        print(message, file=sys.stderr)
        sys.exit(1)
