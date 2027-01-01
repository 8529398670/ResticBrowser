#!/usr/bin/env python3
"""View-only progress page for the jobs in state/. Same access rules as the drive bays page."""
import glob, ipaddress, json, os, subprocess, threading, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

HERE = os.path.dirname(os.path.abspath(__file__))


def local(key, default):
    """A setting of this machine, from local.json beside README.md. git ignores that file."""
    try:
        with open(os.path.join(HERE, "..", "local.json")) as f:
            return json.load(f).get(key, default)
    except FileNotFoundError:
        return default


DIR = os.environ.get("JOBS_DIR", HERE)
PORT = int(os.environ.get("JOBS_PORT", "8045"))
ALLOWED = [ipaddress.ip_network(n) for n in ["127.0.0.0/8"] + local("allowed", [])]


SAVED = f"{DIR}/archives.json"  # the last numbers, so a restart shows them at once
archives = {}  # name -> what the page shows of it
try:
    with open(SAVED) as f:
        archives.update(json.load(f))
except (OSError, ValueError):
    pass


def find_archives():
    """The restic archives the jobs write to, as {path: (password file, being added to now)}."""
    found = {}
    for path in glob.glob(f"{DIR}/defs/*.json"):
        try:
            with open(path) as f:
                steps = json.load(f)["steps"]
        except (OSError, ValueError, KeyError):
            continue
        try:
            with open(f"{DIR}/state/{os.path.basename(path)}") as f:
                now = {s["id"]: s["status"] for s in json.load(f)["steps"]}
        except (OSError, ValueError, KeyError):
            now = {}
        for step in steps:
            cmd = step["cmd"]
            if cmd[:2] != ["restic", "-r"] or "--password-file" not in cmd:
                continue
            password = os.path.expanduser(cmd[cmd.index("--password-file") + 1])
            busy = now.get(step["id"]) == "running" and ("backup" in cmd or "copy" in cmd)
            # An archive that moved to another bay keeps its folder name.
            repo = cmd[2]
            if not os.path.exists(f"{repo}/config"):
                now_at = glob.glob(f"/mnt/bay[1-4]/{glob.escape(os.path.basename(repo))}/config")
                repo = os.path.dirname(now_at[0]) if now_at else repo
            found[repo] = (password, busy or found.get(repo, (None, False))[1])
    return found


def measure(path, password):
    """What the snapshots hold together, and what the archive takes on the drive."""
    out = subprocess.run(["restic", "-r", path, "--password-file", password, "--no-lock", "snapshots", "--json"],
                         capture_output=True, text=True, timeout=120, check=True).stdout
    # A step that ran again leaves a second snapshot with the same date and folders: count one.
    held = {}
    for snap in json.loads(out) or []:
        size = snap.get("summary", {}).get("total_bytes_processed")
        key = (snap["time"][:19], snap["hostname"], tuple(snap["paths"]))
        held[key] = max(held.get(key, 0), size or 0)
    disk = 0
    for folder, _, files in os.walk(path):
        for name in files:
            try:
                disk += os.lstat(os.path.join(folder, name)).st_size
            except OSError:
                pass
    return {"backups": len(held), "held": sum(held.values()), "disk": disk}


def watch_archives():
    """Measures an archive again when its snapshots change, but not while data is going in."""
    seen, saved = {}, None
    while True:
        for path, (password, busy) in find_archives().items():
            name = os.path.basename(path)
            try:
                stamp = os.stat(f"{path}/snapshots").st_mtime
                if name not in archives or path not in seen or (seen.get(path) != stamp and not busy):
                    archives[name] = measure(path, password)
                    seen[path] = None if busy else stamp
                archives[name] = {**archives[name], "busy": busy}
            except (OSError, ValueError, KeyError, subprocess.SubprocessError):
                continue  # the drive is not there: keep the last numbers
            if archives != saved:
                try:
                    with open(SAVED + ".tmp", "w") as f:
                        json.dump(archives, f)
                    os.replace(SAVED + ".tmp", SAVED)
                    saved = dict(archives)
                except OSError:
                    pass
        time.sleep(15)


def queue_place(name, seen=()):
    """How many jobs have to finish before this one, following the "job" entries in its needs."""
    if name in seen:
        return 0
    try:
        with open(f"{DIR}/defs/{name}.json") as f:
            before = [n["job"] for s in json.load(f)["steps"] for n in s.get("needs", []) if "job" in n]
    except (OSError, ValueError, KeyError):
        return 0
    return max((1 + queue_place(b, (*seen, name)) for b in before), default=0)


def state():
    jobs = []
    for path in glob.glob(f"{DIR}/state/*.json"):
        try:
            with open(path) as f:
                jobs.append(json.load(f))
        except (OSError, ValueError):
            continue
    # A fixed order: running, then stopped or failed, then waiting in queue order, then finished (newest first).
    # Not by "updated" alone: waiting jobs all update every 2 seconds and would keep trading places.
    rank = {"running": 0, "failed": 1, "stopped": 1, "waiting": 2, "done": 3}
    jobs.sort(key=lambda j: (rank.get(j["status"], 1), queue_place(j["name"]) if j["status"] != "done" else 0,
                             -j.get("updated", 0) if j["status"] == "done" else 0, j["name"]))
    return {"at": time.time(), "jobs": jobs, "archives": [{"name": n, **archives[n]} for n in sorted(archives)]}


def host_ok(host):
    """Only accept requests addressed to this machine, so other websites can't read the page."""
    name = (host or "").rsplit(":", 1)[0].lower()
    if name in ("localhost", os.uname().nodename.lower(), os.uname().nodename.lower() + ".local"):
        return True
    try:
        return any(ipaddress.ip_address(name) in n for n in ALLOWED)
    except ValueError:
        return False


class Handler(BaseHTTPRequestHandler):
    timeout = 15

    def do_GET(self):
        ip = ipaddress.ip_address(self.client_address[0])
        if not any(ip in n for n in ALLOWED) or not host_ok(self.headers.get("Host")):
            return self.reply(403, "text/plain", b"Not allowed\n")
        path = self.path.split("?")[0]
        if path == "/":
            with open(os.path.join(HERE, "index.html"), "rb") as f:
                return self.reply(200, "text/html; charset=utf-8", f.read())
        if path == "/api/state":
            return self.reply(200, "application/json", json.dumps(state()).encode())
        self.reply(404, "text/plain", b"Not found\n")

    def reply(self, code, ctype, body):
        self.send_response(code)
        for k, v in (("Content-Type", ctype), ("Content-Length", str(len(body))),
                     ("Cache-Control", "no-store"), ("X-Content-Type-Options", "nosniff"),
                     ("X-Frame-Options", "DENY")):
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *a):
        pass


if __name__ == "__main__":
    threading.Thread(target=watch_archives, daemon=True).start()
    ThreadingHTTPServer(("0.0.0.0", PORT), Handler).serve_forever()
