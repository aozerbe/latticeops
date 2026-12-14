#!/usr/bin/env bash
# configure-profile.sh — generate a validated, hardware-tailored SSD v2 profile
# interactively or via --non-interactive flags for agentic workflows.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
OUT_PATH="$SCRIPT_DIR/profile.env"
NON_INTERACTIVE=0

TARGET_DEVICE="" TARGET_MODEL="" TARGET_SERIAL="" ALLOW_NON_USB="0"
PROTECT_INTERNAL_SERIALS="auto" USB_QUIRK_VID_PID="auto"
ROOT_PARTITION_END="85%" BTRFS_PROFILE="single"
HOSTNAME="latticeops" USERNAME="" USER_SHELL="/usr/bin/zsh"
TIMEZONE="" LOCALE="" KEYMAP="" XKB_LAYOUT=""
CPU_UCODE="auto" GPU_DRIVER="auto" DESKTOP_PROFILE="kde"
TOOL_PROFILE="standard" SYNC_EXPLOIT_INTEL="1" INSTALL_NODE_GO="1" ENABLE_DEVIN_BRIDGE="0"

usage() {
  cat <<USAGE
Usage: $0 [options]
Generates a tailored profile.env for scripts/ssd-v2/.

Options:
  --out PATH                     Output profile path (default: $OUT_PATH)
  --non-interactive              Do not prompt; use defaults/probed values + flags
  --device /dev/sdX              Target SSD device (required in --non-interactive)
  --allow-non-usb                Allow non-USB target (not recommended)
  --protect-serials "S1 S2"      Space-separated internal disk serials to lock RO=1 (or "auto"/"none")
  --usb-quirk SPEC               "auto", "<vid>:<pid>", or "none" (default: auto)
  --root-end SIZE                GPT root partition end, e.g. 85%, 400GiB, 100% (default: 85%)
  --btrfs-profile MODE           single or dup (default: single; dup is opt-in for aging drives)
  --hostname NAME                Target hostname (default: latticeops)
  --username USER                Target non-root user (default: current non-root user or operator)
  --shell PATH                   User login shell (default: /usr/bin/zsh)
  --timezone TZ                  Target timezone (default: host timezone or UTC)
  --locale LOCALE                Target locale (default: host locale or en_US.UTF-8)
  --keymap MAP                   Console keymap (default: host keymap or us)
  --xkb-layout LAYOUT            X11/Wayland keyboard layout (default: host xkb or us)
  --cpu-ucode TYPE               auto, amd, intel, or none (default: auto)
  --gpu-driver TYPE              auto, amd, intel, modesetting, or none (default: auto)
  --desktop MODE                 kde, xfce, or headless (default: kde)
  --tool-profile MODE            minimal, standard, or full (default: standard)
  --sync-intel 0|1               Sync /opt/exploit-intel in stage 03 (default: 1)
  --install-node-go 0|1          Pre-install /opt/node22 & /opt/go in stage 03 (default: 1)
  --enable-devin-bridge 0|1      Enable optional devin-acp loopback bridge (default: 0)
  -h, --help                     Show this help
USAGE
}

while [ $# -gt 0 ]; do
  case "$1" in
    --out) OUT_PATH="${2:?missing output path}"; shift 2 ;;
    --non-interactive) NON_INTERACTIVE=1; shift ;;
    --device) TARGET_DEVICE="${2:?missing device}"; shift 2 ;;
    --allow-non-usb) ALLOW_NON_USB=1; shift ;;
    --protect-serials) PROTECT_INTERNAL_SERIALS="${2:?missing serials}"; shift 2 ;;
    --usb-quirk) USB_QUIRK_VID_PID="${2:?missing usb-quirk}"; shift 2 ;;
    --root-end) ROOT_PARTITION_END="${2:?missing root-end}"; shift 2 ;;
    --btrfs-profile) BTRFS_PROFILE="${2:?missing btrfs-profile}"; shift 2 ;;
    --hostname) HOSTNAME="${2:?missing hostname}"; shift 2 ;;
    --username) USERNAME="${2:?missing username}"; shift 2 ;;
    --shell) USER_SHELL="${2:?missing shell}"; shift 2 ;;
    --timezone) TIMEZONE="${2:?missing timezone}"; shift 2 ;;
    --locale) LOCALE="${2:?missing locale}"; shift 2 ;;
    --keymap) KEYMAP="${2:?missing keymap}"; shift 2 ;;
    --xkb-layout) XKB_LAYOUT="${2:?missing xkb-layout}"; shift 2 ;;
    --cpu-ucode) CPU_UCODE="${2:?missing cpu-ucode}"; shift 2 ;;
    --gpu-driver) GPU_DRIVER="${2:?missing gpu-driver}"; shift 2 ;;
    --desktop) DESKTOP_PROFILE="${2:?missing desktop}"; shift 2 ;;
    --tool-profile) TOOL_PROFILE="${2:?missing tool-profile}"; shift 2 ;;
    --sync-intel) SYNC_EXPLOIT_INTEL="${2:?missing sync-intel}"; shift 2 ;;
    --install-node-go) INSTALL_NODE_GO="${2:?missing install-node-go}"; shift 2 ;;
    --enable-devin-bridge) ENABLE_DEVIN_BRIDGE="${2:?missing enable-devin-bridge}"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

PROBE_JSON="$("$SCRIPT_DIR/probe-host.sh" --json)"

eval_defaults() {
  python3 - "$PROBE_JSON" "$TARGET_DEVICE" "$PROTECT_INTERNAL_SERIALS" "$USB_QUIRK_VID_PID" "$CPU_UCODE" "$GPU_DRIVER" <<'PY'
import json, shlex, sys

probe = json.loads(sys.argv[1])
target_dev = sys.argv[2]
protect_arg = sys.argv[3]
quirk_arg = sys.argv[4]
cpu_arg = sys.argv[5]
gpu_arg = sys.argv[6]

host = probe.get("host", {})
usb_disks = probe.get("usb_disks", [])
internal_disks = probe.get("internal_disks", [])

matched = None
for d in usb_disks + internal_disks:
    if d.get("device") == target_dev:
        matched = d
        break

if protect_arg == "auto":
    serials = [d["serial"] for d in internal_disks if d.get("serial")]
    protect_val = " ".join(serials) if serials else "none"
else:
    protect_val = protect_arg

if quirk_arg == "auto":
    vidpid = (matched or {}).get("usb_vid_pid", "")
    # Known Realtek RTL9210 / RTL9201R bridge needing non-UAS quirk when UAS misbehaves
    quirk_val = vidpid if vidpid == "0bda:9201" else "none"
else:
    quirk_val = quirk_arg

cpu_val = host.get("cpu_vendor", "amd") if cpu_arg == "auto" else cpu_arg
gpu_val = host.get("gpu_vendor", "modesetting") if gpu_arg == "auto" else gpu_arg

pairs = {
    "PROBED_ROOT_DISK": probe.get("root_disk", ""),
    "PROBED_MODEL": (matched or {}).get("model", ""),
    "PROBED_SERIAL": (matched or {}).get("serial", ""),
    "PROBED_PROTECT_SERIALS": protect_val,
    "PROBED_USB_QUIRK": quirk_val,
    "PROBED_CPU_UCODE": cpu_val,
    "PROBED_GPU_DRIVER": gpu_val,
    "PROBED_TIMEZONE": host.get("timezone", "UTC"),
    "PROBED_LOCALE": host.get("locale", "en_US.UTF-8"),
    "PROBED_KEYMAP": host.get("keymap", "us"),
    "PROBED_XKB": host.get("xkb_layout", "us"),
    "PROBED_USER": host.get("suggested_username", "operator"),
    "PROBED_FIRST_USB": usb_disks[0]["device"] if len(usb_disks) == 1 else "",
}
for k, v in pairs.items():
    print(f"{k}={shlex.quote(str(v))}")
PY
}

if [ "$NON_INTERACTIVE" -ne 1 ]; then
  "$SCRIPT_DIR/probe-host.sh"
  echo
  eval "$(eval_defaults)"
  [ -n "$TARGET_DEVICE" ] || TARGET_DEVICE="$PROBED_FIRST_USB"
  read -r -p "Target SSD device [${TARGET_DEVICE:-/dev/sdX}]: " ans; [ -n "$ans" ] && TARGET_DEVICE="$ans"
  eval "$(eval_defaults)"
  [ -n "$USERNAME" ] || USERNAME="$PROBED_USER"
  [ -n "$TIMEZONE" ] || TIMEZONE="$PROBED_TIMEZONE"
  [ -n "$LOCALE" ] || LOCALE="$PROBED_LOCALE"
  [ -n "$KEYMAP" ] || KEYMAP="$PROBED_KEYMAP"
  [ -n "$XKB_LAYOUT" ] || XKB_LAYOUT="$PROBED_XKB"
  read -r -p "Target hostname [$HOSTNAME]: " ans; [ -n "$ans" ] && HOSTNAME="$ans"
  read -r -p "Target username [$USERNAME]: " ans; [ -n "$ans" ] && USERNAME="$ans"
  read -r -p "Target timezone [$TIMEZONE]: " ans; [ -n "$ans" ] && TIMEZONE="$ans"
  read -r -p "Target keyboard layout (vconsole/xkb) [$KEYMAP/$XKB_LAYOUT]: " ans
  if [ -n "$ans" ]; then KEYMAP="$ans"; XKB_LAYOUT="$ans"; fi
  read -r -p "Desktop profile (kde/xfce/headless) [$DESKTOP_PROFILE]: " ans; [ -n "$ans" ] && DESKTOP_PROFILE="$ans"
  read -r -p "Tool profile (minimal/standard/full) [$TOOL_PROFILE]: " ans; [ -n "$ans" ] && TOOL_PROFILE="$ans"
  read -r -p "Btrfs data profile (single/dup) [$BTRFS_PROFILE]: " ans; [ -n "$ans" ] && BTRFS_PROFILE="$ans"
  read -r -p "GPT root partition end [$ROOT_PARTITION_END]: " ans; [ -n "$ans" ] && ROOT_PARTITION_END="$ans"
else
  [ -n "$TARGET_DEVICE" ] || { echo "--device is required in --non-interactive mode" >&2; exit 2; }
  eval "$(eval_defaults)"
  [ -n "$USERNAME" ] || USERNAME="$PROBED_USER"
  [ -n "$TIMEZONE" ] || TIMEZONE="$PROBED_TIMEZONE"
  [ -n "$LOCALE" ] || LOCALE="$PROBED_LOCALE"
  [ -n "$KEYMAP" ] || KEYMAP="$PROBED_KEYMAP"
  [ -n "$XKB_LAYOUT" ] || XKB_LAYOUT="$PROBED_XKB"
fi

[ -n "$TARGET_DEVICE" ] || { echo "TARGET_DEVICE must not be empty" >&2; exit 2; }
if [ "$TARGET_DEVICE" = "$PROBED_ROOT_DISK" ]; then
  echo "SAFETY: refusing host root disk $TARGET_DEVICE" >&2
  exit 1
fi
case "$BTRFS_PROFILE" in dup|single) ;; *) echo "invalid --btrfs-profile: $BTRFS_PROFILE" >&2; exit 2 ;; esac
case "$DESKTOP_PROFILE" in kde|xfce|headless) ;; *) echo "invalid --desktop: $DESKTOP_PROFILE" >&2; exit 2 ;; esac
case "$TOOL_PROFILE" in minimal|standard|full) ;; *) echo "invalid --tool-profile: $TOOL_PROFILE" >&2; exit 2 ;; esac
case "$CPU_UCODE" in auto|amd|intel|none) ;; *) echo "invalid --cpu-ucode: $CPU_UCODE" >&2; exit 2 ;; esac
case "$GPU_DRIVER" in auto|amd|intel|nvidia|modesetting|none) ;; *) echo "invalid --gpu-driver: $GPU_DRIVER" >&2; exit 2 ;; esac
if [[ ! "$USERNAME" =~ ^[a-z_][a-z0-9_-]{0,31}$ ]] || [ "$USERNAME" = "root" ]; then
  echo "invalid non-root username: $USERNAME" >&2
  exit 2
fi

TARGET_MODEL="$PROBED_MODEL"
TARGET_SERIAL="$PROBED_SERIAL"
PROTECT_INTERNAL_SERIALS="$PROBED_PROTECT_SERIALS"
USB_QUIRK_VID_PID="$PROBED_USB_QUIRK"
CPU_UCODE="$PROBED_CPU_UCODE"
GPU_DRIVER="$PROBED_GPU_DRIVER"

mkdir -p "$(dirname "$OUT_PATH")"
cat > "$OUT_PATH" <<EOF
# Generated by configure-profile.sh
TARGET_DEVICE=$(printf '%q' "$TARGET_DEVICE")
TARGET_MODEL=$(printf '%q' "$TARGET_MODEL")
TARGET_SERIAL=$(printf '%q' "$TARGET_SERIAL")
ALLOW_NON_USB=$(printf '%q' "$ALLOW_NON_USB")
PROTECT_INTERNAL_SERIALS=$(printf '%q' "$PROTECT_INTERNAL_SERIALS")
USB_QUIRK_VID_PID=$(printf '%q' "$USB_QUIRK_VID_PID")
ROOT_PARTITION_END=$(printf '%q' "$ROOT_PARTITION_END")
BTRFS_PROFILE=$(printf '%q' "$BTRFS_PROFILE")
HOSTNAME=$(printf '%q' "$HOSTNAME")
USERNAME=$(printf '%q' "$USERNAME")
USER_SHELL=$(printf '%q' "$USER_SHELL")
TIMEZONE=$(printf '%q' "$TIMEZONE")
LOCALE=$(printf '%q' "$LOCALE")
KEYMAP=$(printf '%q' "$KEYMAP")
XKB_LAYOUT=$(printf '%q' "$XKB_LAYOUT")
CPU_UCODE=$(printf '%q' "$CPU_UCODE")
GPU_DRIVER=$(printf '%q' "$GPU_DRIVER")
DESKTOP_PROFILE=$(printf '%q' "$DESKTOP_PROFILE")
TOOL_PROFILE=$(printf '%q' "$TOOL_PROFILE")
SYNC_EXPLOIT_INTEL=$(printf '%q' "$SYNC_EXPLOIT_INTEL")
INSTALL_NODE_GO=$(printf '%q' "$INSTALL_NODE_GO")
ENABLE_DEVIN_BRIDGE=$(printf '%q' "$ENABLE_DEVIN_BRIDGE")
EOF
chmod 0644 "$OUT_PATH"
printf '[+] Wrote SSD provisioning profile: %s\n' "$OUT_PATH"
