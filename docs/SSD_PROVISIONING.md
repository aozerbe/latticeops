# Portable USB SSD Provisioning (`scripts/ssd-v2/`)

`scripts/ssd-v2/` builds a portable, dual-bootable (UEFI removable + Legacy BIOS) Arch/BlackArch + LatticeOps workstation onto an external USB SSD without disturbing your host machine's internal drives.

Provisioning is **profile-driven** and **agent-ready**: nothing is hardcoded to a single machine. You or an AI agent probe the current host first, generate a tailored `profile.env`, inspect the full `--dry-run` plan, and only then write to the target disk.

## Prerequisites

- An Arch Linux or BlackArch Linux host with: `pacman`, `pacman-key`, `parted`, `wipefs`, `blkdiscard`, `partprobe`, `blkid`, `mkfs.vfat`, `mkfs.btrfs`, `btrfs`, `chroot`, `rsync`, `lsblk`, `udevadm`, and `python3`.
- A dedicated external USB SSD (minimum ~64 GiB recommended; allocate more headroom if opting into `--btrfs-profile dup`).

## Workflow

### Step 1: Probe the Host (Read-Only, No Root Required)

```bash
./scripts/ssd-v2/probe-host.sh
# Machine-readable output for agent workflows:
./scripts/ssd-v2/probe-host.sh --json
```

The probe identifies:
- Attached USB/removable disks (`device`, `model`, `serial`, size, USB `vid:pid`, active driver).
- Internal non-USB disks (so their serials can be automatically added to `PROTECT_INTERNAL_SERIALS`).
- Host CPU vendor (`amd`/`intel`), GPU vendor, RAM size, timezone, locale, keymap, and current non-root user.

### Step 2: Generate a Hardware-Tailored `profile.env`

Run interactively:

```bash
./scripts/ssd-v2/configure-profile.sh
```

Or non-interactively (ideal for scripting or AI agents following [skills/ssd-provisioner/SKILL.md](../skills/ssd-provisioner/SKILL.md)):

```bash
./scripts/ssd-v2/configure-profile.sh --non-interactive \
  --device /dev/sdX \
  --username operator \
  --hostname latticeops \
  --desktop kde \
  --tool-profile standard \
  --btrfs-profile single \
  --root-end 85%
```

Generated profiles (`scripts/ssd-v2/profile.env` and `*.local.env`) are gitignored so machine-specific serials and preferences stay local. See [scripts/ssd-v2/profile.env.example](../scripts/ssd-v2/profile.env.example) for all keys.

### Step 3: Dry-Run Preview

Verify target disk identity checks, Btrfs subvolume layout, internal disk protection rules, package selections, and staging parameters without touching any disk:

```bash
./scripts/ssd-v2/run-all.sh --profile ./scripts/ssd-v2/profile.env --dry-run
```

### Step 4: Partition, Install & Stage (Destructive to Target USB Device)

```bash
sudo ./scripts/ssd-v2/run-all.sh --profile ./scripts/ssd-v2/profile.env
```

This executes three modular stages:
1. **`01-partition-and-bootstrap.sh`** — Creates GPT (`bios_grub` + 512 MiB `BA-ESP` + `latticeops-root` Btrfs leaving over-provisioning headroom), subvolumes (`@`, `@home`, `@log`, `@pkg`, `@postgres` with `+C` `nodatacow`, `@docker`, `@snapshots`), dual BIOS/UEFI GRUB, optional USB quirk (`0bda:9201` non-UAS if matched), and `udev` read-only locks for `PROTECT_INTERNAL_SERIALS`. Snapshots `01-base-bootable`.
2. **`02-install-blackarch-tools.sh`** — Adds GPG-verified `[blackarch]`, installs the chosen `TOOL_PROFILE` (`minimal`, `standard`, or `full`), configures Docker `overlay2` and Podman `overlay`. Snapshots `02-tools-installed`.
3. **`03-stage-latticeops.sh`** — Copies LatticeOps, initializes PostgreSQL with `--data-checksums`, stages `latticeops.service` offline, optionally syncs `/opt/exploit-intel` and isolated Node/Go toolchains, and installs `/usr/local/sbin/blackarch-firstboot-finish.sh`. Snapshots `03-latticeops-staged`.

At the end of `run-all.sh`, you are prompted interactively to set `root` and `$USERNAME` passwords inside the target chroot (never logged or stored).

### Step 5: First-Boot Verification on the Target SSD

Boot from the USB SSD, log in, and run:

```bash
sudo blackarch-firstboot-finish.sh
```

This confirms protected internal drives remain `RO=1` and unmounted, validates zram, Btrfs profile, PostgreSQL, `/api/health`, `verify-blackarch.sh`, and `blackarch-mcp` tests, and captures the read-only snapshot `/.snapshots/03-golden-ready`.

## Built-In Safeguards

- Refuses host root disks, `nvme`/`loop`/`mapper`/`md`/`dm-*` unless explicitly overridden, non-USB devices (without `--allow-non-usb`), and any device matching `PROTECT_INTERNAL_SERIALS`.
- Matches `TARGET_SERIAL` and `TARGET_MODEL` recorded in `profile.env` before formatting.
- Keeps internal disks locked read-only (`blockdev --setro`) and hidden (`UDISKS_IGNORE=1`) across boots on the target OS when `PROTECT_INTERNAL_SERIALS` is enabled.
