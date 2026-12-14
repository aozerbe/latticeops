---
name: ssd-provisioner
description: Agentic workflow to probe a user's Linux host and USB SSD, build a tailored profile.env, preview dry-run changes, and safely provision a portable BlackArch + LatticeOps drive.
---

# Agentic LatticeOps SSD Provisioner

Follow this workflow whenever a user wants to create a bootable, portable Arch/BlackArch + LatticeOps USB SSD tailored to their own hardware and preferences.

## Safety Rules
1. **Never** guess `/dev/sdX`, disk serials, CPU/GPU vendors, or keyboard layouts — always run `scripts/ssd-v2/probe-host.sh --json` first.
2. **Never** run destructive partitioning/formatting stages (`run-all.sh` without `--dry-run`, or `01-partition-and-bootstrap.sh` without `--dry-run`) until the user has explicitly reviewed and confirmed the `--dry-run` plan and target disk identity (device, model, serial, size).
3. Protect internal host disks automatically by keeping `PROTECT_INTERNAL_SERIALS` populated with all probed internal disk serials unless the user explicitly asks to disable udev read-only locking (`--protect-serials none`).

## Workflow

### 1. Probe Host & Attached Disks (Read-Only, Non-Root)
Run:
```bash
./scripts/ssd-v2/probe-host.sh --json
```
Check:
- `usb_disks`: identify candidate target USB SSDs (`device`, `model`, `serial`, `size_gib`, `usb_vid_pid`, `mounts`).
- `internal_disks`: note internal disk serials that should be protected from accidental mounts when booting the portable SSD.
- `host`: check `cpu_vendor`, `gpu_vendor`, `timezone`, `locale`, `keymap`, `xkb_layout`, and `suggested_username`.
- `missing_tools`: if any required tools (`pacman`, `btrfs`, `parted`, `wipefs`, `mkfs.vfat`, `mkfs.btrfs`, `rsync`, `lsblk`) are missing on an Arch/BlackArch host, inform the user before proceeding.

### 2. Ask Tailoring Questions
Summarize the detected USB SSD(s) and host hardware cleanly, and ask the user to confirm or choose:
- **Target USB device** (must confirm exact device, model, serial, and size).
- **Target username & hostname** (default to probed non-root user + `latticeops`).
- **Desktop environment**: `kde` (Plasma), `xfce`, or `headless`.
- **Tool profile**: `minimal` (core scanners + dev runtimes), `standard` (recommended balanced suite), or `full` (extended BlackArch pentest suite).
- **Btrfs profile & sizing**: `single` data (default, full usable capacity, `dup` metadata) vs `dup` data (`--btrfs-profile dup`, opt-in for aging/unreliable drives), and `85%` root end (leaves 15% SSD over-provisioning) vs explicit size.
- **Timezone, locale, keymap**: confirm probed host values or adjust.

### 3. Generate User Profile (`profile.env`)
Run `configure-profile.sh --non-interactive` with the confirmed flags (this writes `scripts/ssd-v2/profile.env`, which is gitignored):
```bash
./scripts/ssd-v2/configure-profile.sh --non-interactive \
  --device /dev/sdX \
  --username <user> \
  --hostname <host> \
  --timezone <tz> \
  --locale <locale> \
  --keymap <keymap> \
  --xkb-layout <xkb> \
  --desktop <kde|xfce|headless> \
  --tool-profile <minimal|standard|full> \
  --btrfs-profile <single|dup> \
  --root-end <85%|...>
```

### 4. Dry-Run Verification & Explicit Approval
Run the full dry-run without root:
```bash
./scripts/ssd-v2/run-all.sh --profile ./scripts/ssd-v2/profile.env --dry-run
```
Present the dry-run summary and exact target disk banner to the user, and wait for explicit approval to erase the target USB device.

### 5. Execute Provisioning (Requires Root)
Once confirmed, execute:
```bash
sudo ./scripts/ssd-v2/run-all.sh --profile ./scripts/ssd-v2/profile.env
```
Prompting will confirm the target device basename unless `--yes` is added, and ask for `root` and `<username>` passwords interactively at the end (passwords are never logged or stored).

### 6. First-Boot Verification
After booting from the provisioned SSD, run:
```bash
sudo blackarch-firstboot-finish.sh
```
This verifies protected internal disks (`RO=1`), zram, Btrfs profile, PostgreSQL, LatticeOps health (`http://127.0.0.1:8787/api/health`), `verify-blackarch.sh`, and creates the read-only golden snapshot `/.snapshots/03-golden-ready`.
