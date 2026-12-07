#!/usr/bin/env python3
"""Изолированные проверки границ server backup, без доступа к рабочей БД."""

import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest import mock


MODULE = Path(__file__).resolve().parents[1] / "deploy/pilot/backup.py"
spec = importlib.util.spec_from_file_location("vps_backup", MODULE)
backup = importlib.util.module_from_spec(spec)
spec.loader.exec_module(backup)
NAME = "20261207T120000Z-0123456789ab.dump"


class BackupTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.release = self.root / "release"
        self.release.mkdir()
        (self.release / "go.mod").write_text("module isolated-test\n")
        (self.release / "go.sum").write_text("")
        for name in ("cmd", "internal", "migrations", "scripts"):
            (self.release / name).mkdir()
        (self.release / "cmd/main.go").write_text("package main\n")
        (self.release / "migrations/001_initial.sql").write_text("select 1;\n")
        (self.release / "scripts/pilot-check.sql").write_text("select 'check',0;\n")
        self.env_file = self.root / "pilot.env"
        self.env_file.write_text("")
        self.env = mock.patch.dict(os.environ, {"OWNER_DB_PASSWORD": "a" * 48,
                                  "APP_DB_PASSWORD": "b" * 48, "RELEASE_SHA": "c" * 40}, clear=True)
        self.env.start()
        self.addCleanup(self.env.stop)
        self.manager = backup.Backup(self.release, self.env_file, self.root / "copies")
        self.addCleanup(self.manager.lock.close)

    def pair(self):
        archive = self.manager.directory / NAME
        archive.write_bytes(b"not-a-real-dump")
        metadata = {"format": 2, "sha256": backup.digest(archive), "release_manifest": self.manager.release_manifest,
                    "tables": {"users": "1|e4d909c290d0fb1ca068ffaddf22cbd0"}, "checks": {"check": 0}}
        archive.with_suffix(".json").write_text(json.dumps(metadata))
        return archive, metadata

    def test_bad_digest_does_not_create_database(self):
        archive, _ = self.pair()
        archive.write_bytes(b"tampered")
        with mock.patch.object(self.manager, "run") as run:
            with self.assertRaisesRegex(RuntimeError, "Контрольная сумма"):
                self.manager.restore(NAME)
            run.assert_not_called()

    def test_wrong_code_revision_does_not_create_database(self):
        archive, metadata = self.pair()
        metadata["release_manifest"]["source_sha256"] = "d" * 64
        archive.with_suffix(".json").write_text(json.dumps(metadata))
        self.manager.release_manifest = backup.manifest(self.release, "c" * 40)
        with mock.patch.object(self.manager, "run") as run:
            with self.assertRaisesRegex(RuntimeError, "тот же SHA"):
                self.manager.restore(NAME)
            run.assert_not_called()

    def test_path_traversal_and_dump_symlink_are_rejected(self):
        with self.assertRaises(RuntimeError):
            self.manager.archive_path("../" + NAME)
        external = self.root / NAME
        external.write_bytes(b"outside")
        (self.manager.directory / NAME).symlink_to(external)
        with self.assertRaises(RuntimeError):
            self.manager.archive_path(NAME)
        with self.assertRaises(RuntimeError):
            self.manager.archive_path(str(external))

    def test_symlink_manifest_is_rejected(self):
        archive, _ = self.pair()
        manifest = archive.with_suffix(".json")
        manifest.unlink()
        manifest.symlink_to(self.env_file)
        with self.assertRaisesRegex(RuntimeError, "символической"):
            self.manager.restore(NAME)

    def test_subprocess_failure_never_copies_stderr_into_error(self):
        result = subprocess.CompletedProcess(["docker"], 2, stdout=b"", stderr=b"password=private-data")
        with mock.patch.object(backup.subprocess, "run", return_value=result):
            with self.assertRaises(RuntimeError) as error:
                self.manager.run(["docker", "example"])
        self.assertNotIn("private-data", str(error.exception))
        self.assertIn("кодом 2", str(error.exception))

    def test_fetch_never_overwrites_existing_local_pair(self):
        self.pair()
        with mock.patch.object(self.manager, "restic") as restic:
            with self.assertRaisesRegex(RuntimeError, "не перезаписаны"):
                self.manager.fetch("a" * 64, NAME)
            restic.assert_not_called()

    def test_failed_offsite_upload_does_not_report_success(self):
        observed = []
        snapshot_id = "00000003-0000001B-1"

        @contextlib.contextmanager
        def snapshot():
            observed.append("opened")
            yield snapshot_id
            observed.append("committed")

        def run(args, **kwargs):
            self.assertIn("--snapshot=" + snapshot_id, args)
            self.assertEqual(observed, ["opened"])
            kwargs["stdout"].write(b"dump-data")
            return b""

        def fingerprints(database=backup.DATABASE, snapshot=None):
            self.assertEqual(snapshot, snapshot_id)
            self.assertEqual(observed, ["opened"])
            return {"users": "0|d41d8cd98f00b204e9800998ecf8427e"}

        with mock.patch.object(self.manager, "offsite_config"), mock.patch.object(self.manager, "snapshot", snapshot), \
             mock.patch.object(self.manager, "run", side_effect=run), \
             mock.patch.object(self.manager, "require_schema"), \
             mock.patch.object(self.manager, "fingerprints", side_effect=fingerprints), \
             mock.patch.object(self.manager, "checks", return_value={"check": 0}), \
             mock.patch.object(self.manager, "restic", side_effect=RuntimeError("upload failed")):
            with self.assertRaisesRegex(RuntimeError, "upload failed"):
                self.manager.backup()
        self.assertEqual(observed, ["opened", "committed"])
        self.assertFalse((self.manager.directory / "last-success.json").exists())
        self.assertEqual(len(list(self.manager.directory.glob("*.dump"))), 1)
        self.assertEqual(len(list(self.manager.directory.glob("*.json"))), 1)
        self.assertFalse(list(self.manager.directory.glob("*.partial")))

    def test_snapshot_holder_is_terminated_when_backup_fails(self):
        holder = mock.Mock()
        holder.stdin = io.StringIO()
        holder.stdout = io.StringIO("00000003-0000001B-1\n")
        holder.poll.return_value = None
        holder.wait.return_value = 0
        selector = mock.MagicMock()
        selector.__enter__.return_value = selector
        selector.select.return_value = [object()]
        with mock.patch.object(backup.subprocess, "Popen", return_value=holder), \
             mock.patch.object(backup.selectors, "DefaultSelector", return_value=selector):
            with self.assertRaisesRegex(RuntimeError, "dump failed"):
                with self.manager.snapshot() as snapshot:
                    self.assertEqual(snapshot, "00000003-0000001B-1")
                    raise RuntimeError("dump failed")
        holder.terminate.assert_called_once()
        holder.wait.assert_called_once_with(timeout=10)
        self.assertTrue(holder.stdin.closed)
        self.assertTrue(holder.stdout.closed)

    def test_snapshot_is_committed_and_failed_holder_is_rejected(self):
        holder = mock.Mock()
        holder.stdin = io.StringIO()
        holder.stdout = io.StringIO("00000003-0000001B-1\n")
        holder.poll.return_value = 1
        holder.wait.return_value = 1
        selector = mock.MagicMock()
        selector.__enter__.return_value = selector
        selector.select.return_value = [object()]
        with mock.patch.object(backup.subprocess, "Popen", return_value=holder), \
             mock.patch.object(backup.selectors, "DefaultSelector", return_value=selector):
            with self.assertRaisesRegex(RuntimeError, "Держатель снимка"):
                with self.manager.snapshot():
                    pass
        holder.terminate.assert_not_called()
        holder.wait.assert_called_once_with(timeout=15)

    def test_restore_targets_new_database_and_keeps_production_unchanged(self):
        _, metadata = self.pair()
        result = subprocess.CompletedProcess(["docker"], 0, stdout=b"", stderr=b"")
        with mock.patch.object(self.manager, "run", return_value=b"") as run, \
             mock.patch.object(backup.subprocess, "run", return_value=result) as pg_restore, \
             mock.patch.object(self.manager, "fingerprints", return_value=metadata["tables"]), \
             mock.patch.object(self.manager, "checks", return_value={"check": 0}), \
             mock.patch.object(self.manager, "require_schema"), mock.patch.object(self.manager, "sql"), \
             mock.patch.object(self.manager, "smoke") as smoke, contextlib.redirect_stdout(io.StringIO()):
            report = self.manager.restore(NAME)
        database = report["database"]
        self.assertTrue(database.startswith("vps_restore_"))
        self.assertNotEqual(database, backup.DATABASE)
        self.assertIn(database, run.call_args.args[0])
        self.assertIn("--dbname=" + database, pg_restore.call_args.args[0])
        smoke.assert_called_once_with(database)
        self.assertTrue((self.manager.directory / (database + ".json")).exists())

    def test_retention_requires_explicit_acceptance(self):
        with mock.patch.object(self.manager, "restic") as restic:
            with self.assertRaisesRegex(RuntimeError, "accept-prune"):
                self.manager.retention(False)
            restic.assert_not_called()

    def test_offsite_cannot_be_a_local_directory_or_http_endpoint(self):
        for repository in ("/var/backups/restic", "s3:http://storage.example/bucket", "s3:https://127.0.0.1/bucket"):
            with self.subTest(repository=repository), mock.patch.dict(os.environ, {"RESTIC_REPOSITORY": repository}):
                with self.assertRaises(RuntimeError):
                    self.manager.offsite_config()

    def test_missing_storage_prevents_dump_creation(self):
        with mock.patch.object(self.manager, "snapshot") as snapshot:
            with self.assertRaises(RuntimeError):
                self.manager.backup()
            snapshot.assert_not_called()
        self.assertFalse(list(self.manager.directory.glob("*.dump")))

    def test_project_name_cannot_inject_docker_arguments(self):
        for project in ("", "../other", "--host=other", "prod;rm", "UpperCase"):
            with self.subTest(project=project), self.assertRaisesRegex(RuntimeError, "имя проекта"):
                backup.Backup(self.release, self.env_file, self.root / "other", project)

    def test_disposable_project_name_is_used_by_pg_commands(self):
        manager = backup.Backup(self.release, self.env_file, self.root / "other", "marshrutka-ci-123")
        self.addCleanup(manager.lock.close)
        args = manager.pg("psql", "-XqAt")
        self.assertEqual(args[args.index("--project-name") + 1], "marshrutka-ci-123")
        self.assertNotIn("marshrutka-pilot", args)


if __name__ == "__main__":
    unittest.main()
