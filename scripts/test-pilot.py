#!/usr/bin/env python3
"""Приёмочная проверка отдельного пилота: живой бэкап, восстановление и откат."""

import argparse
import base64
import html
import http.cookiejar
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request


ROOT = Path(__file__).resolve().parents[1]


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def token():
    return base64.b32encode(secrets.token_bytes(20)).decode().rstrip("=")


def field(body, name):
    match = re.search(r'name="' + re.escape(name) + r'" value="([^"]*)"', body)
    if not match:
        raise AssertionError("В форме нет поля " + name)
    return html.unescape(match.group(1))


def main():
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--state", required=True, help="НОВЫЙ каталог одноразового тестового экземпляра")
    parser.add_argument("--pg-bin", required=True)
    parser.add_argument("--app-port", type=int, default=18082)
    parser.add_argument("--db-port", type=int, default=55434)
    args = parser.parse_args()
    state = Path(args.state).resolve()
    if state.exists():
        raise RuntimeError("Тест создаёт только новый каталог: существующие данные не используются.")
    base = [sys.executable, str(ROOT / "scripts/pilot.py"), "--state", str(state), "--pg-bin", args.pg_bin,
            "--app-port", str(args.app_port), "--db-port", str(args.db_port)]
    secret_values = []

    def clean(text):
        for value in secret_values:
            text = text.replace(value, "[REDACTED]")
        return text

    def cli(*commands, success=True):
        result = subprocess.run(base + list(commands), cwd=ROOT, text=True, capture_output=True, timeout=600)
        if (result.returncode == 0) != success:
            raise AssertionError(clean(result.stderr + result.stdout))
        return result.stdout

    jar = http.cookiejar.CookieJar()
    client = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar), NoRedirect())
    url = f"http://127.0.0.1:{args.app_port}"

    def request(path, values=None, expected=200):
        data = urllib.parse.urlencode(values).encode() if values is not None else None
        try:
            response = client.open(url + path, data=data, timeout=10)
        except urllib.error.HTTPError as error:
            response = error
        with response:
            body = response.read().decode()
            if response.code != expected:
                raise AssertionError(f"HTTP {path}: {response.code}, ожидался {expected}")
            return body, response.headers.get("Location")

    def command_key(page, action):
        body, _ = request(page)
        for form in re.findall(r"<form\b.*?</form>", body, re.S):
            if 'action="' + action + '"' in form:
                return field(form, "command_key")
        raise AssertionError("Нет формы " + action)

    def booking(index, direction="arrival"):
        return {"request_key": token(), "direction": direction, "airline": "Y7", "number": "103" if direction == "arrival" else "104",
                "flight_date": "2026-11-20", "scheduled": "15:30", "seats": "1", "region": "center",
                "customer_name": f"[test] Пассажир {index}", "phone": f"+7900000{index:04}", "dropoff": "[test] Ленинский 1"}

    def sql(query, database=None, app=False, success=True):
        config = json.loads((state / "instance.json").read_text())
        env = os.environ.copy()
        for key in ("PGHOSTADDR", "PGSERVICE", "PGSERVICEFILE", "PGOPTIONS"):
            env.pop(key, None)
        env.update(PGHOST="127.0.0.1", PGPORT=str(args.db_port), PGUSER="pilot_app" if app else "pilot_owner",
                   PGPASSWORD=(state / ("app-password" if app else "owner-password")).read_text().strip(),
                   PGDATABASE=database or config["database"], PGCONNECT_TIMEOUT="5")
        result = subprocess.run([str(Path(args.pg_bin) / "psql"), "-XqAt", "-v", "ON_ERROR_STOP=1"], input=query,
                                env=env, text=True, capture_output=True, timeout=30)
        if (result.returncode == 0) != success:
            raise AssertionError(clean(result.stderr))
        return result.stdout.strip()

    report = {"phases": []}
    writer_stop = threading.Event()
    writer = None
    try:
        print("1/8 — новый экземпляр и прикладной пользователь без прав суперпользователя", flush=True)
        cli("up")
        secret_values.extend((state / name).read_text().strip() for name in ("owner-password", "app-password", "admin-password"))
        status = json.loads(cli("status"))
        assert status["application_running"] and status["database_running"] and status["application_healthy"]
        assert sql("SELECT rolsuper FROM pg_roles WHERE rolname=current_user;", app=True) == "f"
        sql("CREATE TABLE should_not_exist(id int);", app=True, success=False)
        for name in ("owner-password", "app-password", "admin-password"):
            assert (state / name).stat().st_mode & 0o777 == 0o600
        request("/login", {"login": "admin", "password": "admin12345"})
        assert not list(jar), "В пилот попала dev-учётка"
        request("/login", {"login": "pilot-admin", "password": secret_values[2]}, expected=303)
        assert list(jar)
        report["phases"].append("isolated startup and least privilege")

        print("2/8 — заявки обоих направлений, парк, подачи, квитанции и журнал", flush=True)
        for index, capacity in ((1, 4), (2, 8)):
            request("/drivers", {"command_key": command_key("/fleet?view=drivers", "/drivers"),
                                "name": f"[test] Водитель {index}", "phone": f"+7900000010{index}"}, expected=303)
            request("/vehicles", {"command_key": command_key("/fleet", "/vehicles"), "plate": f"[test] А00{index}АА24",
                                 "name": "[test] Тестовый автобус", "capacity": str(capacity)}, expected=303)
            body, _ = request(f"/vehicles/{index}/edit")
            request(f"/vehicles/{index}/edit", {"version": field(body, "version"), "plate": f"[test] А00{index}АА24",
                                               "name": "[test] Тестовый автобус", "capacity": str(capacity),
                                               "default_driver_id": str(index)}, expected=303)
        forms = [booking(1), booking(2, "departure")]
        flights = [request("/bookings", values, expected=303)[1] for values in forms]
        assert flights[0] != flights[1]
        request("/bookings", forms[0], expected=303)
        request(flights[0] + "/dispatches", {"command_key": command_key(flights[0], flights[0] + "/dispatches"),
                                              "vehicle_id": "1", "driver_id": "1"}, expected=303)
        body, _ = request("/bookings/1/edit")
        request("/bookings/1/dispatch", {"dispatch_id": "1", "version": field(body, "version")}, expected=303)
        for status_name in ("confirmed", "no_show"):
            body, _ = request("/bookings/1/edit")
            request("/bookings/1/status", {"status": status_name, "version": field(body, "version")}, expected=303)
        body, _ = request("/bookings/1/edit")
        correction = forms[0].copy()
        correction.update(version=field(body, "version"), status="confirmed", reason="[test] Пассажир подошёл")
        request("/bookings/1/edit", correction, expected=303)
        allocation = {"command_key": command_key(flights[1], flights[1] + "/allocate")}
        request(flights[1] + "/allocate", allocation)
        assert sql("SELECT count(*) FROM bookings WHERE dispatch_id IS NOT NULL;") == "2"
        assert sql("SELECT count(*) FROM booking_status_corrections;") == "1"
        assert int(sql("SELECT count(*) FROM command_receipts;")) >= 6
        assert sql("SELECT count(*) FROM booking_requests;") == "2"
        assert int(sql("SELECT count(*) FROM audit_events;")) > 5
        cli("check")
        report["phases"].append("both directions, assignments, receipts and corrections")

        print("3/8 — согласованный бэкап во время поступления новых заявок", flush=True)
        writer_results, writer_errors = [], []

        def write_bookings():
            index = 100
            try:
                while not writer_stop.is_set():
                    request("/bookings", booking(index), expected=303)
                    writer_results.append(index)
                    index += 1
                    time.sleep(0.015)
            except BaseException as error:
                writer_errors.append(str(error))

        writer = threading.Thread(target=write_bookings)
        writer.start()
        archive = Path(cli("backup").strip().split("Бэкап: ", 1)[1])
        writer_stop.set()
        writer.join(timeout=15)
        assert not writer.is_alive() and not writer_errors and len(writer_results) > 0, writer_errors
        metadata = json.loads(archive.with_suffix(".json").read_text())
        report["bookings_written_during_backup"] = len(writer_results)
        report["snapshot_booking_count"] = int(metadata["tables"]["bookings"].split("|")[0])
        assert int(sql("SELECT count(*) FROM bookings;")) >= report["snapshot_booking_count"]
        report["phases"].append("live consistent snapshot")

        print("4/8 — восстановление, сверка всех таблиц и запуск приложения", flush=True)
        restored, _ = json.JSONDecoder().raw_decode(cli("restore", str(archive)))
        assert restored["tables_match"] and restored["application_health"] == "ok"
        assert json.loads((state / "instance.json").read_text())["database"] == "pilot"
        assert sql("SELECT count(*) FROM booking_status_corrections;", restored["database"]) == "1"
        assert sql("SELECT count(*) FROM booking_requests;", restored["database"]) == metadata["tables"]["booking_requests"].split("|")[0]
        report["restore_database"] = restored["database"]
        report["phases"].append("restore matches all tables and starts application")

        print("5/8 — повреждённая копия отклоняется до создания базы", flush=True)
        broken = state / "backups" / "corrupted-test.dump"
        shutil.copyfile(archive, broken)
        shutil.copyfile(archive.with_suffix(".json"), broken.with_suffix(".json"))
        with broken.open("ab") as stream:
            stream.write(b"corrupted")
        databases_before = sql("SELECT datname FROM pg_database ORDER BY datname;", "postgres")
        cli("restore", str(broken), success=False)
        assert sql("SELECT datname FROM pg_database ORDER BY datname;", "postgres") == databases_before
        report["phases"].append("corruption rejected before restore")

        print("6/8 — сверка и явное переключение на восстановленную копию", flush=True)
        preview = cli("activate", restored["database"])
        assert "Переключение ещё не выполнено" in preview
        assert json.loads((state / "instance.json").read_text())["database"] == "pilot"
        old_count = sql("SELECT count(*) FROM bookings;", "pilot")
        cli("activate", restored["database"], "--accept-snapshot")
        assert sql("SELECT count(*) FROM bookings;", "pilot") == old_count
        request("/login", {"login": "pilot-admin", "password": secret_values[2]}, expected=303)
        for flight in flights:
            body, _ = request(flight)
            assert "[test] Пассажир" in body
        request("/bookings", forms[0], expected=303)
        request(flights[1] + "/allocate", allocation)
        assert sql("SELECT count(*) FROM bookings;") == str(report["snapshot_booking_count"])
        request("/bookings", booking(999), expected=303)
        assert sql("SELECT count(*) FROM bookings;") == str(report["snapshot_booking_count"] + 1)
        cli("check")
        report["phases"].append("restored workflow and retries work, old database preserved")

        print("7/8 — обновление и откат бинаря без отката схемы или потери данных", flush=True)
        current = json.loads((state / "instance.json").read_text())["current"]
        cli("up")
        assert json.loads((state / "instance.json").read_text())["current"] != current
        cli("rollback")
        assert json.loads((state / "instance.json").read_text())["current"] == current
        assert sql("SELECT count(*) FROM bookings;") == str(report["snapshot_booking_count"] + 1)
        report["phases"].append("upgrade and compatible binary rollback preserve data")

        print("8/8 — проверка старых нарушений и остановка с сохранением данных", flush=True)
        sql("UPDATE bookings SET seats=99 WHERE id=1;")
        cli("check", success=False)
        sql("UPDATE bookings SET seats=1 WHERE id=1;")
        cli("check")
        report["phases"].append("preflight detects overcapacity")
        report["success"] = True
        (state / "acceptance.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
        print(json.dumps(report, ensure_ascii=False, indent=2), flush=True)
    finally:
        writer_stop.set()
        if writer:
            writer.join(timeout=15)
        if (state / "instance.json").exists():
            cli("down")
            stopped = json.loads(cli("status"))
            assert not stopped["application_running"] and not stopped["database_running"] and not stopped["application_healthy"]


if __name__ == "__main__":
    main()
