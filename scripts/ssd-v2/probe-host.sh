#!/usr/bin/env bash
# probe-host.sh — read-only hardware, disk, and host environment discovery
# for user-tailored and agentic LatticeOps SSD provisioning.
set -euo pipefail

JSON_MODE=0
while [ $# -gt 0 ]; do
  case "$1" in
    --json) JSON_MODE=1; shift ;;
    -h|--help)
      cat <<USAGE
Usage: $0 [--json]
Inspects attached disks, CPU/GPU vendors, memory, host locale/timezone/keymap,
and required partitioning/bootstrap tools without making any disk changes.
USAGE
      exit 0
      ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

command -v python3 >/dev/null 2>&1 || { echo "python3 is required for probe-host.sh" >&2; exit 1; }

python3 - "$JSON_MODE" <<'PY'
import json
import os
import pwd
import re
import shutil
import subprocess
import sys
from pathlib import Path

json_mode = sys.argv[1] == "1"


def run_text(cmd):
    try:
        res = subprocess.run(cmd, capture_output=True, text=True, check=False)
        return res.stdout.strip()
    except OSError:
        return ""


def find_root_disk():
    src = run_text(["findmnt", "-no", "SOURCE", "/"])
    if not src:
        return ""
    src = src.split("[")[0]
    pk = run_text(["lsblk", "-no", "PKNAME", src])
    if pk:
        return f"/dev/{pk.splitlines()[0].strip()}"
    base = Path(src).name
    return f"/dev/{base}" if base else ""


root_disk = find_root_disk()
lsblk_raw = run_text([
    "lsblk", "-J", "-b", "-o",
    "NAME,PATH,TYPE,SIZE,MODEL,SERIAL,TRAN,RM,HOTPLUG,RO,MOUNTPOINTS,FSTYPE,LABEL"
])
blockdevices = []
if lsblk_raw:
    try:
        blockdevices = json.loads(lsblk_raw).get("blockdevices", [])
    except json.JSONDecodeError:
        blockdevices = []


def flatten_mounts(node):
    mounts = [m for m in (node.get("mountpoints") or []) if m]
    for child in node.get("children") or []:
        mounts.extend(flatten_mounts(child))
    return mounts


def sysfs_usb_info(dev_name):
    sys_block = Path(f"/sys/class/block/{dev_name}/device")
    if not sys_block.exists():
        return "", ""
    resolved = str(sys_block.resolve())
    usb_vid_pid = ""
    driver = ""
    cur = sys_block.resolve()
    for parent in [cur, *cur.parents]:
        if (parent / "idVendor").exists() and (parent / "idProduct").exists():
            vid = (parent / "idVendor").read_text().strip().lower()
            pid = (parent / "idProduct").read_text().strip().lower()
            if vid and pid:
                usb_vid_pid = f"{vid}:{pid}"
            break
    if "/usb" in resolved:
        for parent in [cur, *cur.parents]:
            drv_link = parent / "driver"
            if drv_link.is_symlink():
                name = drv_link.resolve().name
                if name in ("uas", "usb-storage"):
                    driver = name
                    break
    return usb_vid_pid, driver


removable_usb_disks = []
internal_disks = []
for dev in blockdevices:
    if dev.get("type") != "disk":
        continue
    name = dev.get("name") or ""
    if name.startswith(("loop", "zram", "dm-", "md", "sr")):
        continue
    path = dev.get("path") or f"/dev/{name}"
    size_bytes = int(dev.get("size") or 0)
    size_gib = round(size_bytes / (1024 ** 3), 1)
    model = (dev.get("model") or "").strip()
    serial = (dev.get("serial") or "").strip()
    tran = (dev.get("tran") or "").strip().lower()
    rm = bool(dev.get("rm"))
    hotplug = bool(dev.get("hotplug"))
    mounts = flatten_mounts(dev)
    usb_vid_pid, usb_driver = sysfs_usb_info(name)
    entry = {
        "device": path,
        "name": name,
        "model": model,
        "serial": serial,
        "size_bytes": size_bytes,
        "size_gib": size_gib,
        "transport": tran or "unknown",
        "removable": rm or hotplug,
        "ro": bool(dev.get("ro")),
        "usb_vid_pid": usb_vid_pid,
        "usb_driver": usb_driver,
        "mounts": mounts,
        "is_root_disk": path == root_disk,
    }
    if tran == "usb" or usb_vid_pid:
        removable_usb_disks.append(entry)
    else:
        internal_disks.append(entry)


def detect_cpu_vendor():
    try:
        text = Path("/proc/cpuinfo").read_text(errors="ignore")
        if "AuthenticAMD" in text:
            return "amd"
        if "GenuineIntel" in text:
            return "intel"
    except OSError:
        pass
    return "other"


def detect_gpu_vendor():
    pci = run_text(["lspci"]) if shutil.which("lspci") else ""
    for line in pci.splitlines():
        if any(k in line for k in ("VGA", "3D", "Display")):
            low = line.lower()
            if "amd" in low or "ati" in low or "radeon" in low:
                return "amd"
            if "intel" in low:
                return "intel"
            if "nvidia" in low:
                return "nvidia"
    drm_vendors = set()
    for p in Path("/sys/class/drm").glob("card*/device/vendor"):
        try:
            drm_vendors.add(p.read_text().strip().lower())
        except OSError:
            pass
    if "0x1002" in drm_vendors:
        return "amd"
    if "0x8086" in drm_vendors:
        return "intel"
    if "0x10de" in drm_vendors:
        return "nvidia"
    return "other"


def detect_ram_mib():
    try:
        for line in Path("/proc/meminfo").read_text().splitlines():
            if line.startswith("MemTotal:"):
                kb = int(re.findall(r"\d+", line)[0])
                return kb // 1024
    except (OSError, IndexError, ValueError):
        pass
    return 0


def detect_timezone():
    tz = run_text(["timedatectl", "show", "-p", "Timezone", "--value"])
    if tz:
        return tz
    try:
        target = str(Path("/etc/localtime").resolve())
        if "/zoneinfo/" in target:
            return target.split("/zoneinfo/", 1)[1]
    except OSError:
        pass
    return "UTC"


def detect_locale():
    try:
        for line in Path("/etc/locale.conf").read_text().splitlines():
            if line.startswith("LANG="):
                return line.split("=", 1)[1].strip().strip("\"'")
    except OSError:
        pass
    return os.environ.get("LANG") or "en_US.UTF-8"


def detect_keymap():
    keymap = "us"
    xkb = "us"
    try:
        for line in Path("/etc/vconsole.conf").read_text().splitlines():
            if line.startswith("KEYMAP="):
                keymap = line.split("=", 1)[1].strip().strip("\"'") or keymap
            elif line.startswith("XKBLAYOUT="):
                xkb = line.split("=", 1)[1].strip().strip("\"'") or xkb
    except OSError:
        pass
    return keymap, xkb


keymap, xkb_layout = detect_keymap()
sudo_user = os.environ.get("SUDO_USER") or pwd.getpwuid(os.getuid()).pw_name
if sudo_user == "root":
    sudo_user = "operator"

required_tools = [
    "pacman", "pacman-key", "parted", "wipefs", "blkdiscard",
    "partprobe", "blkid", "mkfs.vfat", "mkfs.btrfs", "btrfs",
    "chroot", "rsync", "lsblk", "udevadm",
]
tools_present = {t: bool(shutil.which(t)) for t in required_tools}

payload = {
    "usb_disks": removable_usb_disks,
    "internal_disks": internal_disks,
    "root_disk": root_disk,
    "host": {
        "cpu_vendor": detect_cpu_vendor(),
        "gpu_vendor": detect_gpu_vendor(),
        "ram_mib": detect_ram_mib(),
        "timezone": detect_timezone(),
        "locale": detect_locale(),
        "keymap": keymap,
        "xkb_layout": xkb_layout,
        "suggested_username": sudo_user,
    },
    "tools": tools_present,
    "missing_tools": [k for k, v in tools_present.items() if not v],
}

if json_mode:
    print(json.dumps(payload, indent=2))
else:
    print("=== USB / Removable Disks ===")
    if not removable_usb_disks:
        print("  (none detected)")
    for d in removable_usb_disks:
        print(
            f"  {d['device']}  {d['size_gib']} GiB  model={d['model'] or '?'}  "
            f"serial={d['serial'] or '?'}  vid:pid={d['usb_vid_pid'] or '?'}  "
            f"driver={d['usb_driver'] or '?'}  mounts={','.join(d['mounts']) or 'none'}"
        )
    print("\n=== Internal Disks (Protection Candidates) ===")
    for d in internal_disks:
        tag = " [ROOT]" if d["is_root_disk"] else ""
        print(
            f"  {d['device']}{tag}  {d['size_gib']} GiB  model={d['model'] or '?'}  "
            f"serial={d['serial'] or '?'}  ro={int(d['ro'])}"
        )
    h = payload["host"]
    print("\n=== Host Environment ===")
    print(
        f"  CPU={h['cpu_vendor']}  GPU={h['gpu_vendor']}  RAM={h['ram_mib']} MiB  "
        f"TZ={h['timezone']}  Locale={h['locale']}  Keymap={h['keymap']}/{h['xkb_layout']}  "
        f"SuggestedUser={h['suggested_username']}"
    )
    missing = payload["missing_tools"]
    print(f"\n=== Missing Provisioning Tools ===\n  {', '.join(missing) if missing else 'none (all present)'}")
PY
