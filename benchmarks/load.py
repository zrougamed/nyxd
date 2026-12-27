#!/usr/bin/env python3
"""Compare the latency of nginx in containers of several engines on one machine.

    load.py ROUNDS SECONDS RATES ENGINE...

RATES is a comma-separated list of requests per second; 0 is as fast as possible.
An ENGINE is docker, podman or nyxd=PATH (label=PATH for more than one build).

Every round measures each engine once, in random order, with a new container.
Engines and containers run on CPUs 0 and 1, the load generator on CPUs 2 and 3.
ACCESS_LOG=off turns off the access log of nginx. Prints one JSON line per
measurement; load-summary.py makes tables of them.

IMAGE is the nginx image, ADDRESS the IPv4 address of this machine if the one of
the default route is not the right one.

Needs root, four CPUs, curl, taskset, and the generator:
(cd load && CGO_ENABLED=0 go build -o ../loadgen .)
"""
import json
import os
import random
import socket
import subprocess
import sys
import time

IMAGE = os.environ.get("IMAGE", "localhost:5000/nginx:1.29-alpine")
GENERATOR = os.path.join(os.path.dirname(os.path.abspath(__file__)), "loadgen")
CONNECTIONS = 64
WARMUP = 1
PROCESSES = {
    "docker": ["dockerd", "containerd", "containerd-shim-runc-v2", "docker-proxy"],
    "podman": ["conmon"],
    "nyx": ["nyxd"],
}
# The runtime resets the CPU list of the container, so nginx cannot count its CPUs.
NGINX = "sed -i 's/^worker_processes.*/worker_processes 2;/{log}' /etc/nginx/nginx.conf; exec nginx -g 'daemon off;'"


def own_address():
    """The IPv4 address of the default route. Connecting a UDP socket sends nothing."""
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:
        s.connect(("192.0.2.1", 9))
        return s.getsockname()[0]


def sh(*cmd, check=True):
    r = subprocess.run(cmd, capture_output=True, text=True)
    if check and r.returncode:
        sys.exit(f"{' '.join(cmd)}: exit status {r.returncode}\n{r.stdout}{r.stderr}")
    return r.stdout.strip()


def pids(names):
    found = []
    for pid in filter(str.isdigit, os.listdir("/proc")):
        try:
            arg0 = open(f"/proc/{pid}/cmdline", "rb").read().split(b"\0")[0].decode()
        except OSError:
            continue
        # nginx names its processes "nginx: worker process".
        if os.path.basename(arg0.split(":")[0]) in names:
            found.append(int(pid))
    return found


def pin(processes, cpus):
    for pid in processes:
        sh("taskset", "-acp", cpus, str(pid), check=False)


def cpu_ticks(processes):
    total = 0
    for pid in processes:
        try:
            f = open(f"/proc/{pid}/stat").read().rsplit(")", 1)[1].split()
        except OSError:
            continue
        total += int(f[11]) + int(f[12])
    return total


def steal_ticks():
    return int(open("/proc/stat").readline().split()[8])


def wait(what, ok, seconds=20):
    end = time.time() + seconds
    while not ok():
        if time.time() > end:
            sys.exit(f"{what}: not ready after {seconds} s")
        time.sleep(0.02)


def use_nyxd(path):
    """Stop the nyxd that runs and start the one at path, if any."""
    for pid in pids(["nyxd"]):
        os.kill(pid, 15)
    wait("stop nyxd", lambda: not pids(["nyxd"]), 40)
    if path:
        with open("/tmp/nyxd-load.log", "w") as log:
            subprocess.Popen(["taskset", "-c", "0,1", path], stdout=log, stderr=log, start_new_session=True)
        wait("start nyxd", lambda: subprocess.run(["nyx", "ping"], capture_output=True).returncode == 0)


def main():
    if len(sys.argv) < 5:
        sys.exit(__doc__)
    rounds, seconds = int(sys.argv[1]), int(sys.argv[2])
    rates = [int(r) for r in sys.argv[3].split(",")]
    engines = [e.partition("=")[::2] for e in sys.argv[4:]]
    log = ";s#^\\( *access_log\\) .*#\\1 off;#" if os.environ.get("ACCESS_LOG") == "off" else ""
    command = NGINX.replace("{log}", log)
    address = os.environ.get("ADDRESS") or own_address()
    url = f"http://{address}:8080/"
    ticks = os.sysconf("SC_CLK_TCK")

    for number in range(rounds):
        for name, path in random.sample(engines, len(engines)):
            cli = "nyx" if path else name
            use_nyxd(path)
            sh(cli, "run", "-d", "--name", "load", "-p", "8080:80", IMAGE, "sh", "-c", command)
            wait(name, lambda: sh("curl", "-m1", "-so", "/dev/null", "-w", "%{http_code}", url, check=False) == "200")
            time.sleep(0.3)  # both workers are up
            nginx, engine = pids(["nginx"]), pids(PROCESSES[cli])
            pin(nginx + engine, "0,1")
            for rate in rates:
                cpu, steal, begin = cpu_ticks(engine), steal_ticks(), time.time()
                out = sh(GENERATOR, f"{address}:8080", str(rate), str(CONNECTIONS), str(WARMUP), str(seconds), "2,3")
                took = time.time() - begin
                result = {
                    "round": number,
                    "engine": name,
                    "access_log": not log,
                    "rate": rate,
                    "nginx_processes": len(nginx),
                    "engine_cpu_percent": round((cpu_ticks(engine) - cpu) * 100 / ticks / took, 1),
                    "steal_ticks": steal_ticks() - steal,
                }
                result.update((k, float(v)) for k, v in (x.split("=") for x in out.split()))
                print(json.dumps(result), flush=True)
            sh(cli, "stop", "load")
            sh(cli, "rm", "load")
    use_nyxd(None)


if __name__ == "__main__":
    main()
