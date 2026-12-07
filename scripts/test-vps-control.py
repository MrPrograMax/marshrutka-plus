#!/usr/bin/env python3
"""Exercise VPS deployment refusals without Docker, PostgreSQL or network access."""
import datetime as dt
import fcntl
import hashlib
import importlib.util
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest import mock

SOURCE = Path(__file__).resolve().parents[1]
SPEC = importlib.util.spec_from_file_location("vps_control", SOURCE / "deploy/pilot/control.py")
control = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(control)
REAL_RUN = control.Control.run
REVISION = "a" * 40
PREVIOUS = "b" * 40


class ControlTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(prefix="vps-control-test-")
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.release = self.make_release(REVISION)
        self.settings = self.root / "etc"
        self.settings.mkdir(mode=0o700)
        self.env_file = self.settings / "pilot.env"
        self.write_env(self.env_file, REVISION)
        self.backup_config = {"RESTIC_REPOSITORY": "s3:https://storage.example.org/bucket/pilot", "BACKUP_OFFSITE_CONFIRMED": "1"}
        control.atomic_write(self.settings / "backup.env", "\n".join(key + "=" + value for key, value in self.backup_config.items()).encode())
        self.evidence = self.ci_evidence(REVISION)
        control.write_json(self.settings / "release-evidence.json", self.evidence)
        self.offsite = {"repository_sha256": hashlib.sha256(self.backup_config["RESTIC_REPOSITORY"].encode()).hexdigest(),
                        "encrypted": True, "independent": True, "restore_verified": True,
                        "verified_at": dt.datetime.now(dt.timezone.utc).isoformat()}
        control.write_json(self.settings / "offsite-verified.json", self.offsite)
        self.calls = []
        self.fail_migration = False
        self.bad_image = False
        self.bad_git_sha = False
        self.dirty = False
        owner = self

        def fake_run(instance, args, **kwargs):
            owner.calls.append(args)
            if args[:2] == ["git", "rev-parse"]:
                if args[-1] == "--show-toplevel":
                    return str(instance.release)
                return "c" * 40 if owner.bad_git_sha else instance.revision
            if args[:2] == ["git", "status"]:
                return " M internal/changed.go" if owner.dirty else ""
            if args[:3] == ["docker", "image", "inspect"]:
                return "wrong" if owner.bad_image else instance.revision
            if owner.fail_migration and args[-2:] == ["migrate", "up"]:
                raise RuntimeError("Synthetic migration failed")
            return ""

        self.addCleanup(mock.patch.stopall)
        mock.patch.object(control.Control, "run", fake_run).start()
        mock.patch.object(control.Control, "require_root", return_value=None).start()
        mock.patch.object(control.Control, "run_backup", return_value="").start()
        mock.patch.object(control, "release_manifest", side_effect=lambda path, sha: {"schema_sha256": "schema1", "schema_versions": [1]}).start()
        mock.patch.object(control, "BACKUP_DIRECTORY", self.root / "backups").start()
        self.instance = control.Control(self.release, self.env_file)

    def make_release(self, revision):
        path = self.root / "opt" / "releases" / revision
        (path / "deploy/pilot").mkdir(mode=0o700, parents=True)
        for name in ("control.py", "backup.py", "compose.yaml"):
            (path / "deploy/pilot" / name).write_text("fixture")
        (path / "scripts").mkdir()
        (path / "scripts/pilot-check.sql").write_text("fixture invariant query")
        return path.resolve()

    def write_env(self, path, revision):
        value = {"DOMAIN": "pilot.example.org", "ACME_EMAIL": "admin@example.org", "RELEASE_SHA": revision,
                 "APP_IMAGE": "marshrutka-plus:" + revision, "POSTGRES_PASSWORD": "1" * 48,
                 "OWNER_DB_PASSWORD": "2" * 48, "APP_DB_PASSWORD": "3" * 48}
        control.atomic_write(path, "\n".join(key + "=" + item for key, item in value.items()).encode())

    def ci_evidence(self, revision):
        return {"revision": revision, "ci": [{"event": event, "status": "completed", "conclusion": "success",
                "url": "https://github.com/MrPrograMax/marshrutka-plus/actions/runs/123"} for event in ("push", "pull_request")]}

    def active_record(self):
        old_release = self.make_release(PREVIOUS)
        active = self.settings / "active.env"
        self.write_env(active, PREVIOUS)
        record = {"revision": PREVIOUS, "release": str(old_release), "image": "marshrutka-plus:" + PREVIOUS,
                  "schema_sha256": "schema1", "env_sha256": hashlib.sha256(active.read_bytes()).hexdigest(),
                  "ci_evidence": self.ci_evidence(PREVIOUS)}
        control.write_json(self.settings / "deployment.json", {"current": record, "previous": None})
        control.atomic_write(self.settings / "deployed.sha", (PREVIOUS + "\n").encode())
        return record

    def assert_no_app_start(self):
        self.assertFalse(any("up" in args and "app" in args for args in self.calls))

    def test_env_is_data_and_private_file_required(self):
        path = self.settings / "data.env"
        target = self.root / "must-not-be-created"
        control.atomic_write(path, ("VALUE=$(touch " + str(target) + ")\n").encode())
        self.assertIn("$(touch", control.read_env(path)["VALUE"])
        self.assertFalse(target.exists())
        path.chmod(0o644)
        with self.assertRaises(RuntimeError):
            control.read_env(path)

    def test_symlink_config_is_refused(self):
        link = self.settings / "linked.env"
        link.symlink_to(self.env_file)
        with self.assertRaises(RuntimeError):
            control.Control(self.release, link)

    def test_missing_domain_refuses_before_subprocess(self):
        self.instance.config["DOMAIN"] = ""
        with self.assertRaisesRegex(RuntimeError, "DOMAIN"):
            self.instance.deploy(True)
        self.assertEqual(self.calls, [])

    def test_wrong_git_revision_or_dirty_source_is_refused(self):
        self.bad_git_sha = True
        with self.assertRaisesRegex(RuntimeError, "SHA"):
            self.instance.verify_release()
        self.bad_git_sha = False
        self.dirty = True
        with self.assertRaisesRegex(RuntimeError, "незакоммиченные"):
            self.instance.verify_release()
        self.assert_no_app_start()

    def test_other_revision_and_failed_ci_are_refused(self):
        with self.assertRaises(RuntimeError):
            self.instance.verify_ci(self.ci_evidence(PREVIOUS))
        self.evidence["ci"][0]["conclusion"] = "failure"
        with self.assertRaises(RuntimeError):
            self.instance.verify_ci(self.evidence)
        self.assert_no_app_start()

    def test_changed_offsite_destination_and_stale_drill_are_refused(self):
        self.offsite["repository_sha256"] = "0" * 64
        control.write_json(self.settings / "offsite-verified.json", self.offsite)
        with self.assertRaises(RuntimeError):
            self.instance.verify_offsite()
        self.offsite["repository_sha256"] = hashlib.sha256(self.backup_config["RESTIC_REPOSITORY"].encode()).hexdigest()
        self.offsite["verified_at"] = (dt.datetime.now(dt.timezone.utc) - dt.timedelta(days=32)).isoformat()
        control.write_json(self.settings / "offsite-verified.json", self.offsite)
        with self.assertRaises(RuntimeError):
            self.instance.verify_offsite()

    def test_first_deploy_requires_explicit_acceptance(self):
        with self.assertRaisesRegex(RuntimeError, "accept-first-deploy"):
            self.instance.deploy()
        self.assertFalse(any("up" in args or "stop" in args for args in self.calls))
        self.assertFalse((self.release.parent.parent / "current").exists())

    def test_image_revision_mismatch_never_starts_app(self):
        self.bad_image = True
        with self.assertRaisesRegex(RuntimeError, "OCI"):
            self.instance.deploy(True)
        self.assert_no_app_start()

    def test_backup_failure_preserves_running_release(self):
        self.active_record()
        def backup(command, **kwargs):
            if command == "backup":
                raise RuntimeError("offsite unavailable")
            return ""
        with mock.patch.object(self.instance, "run_backup", side_effect=backup):
            with self.assertRaisesRegex(RuntimeError, "offsite unavailable"):
                self.instance.deploy()
        self.assertFalse(any("stop" in args or "up" in args for args in self.calls))
        self.assertEqual((self.settings / "deployed.sha").read_text().strip(), PREVIOUS)
        self.assertFalse((self.settings / "maintenance.json").exists())

    def test_migration_failure_leaves_maintenance_without_app_start(self):
        self.fail_migration = True
        with self.assertRaisesRegex(RuntimeError, "migration failed"):
            self.instance.deploy(True)
        self.assert_no_app_start()
        self.assertFalse((self.settings / "deployed.sha").exists())
        self.assertEqual(control.read_json(self.settings / "maintenance.json")["reason"], "deployment_failed")
        self.assertFalse((self.release.parent.parent / "current").exists())

    def test_shared_backup_lock_prevents_schema_changes(self):
        directory = control.BACKUP_DIRECTORY
        directory.mkdir(mode=0o700)
        with (directory / ".backup.lock").open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            with self.assertRaisesRegex(RuntimeError, "восстановление"):
                self.instance.deploy(True)
        self.assertFalse(any("up" in args or "stop" in args for args in self.calls))

    def test_for_start_requires_accepted_sha_and_unchanged_config(self):
        record = self.active_record()
        with self.assertRaises(RuntimeError):
            self.instance.validate(True)
        control.atomic_write(self.settings / "deployed.sha", (REVISION + "\n").encode())
        record["revision"] = REVISION
        control.write_json(self.settings / "deployment.json", {"current": record, "previous": None})
        with self.assertRaisesRegex(RuntimeError, "Настройки изменились"):
            self.instance.validate(True)
        self.assert_no_app_start()

    def accept_current_fixture(self):
        data = self.env_file.read_bytes()
        control.atomic_write(self.settings / "active.env", data)
        record = {"revision": REVISION, "release": str(self.release), "image": "marshrutka-plus:" + REVISION,
                  "schema_sha256": "schema1", "env_sha256": hashlib.sha256(data).hexdigest(), "ci_evidence": self.evidence}
        control.write_json(self.settings / "deployment.json", {"current": record, "previous": None})
        control.atomic_write(self.settings / "deployed.sha", (REVISION + "\n").encode())

    def test_expired_restore_drill_does_not_block_accepted_restart(self):
        self.accept_current_fixture()
        self.offsite["verified_at"] = (dt.datetime.now(dt.timezone.utc) - dt.timedelta(days=32)).isoformat()
        control.write_json(self.settings / "offsite-verified.json", self.offsite)
        with mock.patch.object(self.instance, "run_backup", side_effect=RuntimeError("storage offline")) as backup, mock.patch.object(self.instance, "check_database") as database:
            self.instance.validate(accepted_only=True)
            self.instance.validate(for_start=True)
        backup.assert_not_called()
        database.assert_called_once()
        with self.assertRaisesRegex(RuntimeError, "31"):
            self.instance.deploy()
        self.assert_no_app_start()

    def test_storage_outage_blocks_new_deploy_but_not_accepted_restart(self):
        self.accept_current_fixture()
        with mock.patch.object(self.instance, "run_backup", side_effect=RuntimeError("storage offline")):
            self.instance.validate(accepted_only=True)
            with mock.patch.object(self.instance, "check_database"):
                self.instance.validate(for_start=True)
            with self.assertRaisesRegex(RuntimeError, "storage offline"):
                self.instance.deploy()
        self.assertFalse(any("up" in args or "stop" in args for args in self.calls))

    def test_privileged_runtime_role_is_refused(self):
        with mock.patch.object(self.instance, "sql", side_effect=["1", "1", "1"]):
            with self.assertRaisesRegex(RuntimeError, "административные права"):
                self.instance.check_database()

    def test_accepted_first_deploy_records_only_after_health(self):
        with mock.patch.object(self.instance, "ensure_admin"), mock.patch.object(self.instance, "check_database"), mock.patch.object(self.instance, "probe_https") as health, mock.patch("builtins.print"):
            self.instance.deploy(True)
        health.assert_called_once()
        self.assertEqual((self.settings / "deployed.sha").read_text().strip(), REVISION)
        self.assertEqual((self.release.parent.parent / "current").resolve(), self.release)
        self.assertEqual((self.settings / "active.env").stat().st_mode & 0o777, 0o600)
        record = control.read_json(self.settings / "deployment.json")
        self.assertEqual(record["current"]["revision"], REVISION)
        self.assertIsNone(record["previous"])
        self.assertNotIn("POSTGRES_PASSWORD", str(record))

    def test_same_schema_update_and_rollback_preserve_previous_configuration(self):
        self.active_record()
        with mock.patch.object(control.Control, "ensure_admin"), mock.patch.object(control.Control, "check_database"), mock.patch.object(control.Control, "probe_https"), mock.patch("builtins.print"):
            self.instance.deploy()
            self.assertEqual(control.read_json(self.settings / "deployment.json")["current"]["revision"], REVISION)
            self.instance.rollback()
        state = control.read_json(self.settings / "deployment.json")
        self.assertEqual(state["current"]["revision"], PREVIOUS)
        self.assertEqual(state["previous"]["revision"], REVISION)
        self.assertEqual(control.read_env(self.env_file)["RELEASE_SHA"], PREVIOUS)
        self.assertEqual(control.read_env(self.settings / "previous.env")["RELEASE_SHA"], REVISION)

    def test_health_failure_never_commits_release_marker(self):
        with mock.patch.object(self.instance, "ensure_admin"), mock.patch.object(self.instance, "check_database"), mock.patch.object(self.instance, "probe_https", side_effect=RuntimeError("certificate invalid")):
            with self.assertRaisesRegex(RuntimeError, "certificate invalid"):
                self.instance.deploy(True)
        self.assertFalse((self.settings / "deployed.sha").exists())
        self.assertFalse((self.settings / "deployment.json").exists())
        self.assertTrue((self.settings / "maintenance.json").exists())

    def test_initial_admin_password_is_saved_private_and_not_in_argv(self):
        captured = {}
        def capture(args, **kwargs):
            captured["args"] = args
            captured["environment"] = kwargs["env"]
            return ""
        with mock.patch.object(self.instance, "sql", return_value="0"), mock.patch.object(self.instance, "run", side_effect=capture):
            self.instance.ensure_admin()
        password_file = self.settings / "initial-admin-password"
        self.assertEqual(password_file.stat().st_mode & 0o777, 0o600)
        self.assertGreaterEqual(len(password_file.read_text().strip()), 24)
        self.assertNotIn(password_file.read_text().strip(), " ".join(captured["args"]))
        self.assertEqual(captured["environment"]["ADDUSER_PASSWORD"], password_file.read_text().strip())

    def test_external_error_does_not_disclose_stderr(self):
        result = subprocess.CompletedProcess(["docker"], 1, b"secret-dsn", b"secret-dsn")
        with mock.patch("subprocess.run", return_value=result):
            with self.assertRaises(RuntimeError) as raised:
                REAL_RUN(self.instance, ["docker", "inspect"])
        self.assertNotIn("secret-dsn", str(raised.exception))

    def test_schema_changing_rollback_is_refused_before_backup_or_stop(self):
        current = self.active_record()
        older = self.make_release("c" * 40)
        self.write_env(self.settings / "previous.env", "c" * 40)
        previous = {"revision": "c" * 40, "release": str(older), "ci_evidence": self.ci_evidence("c" * 40)}
        control.write_json(self.settings / "deployment.json", {"current": current, "previous": previous})
        before = self.env_file.read_bytes()
        with mock.patch.object(control, "release_manifest", return_value={"schema_sha256": "different"}):
            with self.assertRaisesRegex(RuntimeError, "Схема изменилась"):
                self.instance.rollback()
        self.assertEqual(self.env_file.read_bytes(), before)
        self.assertFalse(any("stop" in args or "up" in args for args in self.calls))


if __name__ == "__main__":
    unittest.main()
