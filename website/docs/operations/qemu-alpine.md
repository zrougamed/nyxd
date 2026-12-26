# Alpine 3.23 in QEMU

Try nyxd in a small Alpine Linux 3.23 VM on x86_64, or test an arm64 build before installing it on a board such as a
Raspberry Pi.

## Why Alpine virt ISO?

The **virt** flavour is small (~67 MiB), ships a kernel that works well under QEMU, and has a serial console, so it needs no display.

## x86_64 (typical laptop / CI host)

1. Download the latest **3.23.x** virt ISO from the [Alpine 3.23 x86_64 release directory](https://dl-cdn.alpinelinux.org/alpine/v3.23/releases/x86_64/) (pick the current `alpine-virt-3.23.*-x86_64.iso`).

2. Run the helper script (see [scripts/qemu-alpine-nyxd.sh](https://github.com/zrougamed/nyxd/blob/main/scripts/qemu-alpine-nyxd.sh)) or manually:

```bash
qemu-system-x86_64 \
  -machine accel=kvm:tcg \
  -m 2048 -smp 2 \
  -netdev user,id=n0,hostfwd=tcp::5555-:22 \
  -device virtio-net-pci,netdev=n0 \
  -drive file=./alpine-virt-3.23.4-x86_64.iso,media=cdrom,if=virtio \
  -serial mon:stdio
```

Set the ISO path. Without KVM, use `-machine accel=tcg` (slow). `hostfwd` makes the VM's SSH port reachable on port 5555.

3. Inside Alpine, install Go, crun, git, build **nyxd** from this repo, and run the daemon as root (same flow as [Install](/docs/getting-started/install)).

## aarch64 (ARM64 guest on a PC)

Use **`qemu-system-aarch64`** with a **virt** machine and a **3.23** aarch64 ISO from [releases/aarch64](https://dl-cdn.alpinelinux.org/alpine/v3.23/releases/aarch64/). It also needs UEFI firmware, which distributions package as `edk2` or `qemu-efi-aarch64`.

## Scripted helper

```bash
chmod +x scripts/qemu-alpine-nyxd.sh
./scripts/qemu-alpine-nyxd.sh              # x86_64, downloads 3.23.4 virt ISO if missing
ARCH=aarch64 ./scripts/qemu-alpine-nyxd.sh /path/to/alpine-virt-3.23.x-aarch64.iso
```

Environment variables are documented at the top of the script.
