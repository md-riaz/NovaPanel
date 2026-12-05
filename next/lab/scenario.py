"""Black-box Starter Panel acceptance; runs only inside the isolated lab."""

import base64
import http.cookiejar
import json
import os
from pathlib import Path
import re
import secrets
import signal
import socket
import sqlite3
import ssl
import subprocess
import sys
from tempfile import NamedTemporaryFile
import time
import urllib.error
import urllib.parse
import urllib.request


BASE = "http://127.0.0.1:8183"
STATIC, PHP, MOVED = "static.lab.test", "php.lab.test", "moved.lab.test"
RUNTIME = Path("/var/lib/novapanel/runtime")
EXECUTOR_SOCKET = "/run/novapanel-runtime/host.sock"
STATE = RUNTIME / ".lab-scenario.json"
PEBBLE_CA = "/lab/pebble-certs/pebble.minica.pem"
SITE_CA = "/run/novapanel-lab-site-ca.pem"
BROWSER = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))


def request(path, status=200, *, method="GET", payload=None, token=None, key=None, browser=False):
    headers = {} if browser else {"Accept": "application/json"}
    body = None
    if payload is not None:
        if browser:
            headers["Content-Type"] = "application/x-www-form-urlencoded"
            body = urllib.parse.urlencode(payload).encode()
        else:
            headers["Content-Type"] = "application/json"
            body = json.dumps(payload).encode()
    if token:
        headers["Authorization"] = "Bearer " + token
    if key:
        headers["Idempotency-Key"] = key
    spec = urllib.request.Request(BASE + path, data=body, headers=headers, method=method)
    try:
        response = (BROWSER.open if browser else urllib.request.urlopen)(spec, timeout=10)
    except urllib.error.HTTPError as error:
        response = error
    with response:
        assert response.status == status, f"{method} {path}: expected {status}, got {response.status}"
        value = response.read()
        if browser:
            return response.geturl(), value.decode()
        return json.loads(value) if value and response.headers.get_content_type() == "application/json" else value


def executor_ready():
    try:
        with socket.socket(socket.AF_UNIX) as conn:
            conn.settimeout(0.25)
            conn.connect(EXECUTOR_SOCKET)
            return True
    except OSError:
        return False


def ready():
    for _ in range(120):
        try:
            request("/up")
            if executor_ready():
                return
        except (OSError, AssertionError):
            pass
        time.sleep(0.25)
    raise AssertionError("dashboard or executor did not start")


def command(*args, input=None, env=None, cwd=None, umask=-1, check=True):
    result = subprocess.run(args, capture_output=True, input=input, env=env, cwd=cwd, umask=umask, timeout=30)
    if check:
        assert not result.returncode, f"{args[0]} failed ({result.returncode})"
    return result.stdout


def console(*args, password=None):
    env = dict(line.split("=", 1) for line in Path("/etc/novapanel/novapanel.env").read_text().splitlines() if line)
    env["PATH"] = "/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
    try:
        result = subprocess.run(
            ("setpriv", "--reuid", "novapanel-web", "--regid", "novapanel-app", "--clear-groups", "--no-new-privs", "novapanel", *args),
            capture_output=True, input=password, env=env, cwd="/var/lib/novapanel/app", umask=0o007, timeout=30)
        if result.returncode == 0:
            return result.stdout.decode().strip()
        failure, stderr = f"exit {result.returncode}", result.stderr
    except subprocess.TimeoutExpired as error:
        failure, stderr = "timed out", error.stderr or b""
    except OSError:
        failure, stderr = "could not start", b""
    stderr = stderr.decode(errors="replace")
    key = env.get("APP_KEY", "")
    for secret in (key, key.removeprefix("base64:"), (password or b"").rstrip(b"\r\n").decode(errors="replace")):
        if secret:
            stderr = stderr.replace(secret, "[redacted]")
    stderr = re.sub(r"[0-9a-fA-F]{32,}", "[redacted]", stderr)
    stderr = " ".join(re.sub(r"[\x00-\x1f\x7f-\x9f]", " ", stderr).split())
    raise AssertionError(f"{args[0]} failed ({failure}): {stderr or 'no stderr'}")


def wait_job(token, job, status="succeeded"):
    for _ in range(300):
        job = request("/v1/jobs/" + job["id"], token=token)
        if job["status"] != "queued":
            assert job["status"] == status, f"{job['kind']}: expected {status}, got {job['status']}: {job.get('message', '')}"
            print(job["kind"], job["id"], status, flush=True)
            return job
        time.sleep(0.3)
    raise AssertionError(f"job never finished: {job['id']}")


def mutate(token, method, path, payload=None, *, key=None, status="succeeded"):
    job = request(path, 202, token=token, method=method, payload=payload, key=key or secrets.token_hex(16))
    return wait_job(token, job, status) if status else job


def publish(token, site, name, content):
    return mutate(token, "PUT", f"/v1/sites/{site}/files", {"path": name, "content": base64.b64encode(content.encode()).decode()})


def site_response(domain, name, https=False, status=None):
    port = 443 if https else 80
    options = ("--cacert", SITE_CA) if https else ()
    address = f"{'https' if https else 'http'}://{domain}/{name}"
    common = ("curl", "--noproxy", "*", "--max-time", "10", "--resolve", f"{domain}:{port}:127.0.0.1", *options)
    if status is not None:
        assert command(*common, "-sS", "-o", "/dev/null", "-w", "%{http_code}", address).decode() == str(status)
        return None
    return command(*common, "-fsS", address).decode()


def certificate_serial(domain):
    context = ssl.create_default_context(cafile=SITE_CA)
    with socket.create_connection(("127.0.0.1", 443), timeout=10) as raw, context.wrap_socket(raw, server_hostname=domain) as peer:
        return peer.getpeercert()["serialNumber"]


def until(check, description, seconds=10):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        if check():
            return
        time.sleep(0.05)
    raise AssertionError(description)


def config_recovery(token, site):
    path = f"/v1/sites/{site}/files"
    config = Path(f"/etc/nginx/conf.d/novapanel-starter-{site}.conf")
    descriptor = RUNTIME / "state" / f"{site}.json"
    journal = RUNTIME / "state/pending.json"
    supervisor = ("supervisorctl", "-c", "/lab/supervisor.conf")
    gate = Path("/run/novapanel-lab-nginx-gate")
    paused = Path("/run/novapanel-lab-nginx-paused")
    payload = {"path": "index.html", "content": base64.b64encode(b"crash-recovered").decode()}
    before, prior_config = descriptor.read_bytes(), config.read_bytes()
    current = site_response(STATIC, "")
    assert not journal.exists() and not paused.exists()
    os.mkfifo(gate, 0o600)
    try:
        job = mutate(token, "PUT", path, payload, key="config-crash", status=None)
        until(lambda: paused.exists() and paused.read_text().strip().isdigit(), "executor did not reach Nginx validation")
        assert int(paused.read_text()) > 1
        recorded = json.loads(journal.read_bytes())
        assert recorded["Before"] == json.loads(before)
        assert recorded["After"]["LastJob"] == recorded["After"]["Release"] == job["id"]
        assert job["id"] in config.read_text() and descriptor.read_bytes() == before
        assert site_response(STATIC, "") == current
        command(*supervisor, "signal", "KILL", "worker")
        until(lambda: b"EXITED" in command(*supervisor, "status", "worker", check=False),
              "worker did not exit after SIGKILL")
        command(*supervisor, "signal", "KILL", "executor")
        until(lambda: command(*supervisor, "status", "worker", "executor", check=False).count(b"EXITED") == 2,
              "worker and executor did not exit after SIGKILL")
    finally:
        gate.unlink(missing_ok=True)
        if paused.exists():
            pid = paused.read_text().strip()
            if pid.isdigit() and int(pid) > 1:
                try:
                    os.kill(int(pid), signal.SIGKILL)
                except ProcessLookupError:
                    pass
            paused.unlink()
    assert journal.exists()
    assert request("/v1/jobs/" + job["id"], token=token)["status"] == "queued"
    release = RUNTIME / "content" / site / "releases" / job["id"]
    stage = release.stat()
    assert (release / "index.html").read_bytes() == b"crash-recovered"
    command(*supervisor, "start", "executor")
    until(executor_ready, "restarted executor did not finish recovery and bind its socket", seconds=30)
    assert not journal.exists() and descriptor.read_bytes() == before
    assert site_response(STATIC, "") == current and config.read_bytes() == prior_config
    command(*supervisor, "start", "worker")
    wait_job(token, job)
    assert mutate(token, "PUT", path, payload, key="config-crash")["id"] == job["id"]
    assert site_response(STATIC, "") == "crash-recovered"
    replayed = release.stat()
    assert (stage.st_ino, stage.st_mtime_ns) == (replayed.st_ino, replayed.st_mtime_ns)
    print("SIGKILL during config publication: journal recovered, same job completed, staged release reused", flush=True)

    command(*supervisor, "stop", "worker")
    rollback = {"path": "index.html", "content": base64.b64encode(b"candidate-must-roll-back").decode()}
    job = mutate(token, "PUT", path, rollback, status=None)
    before, prior_config = descriptor.read_bytes(), config.read_bytes()
    prior_probe = site_response(STATIC, "_novapanel_starter_health")
    probe = f"{site}:{job['id']}:"
    with NamedTemporaryFile(dir="/etc/nginx/conf.d", prefix="novapanel-lab-probe-", suffix=".conf") as fixture:
        # This valid HTTP-level filter changes just the candidate health response.
        fixture.write(f"sub_filter_types *;\nsub_filter '{probe}' 'lab-rejected-probe';\n".encode())
        fixture.flush()
        command(*supervisor, "start", "worker")
        until(lambda: site_response(STATIC, "_novapanel_starter_health") == "lab-rejected-probe"
              and site_response(STATIC, "") == "candidate-must-roll-back",
              "Nginx never served the candidate with the deliberately rejected probe")
        assert journal.exists() and descriptor.read_bytes() == before
        wait_job(token, job, "failed")
        assert config.read_bytes() == prior_config and descriptor.read_bytes() == before and not journal.exists()
        assert site_response(STATIC, "_novapanel_starter_health") == prior_probe
        assert site_response(STATIC, "") == "crash-recovered"
    publish(token, site, "index.html", current)
    assert site_response(STATIC, "") == current
    print("real Nginx reload followed by probe failure: prior config and release restored", flush=True)


def bootstrap_owner():
    email = "owner@lab.test"
    password = secrets.token_urlsafe(24)
    console("owner:bootstrap", email, password=(password + "\n").encode())
    return email, password


def bootstrap_smoke():
    with subprocess.Popen(
        ("setpriv", "--reuid", "novapanel-worker", "--regid", "novapanel-app", "--groups", "novapanel-worker",
         "--no-new-privs", sys.executable, "-c",
         "import sqlite3, sys; db = sqlite3.connect(sys.argv[1]); "
         "assert db.execute('PRAGMA journal_mode').fetchone() == ('wal',); "
         "db.execute('SELECT id FROM identity_owners').fetchall(); print('ready', flush=True); sys.stdin.read()",
         os.environ["PANEL_DB_PATH"]), stdin=subprocess.PIPE, stdout=subprocess.PIPE,
        cwd="/var/lib/novapanel/app", umask=0o007,
    ) as peer:
        try:
            assert peer.stdout.readline() == b"ready\n", "worker SQLite connection did not open"
            bootstrap_owner()
        finally:
            peer.stdin.close()
    print("owner bootstrap with worker SQLite connection verified", flush=True)


def exercise():
    email, password = bootstrap_owner()
    _, token = console("token:create", "lab", "sites:read,sites:write,jobs:read").split()
    read_id, read_token = console("token:create", "read-only", "sites:read").split()
    assert request("/sites", browser=True)[0] == BASE + "/login"
    login = request("/login", browser=True)[1]
    fields = {"email": email, "password": password}
    request("/login", 419, method="POST", payload=fields, browser=True)
    assert request("/login", method="POST", payload=dict(fields, _token=re.search(r'name="_token" value="([^"]+)"', login)[1]), browser=True)[0] == BASE + "/sites"
    request("/v1/sites", 401, browser=True)
    assert request("/v1/sites", token=read_token) == []
    request("/v1/sites", 403, method="POST", key="scope", token=read_token, payload={"domain": STATIC, "workload": "static"})
    console("token:revoke", read_id)
    request("/v1/sites", 401, token=read_token)
    print("owner login, CSRF and token scopes verified", flush=True)

    create = {"domain": STATIC, "workload": "static"}
    first = mutate(token, "POST", "/v1/sites", create, key="create-static")
    static = first["site_id"]
    php = mutate(token, "POST", "/v1/sites", {"domain": PHP, "workload": "php"})["site_id"]
    request("/v1/sites", 409, method="POST", key="create-static", token=token, payload={"domain": MOVED, "workload": "static"})
    a = f"/v1/sites/{static}"
    b = f"/v1/sites/{php}"
    publish(token, static, "index.html", "static-original")
    config_recovery(token, static)
    published = publish(token, static, "assets/proof.txt", "backup-original")
    release_file = RUNTIME / "content" / static / "releases" / published["id"] / "index.html"
    assert release_file.is_file()
    original_release = RUNTIME / "content" / static / "releases" / first["id"]
    original_stat = original_release.stat()
    descriptor = RUNTIME / "state" / f"{static}.json"
    config = Path(f"/etc/nginx/conf.d/novapanel-starter-{static}.conf")
    files = (descriptor, config)
    before = [(file.read_bytes(), file.stat().st_ino) for file in files]
    replay_frame = json.dumps({"job_id": first["id"], "intent": {
        "kind": "create_site", "site_id": static, "domain": STATIC, "workload": "static",
    }}).encode()
    # Send a second delivery as the exact worker identity to the real executor.
    response = command(
        "setpriv", "--reuid", "novapanel-worker", "--regid", "novapanel-app", "--groups", "novapanel-worker",
        "python3", "-c",
        "import socket,sys; s=socket.socket(socket.AF_UNIX); "
        "s.connect('/run/novapanel-runtime/host.sock'); s.sendall(sys.stdin.buffer.read()); "
        "s.shutdown(socket.SHUT_WR); sys.stdout.buffer.write(s.makefile('rb').read())",
        input=replay_frame,
    )
    assert not json.loads(response).get("code")
    stat = original_release.stat()
    assert (stat.st_ino, stat.st_mtime_ns) == (original_stat.st_ino, original_stat.st_mtime_ns)
    assert [(file.read_bytes(), file.stat().st_ino) for file in files] == before
    assert site_response(STATIC, "") == "static-original"
    print("duplicate privileged delivery preserved the active release", flush=True)
    script = ('<?php echo (PHP_SAPI === "fpm-fcgi" && !is_readable("' + str(release_file)
              + '") && !is_readable("/var/lib/novapanel/app/panel.sqlite")) ? "php-isolated" : "isolation-failed";')
    publish(token, php, "probe.php", script)
    assert site_response(PHP, "probe.php") == "php-isolated"
    assert site_response(STATIC, "") == "static-original"
    site_response("localhost", "up", status=404)
    assert Path("/var/lib/novapanel/app/panel.sqlite").is_file()
    php_account = "np" + php[:30]
    command("setpriv", "--reuid", php_account, "--regid", php_account, "--clear-groups", "/bin/sh", "-c",
            'test ! -r "$1" && test ! -r /var/lib/novapanel/app/panel.sqlite && test ! -w "$2"', "check",
            str(release_file), str(RUNTIME / "content" / php / "releases"))
    command("setpriv", "--reuid", "novapanel-web", "--regid", "novapanel-app", "--clear-groups", "/bin/sh", "-c",
            'test ! -r "$1" && test ! -w /run/novapanel-runtime/host.sock', "check", str(release_file))
    request(a + "/files", 422, token=token, method="PUT", key="traversal", payload={"path": "../escape", "content": "eA=="})
    site_response(STATIC, "missing?secret=lab-redaction-sentinel", status=404)
    log = mutate(token, "POST", a + "/logs")["output"]
    php_log = mutate(token, "POST", b + "/logs")["output"]
    assert "GET [withheld] 404" in log and "lab-redaction-sentinel" not in log and "GET [withheld] 404" not in php_log
    backup = mutate(token, "POST", a + "/backups")["id"]
    request(b + "/restore", 404, token=token, method="POST", key="cross-site-restore", payload={"backup_id": backup})
    publish(token, static, "index.html", "static-mutated")
    publish(token, static, "assets/proof.txt", "backup-mutated")
    assert site_response(STATIC, "assets/proof.txt") == "backup-mutated"

    with NamedTemporaryFile(dir="/etc/nginx/conf.d", prefix="novapanel-lab-", suffix=".conf") as collision:
        collision.write(f"server {{ listen 127.0.0.1:80; server_name {MOVED}; return 204; }}\n".encode())
        collision.flush()
        mutate(token, "PATCH", a + "/domain", {"domain": MOVED}, status="failed")
        assert site_response(STATIC, "") == "static-mutated"
        assert request(a, token=token)["domain"] == STATIC
    # Rolling back the rejected candidate may have loaded the fixture into the
    # live Nginx workers. Unlinking its file does not unload that generation.
    command("/usr/sbin/nginx", "-t")
    command("/usr/sbin/nginx", "-s", "reload")

    def collision_cleared():
        try:
            return site_response(MOVED, "_novapanel_starter_health") == "novapanel-starter"
        except AssertionError:
            return False

    until(collision_cleared, "Nginx still serves the removed domain collision fixture")
    assert site_response(STATIC, "") == "static-mutated"
    print("removed domain-collision fixture and observed Nginx default vhost", flush=True)
    mutate(token, "PATCH", a + "/domain", {"domain": MOVED})
    mutate(token, "POST", a + "/restore", {"backup_id": backup})
    assert request(a, token=token)["domain"] == MOVED
    assert site_response(MOVED, "") == "static-original"
    assert site_response(MOVED, "assets/proof.txt") == "backup-original"
    history = request("/v1/jobs?site_id=" + static, token=token)
    assert all(job["site_id"] == static for job in history)
    assert {"backup_site", "restore_site", "read_logs"} <= {job["kind"] for job in history}
    assert all(not job.get("output") for job in history if job["kind"] == "read_logs")

    mutate(token, "POST", a + "/dns/check")
    assert request(a, token=token)["dns"] == "ready"
    ca = command("curl", "-fsS", "--noproxy", "*", "--cacert", PEBBLE_CA, "https://localhost:15000/roots/0")
    Path(SITE_CA).write_bytes(ca)
    mutate(token, "POST", a + "/tls/issue")
    assert site_response(MOVED, "", https=True) == "static-original"
    prior = certificate_serial(MOVED)
    mutate(token, "POST", a + "/tls/renew")
    assert certificate_serial(MOVED) != prior
    assert site_response(MOVED, "", https=True) == "static-original"

    disposable = mutate(token, "POST", "/v1/sites", {"domain": "delete.lab.test", "workload": "static"})["site_id"]
    backup_deleted = mutate(token, "POST", f"/v1/sites/{disposable}/backups")["id"]
    mutate(token, "DELETE", f"/v1/sites/{disposable}")
    request(f"/v1/sites/{disposable}", 404, token=token)
    request(f"/v1/sites/{disposable}/restore", 404, token=token, method="POST", key="removed-restore", payload={"backup_id": backup_deleted})
    assert request("/v1/jobs/" + backup_deleted, token=token)["kind"] == "backup_site"
    assert (RUNTIME / "backups" / f"{disposable}-{backup_deleted}.tar.gz").is_file()

    supervisor = ("supervisorctl", "-c", "/lab/supervisor.conf")
    command(*supervisor, "stop", "worker")
    pending = mutate(token, "POST", a + "/dns/check", status=None)
    assert request("/v1/jobs/" + pending["id"], token=token)["status"] == "queued"
    command(*supervisor, "start", "worker")
    wait_job(token, pending)
    command(*supervisor, "stop", "worker")
    # Fail only the independent post-commit notification, leaving admission intact.
    db_path = "/var/lib/novapanel/app/panel.sqlite"
    with sqlite3.connect(db_path) as db:
        db.execute("CREATE TRIGGER lab_reject_notification BEFORE UPDATE OF notified ON starter_jobs "
                   "BEGIN SELECT RAISE(ABORT, 'lab post-commit notification failure'); END")
        db.commit()
        try:
            pending = mutate(token, "POST", a + "/dns/check", key="lost-notification", status=None)
            assert db.execute("SELECT notified, status FROM starter_jobs WHERE id = ?", (pending["id"],)).fetchone() == (0, "queued")
        finally:
            db.execute("DROP TRIGGER lab_reject_notification")
            db.commit()
    assert request("/v1/jobs/" + pending["id"], token=token)["status"] == "queued"
    print("post-commit notification rejected with durable queued admission", flush=True)
    with os.fdopen(os.open(STATE, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "w") as stream:
        json.dump({"token": token, "create": create, "first": first["id"], "site": static, "pending": pending, "backup": backup}, stream)


def after_restart():
    data = json.loads(STATE.read_text())
    token = data["token"]
    wait_job(token, data["pending"])
    recovered = mutate(token, "POST", f"/v1/sites/{data['site']}/dns/check", key="lost-notification")
    assert recovered["id"] == data["pending"]["id"]
    replay = mutate(token, "POST", "/v1/sites", data["create"], key="create-static")
    assert replay["id"] == data["first"] and replay["site_id"] == data["site"]
    assert site_response(PHP, "probe.php") == "php-isolated"
    assert site_response(MOVED, "", https=True) == "static-original"
    mutate(token, "POST", f"/v1/sites/{data['site']}/restore", {"backup_id": data["backup"]})
    assert site_response(MOVED, "assets/proof.txt", https=True) == "backup-original"
    STATE.unlink()
    print("restarted container retained identity, job history, contents and HTTPS", flush=True)


if __name__ == "__main__":
    if sys.argv[1] == "bootstrap-smoke":
        bootstrap_smoke()
    else:
        ready()
        {"exercise": exercise, "after-restart": after_restart}[sys.argv[1]]()
