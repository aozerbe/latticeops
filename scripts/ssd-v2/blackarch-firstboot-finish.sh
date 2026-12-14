#!/usr/bin/env bash
# blackarch-firstboot-finish.sh — post-boot verification and snapshot helper
# for LatticeOps SSD v2 installations. Runs as root on the booted SSD.
set -euo pipefail

PROFILE_FILE="/etc/latticeops/ssd-profile.env"
DRY_RUN=0 SKIP_INTEL_CHECK=0

while [ $# -gt 0 ]; do
  case "$1" in
    --profile) PROFILE_FILE="${2:?missing profile}"; shift 2 ;;
    --dry-run) DRY_RUN=1; shift ;;
    --skip-intel-check) SKIP_INTEL_CHECK=1; shift ;;
    -h|--help)
      cat <<USAGE
Usage: $0 [--profile PATH] [--dry-run] [--skip-intel-check]
Completes live service checks, verifies disk/Btrfs/MCP state, runs
verify-blackarch.sh, and creates read-only snapshot /.snapshots/03-golden-ready.
USAGE
      exit 0
      ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

info() { printf '\033[36m[*]\033[0m %s\n' "$*"; }
ok()   { printf '\033[32m[+]\033[0m %s\n' "$*"; }
warn() { printf '\033[33m[!]\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[31m[x]\033[0m %s\n' "$*" >&2; exit 1; }

PROTECT_INTERNAL_SERIALS="none"
USB_QUIRK_VID_PID="none"
BTRFS_PROFILE="single"
SYNC_EXPLOIT_INTEL="1"
ENABLE_DEVIN_BRIDGE="0"
USERNAME="operator"
if [ -f "$PROFILE_FILE" ]; then
  # shellcheck disable=SC1090
  . "$PROFILE_FILE"
fi

if [ "$DRY_RUN" -eq 1 ]; then
  cat <<PLAN
DRY RUN — no service, PostgreSQL, network, or snapshot writes will be performed.
Profile: $PROFILE_FILE (user=$USERNAME, btrfs=$BTRFS_PROFILE, protected='$PROTECT_INTERNAL_SERIALS', usb_quirk=$USB_QUIRK_VID_PID, devin_bridge=$ENABLE_DEVIN_BRIDGE)
Planned actions:
  1. verify every serial in PROTECT_INTERNAL_SERIALS is RO=1 and unmounted (if configured)
  2. verify zram swap, Btrfs metadata/data profile, and optional USB quirk binding
  3. ensure postgresql, docker, avahi-daemon, and latticeops are active
  4. set traffic_capture=true and run /opt/latticeops-src/scripts/configure-blackarch-full.sh
  5. restart latticeops and verify http://127.0.0.1:8787/api/health
  6. run verify-blackarch.sh, blackarch-mcp unit tests, and exploit-intel checks
  7. optionally check devin-acp-bridge if ENABLE_DEVIN_BRIDGE=1
  8. create read-only snapshot /.snapshots/03-golden-ready
PLAN
  exit 0
fi
[ "$(id -u)" -eq 0 ] || die "run as root on the booted SSD (or use --dry-run)"

if [ -n "$PROTECT_INTERNAL_SERIALS" ] && [ "$PROTECT_INTERNAL_SERIALS" != "none" ]; then
  info "Verifying protected internal disks are RO=1 and unmounted"
  for ser in $PROTECT_INTERNAL_SERIALS; do
    dev="$(lsblk -pn -o PATH,SERIAL 2>/dev/null | awk -v s="$ser" '$2 == s { print $1; exit }')"
    [ -n "$dev" ] || { warn "protected serial $ser not attached on this host"; continue; }
    while read -r name ro mp; do
      [ -n "$name" ] || continue
      if [ "$ro" != "1" ] || [ -n "$mp" ]; then
        die "UNSAFE protected disk node $name ($ser): RO=$ro MOUNTPOINT=${mp:-none}"
      fi
    done < <(lsblk -ln -o NAME,RO,MOUNTPOINT "$dev" 2>/dev/null || true)
  done
  ok "all attached protected disks are RO=1 and unmounted"
fi

info "Verifying zram, Btrfs profile, and optional USB storage rules"
swapon --show | grep -q zram0 || warn "zram0 swap is not active"
btrfs filesystem df / | grep -qi "Data, ${BTRFS_PROFILE}" || warn "root Btrfs Data profile is not ${BTRFS_PROFILE}"
btrfs filesystem df / | grep -q 'Metadata, DUP' || die "root Btrfs Metadata profile is not DUP"
if [[ "$USB_QUIRK_VID_PID" =~ ^([0-9a-fA-F]{4}):([0-9a-fA-F]{4})$ ]]; then
  q_vid="${BASH_REMATCH[1],,}"; q_pid="${BASH_REMATCH[2],,}"
  usb_ok=0
  for iface_link in /sys/bus/usb/drivers/usb-storage/*:*; do
    [ -e "$iface_link" ] || continue
    usbdev="${iface_link##*/}"; usbdev="${usbdev%%:*}"
    if [ "$(cat "/sys/bus/usb/devices/$usbdev/idVendor" 2>/dev/null)" = "$q_vid" ] && \
       [ "$(cat "/sys/bus/usb/devices/$usbdev/idProduct" 2>/dev/null)" = "$q_pid" ]; then
      usb_ok=1
    fi
  done
  [ "$usb_ok" -eq 1 ] || warn "configured USB quirk $q_vid:$q_pid not currently bound to usb-storage"
fi
ok "storage and swap verification complete"

info "Ensuring core services are active"
for svc in postgresql docker avahi-daemon latticeops; do
  systemctl start "$svc.service" 2>/dev/null || true
  systemctl is-active --quiet "$svc" || die "required service is not active: $svc"
done
ok "core services active"

info "Enabling traffic capture and applying BlackArch integration"
runuser -u postgres -- psql -d latticeops -v ON_ERROR_STOP=1 -c \
  "INSERT INTO settings(key,value) VALUES ('traffic_capture','true') ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now();" >/dev/null
/opt/latticeops-src/scripts/configure-blackarch-full.sh

info "Restarting LatticeOps and checking /api/health"
systemctl restart latticeops.service
for _ in $(seq 1 60); do curl -fsS --max-time 2 http://127.0.0.1:8787/api/health >/dev/null 2>&1 && break; sleep 1; done
curl -fsS --max-time 5 http://127.0.0.1:8787/api/health >/dev/null || die "LatticeOps /api/health did not become ready"
ok "LatticeOps API is healthy"

info "Running full verify-blackarch suite"
verify_log="$(mktemp /tmp/verify-blackarch.XXXXXX.log)"
trap 'rm -f "$verify_log"' EXIT
/opt/latticeops-src/scripts/verify-blackarch.sh 2>&1 | tee "$verify_log"
if grep -Eq '[1-9][0-9]* failed|[1-9][0-9]* warnings' "$verify_log"; then
  die "verify-blackarch.sh reported failures or warnings"
fi
ok "verify-blackarch passed with zero failures and zero warnings"

info "Running blackarch-mcp unit tests"
python3 -m unittest discover -s /opt/latticeops-src/adapters/blackarch-mcp -v
if [ "$SKIP_INTEL_CHECK" -ne 1 ] && [ "$SYNC_EXPLOIT_INTEL" = "1" ]; then
  python3 /opt/latticeops-src/scripts/update_exploit_intel.py --root /opt/exploit-intel --profile standard --check --json
fi

if [ "$ENABLE_DEVIN_BRIDGE" = "1" ] && systemctl is-enabled devin-acp-bridge.service >/dev/null 2>&1; then
  info "Checking optional devin-acp-bridge health"
  curl -fsS --max-time 5 http://127.0.0.1:4098/health >/dev/null || warn "devin-acp-bridge not yet healthy (configure /etc/devin-acp-bridge/bridge.env)"
fi

info "Creating golden read-only Btrfs snapshot"
mkdir -p /.snapshots
if [ ! -e /.snapshots/03-golden-ready ]; then
  btrfs subvolume snapshot -r / /.snapshots/03-golden-ready
fi
sync
ok "golden snapshot present: /.snapshots/03-golden-ready"

cat <<'NEXT'

============================================================
SSD first-boot setup succeeded.

Next steps:
  1. Open http://127.0.0.1:8787 and set the LatticeOps administrator password.
  2. Configure at least one LLM provider in LatticeOps Settings.
  3. Optional: run `mullvad account login` before activating pentest-egress-gate.
============================================================
NEXT
