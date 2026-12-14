#!/usr/bin/env bash
# 03-stage-latticeops.sh — stage LatticeOps, PostgreSQL, optional exploit
# intelligence mirrors, and isolated Node/Go toolchains into the mounted SSD.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_DEFAULT="$(cd "$SCRIPT_DIR/../.." && pwd)"
# shellcheck source=common.sh
. "$SCRIPT_DIR/common.sh"

PROFILE_FILE=""
ARGS=("$@")
i=0
while [ $i -lt ${#ARGS[@]} ]; do
  if [ "${ARGS[$i]}" = "--profile" ] && [ $((i + 1)) -lt ${#ARGS[@]} ]; then
    PROFILE_FILE="${ARGS[$((i + 1))]}"
    break
  fi
  i=$((i + 1))
done
load_profile_file "$PROFILE_FILE"

REPO="$REPO_DEFAULT"
DRY_RUN=0 KEEP_MOUNTED=0 SKIP_INTEL=0
usage() {
  cat <<USAGE
Usage: $0 [--profile PATH] --device /dev/sdX [options]
  --profile PATH          Load profile settings
  --device /dev/sdX       Target removable SSD block device
  --repo PATH             LatticeOps repository path (default: $REPO_DEFAULT)
  --username USER         Target non-root user (default: $USERNAME)
  --skip-intel            Skip /opt/exploit-intel synchronization
  --dry-run               Verify inputs and print planned actions only
  --keep-mounted          Leave target mounted
  --allow-non-usb         Allow non-USB target device
USAGE
}

while [ $# -gt 0 ]; do
  case "$1" in
    --profile) shift 2 ;;
    --device) TARGET_DEVICE="${2:?missing device}"; shift 2 ;;
    --repo) REPO="${2:?missing repo}"; shift 2 ;;
    --username) USERNAME="${2:?missing username}"; shift 2 ;;
    --skip-intel) SKIP_INTEL=1; SYNC_EXPLOIT_INTEL=0; shift ;;
    --dry-run) DRY_RUN=1; shift ;;
    --keep-mounted) KEEP_MOUNTED=1; shift ;;
    --allow-non-usb) ALLOW_NON_USB=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

validate_profile_settings
[ -n "$TARGET_DEVICE" ] || die "--device required (or set TARGET_DEVICE in --profile)"
verify_target_device "$TARGET_DEVICE" "$ALLOW_NON_USB" "$TARGET_SERIAL" "$TARGET_MODEL"
[ "$SKIP_INTEL" -eq 1 ] && SYNC_EXPLOIT_INTEL=0

if [ "$DRY_RUN" -eq 1 ]; then
  cat <<PLAN
DRY RUN — no target writes, copies, or chroot mutations will be performed.
Inputs: repo=$REPO user=$USERNAME sync_intel=$SYNC_EXPLOIT_INTEL install_node_go=$INSTALL_NODE_GO enable_devin_bridge=$ENABLE_DEVIN_BRIDGE
Planned actions:
  1. mount target tree and copy LatticeOps to /home/$USERNAME/Projects/latticeops and /opt/latticeops-src
  2. sync /opt/exploit-intel standard profile if SYNC_EXPLOIT_INTEL=1
  3. initialize PostgreSQL (--data-checksums on @postgres nodatacow) and stage LatticeOps offline via scripts/install-blackarch.sh --yes --no-start
  4. install isolated /opt/node22 (Playwright MCP) and /opt/go with SHA256 verification if INSTALL_NODE_GO=1
  5. render devin-acp-bridge systemd unit for $USERNAME only if ENABLE_DEVIN_BRIDGE=1
  6. persist non-secret SSD profile to /etc/latticeops/ssd-profile.env and install blackarch-firstboot-finish.sh
  7. create snapshot 03-latticeops-staged
PLAN
  exit 0
fi
[ "$(id -u)" -eq 0 ] || die "run as root (or use --dry-run)"
[ -d "$REPO" ] || die "repo not found: $REPO"
[ -x "$REPO/scripts/install-blackarch.sh" ] || die "missing install-blackarch.sh in $REPO"

cleanup() { if [ "$KEEP_MOUNTED" -ne 1 ]; then unmount_target_tree; fi; }
trap cleanup EXIT
mount_target_tree "$TARGET_DEVICE"

TARGET_HOME="$MNT_ROOT/home/$USERNAME"
[ -d "$TARGET_HOME" ] || mkdir -p "$TARGET_HOME"
mkdir -p "$TARGET_HOME/Projects" "$MNT_ROOT/opt" "$MNT_ROOT/etc/latticeops"

info "Copying LatticeOps repository into target"
rsync -a --exclude='.git/' --exclude='*.iso' --exclude='*.gguf' --exclude='__pycache__/' \
  --exclude='node_modules/' --exclude='web/.next/' --exclude='scripts/ssd-v2/profile.env' \
  --exclude='scripts/ssd-v2/*.local.env' \
  "$REPO/" "$TARGET_HOME/Projects/latticeops/"
rsync -a --exclude='.git/' --exclude='*.iso' --exclude='*.gguf' --exclude='__pycache__/' \
  --exclude='node_modules/' --exclude='web/.next/' --exclude='scripts/ssd-v2/profile.env' \
  --exclude='scripts/ssd-v2/*.local.env' \
  "$REPO/" "$MNT_ROOT/opt/latticeops-src/"
chown -R 1000:1000 "$TARGET_HOME"

if [ "$SYNC_EXPLOIT_INTEL" = "1" ] && [ -f "$REPO/scripts/update_exploit_intel.py" ]; then
  info "Synchronizing /opt/exploit-intel standard profile inside chroot"
  chroot "$MNT_ROOT" python3 /opt/latticeops-src/scripts/update_exploit_intel.py --root /opt/exploit-intel --profile standard || warn "exploit-intel sync failed (non-fatal offline)"
fi

if [ "$INSTALL_NODE_GO" = "1" ]; then
  info "Pre-installing isolated Node.js v22.23.5 and Go 1.26.3 with SHA256 verification"
  if [ ! -x "$MNT_ROOT/opt/node22/bin/node" ]; then
    tmpnode="$(mktemp -d /tmp/node22-stage.XXXXXX)"
    curl -fsSLo "$tmpnode/node-v22.23.5-linux-x64.tar.xz" "https://nodejs.org/dist/v22.23.5/node-v22.23.5-linux-x64.tar.xz"
    curl -fsSLo "$tmpnode/SHASUMS256.txt" "https://nodejs.org/dist/v22.23.5/SHASUMS256.txt"
    (cd "$tmpnode" && grep ' node-v22.23.5-linux-x64.tar.xz$' SHASUMS256.txt | sha256sum -c -)
    mkdir -p "$MNT_ROOT/opt/node22"
    tar -xJf "$tmpnode/node-v22.23.5-linux-x64.tar.xz" -C "$MNT_ROOT/opt/node22" --strip-components=1
    rm -rf "$tmpnode"
  fi
  chroot "$MNT_ROOT" env PATH=/opt/node22/bin:/usr/bin:/bin PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 npm install -g @playwright/cli @playwright/mcp || warn "global Playwright package install failed"
  if [ ! -x "$MNT_ROOT/opt/go/bin/go" ]; then
    tmpgo="$(mktemp -d /tmp/go-stage.XXXXXX)"
    curl -fsSLo "$tmpgo/go.tar.gz" "https://go.dev/dl/go1.26.3.linux-amd64.tar.gz"
    (cd "$tmpgo" && echo '2b2cfc7148493da5e73981bffbf3353af381d5f93e789c82c79aff64962eb556  go.tar.gz' | sha256sum -c -)
    rm -rf "$MNT_ROOT/opt/go"
    mkdir -p "$MNT_ROOT/opt"
    tar -xzf "$tmpgo/go.tar.gz" -C "$MNT_ROOT/opt"
    rm -rf "$tmpgo"
  fi
fi

info "Initializing PostgreSQL and staging LatticeOps offline"
mkdir -p "$MNT_ROOT/var/lib/postgres/data"
chroot "$MNT_ROOT" chown postgres:postgres /var/lib/postgres /var/lib/postgres/data
chmod 0700 "$MNT_ROOT/var/lib/postgres/data"
if [ ! -f "$MNT_ROOT/var/lib/postgres/data/PG_VERSION" ]; then
  chroot "$MNT_ROOT" runuser -u postgres -- initdb -D /var/lib/postgres/data --locale=C --encoding=UTF8 --data-checksums
fi
chroot "$MNT_ROOT" env PATH=/opt/go/bin:/opt/node22/bin:/usr/bin:/bin /opt/latticeops-src/scripts/install-blackarch.sh --yes --no-start
touch "$MNT_ROOT/etc/latticeops/latticeops.env"
grep -q '^NMAP_PRIVILEGED=1$' "$MNT_ROOT/etc/latticeops/latticeops.env" || echo 'NMAP_PRIVILEGED=1' >> "$MNT_ROOT/etc/latticeops/latticeops.env"
if [ -x "$MNT_ROOT/opt/node22/bin/node" ]; then
  sed -i '/^PATH=/d' "$MNT_ROOT/etc/latticeops/latticeops.env"
  echo 'PATH=/opt/node22/bin:/usr/local/sbin:/usr/local/bin:/usr/bin:/bin' >> "$MNT_ROOT/etc/latticeops/latticeops.env"
fi
chroot "$MNT_ROOT" usermod -aG wireshark latticeops 2>/dev/null || warn "could not add latticeops to wireshark group"

if [ "$ENABLE_DEVIN_BRIDGE" = "1" ] && [ -f "$REPO/deploy/systemd/devin-acp-bridge.service" ]; then
  info "Staging optional devin-acp-bridge unit for $USERNAME (generate token on first boot)"
  mkdir -p "$MNT_ROOT/etc/devin-acp-bridge"
  chown root:1000 "$MNT_ROOT/etc/devin-acp-bridge"
  chmod 0750 "$MNT_ROOT/etc/devin-acp-bridge"
  sed -e "s#__BRIDGE_USER__#${USERNAME}#g" -e "s#__BRIDGE_GROUP__#${USERNAME}#g" \
    "$REPO/deploy/systemd/devin-acp-bridge.service" > "$MNT_ROOT/etc/systemd/system/devin-acp-bridge.service"
  chmod 0644 "$MNT_ROOT/etc/systemd/system/devin-acp-bridge.service"
fi

# Persist resolved non-secret settings for firstboot completion
cat > "$MNT_ROOT/etc/latticeops/ssd-profile.env" <<EOF
TARGET_MODEL=$(printf '%q' "$TARGET_MODEL")
TARGET_SERIAL=$(printf '%q' "$TARGET_SERIAL")
PROTECT_INTERNAL_SERIALS=$(printf '%q' "$PROTECT_INTERNAL_SERIALS")
USB_QUIRK_VID_PID=$(printf '%q' "$USB_QUIRK_VID_PID")
BTRFS_PROFILE=$(printf '%q' "$BTRFS_PROFILE")
HOSTNAME=$(printf '%q' "$HOSTNAME")
USERNAME=$(printf '%q' "$USERNAME")
DESKTOP_PROFILE=$(printf '%q' "$DESKTOP_PROFILE")
TOOL_PROFILE=$(printf '%q' "$TOOL_PROFILE")
SYNC_EXPLOIT_INTEL=$(printf '%q' "$SYNC_EXPLOIT_INTEL")
INSTALL_NODE_GO=$(printf '%q' "$INSTALL_NODE_GO")
ENABLE_DEVIN_BRIDGE=$(printf '%q' "$ENABLE_DEVIN_BRIDGE")
EOF
chmod 0644 "$MNT_ROOT/etc/latticeops/ssd-profile.env"
install -m 0755 -o root -g root "$SCRIPT_DIR/blackarch-firstboot-finish.sh" "$MNT_ROOT/usr/local/sbin/blackarch-firstboot-finish.sh"

info "Static pre-unmount verification"
if lsattr -d "$MNT_ROOT/var/lib/postgres" 2>/dev/null | grep -q 'C'; then ok "@postgres nodatacow +C present"; else die "@postgres lacks nodatacow +C"; fi
for f in boot/vmlinuz-linux boot/initramfs-linux.img boot/grub/grub.cfg boot/efi/EFI/BOOT/BOOTX64.EFI; do
  [ -e "$MNT_ROOT/$f" ] || die "missing required target artifact: $f"
done
check_protected_disks_untouched
snapshot_root "03-latticeops-staged" 2>/dev/null || warn "could not create staging snapshot"
sync
ok "stage 03 complete: LatticeOps staged offline"
