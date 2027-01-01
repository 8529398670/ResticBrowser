#!/usr/bin/env python3
"""Runs one job from defs/<name>.json step by step, and can be stopped and started at any time.

Finished steps are remembered in state/<name>.json and skipped next time. An interrupted
restic step runs again, and restic itself skips the data it already saved.
Start or resume:  systemctl --user restart job@<name>
Stop:             systemctl --user stop job@<name>
"""
import collections, json, os, re, signal, subprocess, sys, threading, time

HERE = os.path.dirname(os.path.abspath(__file__))
DIR = os.environ.get("JOBS_DIR", HERE)
NAME = sys.argv[1]
if not re.fullmatch(r"[A-Za-z0-9_-]+", NAME):
    sys.exit("bad job name")
STATE, LOG = f"{DIR}/state/{NAME}.json", f"{DIR}/state/{NAME}.log"
BAR = re.compile(r"\[([\d:]+)\]\s+([\d.]+)%\s+(\d+) / (\d+) (.+)")
SNAP = re.compile(r"^(?:skipping source snapshot ([0-9a-f]{8})|snapshot ([0-9a-f]{8}) of )")
RSYNC = re.compile(r"^\s*([\d,]+)B?\s+(\d+)%\s+\S+/s\s")  # rsync --info=progress2
child, stopping = None, False


def expand(v):
    return os.path.expanduser(v) if isinstance(v, str) else v


def save():
    st["updated"] = time.time()
    with open(STATE + ".tmp", "w") as f:
        json.dump(st, f, indent=1)
    os.replace(STATE + ".tmp", STATE)


def on_stop(*_):
    global stopping
    stopping = True
    if child and child.poll() is None:
        child.send_signal(signal.SIGINT)


def missing(needs):
    """What must be connected first, or None. Checks the real drive, not just the folder."""
    mounts = {}
    with open("/proc/self/mounts") as f:
        for line in f:
            dev, path, _, opts = line.split()[:4]
            path = re.sub(r"\\([0-7]{3})", lambda m: chr(int(m[1], 8)), path)  # a space is written \040
            mounts[path] = (dev, opts.split(","))
    for n in needs:
        if "job" in n:  # another job that has to finish first
            try:
                with open(f"{DIR}/state/{n['job']}.json") as f:
                    if json.load(f)["status"] == "done":
                        continue
            except (OSError, ValueError, KeyError):
                pass
            return n["say"]
        dev, opts = mounts.get(expand(n["path"]), (None, []))
        if not dev or ("device" in n and os.path.realpath(n["device"]) != os.path.realpath(dev)) \
                or (n.get("rw") and "rw" not in opts):
            return n["say"]
    return None


def feed(step, line, seen, samples):
    """Update the step from one line of restic output."""
    line = line.strip()
    if not line:
        return
    ran = time.time()  # clock for the speed estimate
    if line.startswith("{"):
        try:
            m = json.loads(line)
        except ValueError:
            return
        if m.get("message_type") == "status":
            step["percent"] = m.get("percent_done", 0) * 100
            step["bytes"] = [m.get("bytes_done", m.get("bytes_restored", 0)), m.get("total_bytes", 0)]
            step["count"] = [m.get("files_done", m.get("files_restored", 0)), m.get("total_files", 0), "files"]
            step["errors"] = m.get("error_count", 0)
        elif m.get("message_type") == "summary" and "total_files_processed" in m:
            step["summary"] = m
        elif m.get("message_type") == "error":
            step["last_error"] = str(m.get("error", {}).get("message", ""))[:300]
    else:
        if (m := RSYNC.match(line)) and step.get("total"):
            done = step.get("had", 0) + int(m[1].replace(",", ""))
            step["percent"] = min(100, done / step["total"] * 100)
            step["bytes"] = [done, step["total"]]
            line = ""
        s, b = SNAP.match(line), BAR.search(line)
        if s:
            sid = s[1] or s[2]
            if sid not in seen:
                seen.add(sid)
                step["part"] = [len(seen), step.get("parts", len(seen))]
            step["percent"] = None
            samples.clear()
        if b:
            step["percent"] = float(b[2])
            step["count"] = [int(b[3]), int(b[4]), b[5]]
            # restic's own elapsed time stays right even when old lines are read all at once
            ran = 0
            for part in b[1].split(":"):
                ran = ran * 60 + int(part)
        elif line and not s:
            step["last_line"] = line[:300]
    if step.get("percent") is not None:
        p = step["percent"]
        if not samples or p != samples[-1][1]:
            samples.append((ran, p))
        # Speed over the last few minutes, so the estimate follows the drive's current pace.
        while len(samples) > 2 and ran - samples[1][0] > 180:
            samples.popleft()
        dt, dp = samples[-1][0] - samples[0][0], samples[-1][1] - samples[0][1]
        step["finish"] = time.time() + (100 - p) * dt / dp if dt >= 10 and dp > 0 else None


def heartbeat():
    while True:
        time.sleep(2)
        with lock:
            save()


def follow(step, adopt):
    """Show progress of a copy that was started by hand, until it ends."""
    def alive():
        try:
            with open(f"/proc/{adopt['pid']}/cmdline") as f:
                return adopt["match"] in f.read().replace("\0", " ")
        except OSError:
            return False
    if not alive():
        return
    seen, samples = set(), collections.deque()
    with open(adopt["log"], errors="replace") as f:
        while alive() and not stopping:
            line = f.readline()
            if line:
                with lock:
                    feed(step, line, seen, samples)
            else:
                time.sleep(1)


def run(step, cmd, cwd=None):
    global child
    seen, samples, tail = set(), collections.deque(), collections.deque(maxlen=6)
    with open(LOG, "a") as log:
        log.write(f"\n=== {time.ctime()} {step['title']}\n")
        child = subprocess.Popen(cmd, cwd=cwd, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                 stderr=subprocess.STDOUT, text=True, errors="replace",
                                 env=dict(os.environ, RESTIC_PROGRESS_FPS="0.5"))
        for line in child.stdout:
            if not BAR.search(line) and not RSYNC.match(line) and '"message_type":"status"' not in line:
                log.write(line)
                log.flush()
                if line.strip():
                    tail.append(line.strip()[:300])
            with lock:
                feed(step, line, seen, samples)
        rc = child.wait()
        log.write(f"=== exit {rc}\n")
    return rc, "\n".join(tail)


def finish(status, message=None, code=0):
    with lock:
        st.update(status=status, message=message)
        save()
        os._exit(code)


with open(f"{DIR}/defs/{NAME}.json") as f:
    job = json.load(f)
try:
    with open(STATE) as f:
        old = {s["id"]: s for s in json.load(f)["steps"] if s["status"] == "done"}
except (OSError, ValueError, KeyError):
    old = {}
st = {"name": NAME, "title": job["title"], "status": "running", "message": None, "steps": []}
for s in job["steps"]:
    base = {"id": s["id"], "title": s["title"], "status": "pending"}
    for k in ("parts", "total"):
        if k in s:
            base[k] = s[k]
    st["steps"].append(old.get(s["id"], base))
lock = threading.Lock()
signal.signal(signal.SIGTERM, on_stop)
signal.signal(signal.SIGINT, on_stop)
save()
threading.Thread(target=heartbeat, daemon=True).start()

for spec, step in zip(job["steps"], st["steps"]):
    if step["status"] == "done":
        continue
    while (why := missing(spec.get("needs", []))) and not stopping:
        with lock:
            st.update(status="waiting", message=why)
        time.sleep(3)
    if stopping:
        finish("stopped")
    with lock:
        st.update(status="running", message=None)
        step.update(status="running", started=time.time())
    if "dest" in spec:  # rsync only counts what it sends, so add what an earlier run already copied
        step["had"] = sum(os.lstat(os.path.join(d, x)).st_size for d, _, files in os.walk(spec["dest"])
                          for x in files if not x.startswith("."))
    if "adopt" in spec:
        follow(step, spec["adopt"])
    if not stopping and "unlock" in spec:  # only clears locks left by dead processes
        subprocess.run([expand(a) for a in spec["unlock"]], capture_output=True)
    rc, tail = run(step, [expand(a) for a in spec["cmd"]], expand(spec.get("cwd"))) if not stopping else (0, "")
    if stopping:
        with lock:
            step.update(status="pending", finish=None)
        finish("stopped")
    if rc not in spec.get("ok", [0]):
        with lock:
            step.update(status="failed", finish=None)
        finish("failed", tail or f"exit code {rc}", 1)
    with lock:
        step.update(status="done", ended=time.time(), percent=100, finish=None, rc=rc,
                    warning=spec.get("warn", {}).get(str(rc)))
finish("done")
