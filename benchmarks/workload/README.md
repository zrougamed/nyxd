# Workload

What `bench.py` runs, and how to set up the machines. `load.py` compares the engines on one machine instead; its
method is in [`../README.md`](../README.md).

## Machines

Create one VM, install `python3` and `wrk`, and copy its disk once per engine, so that the VMs differ only in the engine.
Give them the same CPU count, memory and disk settings, and run one at a time.

Install the engine as an OpenRC service. On Alpine, add `iptables` for Podman and `nftables` for nyxd: published ports
need them.

## Registry

Serve `nginx:1.29-alpine` and `alpine:3.23` from a registry that every VM reaches at the same speed, copied by digest so
that every run uses the same images:

```bash
crane registry serve --address 127.0.0.1:15000 --disk ./registry
crane copy --platform linux/amd64 nginx:1.29-alpine 127.0.0.1:15000/nginx:1.29-alpine
crane copy --platform linux/amd64 alpine:3.23 127.0.0.1:15000/alpine:3.23
```

In the VM, forward `localhost:5000` to it (for example with `socat`): Docker and nyxd use plain HTTP for `localhost`
only. Podman needs `insecure = true` for `localhost:5000` in `/etc/containers/registries.conf.d/`.

With nyxd 1.5.2 or older on the same machine, give Podman another `default_subnet` in `/etc/containers/containers.conf`:
both use `10.88.0.0/16`.

## Steps

1. Five times: delete the engine's data, drop the page cache, pull nginx, start it with `-p 8080:80` and wait for
   HTTP 200.
2. Fifteen times: start nginx, wait for HTTP 200, stop it, remove it.
3. Thirty times: `run --rm alpine true`.
4. Measure the engine's memory without a container, then with nginx running.
5. `wrk -t2 -c64`: 10 seconds of warm-up, then three runs of 20 seconds.

Repeat the whole run in the reverse engine order, to see how much the host's own load changes the numbers.
