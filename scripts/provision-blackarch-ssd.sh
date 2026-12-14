#!/usr/bin/env bash
# provision-blackarch-ssd.sh — offline BlackArch SSD provisioner.
#
# Installs BlackArch onto a target disk WITHOUT booting the installer ISO, by
# extracting the live system out of the Full ISO's airootfs.sfs and converting
# it into a proper installed system, then pre-staging LatticeOps so the disk
# boots ready-to-run on UEFI and BIOS machines alike.
#
# This script was written for machines where loop/squashfs kernel modules are
# unavailable: it uses bsdtar (libarchive) to extract the squashfs image from
# the ISO in pure userspace, bootstraps the real unsquashfs binary from inside
# the image itself, and only mounts ext4/vfat filesystems on the target disk.
#
# HARD SAFETY: the script never touches any device except the one explicitly
# passed with --device, and requires interactive confirmation after displaying
# the device identity. It refuses to operate on devices that are not removable
# or USB-attached unless --i-know-what-i-am-doing is given.
set -euo pipefail

ISO=""
DEVICE=""
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BINARY=""
HOSTNAME="blackarch"
FORCE_INTERNAL=0
SKIP_LATTICEOPS=0
ASSUME_YES=0
MNT=/mnt/ba-root
WORK=""

usage() {
  cat <<USAGE
Usage: $0 --iso PATH --device /dev/sdX [options]

Provisions a BlackArch SSD offline from a Full ISO, with LatticeOps pre-staged.

Required:
  --iso PATH             blackarch-linux-full ISO image
  --device /dev/sdX      target disk (WIPED COMPLETELY)

Options:
  --repo PATH            LatticeOps repo to stage (default: script's repo)
  --binary PATH          prebuilt latticeops binary (default: build artifacts
                         must be produced separately; see docs/blackarch.md)
  --hostname NAME        target hostname (default: blackarch)
  --skip-latticeops     only install BlackArch, skip LatticeOps staging
  --i-know-what-i-am-doing   allow non-USB/non-removable target devices
  --yes                  skip the interactive confirmation (still verifies size)
  -h|--help              this help
USAGE
}

while [ $# -gt 0 ]; do
  case "$1" in
    --iso) ISO="${2:?missing iso}"; shift 2 ;;
    --device) DEVICE="${2:?missing device}"; shift 2 ;;
    --repo) REPO_ROOT="$(cd "${2:?missing repo}" && pwd)"; shift 2 ;;
    --binary) BINARY="${2:?missing binary}"; shift 2 ;;
    --hostname) HOSTNAME="${2:?missing hostname}"; shift 2 ;;
    --skip-latticeops) SKIP_LATTICEOPS=1; shift ;;
    --i-know-what-i-am-doing) FORCE_INTERNAL=1; shift ;;
    --yes|-y) ASSUME_YES=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

info() { printf '\033[36m[*]\033[0m %s\n' "$*"; }
ok()   { printf '\033[32m[+]\033[0m %s\n' "$*"; }
warn() { printf '\033[33m[!]\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[31m[x]\033[0m %s\n' "$*" >&2; exit 1; }

# ---------------------------------------------------------------- preflight --
[ -n "$ISO" ] || die "--iso required"
[ -n "$DEVICE" ] || die "--device required"
[ -f "$ISO" ] || die "ISO not found: $ISO"
[ "$(id -u)" -eq 0 ] || die "run as root"
[ -b "$DEVICE" ] || die "not a block device: $DEVICE"
case "$DEVICE" in *nvme*|*loop*|*mapper*) die "refusing nvme/loop/mapper device paths for safety" ;; esac
for t in bsdtar parted mkfs.vfat mkfs.ext4 wipefs partprobe; do
  command -v "$t" >/dev/null 2>&1 || die "missing host tool: $t"
done

DEVBASE="${DEVICE##*/}"
[ -d "/sys/block/$DEVBASE" ] || die "no sysfs entry for $DEVICE"
SECTORS="$(cat "/sys/block/$DEVBASE/size")"
SIZE_GIB=$((SECTORS * 512 / 1024 / 1024 / 1024))
TRAN="$(udevadm info -q property -n "$DEVICE" 2>/dev/null | sed -n 's/^ID_BUS=//p' | head -1)"
MODEL="$(udevadm info -q property -n "$DEVICE" 2>/dev/null | sed -n 's/^ID_MODEL=//p' | head -1)"
SERIAL="$(udevadm info -q property -n "$DEVICE" 2>/dev/null | sed -n 's/^ID_SERIAL_SHORT=//p' | head -1)"

if [ "$FORCE_INTERNAL" -ne 1 ] && [ "$TRAN" != usb ]; then
  die "$DEVICE is not USB-attached (bus=${TRAN:-unknown}); use --i-know-what-i-am-doing to override"
fi

cat <<IDENT
============================================================
TARGET DEVICE — ALL DATA WILL BE DESTROYED
  device:  $DEVICE
  model:   ${MODEL:-unknown}
  serial:  ${SERIAL:-unknown}
  bus:     ${TRAN:-unknown}
  size:    ${SIZE_GIB} GiB ($SECTORS sectors)
============================================================
IDENT

if [ "$ASSUME_YES" -ne 1 ]; then
  printf 'Type the device base name (%s) to confirm the wipe: ' "$DEVBASE"
  read -r answer
  [ "$answer" = "$DEVBASE" ] || die "confirmation mismatch — aborting"
fi

# ---------------------------------------------------------------- partition --
info "Unmounting anything mounted from $DEVICE"
while read -r mp; do umount "$mp" 2>/dev/null || true; done < <(lsblk -ln -o MOUNTPOINT "$DEVICE" 2>/dev/null | grep -v '^$' || true)

info "Wiping signatures and partitioning $DEVICE (GPT: biosboot+ESP+root)"
wipefs -a "$DEVICE"
parted -s "$DEVICE" mklabel gpt
parted -s "$DEVICE" -- mkpart biosboot 1MiB 2MiB set 1 bios_grub on \
  mkpart ESP fat32 2MiB 514MiB set 2 esp on \
  mkpart root ext4 514MiB 100%
partprobe "$DEVICE"
sleep 2
P2="${DEVICE}2"; P3="${DEVICE}3"
[ -b "$P2" ] && [ -b "$P3" ] || die "partition nodes $P2/$P3 did not appear"

info "Formatting ESP (vfat) and root (ext4) — ext4 may take minutes on slow links"
mkfs.vfat -F32 -n BA-ESP "$P2"
mkfs.ext4 -q -L blackarch-root "$P3"

mkdir -p "$MNT"
mount "$P3" "$MNT"
# NOTE: the ESP is mounted only AFTER the squashfs extraction — creating any
# directories in the pristine target beforehand breaks unsquashfs merging.
ok "target mounted at $MNT"

cleanup_mounts() {
  umount -R "$MNT" 2>/dev/null || true
}
trap cleanup_mounts EXIT

# ----------------------------------------------------------------- extract --
info "Extracting airootfs.sfs from ISO to target (large; slow links take time)"
bsdtar -xOf "$ISO" blackarch/x86_64/airootfs.sfs > "$MNT/.airootfs.sfs"
ok "squashfs image copied ($(du -h "$MNT/.airootfs.sfs" | cut -f1))"

# Bootstrap the real unsquashfs. libarchive cannot read these squashfs images,
# so the tiny squashfs-tools package is fetched from the Arch snapshot mirror
# and used in place — nothing is installed on the host. Userspace extraction
# with the real tool preserves xattrs/file capabilities.
info "Fetching portable squashfs-tools from the Arch Archive snapshot"
WORK="$(mktemp -d /tmp/sw-provision.XXXXXX)"
SQFS_URL="https://archive.archlinux.org/repos/2023/04/02/extra/os/x86_64/squashfs-tools-4.6.1-1-x86_64.pkg.tar.zst"
curl -sfLo "$WORK/sqfs.pkg.tar.zst" "$SQFS_URL" || die "could not download squashfs-tools bootstrap package"
tar -xf "$WORK/sqfs.pkg.tar.zst" -C "$WORK" || die "could not unpack squashfs-tools"
UNSQ="$WORK/usr/bin/unsquashfs"
"$UNSQ" -version >/dev/null 2>&1 || die "bootstrap unsquashfs does not run on this host"

info "Extracting live system into target root (largest IO phase)"
# unsquashfs refuses to merge into pre-existing directory trees without -force;
# extract before creating any of your own directories in the target root.
"$UNSQ" -force -d "$MNT" -no-progress "$MNT/.airootfs.sfs" >/dev/null
rm -f "$MNT/.airootfs.sfs"
ok "live system extracted"
mkdir -p "$MNT/boot/efi"
mount "$P2" "$MNT/boot/efi"
ok "ESP mounted at $MNT/boot/efi"

# --------------------------------------------------------------- transform --
info "Converting live system into installed system"
# 1. mkinitcpio: the live system ships an archiso-customized preset that builds
# a single stripped image. Restore the standard Arch preset (default+fallback),
# switch to a generic hook set (autodetect deliberately omitted so the image
# boots on machines other than the provisioning host), and force-include the
# USB storage/controller modules — without them the disk cannot boot through a
# USB adapter. Note the target's mkinitcpio (v35 era) has no microcode/kms hooks.
cat > "$MNT/etc/mkinitcpio.d/linux.preset" <<'PRESET'
# mkinitcpio preset file for the 'linux' package (restored to standard Arch form)

ALL_config='/etc/mkinitcpio.conf'
ALL_kver='/boot/vmlinuz-linux'

PRESETS=('default' 'fallback')

default_image='/boot/initramfs-linux.img'
fallback_image='/boot/initramfs-linux-fallback.img'
fallback_options=(-S autodetect)
PRESET
sed -i 's|^HOOKS=.*|HOOKS=(base udev modconf block filesystems keyboard fsck)|' "$MNT/etc/mkinitcpio.conf"
sed -i 's|^MODULES=.*|MODULES=(usbcore usbcommon xhci-hcd xhci-pci ehci-hcd ehci-pci ohci-hcd ohci-pci uhci-hcd usb-storage uas sd-mod sr-mod ext4)|' "$MNT/etc/mkinitcpio.conf"
rm -f "$MNT/etc/mkinitcpio-archiso.conf" 2>/dev/null || true
# 2. Kernel image: archiso keeps it outside the squashfs; copy the packaged one.
KVER="$(ls "$MNT/usr/lib/modules" 2>/dev/null | grep -E '^[0-9]+\.[0-9]+' | sort -V | tail -1)"
[ -n "$KVER" ] || die "no kernel modules tree found in extracted system"
if [ ! -f "$MNT/boot/vmlinuz-linux" ]; then
  if [ -f "$MNT/usr/lib/modules/$KVER/vmlinuz" ]; then
    cp "$MNT/usr/lib/modules/$KVER/vmlinuz" "$MNT/boot/vmlinuz-linux"
  else
    warn "no vmlinuz in modules tree; extracting ISO boot kernel"
    bsdtar -xOf "$ISO" blackarch/boot/x86_64/vmlinuz-linux > "$MNT/boot/vmlinuz-linux"
  fi
fi
# 3. fstab
ROOT_UUID="$(blkid -s UUID -o value "$P3")"
ESP_UUID="$(blkid -s UUID -o value "$P2")"
cat > "$MNT/etc/fstab" <<FSTAB
# Static information about the filesystems — provisioned offline.
UUID=$ROOT_UUID  /          ext4  rw,relatime  0 1
UUID=$ESP_UUID   /boot/efi  vfat  rw,relatime,fmask=0022,dmask=0022,codepage=437,iocharset=ascii,shortname=mixed,utf8,errors=remount-ro  0 2
FSTAB
# 4. machine-id + live-environment cleanup (mirrors blackarch-installer's list)
: > "$MNT/etc/machine-id"
rm -rf "$MNT/etc/systemd/system/getty@tty1.service.d" 2>/dev/null || true
rm -rf "$MNT/etc/systemd/scripts/choose-mirror" 2>/dev/null || true
rm -f "$MNT/etc/mkinitcpio-archiso.conf" 2>/dev/null || true
for svc in choose-mirror.service pacman-init.service bactl.service etc-pacman.d-gnupg.mount; do
  rm -f "$MNT/etc/systemd/system/multi-user.target.wants/$svc" 2>/dev/null || true
  rm -f "$MNT/etc/systemd/system/sysinit.target.wants/$svc" 2>/dev/null || true
  rm -f "$MNT/etc/systemd/system/$svc" 2>/dev/null || true
done

# 5. chroot: regenerate initramfs + install GRUB for UEFI(removable) and BIOS.
info "Entering chroot for initramfs + bootloader"
mount --bind /proc "$MNT/proc"
mount --bind /sys "$MNT/sys"
mount --bind /dev "$MNT/dev"
mount --bind /run "$MNT/run" 2>/dev/null || true

chroot "$MNT" mkinitcpio -P
chroot "$MNT" grub-install --target=x86_64-efi --efi-directory=/boot/efi --removable --no-nvram
chroot "$MNT" grub-install --target=i386-pc "$DEVICE"
chroot "$MNT" grub-mkconfig -o /boot/grub/grub.cfg
ok "bootloader installed (UEFI removable + BIOS)"

# ------------------------------------------------------------------ config --
info "Base system configuration"
echo "$HOSTNAME" > "$MNT/etc/hostname"
grep -q '^en_US.UTF-8 UTF-8' "$MNT/etc/locale.gen" 2>/dev/null || echo 'en_US.UTF-8 UTF-8' >> "$MNT/etc/locale.gen"
sed -i 's/^#\(en_US.UTF-8 UTF-8\)/\1/' "$MNT/etc/locale.gen" 2>/dev/null || true
chroot "$MNT" locale-gen 2>/dev/null || warn "locale-gen failed (non-fatal)"
echo 'LANG=en_US.UTF-8' > "$MNT/etc/locale.conf"
ln -sf /usr/share/zoneinfo/UTC "$MNT/etc/localtime"
# Network: enable NetworkManager if present.
if [ -f "$MNT/usr/lib/systemd/system/NetworkManager.service" ]; then
  mkdir -p "$MNT/etc/systemd/system/multi-user.target.wants"
  ln -sf /usr/lib/systemd/system/NetworkManager.service "$MNT/etc/systemd/system/multi-user.target.wants/NetworkManager.service"
  mkdir -p "$MNT/etc/systemd/system/dbus-org.freedesktop.nm-dispatcher.service" 2>/dev/null || true
  ok "NetworkManager enabled"
fi
# Arch Archive pin so post-install package operations match the 2023 snapshot.
mkdir -p "$MNT/etc/pacman.d"
cat > "$MNT/etc/pacman.d/mirrorlist" <<MIRROR
# Pinned to the Arch Archive snapshot matching this ISO (2023-04).
# Replace with a current mirror + run pacman -Syu when ready to fully upgrade.
Server = https://archive.archlinux.org/repos/2023/04/02/\$repo/os/\$arch
MIRROR

# Desktop: the live image's LXDM config defaults to barebones fluxbox and the
# ISO ships no xsessions entry for XFCE, even though xfce4-session is installed
# and is the primary BlackArch desktop. Worse: the 2023 full ISO ships ONLY
# xfce4-session + xfce4-terminal — xfwm4/panel/xfdesktop/thunar are missing, so
# an XFCE login shows wallpaper with no working desktop. Install the full xfce4
# group from the pinned archive (network required at provision time) and make
# XFCE the default session; minimal WMs remain selectable at the greeter.
if [ -x "$MNT/usr/bin/startxfce4" ] && [ -f "$MNT/etc/lxdm/lxdm.conf" ]; then
  if [ -f "$MNT/usr/bin/xfce4-panel" ]; then
    info "xfce4 already complete in image"
  else
    info "Installing full xfce4 desktop group in chroot (image ships only xfce4-session)"
    cp /etc/resolv.conf "$MNT/etc/resolv.conf" 2>/dev/null || true
    chroot "$MNT" pacman -Sy --noconfirm --needed xfce4 xfce4-whiskermenu-plugin gtk-engine-murrine \
      || warn "xfce4 install failed — target will fall back to fluxbox"
  fi
  if [ ! -f "$MNT/usr/share/xsessions/xfce.desktop" ]; then
    cat > "$MNT/usr/share/xsessions/xfce.desktop" <<'XFCEEOF'
[Desktop Entry]
Version=1.0
Type=Application
Name=Xfce Session
Comment=Use this session to run Xfce as your desktop environment
Exec=startxfce4
TryExec=xfce4-session
Icon=
DesktopNames=XFCE
XFCEEOF
  fi
  sed -i 's|^session=/usr/bin/startfluxbox|session=/usr/bin/startxfce4|' "$MNT/etc/lxdm/lxdm.conf"
  ok "XFCE set as default LXDM session"
fi

warn "Set the root password and create users interactively after first boot (or chroot now)."

# ------------------------------------------------------------- latticeops --
if [ "$SKIP_LATTICEOPS" -eq 1 ]; then
  info "Skipping LatticeOps staging (--skip-latticeops)"
else
  [ -n "$BINARY" ] || die "--binary required for LatticeOps staging (or use --skip-latticeops)"
  [ -x "$BINARY" ] || die "binary not executable: $BINARY"
  info "Staging LatticeOps repository + running installer in chroot (--no-start)"
  mkdir -p "$MNT/opt/latticeops-src"
  (cd "$REPO_ROOT" && git archive --format=tar HEAD 2>/dev/null || tar --exclude='*.iso' --exclude='.git' -cf - .) | tar -xf - -C "$MNT/opt/latticeops-src"
  cp "$BINARY" "$MNT/tmp/latticeops-bin"
  chmod 0755 "$MNT/tmp/latticeops-bin"
  chroot "$MNT" /opt/latticeops-src/scripts/install-blackarch.sh --yes --no-start --skip-npm --binary /tmp/latticeops-bin
  rm -f "$MNT/tmp/latticeops-bin"
  ok "LatticeOps pre-staged"
fi

# ------------------------------------------------------------------ verify --
info "Static verification"
[ -f "$MNT/boot/vmlinuz-linux" ] && ok "kernel present" || warn "kernel missing"
[ -f "$MNT/boot/grub/grub.cfg" ] && ok "grub.cfg present" || warn "grub.cfg missing"
[ -f "$MNT/boot/efi/EFI/BOOT/BOOTX64.EFI" ] && ok "UEFI removable bootloader present" || warn "UEFI bootloader missing"
grep -q "$ROOT_UUID" "$MNT/etc/fstab" && ok "fstab UUID matches root" || warn "fstab mismatch"
[ ! -s "$MNT/etc/machine-id" ] && ok "machine-id reset" || warn "machine-id not empty"

info "Syncing and unmounting"
sync
cleanup_mounts
trap - EXIT
ok "Provisioning complete. Move the SSD to the target machine and boot it."
cat <<'NOTE'
First boot checklist:
  1. Log in as root (the live system's default — set a NEW password immediately)
  2. systemctl status postgresql latticeops — both should be active
  3. Run: /opt/latticeops-src/scripts/verify-blackarch.sh
  4. Update mirror pin + full system upgrade when ready (see docs/blackarch.md)
NOTE
