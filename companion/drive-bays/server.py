#!/usr/bin/env python3
"""View-only status page for the 4-bay ACASIS enclosure. Never writes to a drive."""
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


PORT = int(os.environ.get("BAYS_PORT", "8044"))
STATE = os.environ.get("BAYS_STATE", os.path.join(HERE, "last-seen.json"))
ALLOWED = [ipaddress.ip_network(n) for n in ["127.0.0.0/8"] + local("allowed", [])]
# Serial number of the USB bridge built into each bay (see /etc/udev/rules.d/60-acasis-bays.rules)
BRIDGES = {int(n): serial for n, serial in local("bridges", {}).items()}
COLS = ("NAME,SIZE,MODEL,SERIAL,PTTYPE,LOG-SEC,FSTYPE,FSVER,LABEL,UUID,PARTLABEL,"
        "PARTTYPENAME,FSSIZE,FSUSED,FSAVAIL,MOUNTPOINTS,RO")
families = {}  # model -> what smartctl's drive list calls it
archives = {}  # filesystem UUID -> {"at", "busy", "list": [{"name", "size", "stamp"}]}
lock, cache = threading.Lock(), {"at": 0, "data": None}


def read(path):
    try:
        with open(path) as f:
            return f.read().strip()
    except OSError:
        return None


def load_seen():
    try:
        with open(STATE) as f:
            return json.load(f)
    except (OSError, ValueError):
        return {}


def mount_modes():
    """{mount point: "ro" or "rw"} as the kernel reports it."""
    out = {}
    with open("/proc/self/mounts") as f:
        for line in f:
            _, path, _, opts = line.split()[:4]
            for code, ch in (("\\040", " "), ("\\011", "\t"), ("\\012", "\n"), ("\\134", "\\")):
                path = path.replace(code, ch)
            out[path] = opts.split(",")[0]
    return out


def lsblk(dev):
    try:
        p = subprocess.run(["lsblk", "-J", "-b", "-o", COLS, dev],
                           capture_output=True, text=True, timeout=6)
        disk = json.loads(p.stdout)["blockdevices"][0]
        modes = mount_modes()
        for d in [disk] + disk.get("children", []):
            d["modes"] = {m: modes[m] for m in d["mountpoints"] if m in modes}
        return disk
    except (subprocess.TimeoutExpired, ValueError, KeyError, IndexError):
        return None


def details(disk):
    """Spin speed as udev read it when the drive was plugged in, plus what drive-models.json knows."""
    model, out = disk["model"] or "", {}
    try:
        p = subprocess.run(["udevadm", "info", "-q", "property", "-n", "/dev/" + disk["name"]],
                           capture_output=True, text=True, timeout=4)
        props = dict(line.split("=", 1) for line in p.stdout.splitlines() if "=" in line)
        rpm = props.get("ID_ATA_ROTATION_RATE_RPM", "")
        out["rpm"] = int(rpm) if rpm.isdigit() else None
    except (OSError, subprocess.TimeoutExpired):
        pass
    try:
        with open(os.path.join(HERE, "drive-models.json")) as f:
            for name, known in json.load(f).items():
                if name in model:
                    return {**out, **known}
    except (OSError, ValueError):
        pass
    # Not in our list: smartctl's own list marks SMR drives. This only reads that list, not the drive.
    if model and model not in families:
        try:
            families[model] = subprocess.run(["smartctl", "-P", "showall", model],
                                             capture_output=True, text=True, timeout=4).stdout
        except (OSError, subprocess.TimeoutExpired):
            families[model] = ""
    if "(SMR" in families.get(model, ""):
        out["recording"] = "SMR"
    return out


def scan_archives(uuid, mount):
    """Size of each restic archive at the top of a drive. Only re-measures ones that changed."""
    known = {a["name"]: a for a in archives[uuid]["list"] or []}
    found = []
    try:
        for name in sorted(os.listdir(mount)):
            path = os.path.join(mount, name)
            try:
                if not all(os.path.exists(os.path.join(path, x)) for x in ("config", "data", "keys", "snapshots")):
                    continue
                # The file counts catch an archive that was still being copied in: rsync keeps the dates.
                stamp = [(os.stat(p).st_mtime, len(os.listdir(p)))
                         for p in (os.path.join(path, x) for x in ("index", "snapshots"))]
                if name in known and known[name]["stamp"] == stamp:
                    found.append(known[name])
                    continue
                p = subprocess.run(["du", "-s", "-B1", path], capture_output=True, text=True, timeout=600)
                if p.returncode == 0:
                    found.append({"name": name, "size": int(p.stdout.split()[0]), "stamp": stamp})
                elif name in known:
                    found.append(known[name])
            except (OSError, ValueError, subprocess.TimeoutExpired):
                if name in known:
                    found.append(known[name])
        archives[uuid]["list"] = found
    except OSError:
        pass
    finally:
        archives[uuid].update(at=time.time(), busy=False)


def add_archives(disk):
    """Attach the last measured sizes; measure in the background, at most every 5 minutes."""
    for p in [disk] + disk.get("children", []):
        mount = next((m for m in p["mountpoints"] if m), None)
        if not mount or not p["uuid"]:
            continue
        a = archives.setdefault(p["uuid"], {"at": 0, "busy": False, "list": None})
        if not a["busy"] and time.time() - a["at"] > 300:
            a["busy"] = True
            threading.Thread(target=scan_archives, args=(p["uuid"], mount), daemon=True).start()
        p["archives"] = a["list"] and [{"name": x["name"], "size": x["size"]} for x in a["list"]]


def collect():
    bridges = {read(p): os.path.dirname(p) for p in glob.glob("/sys/bus/usb/devices/*/serial")}
    seen = load_seen()
    before = json.dumps(seen, sort_keys=True)
    bays = []
    for n, serial in BRIDGES.items():
        usb, link = bridges.get(serial), f"/dev/bay/{n}"
        bay = {"bay": n, "path": link, "usb_mbps": read(usb + "/speed") if usb else None, "drive": None}
        if not usb:
            bay["status"] = "offline"
        elif not os.path.exists(link):
            bay["status"] = "empty"
        else:
            bay["drive"] = lsblk(link)
            bay["status"] = "ok" if bay["drive"] else "stuck"
        if bay["drive"]:
            d = bay["drive"]
            d["details"] = details(d)
            add_archives(d)
            # Rounded to the hour so the file is not rewritten on every refresh.
            seen[str(n)] = {"model": d["model"], "serial": d["serial"], "size": d["size"],
                            "at": int(time.time() // 3600 * 3600)}
        bay["last_seen"] = seen.get(str(n))
        bays.append(bay)
    if json.dumps(seen, sort_keys=True) != before:
        with open(STATE + ".tmp", "w") as f:
            json.dump(seen, f, indent=1)
        os.replace(STATE + ".tmp", STATE)
    return {"at": int(time.time()), "host": os.uname().nodename, "bays": bays}


def state():
    with lock:
        if time.time() - cache["at"] > 4:
            cache["data"], cache["at"] = collect(), time.time()
        return cache["data"]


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
    ThreadingHTTPServer(("0.0.0.0", PORT), Handler).serve_forever()
