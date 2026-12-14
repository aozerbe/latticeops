#!/usr/bin/env bash
# 01-partition-and-bootstrap.sh — guarded portable SSD partitioning and Arch Linux
# bootstrap with Btrfs subvolumes, optional USB quirk, and internal disk protection.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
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

ASSUME_YES=0 DRY_RUN=0 KEEP_MOUNTED=0
usage() {
  cat <<USAGE
Usage: $0 [--profile PATH] --device /dev/sdX [options]
  --profile PATH               Load hardware & operator settings from profile.env
  --device /dev/sdX            Target removable SSD block device
  --hostname NAME              Target hostname (default: $HOSTNAME)
  --username USER              Target non-root sudo user (default: $USERNAME)
  --timezone TZ                Target timezone (default: $TIMEZONE)
  --locale LOCALE              Target locale (default: $LOCALE)
  --keymap MAP                 Console keymap (default: $KEYMAP)
  --xkb-layout LAYOUT          X11/Wayland keyboard layout (default: $XKB_LAYOUT)
  --root-end SIZE              GPT root end, e.g. 85%, 400GiB, 100% (default: $ROOT_PARTITION_END)
  --btrfs-profile MODE         dup or single (default: $BTRFS_PROFILE)
  --desktop MODE               kde, xfce, or headless (default: $DESKTOP_PROFILE)
  --yes                        Skip typing device basename (identity banner still shown)
  --dry-run                    Verify device/profile and print planned actions only
  --keep-mounted               Leave target mounted for orchestrator chaining
  --allow-non-usb              Allow non-USB target (requires explicit flag)
USAGE
}

while [ $# -gt 0 ]; do
  case "$1" in
    --profile) shift 2 ;;
    --device) TARGET_DEVICE="${2:?missing device}"; shift 2 ;;
    --hostname) HOSTNAME="${2:?missing hostname}"; shift 2 ;;
    --username) USERNAME="${2:?missing username}"; shift 2 ;;
    --timezone) TIMEZONE="${2:?missing timezone}"; shift 2 ;;
    --locale) LOCALE="${2:?missing locale}"; shift 2 ;;
    --keymap) KEYMAP="${2:?missing keymap}"; shift 2 ;;
    --xkb-layout) XKB_LAYOUT="${2:?missing xkb-layout}"; shift 2 ;;
    --root-end) ROOT_PARTITION_END="${2:?missing root-end}"; shift 2 ;;
    --btrfs-profile) BTRFS_PROFILE="${2:?missing btrfs-profile}"; shift 2 ;;
    --desktop) DESKTOP_PROFILE="${2:?missing desktop}"; shift 2 ;;
    --yes|-y) ASSUME_YES=1; shift ;;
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

BASE="${TARGET_DEVICE##*/}"
MODEL="$(lsblk -dn -o MODEL "$TARGET_DEVICE" 2>/dev/null | xargs || true)"
SERIAL="$(lsblk -dn -o SERIAL "$TARGET_DEVICE" 2>/dev/null | xargs || true)"
SIZE="$(lsblk -dn -o SIZE "$TARGET_DEVICE" 2>/dev/null | xargs || true)"

cat <<IDENT
============================================================
TARGET DEVICE — ALL DATA WILL BE DESTROYED
  device:    $TARGET_DEVICE
  model:     ${MODEL:-unknown}
  serial:    ${SERIAL:-unknown}
  size:      ${SIZE:-unknown}
  layout:    1MiB bios_grub, 2-514MiB ESP, 514MiB-${ROOT_PARTITION_END} Btrfs ($BTRFS_PROFILE)
  identity:  user=$USERNAME host=$HOSTNAME tz=$TIMEZONE desktop=$DESKTOP_PROFILE
============================================================
IDENT

if [ "$ASSUME_YES" -ne 1 ] && [ "$DRY_RUN" -ne 1 ]; then
  printf 'Type the device base name (%s) to confirm the wipe: ' "$BASE"
  read -r answer
  [ "$answer" = "$BASE" ] || die "confirmation mismatch — aborting"
fi

if [ "$DRY_RUN" -eq 1 ]; then
  cat <<PLAN
DRY RUN — no disk writes will be performed.
Planned actions:
  1. unmount ${TARGET_DEVICE}*, wipefs -a $TARGET_DEVICE, blkdiscard (if supported), udev settle
  2. GPT: biosboot 1-2MiB, ESP 2-514MiB, root btrfs 514MiB-${ROOT_PARTITION_END}
  3. format BA-ESP vfat and latticeops-root Btrfs (-m dup -d $BTRFS_PROFILE --csum xxhash)
  4. create @ @home @log @pkg @postgres (+C before writes) @docker @snapshots
  5. bootstrap Arch base + kernel + microcode ($CPU_UCODE) + GPU ($GPU_DRIVER) + desktop ($DESKTOP_PROFILE)
  6. configure USB quirk ($USB_QUIRK_VID_PID), protected serial locks ($PROTECT_INTERNAL_SERIALS), zram, journal limits, fstab, mkinitcpio
  7. configure hostname=$HOSTNAME locale=$LOCALE timezone=$TIMEZONE keymap=$KEYMAP/$XKB_LAYOUT user=$USERNAME
  8. build initramfs, install removable UEFI GRUB + BIOS GRUB on $TARGET_DEVICE, verify grub.cfg
  9. create snapshot 01-base-bootable; unmount unless --keep-mounted
PLAN
  exit 0
fi

[ "$(id -u)" -eq 0 ] || die "run as root (or use --dry-run)"
for t in pacman pacman-key parted wipefs blkdiscard partprobe blkid mkfs.vfat mkfs.btrfs btrfs chroot rsync lsblk udevadm; do
  command -v "$t" >/dev/null 2>&1 || die "missing host tool: $t"
done
P2="$(part_path "$TARGET_DEVICE" 2)"
P3="$(part_path "$TARGET_DEVICE" 3)"

cleanup() {
  if [ "$KEEP_MOUNTED" -ne 1 ]; then unmount_target_tree; fi
  rm -f /tmp/ba-bootstrap-pacman.conf
}
trap cleanup EXIT

info "Unmounting existing mounts on $TARGET_DEVICE"
while read -r mp; do [ -n "$mp" ] && umount "$mp" 2>/dev/null || true; done < <(lsblk -ln -o MOUNTPOINTS "$TARGET_DEVICE" 2>/dev/null || true)
info "Wiping signatures and discarding $TARGET_DEVICE"
wipefs -a "$TARGET_DEVICE"
blkdiscard "$TARGET_DEVICE" 2>/dev/null || warn "blkdiscard skipped/unsupported on this USB bridge"
udevadm settle

info "Creating GPT layout (root end: $ROOT_PARTITION_END)"
parted -s "$TARGET_DEVICE" mklabel gpt
parted -s "$TARGET_DEVICE" mkpart biosboot 1MiB 2MiB
parted -s "$TARGET_DEVICE" set 1 bios_grub on
parted -s "$TARGET_DEVICE" mkpart ESP fat32 2MiB 514MiB
parted -s "$TARGET_DEVICE" set 2 esp on
parted -s "$TARGET_DEVICE" mkpart root btrfs 514MiB "$ROOT_PARTITION_END"
partprobe "$TARGET_DEVICE"
udevadm settle
for _ in 1 2 3 4 5 6 7 8 9 10; do [ -b "$P2" ] && [ -b "$P3" ] && break; sleep 1; done
[ -b "$P2" ] && [ -b "$P3" ] || die "partition nodes $P2/$P3 did not appear"

info "Formatting ESP and Btrfs ($BTRFS_PROFILE) root"
mkfs.vfat -F32 -n BA-ESP "$P2"
mkfs.btrfs -f -m dup -d "$BTRFS_PROFILE" --csum xxhash -L latticeops-root "$P3"

info "Creating Btrfs subvolume layout"
mkdir -p "$MNT_TOP"
mount -o "$BTRFS_OPTS,subvolid=5" "$P3" "$MNT_TOP"
for sv in @ @home @log @pkg @postgres @docker @snapshots; do
  [ -e "$MNT_TOP/$sv" ] || btrfs subvolume create "$MNT_TOP/$sv"
done
chattr +C "$MNT_TOP/@postgres"
umount "$MNT_TOP"
mount_target_tree "$TARGET_DEVICE"
ok "target tree mounted"

# Build profile-tailored base package list
extra_pkgs=()
case "$CPU_UCODE" in
  amd) extra_pkgs+=(amd-ucode) ;;
  intel) extra_pkgs+=(intel-ucode) ;;
  auto)
    if grep -q 'AuthenticAMD' /proc/cpuinfo 2>/dev/null; then extra_pkgs+=(amd-ucode)
    elif grep -q 'GenuineIntel' /proc/cpuinfo 2>/dev/null; then extra_pkgs+=(intel-ucode)
    fi ;;
  none) ;;
esac

case "$GPU_DRIVER" in
  amd) extra_pkgs+=(mesa vulkan-radeon) ;;
  intel) extra_pkgs+=(mesa vulkan-intel) ;;
  nvidia) extra_pkgs+=(mesa) ;;
  auto|modesetting) extra_pkgs+=(mesa) ;;
  none) ;;
esac

case "$DESKTOP_PROFILE" in
  kde) extra_pkgs+=(plasma-meta sddm konsole dolphin kate spectacle okular gwenview chromium firefox noto-fonts noto-fonts-emoji ttf-dejavu terminus-font) ;;
  xfce) extra_pkgs+=(xorg-server lightdm lightdm-gtk-greeter xfce4 xfce4-goodies firefox noto-fonts noto-fonts-emoji ttf-dejavu terminus-font) ;;
  headless) extra_pkgs+=(tmux htop terminus-font) ;;
esac

info "Bootstrapping Arch Linux with target-isolated pacman state"
mkdir -p "$MNT_ROOT/var/lib/pacman" "$MNT_ROOT/var/cache/pacman/pkg" "$MNT_ROOT/var/log" \
  "$MNT_ROOT/etc/pacman.d/gnupg" "$MNT_ROOT/etc/pacman.d/hooks" "$MNT_ROOT/tmp"
cp /etc/pacman.d/mirrorlist "$MNT_ROOT/etc/pacman.d/mirrorlist"
cp -L /etc/resolv.conf "$MNT_ROOT/etc/resolv.conf" 2>/dev/null || cp /etc/resolv.conf "$MNT_ROOT/etc/resolv.conf"
cat > /tmp/ba-bootstrap-pacman.conf <<PACCONF
[options]
RootDir = $MNT_ROOT
DBPath = $MNT_ROOT/var/lib/pacman/
CacheDir = $MNT_ROOT/var/cache/pacman/pkg/
LogFile = $MNT_ROOT/var/log/pacman.log
GPGDir = $MNT_ROOT/etc/pacman.d/gnupg/
HookDir = $MNT_ROOT/etc/pacman.d/hooks/
Architecture = auto
SigLevel = Required DatabaseOptional
ParallelDownloads = 5
[core]
Include = $MNT_ROOT/etc/pacman.d/mirrorlist
[extra]
Include = $MNT_ROOT/etc/pacman.d/mirrorlist
PACCONF
pacman-key --gpgdir "$MNT_ROOT/etc/pacman.d/gnupg" --init
pacman-key --gpgdir "$MNT_ROOT/etc/pacman.d/gnupg" --populate archlinux
pacman --config /tmp/ba-bootstrap-pacman.conf -Sy --noconfirm --needed \
  base base-devel linux linux-headers linux-firmware btrfs-progs grub efibootmgr zram-generator \
  networkmanager openssh sudo zsh git rsync curl wget ca-certificates acl libcap avahi bind whois \
  pipewire pipewire-pulse pipewire-alsa wireplumber bluez bluez-utils "${extra_pkgs[@]}"
rm -f /tmp/ba-bootstrap-pacman.conf
if grep -q '^#ParallelDownloads' "$MNT_ROOT/etc/pacman.conf"; then
  sed -i 's/^#ParallelDownloads.*/ParallelDownloads = 5/' "$MNT_ROOT/etc/pacman.conf"
elif ! grep -q '^ParallelDownloads' "$MNT_ROOT/etc/pacman.conf"; then
  echo 'ParallelDownloads = 5' >> "$MNT_ROOT/etc/pacman.conf"
fi
ok "Arch bootstrap complete"

info "Configuring USB bridge rules and internal disk protection"
mkdir -p "$MNT_ROOT/etc/udev/rules.d" "$MNT_ROOT/etc/modprobe.d" "$MNT_ROOT/usr/local/sbin"
quirk_kernel_arg=""
if [[ "$USB_QUIRK_VID_PID" =~ ^([0-9a-fA-F]{4}):([0-9a-fA-F]{4})$ ]]; then
  q_vid="${BASH_REMATCH[1],,}"
  q_pid="${BASH_REMATCH[2],,}"
  quirk_kernel_arg="usb-storage.quirks=${q_vid}:${q_pid}:u"
  printf 'options usb-storage quirks=%s:%s:u\n' "$q_vid" "$q_pid" > "$MNT_ROOT/etc/modprobe.d/usb-storage-quirks.conf"
  cat > "$MNT_ROOT/etc/udev/rules.d/99-usb-ssd-power.rules" <<EOT
ACTION=="add|change", SUBSYSTEM=="usb", ATTR{idVendor}=="$q_vid", ATTR{idProduct}=="$q_pid", ATTR{power/control}="on"
ACTION=="add|change", SUBSYSTEM=="block", ATTRS{idVendor}=="$q_vid", ATTRS{idProduct}=="$q_pid", ATTR{queue/max_sectors_kb}="128"
ACTION=="add|change", SUBSYSTEM=="scsi_disk", ATTRS{idVendor}=="$q_vid", ATTRS{idProduct}=="$q_pid", ATTR{provisioning_mode}="unmap"
EOT
fi

if [ -n "${PROTECT_INTERNAL_SERIALS:-}" ] && [ "$PROTECT_INTERNAL_SERIALS" != "none" ]; then
  cat > "$MNT_ROOT/usr/local/sbin/disk-protect" <<'EOT'
#!/usr/bin/env bash
set -euo pipefail
dev="${1:-}"
[ -n "$dev" ] && [ -b "/dev/$dev" ] || exit 0
/usr/bin/blockdev --setro "/dev/$dev" 2>/dev/null || true
EOT
  chmod 0755 "$MNT_ROOT/usr/local/sbin/disk-protect"
  : > "$MNT_ROOT/etc/udev/rules.d/99-disk-protect.rules"
  for s in $PROTECT_INTERNAL_SERIALS; do
    printf 'SUBSYSTEM=="block", ENV{ID_SERIAL_SHORT}=="%s", ENV{UDISKS_IGNORE}="1", RUN+="/usr/local/sbin/disk-protect %%k"\n' "$s" \
      >> "$MNT_ROOT/etc/udev/rules.d/99-disk-protect.rules"
  done
fi

mkdir -p "$MNT_ROOT/etc/systemd/journald.conf.d"
cat > "$MNT_ROOT/etc/systemd/zram-generator.conf" <<'EOT'
[zram0]
zram-size = min(ram / 2, 4096)
compression-algorithm = zstd
EOT
cat > "$MNT_ROOT/etc/systemd/journald.conf.d/99-limit.conf" <<'EOT'
[Journal]
SystemMaxUse=100M
RuntimeMaxUse=50M
EOT

info "Writing fstab and boot configuration"
ROOT_UUID="$(blkid -s UUID -o value "$P3")"
ESP_UUID="$(blkid -s UUID -o value "$P2")"
cat > "$MNT_ROOT/etc/fstab" <<FSTAB
UUID=$ROOT_UUID /                    btrfs $BTRFS_OPTS,subvol=@         0 0
UUID=$ROOT_UUID /home                btrfs $BTRFS_OPTS,subvol=@home     0 0
UUID=$ROOT_UUID /var/log             btrfs $BTRFS_OPTS,subvol=@log      0 0
UUID=$ROOT_UUID /var/cache/pacman/pkg btrfs $BTRFS_OPTS,subvol=@pkg     0 0
UUID=$ROOT_UUID /var/lib/postgres    btrfs $BTRFS_NOCOW_OPTS,subvol=@postgres 0 0
UUID=$ROOT_UUID /var/lib/docker      btrfs $BTRFS_OPTS,subvol=@docker   0 0
UUID=$ROOT_UUID /.snapshots          btrfs $BTRFS_OPTS,subvol=@snapshots 0 0
UUID=$ESP_UUID  /boot/efi            vfat  rw,relatime,fmask=0022,dmask=0022,codepage=437,iocharset=ascii,shortname=mixed,utf8,errors=remount-ro 0 2
FSTAB
cat > "$MNT_ROOT/etc/mkinitcpio.conf" <<'EOT'
MODULES=(btrfs uas usbcore usb-common xhci-hcd xhci-pci ehci-hcd ehci-pci ohci-hcd ohci-pci uhci-hcd usb-storage sd-mod nvme ahci)
BINARIES=(/usr/bin/btrfs)
FILES=()
HOOKS=(base udev microcode modconf kms keyboard keymap consolefont block filesystems fsck)
EOT
if [ -n "$quirk_kernel_arg" ]; then
  python3 - "$MNT_ROOT/etc/default/grub" "$quirk_kernel_arg" <<'PY'
from pathlib import Path
import re, sys
path = Path(sys.argv[1])
quirk = sys.argv[2]
text = path.read_text() if path.exists() else ''
if quirk not in text:
    match = re.search(r'^GRUB_CMDLINE_LINUX="(.*)"$', text, re.M)
    if match:
        value = (match.group(1).strip() + ' ' + quirk).strip()
        text = text[:match.start()] + f'GRUB_CMDLINE_LINUX="{value}"' + text[match.end():]
    else:
        text += ('\n' if text and not text.endswith('\n') else '') + f'GRUB_CMDLINE_LINUX="{quirk}"\n'
    path.write_text(text)
PY
fi

info "Configuring identity, locale, keyboard, user, and services"
echo "$HOSTNAME" > "$MNT_ROOT/etc/hostname"
cat > "$MNT_ROOT/etc/hosts" <<EOT
127.0.0.1 localhost
::1 localhost
127.0.1.1 $HOSTNAME.localdomain $HOSTNAME
EOT
sed -i "s/^#\\(${LOCALE//./\\.}\\)/\\1/" "$MNT_ROOT/etc/locale.gen" 2>/dev/null || true
grep -q "^${LOCALE}" "$MNT_ROOT/etc/locale.gen" || echo "${LOCALE} UTF-8" >> "$MNT_ROOT/etc/locale.gen"
printf 'LANG=%s\n' "$LOCALE" > "$MNT_ROOT/etc/locale.conf"
chroot "$MNT_ROOT" locale-gen
ln -snf "/usr/share/zoneinfo/$TIMEZONE" "$MNT_ROOT/etc/localtime"
cat > "$MNT_ROOT/etc/vconsole.conf" <<EOT
KEYMAP=$KEYMAP
XKBLAYOUT=$XKB_LAYOUT
FONT=ter-114n
EOT
if [ "$DESKTOP_PROFILE" != "headless" ]; then
  mkdir -p "$MNT_ROOT/etc/X11/xorg.conf.d"
  cat > "$MNT_ROOT/etc/X11/xorg.conf.d/00-keyboard.conf" <<EOT
Section "InputClass"
    Identifier "system-keyboard"
    MatchIsKeyboard "on"
    Option "XkbLayout" "$XKB_LAYOUT"
EndSection
EOT
fi
: > "$MNT_ROOT/etc/machine-id"
if ! chroot "$MNT_ROOT" id "$USERNAME" >/dev/null 2>&1; then
  chroot "$MNT_ROOT" groupadd -g 1000 "$USERNAME" 2>/dev/null || true
  chroot "$MNT_ROOT" useradd -u 1000 -g 1000 -m -G wheel -s "$USER_SHELL" "$USERNAME"
fi
mkdir -p "$MNT_ROOT/etc/sudoers.d"
printf '%%wheel ALL=(ALL:ALL) ALL\n' > "$MNT_ROOT/etc/sudoers.d/10-wheel"
chmod 0440 "$MNT_ROOT/etc/sudoers.d/10-wheel"
chroot "$MNT_ROOT" visudo -c >/dev/null

services=(NetworkManager.service systemd-timesyncd.service bluetooth.service avahi-daemon.service btrfs-scrub@-.timer fstrim.timer)
if [ "$DESKTOP_PROFILE" = "kde" ]; then services+=(sddm.service); fi
if [ "$DESKTOP_PROFILE" = "xfce" ]; then services+=(lightdm.service); fi
for svc in "${services[@]}"; do
  chroot "$MNT_ROOT" systemctl enable "$svc" >/dev/null 2>&1 || warn "could not enable $svc"
done

info "Building initramfs and installing portable dual-mode GRUB"
chroot "$MNT_ROOT" mkinitcpio -P
chroot "$MNT_ROOT" grub-install --target=x86_64-efi --efi-directory=/boot/efi --removable --no-nvram
chroot "$MNT_ROOT" grub-install --target=i386-pc "$TARGET_DEVICE"
chroot "$MNT_ROOT" grub-mkconfig -o /boot/grub/grub.cfg

info "Verifying static boot artifacts"
[ -f "$MNT_ROOT/boot/vmlinuz-linux" ] || die "missing vmlinuz-linux"
[ -f "$MNT_ROOT/boot/initramfs-linux.img" ] || die "missing initramfs-linux.img"
[ -f "$MNT_ROOT/boot/grub/grub.cfg" ] || die "missing grub.cfg"
[ -f "$MNT_ROOT/boot/efi/EFI/BOOT/BOOTX64.EFI" ] || die "missing removable BOOTX64.EFI"
check_protected_disks_untouched
snapshot_root "01-base-bootable"
sync
ok "stage 01 complete: bootable base system provisioned"
