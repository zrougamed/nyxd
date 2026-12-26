---
sidebar_label: Benchmarks
---

# Benchmarks: nyxd, Docker and Podman

The same nginx workload on three identical Alpine Linux 3.23 virtual machines, one with Docker, one with Podman and
one with nyxd. All three engines ran as root with their default settings. Measured on 2026-12-26 with nyxd 1.5.0.

## nyxd and Docker

nyxd is ahead of Docker in 11 of the 13 measurements, level in one and behind in one.

| Measurement | Docker | nyxd | Difference |
|-------------|-------:|-----:|------------|
| Start a container until it answers HTTP 200 | 209 ms | **98 ms** | 2.1 times as fast |
| Run a short command | 250 ms | **73 ms** | 3.4 times as fast |
| Pull the image | 1.38 s | **0.94 s** | 1.5 times as fast |
| Requests per second | 31,978 | **36,225** | 13% more |
| Engine memory, no container | 148 MiB | **19 MiB** | 87% less |
| Installed packages | 265 MiB | **19 MiB** | 93% less |
| Disk used by the nginx image and engine data | 85.5 MiB | 85.1 MiB | level |
| Latency, 99th percentile | **6.0 ms** | 8.0 ms | 2 ms slower |

## All results

Lower is better, except for requests per second. The best value in each row is bold.

| Measurement | Docker | Podman | nyxd |
|-------------|-------:|-------:|-----:|
| Start a container until it answers HTTP 200 | 209 ms | 167 ms | **98 ms** |
| Run a short command (`run --rm alpine true`) | 250 ms | 261 ms | **73 ms** |
| Stop a container | 137 ms | 244 ms | **99 ms** |
| Remove a container | 24 ms | 40 ms | **4 ms** |
| Pull the image | 1.38 s | 1.69 s | **0.94 s** |
| Pull the image and start it until it answers HTTP 200 | 2.39 s | 1.99 s | **1.88 s** |
| Requests per second | 31,978 | **40,683** | 36,225 |
| Latency, median | 2.03 ms | **1.39 ms** | 1.56 ms |
| Latency, 99th percentile | 6.0 ms | **5.5 ms** | 8.0 ms |
| Engine memory, no container | 148 MiB | **0 MiB** | 19 MiB |
| Engine memory, one container | 173 MiB | **0.7 MiB** | 22 MiB |
| Installed packages | 265 MiB | 72 MiB | **19 MiB** |
| Disk used by the nginx image and engine data | 85.5 MiB | **60.7 MiB** | 85.1 MiB |

- nyxd starts, stops and removes containers fastest, and needs the least disk space to install.
- Podman serves the most requests. It has no daemon, so it uses almost no memory between commands.
- Podman and nyxd are close on pull and start: the 10th to 90th percentiles overlap (1.72 to 2.25 s for Podman,
  1.78 to 2.04 s for nyxd). Podman unpacks the image during the pull, nyxd at the first start.
- nyxd has the highest 99th percentile latency.

## Environment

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
| Load generator | wrk 4.2.0, in the VM | same | same |

The three disks are copies of one base installation. `iptables` for Podman and `nftables` for nyxd were installed
separately, because the Alpine packages of both do not pull them in and published ports need them.

## Method

- **Images:** `nginx:1.29-alpine` (`sha256:3bcf852aed06…`, 26 MB compressed) and `alpine:3.23`
  (`sha256:644c1ad8fc45…`), from a registry on the VM's host, so internet speed has no effect.
- **Order:** one VM at a time, in two rounds: Docker, Podman, nyxd, then the reverse.
- **Times:** medians over both rounds, measured around the CLI command: 10 pulls, each with an empty image store
  and a cold page cache; 30 starts, stops and removals; 60 short runs.
- **Load:** six runs of `wrk -t2 -c64 -d20s` after a 10-second warm-up, against the port published on the VM's
  address. The table has the median.
- **Memory:** proportional set size (PSS) of every engine process outside the containers, 5 seconds after the last
  command without a container, 10 seconds after the start with one. Mean of two rounds.

## Limits

- `wrk` shares the two CPUs with nginx and the engine. The request rates compare the engines; they are not the most
  that nginx can serve.
- The host ran other work at the same time. The medians of the two rounds differ by up to 20% for pulls, 12% for the other times
  and 2% for request rates.
- One container on one machine: the numbers say nothing about many containers, large images or arm64.

## Run it

[`bench.py`](https://github.com/zrougamed/nyxd/blob/main/benchmarks/bench.py) makes every measurement on this page and prints all samples as JSON. The samples behind the
tables are in [`2026-12-26-nginx-alpine.json`](https://github.com/zrougamed/nyxd/blob/main/benchmarks/results/2026-12-26-nginx-alpine.json).

```bash
# On a throwaway VM with one engine installed: this deletes the engine's images, containers and volumes.
BENCH_DISPOSABLE_VM=1 python3 bench.py nyxd localhost:5000    # or docker, podman
```

It needs `python3`, `wrk` and a registry that serves both images. [Workload](https://github.com/zrougamed/nyxd/blob/main/benchmarks/workload/README.md) describes the setup.
