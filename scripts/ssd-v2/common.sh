#!/usr/bin/env bash
# Shared helpers for the LatticeOps SSD v2 provisioning suite. Source only.

info() { printf '\033[36m[*]\033[0m %s\n' "$*"; }
ok()   { printf '\033[32m[+]\033[0m %s\n' "$*"; }
warn() { printf '\033[33m[!]\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[31m[x]\033[0m %s\n' "$*" >&2; exit 1; }

MNT_ROOT="${MNT_ROOT:-/mnt/ba-root}"
MNT_TOP="${MNT_TOP:-/mnt/ba-top}"
BTRFS_OPTS="rw,noatime,compress=zstd:3,ssd,discard=async,space_cache=v2"
BTRFS_NOCOW_OPTS="rw,noatime,nodatacow,ssd,discard=async,space_cache=v2"

# Defaults (overridden cleanly by --profile PATH and CLI flags)
TARGET_DEVICE="${TARGET_DEVICE:-}"
TARGET_MODEL="${TARGET_MODEL:-}"
TARGET_SERIAL="${TARGET_SERIAL:-}"
ALLOW_NON_USB="${ALLOW_NON_USB:-0}"
PROTECT_INTERNAL_SERIALS="${PROTECT_INTERNAL_SERIALS:-none}"
USB_QUIRK_VID_PID="${USB_QUIRK_VID_PID:-none}"
ROOT_PARTITION_END="${ROOT_PARTITION_END:-85%}"
BTRFS_PROFILE="${BTRFS_PROFILE:-single}"
HOSTNAME="${HOSTNAME:-latticeops}"
USERNAME="${USERNAME:-operator}"
USER_SHELL="${USER_SHELL:-/usr/bin/zsh}"
TIMEZONE="${TIMEZONE:-UTC}"
LOCALE="${LOCALE:-en_US.UTF-8}"
KEYMAP="${KEYMAP:-us}"
XKB_LAYOUT="${XKB_LAYOUT:-us}"
CPU_UCODE="${CPU_UCODE:-auto}"
GPU_DRIVER="${GPU_DRIVER:-auto}"
DESKTOP_PROFILE="${DESKTOP_PROFILE:-kde}"
TOOL_PROFILE="${TOOL_PROFILE:-standard}"
SYNC_EXPLOIT_INTEL="${SYNC_EXPLOIT_INTEL:-1}"
INSTALL_NODE_GO="${INSTALL_NODE_GO:-1}"
ENABLE_DEVIN_BRIDGE="${ENABLE_DEVIN_BRIDGE:-0}"

load_profile_file() {
  local profile_path="${1:-}"
  [ -n "$profile_path" ] || return 0
  [ -f "$profile_path" ] || die "profile file not found: $profile_path"
  # shellcheck disable=SC1090
  . "$profile_path"
}

validate_profile_settings() {
  case "$BTRFS_PROFILE" in
    dup|single) ;;
    *) die "invalid BTRFS_PROFILE '$BTRFS_PROFILE' (expected dup or single)" ;;
  esac
  case "$DESKTOP_PROFILE" in
    kde|xfce|headless) ;;
    *) die "invalid DESKTOP_PROFILE '$DESKTOP_PROFILE' (expected kde, xfce, or headless)" ;;
  esac
  case "$TOOL_PROFILE" in
    minimal|standard|full) ;;
    *) die "invalid TOOL_PROFILE '$TOOL_PROFILE' (expected minimal, standard, or full)" ;;
  esac
  if [[ ! "$USERNAME" =~ ^[a-z_][a-z0-9_-]{0,31}$ ]] || [ "$USERNAME" = "root" ]; then
    die "invalid non-root USERNAME '$USERNAME'"
  fi
  if [ "$USB_QUIRK_VID_PID" != "none" ] && [ "$USB_QUIRK_VID_PID" != "auto" ]; then
    if [[ ! "$USB_QUIRK_VID_PID" =~ ^[0-9a-fA-F]{4}:[0-9a-fA-F]{4}$ ]]; then
      die "invalid USB_QUIRK_VID_PID '$USB_QUIRK_VID_PID' (expected vid:pid, auto, or none)"
    fi
  fi
}

part_path() {
  local device="$1" part="$2"
  if [[ "$device" =~ [0-9]$ ]]; then printf '%sp%s' "$device" "$part"; else printf '%s%s' "$device" "$part"; fi
}

find_host_root_disk() {
  local src pk base
  src="$(findmnt -no SOURCE / 2>/dev/null || true)"
  src="${src%%\[*}"
  [ -n "$src" ] || return 0
  pk="$(lsblk -no PKNAME "$src" 2>/dev/null | head -1 | xargs || true)"
  if [ -n "$pk" ]; then
    printf '/dev/%s' "$pk"
  else
    base="$(basename "$src" 2>/dev/null || true)"
    [ -n "$base" ] && printf '/dev/%s' "$base"
  fi
}

verify_target_device() {
  local device="${1:-}" allow_non_usb="${2:-0}" expected_serial="${3:-}" expected_model="${4:-}"
  local tran model serial sysfs protected base root_disk
  [ -n "$device" ] || die "target device is empty"
  case "$device" in
    *loop*|*mapper*|*md*|*dm-*|*zram*) die "SAFETY: refusing virtual/device-mapper path: $device" ;;
  esac
  [ -b "$device" ] || die "SAFETY: not a block device: $device"
  root_disk="$(find_host_root_disk || true)"
  if [ -n "$root_disk" ] && [ "$(readlink -f "$device")" = "$(readlink -f "$root_disk")" ]; then
    die "SAFETY: refusing host root disk: $device"
  fi
  base="${device##*/}"
  tran="$(lsblk -dn -o TRAN "$device" 2>/dev/null | xargs || true)"
  model="$(lsblk -dn -o MODEL "$device" 2>/dev/null | xargs || true)"
  serial="$(lsblk -dn -o SERIAL "$device" 2>/dev/null | xargs || true)"
  sysfs="$(readlink -f "/sys/block/$base" 2>/dev/null || true)"

  if [ -n "${PROTECT_INTERNAL_SERIALS:-}" ] && [ "$PROTECT_INTERNAL_SERIALS" != "none" ]; then
    for protected in $PROTECT_INTERNAL_SERIALS; do
      [ "$serial" != "$protected" ] || die "SAFETY: refusing protected internal disk serial $serial on $device"
    done
  fi

  if [ "$allow_non_usb" != "1" ]; then
    [ "$tran" = "usb" ] || die "SAFETY: $device transport is '${tran:-unknown}', not usb (pass --allow-non-usb only if intentional)"
    case "$sysfs" in */usb*) ;; *) die "SAFETY: sysfs path for $device is not USB-attached: ${sysfs:-missing}" ;; esac
  else
    warn "Non-USB override enabled for $device (${tran:-unknown} / ${model:-unknown})"
  fi

  if [ -n "$expected_serial" ] && [ "$serial" != "$expected_serial" ]; then
    die "SAFETY: serial mismatch for $device: got '${serial:-unknown}', expected $expected_serial"
  fi
  if [ -n "$expected_model" ] && [ "$model" != "$expected_model" ]; then
    die "SAFETY: model mismatch for $device: got '${model:-unknown}', expected $expected_model"
  fi
  ok "target identity verified: $device (${model:-unknown}, serial ${serial:-unknown}, transport ${tran:-unknown})"
}

is_mounted() { mountpoint -q "$1"; }

mount_target_tree() {
  local device="$1" p2 p3
  p2="$(part_path "$device" 2)"
  p3="$(part_path "$device" 3)"
  mkdir -p "$MNT_ROOT" "$MNT_TOP"
  is_mounted "$MNT_ROOT" || mount -o "$BTRFS_OPTS,subvol=@" "$p3" "$MNT_ROOT"
  mkdir -p "$MNT_ROOT/home" "$MNT_ROOT/var/log" "$MNT_ROOT/var/cache/pacman/pkg" \
    "$MNT_ROOT/var/lib/postgres" "$MNT_ROOT/var/lib/docker" "$MNT_ROOT/.snapshots" "$MNT_ROOT/boot/efi"
  is_mounted "$MNT_ROOT/home" || mount -o "$BTRFS_OPTS,subvol=@home" "$p3" "$MNT_ROOT/home"
  is_mounted "$MNT_ROOT/var/log" || mount -o "$BTRFS_OPTS,subvol=@log" "$p3" "$MNT_ROOT/var/log"
  is_mounted "$MNT_ROOT/var/cache/pacman/pkg" || mount -o "$BTRFS_OPTS,subvol=@pkg" "$p3" "$MNT_ROOT/var/cache/pacman/pkg"
  is_mounted "$MNT_ROOT/var/lib/postgres" || mount -o "$BTRFS_NOCOW_OPTS,subvol=@postgres" "$p3" "$MNT_ROOT/var/lib/postgres"
  is_mounted "$MNT_ROOT/var/lib/docker" || mount -o "$BTRFS_OPTS,subvol=@docker" "$p3" "$MNT_ROOT/var/lib/docker"
  is_mounted "$MNT_ROOT/.snapshots" || mount -o "$BTRFS_OPTS,subvol=@snapshots" "$p3" "$MNT_ROOT/.snapshots"
  is_mounted "$MNT_ROOT/boot/efi" || mount "$p2" "$MNT_ROOT/boot/efi"
  is_mounted "$MNT_TOP" || mount -o "$BTRFS_OPTS,subvolid=5" "$p3" "$MNT_TOP"
  mount_chroot_binds
}

mount_chroot_binds() {
  local spec src dst
  for spec in /proc /sys /dev /dev/pts /run; do
    src="$spec"; dst="$MNT_ROOT${spec}"
    mkdir -p "$dst"
    if ! is_mounted "$dst"; then
      if [ "$spec" = "/dev/pts" ]; then mount --bind /dev/pts "$dst"; else mount --bind "$src" "$dst"; fi
    fi
  done
}

unmount_target_tree() {
  local mp
  for mp in "$MNT_ROOT/proc" "$MNT_ROOT/sys" "$MNT_ROOT/dev/pts" "$MNT_ROOT/dev" "$MNT_ROOT/run" \
    "$MNT_ROOT/boot/efi" "$MNT_ROOT/.snapshots" "$MNT_ROOT/var/lib/docker" "$MNT_ROOT/var/lib/postgres" \
    "$MNT_ROOT/var/cache/pacman/pkg" "$MNT_ROOT/var/log" "$MNT_ROOT/home"; do
    if is_mounted "$mp"; then umount "$mp" 2>/dev/null || umount -l "$mp" 2>/dev/null || warn "could not unmount $mp"; fi
  done
  if is_mounted "$MNT_ROOT"; then umount "$MNT_ROOT" 2>/dev/null || umount -R "$MNT_ROOT" 2>/dev/null || umount -l "$MNT_ROOT" 2>/dev/null || warn "could not unmount $MNT_ROOT"; fi
  if is_mounted "$MNT_TOP"; then umount "$MNT_TOP" 2>/dev/null || umount -R "$MNT_TOP" 2>/dev/null || umount -l "$MNT_TOP" 2>/dev/null || warn "could not unmount $MNT_TOP"; fi
}

snapshot_root() {
  local name="$1"
  local dst="$MNT_TOP/@snapshots/$name"
  if [ -e "$dst" ]; then warn "snapshot already exists: $name"; return 0; fi
  btrfs subvolume snapshot -r "$MNT_TOP/@" "$dst"
  ok "created read-only Btrfs snapshot: $name"
}

check_protected_disks_untouched() {
  local s dev node ro mp bad=0
  if [ -z "${PROTECT_INTERNAL_SERIALS:-}" ] || [ "$PROTECT_INTERNAL_SERIALS" = "none" ]; then
    return 0
  fi
  for s in $PROTECT_INTERNAL_SERIALS; do
    dev="$(lsblk -pn -o PATH,SERIAL 2>/dev/null | awk -v ser="$s" '$2 == ser { print $1; exit }')"
    [ -n "$dev" ] || continue
    while read -r node ro mp; do
      [ -n "$node" ] || continue
      if [ -n "$mp" ]; then
        warn "Protected disk node $node ($s) is mounted at $mp"
        bad=1
      fi
    done < <(lsblk -ln -o NAME,RO,MOUNTPOINT "$dev" 2>/dev/null || true)
    lsblk -o NAME,SIZE,RO,MOUNTPOINTS "$dev" 2>/dev/null || true
  done
  [ "$bad" -eq 0 ] || warn "One or more protected internal disks have active mountpoints"
}
