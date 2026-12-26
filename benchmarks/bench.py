#!/usr/bin/env python3
"""Measure one container engine on a disposable Linux VM.

    bench.py docker|podman|nyxd [REGISTRY]

Run as root on a VM that has only that engine installed, as an OpenRC service.
It DELETES the engine's data directory before every cold pull: never run it on
a machine whose images, containers or volumes matter. It refuses to run unless
BENCH_DISPOSABLE_VM=1 is set.

REGISTRY (default localhost:5000) must serve nginx:1.29-alpine and alpine:3.23.
Needs python3 and wrk. Prints one JSON document with every sample.
"""
import json
import os
import re
import shutil
import statistics
import subprocess
import sys
import time
import urllib.request

ENGINES = {
    "docker": {
        "cli": "docker",
        "services": ["docker", "containerd"],
        "data": ["/var/lib/docker", "/var/lib/containerd"],
        "ready": "docker info",
        "version": ["docker version --format '{{.Server.Version}}'", "containerd --version", "runc --version"],
    },
    "podman": {
        "cli": "podman",
        "services": [],
        "data": ["/var/lib/containers", "/run/containers", "/run/libpod"],
        "ready": "podman info",
        "version": ["podman --version", "conmon --version", "crun --version"],
    },
    "nyxd": {
        "cli": "nyx",
        "services": ["nyxd"],
        "data": ["/var/lib/nyxd"],
        "ready": "nyx ping",
        "version": ["nyxd -version", "crun --version"],
    },
}
PORT = 8080
COLD_PULLS, STARTS, ONESHOTS = 5, 15, 30
# Helpers of the test setup, never part of an engine (socat may forward the registry).
IGNORE = {"socat", "wrk", "sshd", "sshd-session"}
LOAD = ["wrk", "-t2", "-c64", "--latency"]


def sh(cmd, check=True):
    r = subprocess.run(cmd, shell=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    if check and r.returncode != 0:
        raise SystemExit(f"{cmd}: exit {r.returncode}\n{r.stdout}{r.stderr}")
    return r.stdout.strip()


def timed(cmd):
    t = time.perf_counter()
    sh(cmd)
    return time.perf_counter() - t


def wait_http(url, limit=60):
    end = time.monotonic() + limit
    while time.monotonic() < end:
        try:
            with urllib.request.urlopen(url, timeout=1) as r:
                if r.status == 200:
                    return
        except OSError:
            time.sleep(0.002)
    raise SystemExit(f"{url} did not answer within {limit}s")


def engine_down(e):
    for s in e["services"]:
        sh(f"rc-service {s} stop", check=False)
    time.sleep(1)


def engine_up(e):
    for s in reversed(e["services"]):
        sh(f"rc-service {s} start", check=False)
    for _ in range(300):
        if subprocess.run(e["ready"], shell=True, capture_output=True).returncode == 0:
            return
        time.sleep(0.1)
    raise SystemExit("engine did not start")


def wipe(e):
    engine_down(e)
    for d in e["data"]:
        # Layer mounts can outlive a stopped engine.
        for line in reversed(open("/proc/mounts").read().splitlines()):
            m = line.split()[1]
            if m.startswith(d + "/"):
                sh(f"umount -l '{m}'", check=False)
        if os.path.isdir(d):
            for name in os.listdir(d):
                p = os.path.join(d, name)
                shutil.rmtree(p) if os.path.isdir(p) and not os.path.islink(p) else os.unlink(p)
    engine_up(e)
    sh("sync; echo 3 > /proc/sys/vm/drop_caches")


def host_processes():
    """PIDs outside any container, with their command name."""
    ns, out = os.readlink("/proc/self/ns/pid"), {}
    for pid in filter(str.isdigit, os.listdir("/proc")):
        try:
            if os.readlink(f"/proc/{pid}/ns/pid") == ns and os.readlink(f"/proc/{pid}/exe"):
                out[int(pid)] = open(f"/proc/{pid}/comm").read().strip()
        except OSError:
            pass
    return out


def engine_memory(before):
    """Proportional set size, in MiB, of the processes the engine added."""
    procs, me = {}, os.getpid()
    for pid, comm in host_processes().items():
        if pid in before or pid == me or comm in IGNORE:
            continue
        try:
            pss = re.search(r"^Pss:\s+(\d+)", open(f"/proc/{pid}/smaps_rollup").read(), re.M)
        except OSError:
            continue
        procs[comm] = round(procs.get(comm, 0) + int(pss.group(1)) / 1024, 1)
    return {"total": round(sum(procs.values()), 1), "processes": procs}


def load(url, seconds):
    out = sh(" ".join(LOAD + [f"-d{seconds}s", url]))
    unit = {"us": 0.001, "ms": 1.0, "s": 1000.0}

    def pct(p):
        v, u = re.search(rf"^\s+{p}%\s+([\d.]+)(us|ms|s)", out, re.M).groups()
        return round(float(v) * unit[u], 3)

    errors = re.search(r"Socket errors:.*|Non-2xx.*", out)
    return {
        "rps": float(re.search(r"Requests/sec:\s+([\d.]+)", out).group(1)),
        "p50_ms": pct(50),
        "p99_ms": pct(99),
        "errors": errors.group(0) if errors else "",
    }


def main():
    if len(sys.argv) < 2 or sys.argv[1] not in ENGINES:
        raise SystemExit(__doc__)
    if os.environ.get("BENCH_DISPOSABLE_VM") != "1":
        raise SystemExit("bench.py deletes the engine's data; set BENCH_DISPOSABLE_VM=1 on a throwaway VM")
    name, e = sys.argv[1], ENGINES[sys.argv[1]]
    reg = sys.argv[2] if len(sys.argv) > 2 else "localhost:5000"
    cli, nginx, alpine = e["cli"], f"{reg}/nginx:1.29-alpine", f"{reg}/alpine:3.23"
    addr = sh("ip -4 -o addr show dev eth0").split()[3].split("/")[0]
    url = f"http://{addr}:{PORT}/"
    run = f"{cli} run -d --name web -p {PORT}:80 {nginx}"

    engine_down(e)
    before = host_processes()
    engine_up(e)
    res = {"engine": name, "versions": [sh(v).splitlines()[0] for v in e["version"]]}

    res["pull_s"], res["pull_to_200_s"] = [], []
    for _ in range(COLD_PULLS):
        wipe(e)
        t = time.perf_counter()
        sh(f"{cli} pull {nginx}")
        res["pull_s"].append(time.perf_counter() - t)
        sh(run)
        wait_http(url)
        res["pull_to_200_s"].append(time.perf_counter() - t)
        sh(f"{cli} stop web")
        sh(f"{cli} rm web")
    sh("sync")
    res["disk_mib"] = round(sum(int(sh(f"du -sxk {d}").split()[0]) for d in e["data"] if os.path.isdir(d)) / 1024, 1)

    res["start_to_200_s"], res["stop_s"], res["rm_s"] = [], [], []
    for _ in range(STARTS):
        t = time.perf_counter()
        sh(run)
        wait_http(url)
        res["start_to_200_s"].append(time.perf_counter() - t)
        time.sleep(0.5)
        res["stop_s"].append(timed(f"{cli} stop web"))
        res["rm_s"].append(timed(f"{cli} rm web"))

    sh(f"{cli} pull {alpine}")
    sh(f"{cli} run --rm {alpine} true")
    res["oneshot_s"] = [timed(f"{cli} run --rm {alpine} true") for _ in range(ONESHOTS)]

    time.sleep(5)
    res["memory_idle_mib"] = engine_memory(before)
    sh(run)
    wait_http(url)
    time.sleep(10)
    res["memory_one_container_mib"] = engine_memory(before)
    load(url, 10)
    res["load"] = [load(url, 20) for _ in range(3)]
    sh(f"{cli} stop web")
    sh(f"{cli} rm web")

    res["median"] = {k: round(statistics.median(v), 3) for k, v in res.items() if k.endswith("_s")}
    for k in ("rps", "p50_ms", "p99_ms"):
        res["median"][k] = statistics.median(x[k] for x in res["load"])
    print(json.dumps(res, indent=1))


main()
