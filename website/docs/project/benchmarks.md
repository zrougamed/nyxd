---
sidebar_label: Benchmarks
---

# Benchmarks: nyxd, Docker and Podman

Two series with the same nginx image on Alpine Linux 3.23. All engines ran as root with their default settings.

- **Web server under load** (2026-12-27, nyxd 1.6.0): requests per second and latency, all engines on one machine.
- **Container operations** (2026-12-26, nyxd 1.5.0): start, stop, pull, memory and disk, one machine for each engine.

## nyxd and Docker

| Measurement | Docker | nyxd | Difference |
|-------------|-------:|-----:|------------|
| Requests per second, access log on | 46,140 | **57,256** | 24% more |
| Latency at full load, 99th percentile | 5.43 ms | **2.51 ms** | 54% lower |
| Latency at 20,000 requests/s, 99th percentile | 0.67 ms | **0.20 ms** | 70% lower |
| Latency at 5,000 requests/s, 99th percentile | 0.20 ms | 0.21 ms | level |
| Start a container until it answers HTTP 200 | 209 ms | **98 ms** | 2.1 times as fast |
| Run a short command | 250 ms | **73 ms** | 3.4 times as fast |
| Pull the image | 1.38 s | **0.94 s** | 1.5 times as fast |
| Engine memory, no container | 148 MiB | **19 MiB** | 87% less |
| Installed packages | 265 MiB | **19 MiB** | 93% less |
| Disk used by the nginx image and engine data | 85.5 MiB | 85.1 MiB | level |

The load results depend on logging. With the access log of nginx turned off, all engines are level.

## Web server under load

Medians of 15 rounds. "Lower than Docker" counts the rounds in which the 99th percentile was lower than that of Docker
in the same round.

### As many requests as possible

| Engine | Requests/s | Median, ms | 99th percentile, ms | 99.9th, ms | Engine CPU | Lower than Docker |
|--------|-----------:|-------:|----------------:|-------:|-----------:|------------------:|
| Docker | 46,140 | 1.01 | 5.43 | 8.05 | 42% | |
| Podman | **58,668** | 0.97 | 3.01 | 3.99 | 20% | 15 of 15 |
| nyxd 1.5.2 | 57,472 | **0.92** | 4.05 | 6.70 | 24% | 15 of 15 |
| nyxd 1.6.0 | 57,256 | 1.00 | **2.51** | **3.44** | **15%** | 15 of 15 |

### 20,000 requests per second

| Engine | Median, ms | 99th percentile, ms | Lowest to highest round | Engine CPU | Lower than Docker |
|--------|-------:|----------------:|------------------------:|-----------:|------------------:|
| Docker | 0.09 | 0.67 | 0.38 to 8.37 | 48% | |
| Podman | 0.07 | **0.20** | 0.17 to 0.35 | 17% | 15 of 15 |
| nyxd 1.5.2 | 0.07 | 0.34 | 0.23 to 0.90 | 23% | 14 of 15 |
| nyxd 1.6.0 | 0.07 | **0.20** | 0.17 to 0.25 | **7%** | 15 of 15 |

### 5,000 requests per second

The 99th percentile of every engine is 0.20 or 0.21 ms. Docker uses 25% of a CPU, Podman 7%, nyxd 1.5.2 11% and
nyxd 1.6.0 3%.

### Without an access log

| Engine | 99th percentile at 20,000 requests/s, ms | Requests/s at full load | 99th percentile at full load, ms |
|--------|-------------------------------------:|------------------------:|-----------------------------:|
| Docker | 0.16 | 78,797 | 1.29 |
| Podman | 0.17 | 78,634 | 1.27 |
| nyxd 1.5.2 | 0.17 | 78,214 | 1.29 |
| nyxd 1.6.0 | 0.17 | 77,660 | 1.33 |

These differences are smaller than those between rounds. nginx sends the responses in every engine, and the engine
handles only the log: nginx writes a line for each request, and the engine reads it on the same CPUs. The less CPU that
takes, the more is left for nginx.

- At full load, nyxd 1.6.0 has a lower 99th percentile than Podman in 14 of 15 rounds. Podman serves 2% more
  requests, in 14 of 15 rounds.
- nyxd 1.6.0 reads the output of a busy container in batches. That lowers the 99th percentile at full load by 38%
  compared with 1.5.2, not the number of requests.

### Method

- **One machine:** a VM with four virtual CPUs and 3 GiB of memory, and the engine versions listed below. Engines and
  containers run on CPUs 0 and 1, the load generator on CPUs 2 and 3. Podman has another subnet than its
  default, which nyxd 1.5.2 uses as well.
- **Rounds:** each round measures every engine once, in random order, with a new container. A slow phase of the machine
  affects all engines alike.
- **Load:** 64 keep-alive connections, 4 seconds for each measurement after 1 second of warm-up, 2 nginx workers.
- **Latency** counts from the time a request was due, not from when it was sent. A stall counts for every request it
  delays.
- **Load generator:** [`load`](https://github.com/zrougamed/nyxd/blob/main/benchmarks/load/main.go) polls without sleeping, so that its own wake-ups do not count.
- **Clean rounds:** rounds during which other jobs started on the host were discarded before their results were
  read, and measured again. No CPU time was taken from the VM (steal time 0).
- **Engine CPU:** CPU time of the engine processes outside the container; 100% is one CPU.

## Container operations

Lower is better. The best value in each row is bold.

| Measurement | Docker | Podman | nyxd |
|-------------|-------:|-------:|-----:|
| Start a container until it answers HTTP 200 | 209 ms | 167 ms | **98 ms** |
| Run a short command (`run --rm alpine true`) | 250 ms | 261 ms | **73 ms** |
| Stop a container | 137 ms | 244 ms | **99 ms** |
| Remove a container | 24 ms | 40 ms | **4 ms** |
| Pull the image | 1.38 s | 1.69 s | **0.94 s** |
| Pull the image and start it until it answers HTTP 200 | 2.39 s | 1.99 s | **1.88 s** |
| Engine memory, no container | 148 MiB | N/A (no daemon) | **19 MiB** |
| Engine memory, one container | 173 MiB | **0.7 MiB** | 22 MiB |
| Installed packages | 265 MiB | 72 MiB | **19 MiB** |
| Disk used by the nginx image and engine data | 85.5 MiB | **60.7 MiB** | 85.1 MiB |

- nyxd starts, stops and removes containers fastest, and needs the least disk space to install.
- Podman has no daemon: without a container, nothing of it runs. With one, its monitor `conmon` uses 0.7 MiB.
- Podman and nyxd are close on pull and start: the 10th to 90th percentiles overlap (1.72 to 2.25 s for Podman,
  1.78 to 2.04 s for nyxd). Podman unpacks the image during the pull, nyxd at the first start.

### Method

- **Images:** `nginx:1.29-alpine` (`sha256:3bcf852aed06…`, 26 MB compressed) and `alpine:3.23`
  (`sha256:644c1ad8fc45…`), from a registry on the VM's host, so internet speed has no effect.
- **Order:** one VM at a time, in two rounds: Docker, Podman, nyxd, then the reverse.
- **Times:** medians over both rounds, measured around the CLI command: 10 pulls, each with an empty image store
  and a cold page cache; 30 starts, stops and removals; 60 short runs.
- **Memory:** proportional set size (PSS) of every engine process outside the containers, 5 seconds after the last
  command without a container, 10 seconds after the start with one. Mean of two rounds.

## Environment

The three VMs for the container operations. The VM for the load test has the same guest, processor, hypervisor and
Docker and Podman versions, with four virtual CPUs and 3 GiB of memory.

| Setting | Docker VM | Podman VM | nyxd VM |
|---------|-----------|-----------|---------|
| Engine | Docker 29.5.2 | Podman 5.7.0 | nyxd 1.5.0 (55bdf811) |
| Container runtime | containerd 2.2.0, runc 1.4.5 | conmon 2.1.13, crun 1.28 | crun 1.28 |
| Installed from | Alpine community | Alpine community | pkgs.nyxd.io |
| Network path of the published port | bridge, iptables | bridge, netavark with iptables | bridge, nftables |
| Guest | Alpine 3.23.8, Linux 6.18.71-0-virt | same | same |
| CPU | 2 virtual CPUs, Intel Core i7-1165G7 | same | same |
| Memory | 2048 MiB | same | same |
| Disk | 8 GiB, virtio, no host cache | same | same |
| Hypervisor | VirtualBox 7.2.14 | same | same |

The three disks are copies of one base installation. `iptables` for Podman and `nftables` for nyxd were installed
separately, because the Alpine packages of both do not pull them in and published ports need them.

## Limits

- One container of one image on one machine: the numbers say nothing about many containers, large images or arm64.
- The load generator runs in the same VM. Network cards and a real network are not part of the measurement.
- The Docker daemon keeps running while the other engines are measured. It is idle then.
- The host ran other work during the container operations. The medians of the two rounds differ by up to 20% for pulls
  and 12% for the other times.
- `bench.py` also runs `wrk`, on the CPUs that nginx and the engine use. Its request rates and latencies are in the
  results file, but not on this page: at full load they show how the three share the CPUs.

## Run it

The load test needs one machine with every engine to compare, at least four CPUs, `python3`, `curl` and `taskset`:

```bash
(cd load && CGO_ENABLED=0 go build -o ../loadgen .)
sudo IMAGE=docker.io/library/nginx:1.29-alpine ./load.py 15 4 5000,20000,0 \
  docker podman nyxd=/usr/bin/nyxd > load.jsonl      # ACCESS_LOG=off: no access log
./load-summary.py load.jsonl
```

[`bench.py`](https://github.com/zrougamed/nyxd/blob/main/benchmarks/bench.py) measures the container operations and prints all samples as JSON:

```bash
# On a throwaway VM with one engine installed: this deletes the engine's images, containers and volumes.
BENCH_DISPOSABLE_VM=1 python3 bench.py nyxd localhost:5000    # or docker, podman
```

It needs `python3`, `wrk` and a registry that serves both images. [Workload](https://github.com/zrougamed/nyxd/blob/main/benchmarks/workload/README.md) describes the setup.

All samples: [load test](https://github.com/zrougamed/nyxd/blob/main/benchmarks/results/2026-12-27-nginx-load.jsonl),
[container operations](https://github.com/zrougamed/nyxd/blob/main/benchmarks/results/2026-12-26-nginx-alpine.json).
