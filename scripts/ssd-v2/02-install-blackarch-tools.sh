#!/usr/bin/env bash
# 02-install-blackarch-tools.sh — configure BlackArch repository and install the
# selected security & developer toolset into the mounted SSD target.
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

DRY_RUN=0 KEEP_MOUNTED=0 SKIP_CACHE_CLEAN=0
usage() {
  cat <<USAGE
Usage: $0 [--profile PATH] --device /dev/sdX [options]
  --profile PATH            Load profile settings
  --device /dev/sdX         Target removable SSD block device
  --username USER           Target non-root user (default: $USERNAME)
  --tool-profile MODE       minimal, standard, or full (default: $TOOL_PROFILE)
  --dry-run                 Verify device/profile and print planned actions only
  --keep-mounted            Leave target mounted
  --skip-cache-clean        Do not run pacman -Scc in target
  --allow-non-usb           Allow non-USB target device
USAGE
}

while [ $# -gt 0 ]; do
  case "$1" in
    --profile) shift 2 ;;
    --device) TARGET_DEVICE="${2:?missing device}"; shift 2 ;;
    --username) USERNAME="${2:?missing username}"; shift 2 ;;
    --tool-profile) TOOL_PROFILE="${2:?missing tool-profile}"; shift 2 ;;
    --dry-run) DRY_RUN=1; shift ;;
    --keep-mounted) KEEP_MOUNTED=1; shift ;;
    --skip-cache-clean) SKIP_CACHE_CLEAN=1; shift ;;
    --allow-non-usb) ALLOW_NON_USB=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

validate_profile_settings
[ -n "$TARGET_DEVICE" ] || die "--device required (or set TARGET_DEVICE in --profile)"
verify_target_device "$TARGET_DEVICE" "$ALLOW_NON_USB" "$TARGET_SERIAL" "$TARGET_MODEL"

if [ "$DRY_RUN" -eq 1 ]; then
  cat <<PLAN
DRY RUN — no target writes or package operations will be performed.
Planned actions (tool-profile=$TOOL_PROFILE, user=$USERNAME):
  1. mount target Btrfs subvolumes and chroot binds
  2. configure [blackarch] with three redundant mirrors and GPG-verified blackarch-keyring
  3. install core runtimes, PostgreSQL, Docker/Podman, and base CLI utilities
  4. install security packages according to TOOL_PROFILE=$TOOL_PROFILE
  5. resolve ProjectDiscovery httpx binary alias (/usr/local/bin/httpx-pd) if present
  6. add $USERNAME to docker/wireshark groups and configure overlay2/overlay storage drivers
  7. clean pacman cache unless --skip-cache-clean and snapshot 02-tools-installed
PLAN
  exit 0
fi
[ "$(id -u)" -eq 0 ] || die "run as root (or use --dry-run)"

cleanup() { if [ "$KEEP_MOUNTED" -ne 1 ]; then unmount_target_tree; fi; }
trap cleanup EXIT
mount_target_tree "$TARGET_DEVICE"
if [ ! -s "$MNT_ROOT/etc/resolv.conf" ]; then
  cp -L /etc/resolv.conf "$MNT_ROOT/etc/resolv.conf" 2>/dev/null || cp /etc/resolv.conf "$MNT_ROOT/etc/resolv.conf"
fi

info "Configuring BlackArch repository and keyring"
cat > "$MNT_ROOT/etc/pacman.d/blackarch-mirrorlist" <<'EOT'
Server = https://ftp.halifax.rwth-aachen.de/blackarch/$repo/os/$arch
Server = https://mirrors.dotsrc.org/blackarch/$repo/os/$arch
Server = https://mirror.easyname.at/blackarch/$repo/os/$arch
EOT
if ! grep -q '^\[blackarch\]' "$MNT_ROOT/etc/pacman.conf"; then
  cat >> "$MNT_ROOT/etc/pacman.conf" <<'EOT'

[blackarch]
Include = /etc/pacman.d/blackarch-mirrorlist
EOT
fi
cat > "$MNT_ROOT/tmp/bootstrap-blackarch-keyring" <<'EOT'
#!/usr/bin/env bash
set -euo pipefail
arch="$(uname -m)"
mirrors=("https://ftp.halifax.rwth-aachen.de/blackarch/blackarch/os/$arch" "https://blackarch.org/blackarch/blackarch/os/$arch" "https://mirrors.dotsrc.org/blackarch/blackarch/os/$arch")
tmp="$(mktemp -d /tmp/blackarch-strap.XXXXXX)"
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
signers='8F9A9793CB8591147C2EC70566E0CDBD1E01F333 A0917C4147A37007CB54C1CFD295AA940EFDDF62 4345771566D76038C7FEB43863EC0ADBEA87E4E3 F9A6E68A711354D84A9B91637533BAFE69A25079'
keyring_pkg=""
for repo in "${mirrors[@]}"; do
  rm -f blackarch.db
  curl -sfL -o blackarch.db "$repo/blackarch.db" || continue
  candidate="$(bsdtar -xOf blackarch.db 'blackarch-keyring-*/desc' 2>/dev/null | awk '/^%FILENAME%$/ { getline; print; exit }')"
  [ -n "$candidate" ] || continue
  rm -f "$candidate" "$candidate.sig"
  if curl -sfL -O "$repo/$candidate" && curl -sfL -O "$repo/$candidate.sig"; then
    keyring_pkg="$candidate"
    break
  fi
done
[ -n "$keyring_pkg" ] || { echo 'could not fetch blackarch-keyring from any mirror' >&2; exit 1; }
export GNUPGHOME="$tmp/gnupg"
mkdir -m 700 "$GNUPGHOME"
for fpr in $signers; do
  for ks in keyserver.ubuntu.com hkps://keyserver.ubuntu.com:443 hkps://pgp.mit.edu; do
    if gpg --keyserver "$ks" --recv-keys "$fpr" >/dev/null 2>&1; then break; fi
  done
done
status="$(gpg --status-fd 1 --verify "$keyring_pkg.sig" "$keyring_pkg" 2>/dev/null || true)"
signer="$(printf '%s\n' "$status" | awk '$2 == "VALIDSIG" { print $NF }')"
[ -n "$signer" ] || { echo 'blackarch-keyring signature verification failed' >&2; exit 1; }
case " $signers " in *" $signer "*) ;; *) echo "blackarch-keyring signed by untrusted key $signer" >&2; exit 1 ;; esac
gpgconf --kill all >/dev/null 2>&1 || true
unset GNUPGHOME
mkdir -p "$tmp/pkg"
bsdtar -xf "$keyring_pkg" -C "$tmp/pkg" usr/share/pacman/keyrings
cp "$tmp/pkg/usr/share/pacman/keyrings/"* /usr/share/pacman/keyrings/
pacman-key --populate blackarch
pacman -U --noconfirm --overwrite '/usr/share/pacman/keyrings/blackarch*' "$tmp/$keyring_pkg"
EOT
chmod 0755 "$MNT_ROOT/tmp/bootstrap-blackarch-keyring"
chroot "$MNT_ROOT" /tmp/bootstrap-blackarch-keyring
rm -f "$MNT_ROOT/tmp/bootstrap-blackarch-keyring"
chroot "$MNT_ROOT" pacman-key --populate archlinux blackarch
chroot "$MNT_ROOT" pacman -Sy --noconfirm
ok "BlackArch repository configured with signature verification intact"

batch1=(postgresql nodejs npm python python-pip python-pipx uv go rustup php composer ruby mariadb-clients sqlite docker docker-compose podman fuse-overlayfs github-cli mullvad-vpn ripgrep fd jq yq unzip 7zip python-requests python-beautifulsoup4 python-lxml python-yaml clang lldb)
batch_minimal_sec=(nmap sqlmap nikto gobuster ffuf mitmproxy tcpdump wireshark-cli socat openbsd-netcat sslscan strace ltrace trivy gitleaks yara)
batch_standard_extra=(wpscan zaproxy websocat masscan rustscan arp-scan fping hping bettercap ettercap nbtscan net-snmp openldap smbclient testssl.sh lftp proxychains-ng sshpass hydra medusa john hashcat impacket metasploit exploitdb radare2 binwalk ghidra gdb checksec ropper python-pwntools)
batch_full_blackarch=(blackarch/httpx nuclei nuclei-templates subfinder dnsx katana-pd tlsx feroxbuster dalfox whatweb wafw00f wfuzz arjun kiterunner dirsearch gau waybackurls commix xsstrike caido-cli amass jwt-tool interactsh-client crlfuzz graphqlmap graphw00f nosqlmap sstimap phpggc ysoserial paramspider linkfinder secretfinder subjs droopescan cmseek semgrep trufflehog phpstan naabu netdiscover onesixtyone enum4linux-ng smbmap sslyze netexec evil-winrm responder bloodhound-python peass pspy chisel seclists dirb)

install_batch() {
  local label="$1" fatal="$2"; shift 2
  local packages=("$@") pkg failed=()
  info "Installing $label (${#packages[@]} packages)"
  if chroot "$MNT_ROOT" pacman -S --noconfirm --needed "${packages[@]}"; then
    ok "$label installed"
    return 0
  fi
  warn "$label batch install failed; retrying package-by-package"
  for pkg in "${packages[@]}"; do
    if ! chroot "$MNT_ROOT" pacman -S --noconfirm --needed "$pkg"; then
      failed+=("$pkg")
      warn "FAILED package: $pkg"
    fi
  done
  if [ "${#failed[@]}" -gt 0 ]; then
    printf '%s\n' "${failed[@]}" > "$MNT_ROOT/root/failed-${label// /-}.packages"
    if [ "$fatal" = "1" ]; then die "core packages failed: ${failed[*]}"; fi
    warn "optional packages failed and were recorded: ${failed[*]}"
    return 1
  fi
  ok "$label recovered after package-by-package retry"
}

install_batch "core-dev-containers-opsec" 1 "${batch1[@]}"
install_batch "core-security-cli" 1 "${batch_minimal_sec[@]}"
if [ "$TOOL_PROFILE" = "standard" ] || [ "$TOOL_PROFILE" = "full" ]; then
  install_batch "arch-security-suite" 0 "${batch_standard_extra[@]}" || true
fi
if [ "$TOOL_PROFILE" = "full" ]; then
  install_batch "blackarch-extended-tools" 0 "${batch_full_blackarch[@]}" || true
else
  # Always include core ProjectDiscovery & SAST packages in standard mode without blocking
  install_batch "standard-blackarch-picks" 0 blackarch/httpx nuclei nuclei-templates subfinder dnsx feroxbuster semgrep trufflehog netdiscover seclists || true
fi

if [ -x "$MNT_ROOT/usr/bin/httpx" ] && [ ! -e "$MNT_ROOT/usr/bin/httpx-pd" ]; then
  mkdir -p "$MNT_ROOT/usr/local/bin"
  ln -sfn /usr/bin/httpx "$MNT_ROOT/usr/local/bin/httpx-pd"
fi

info "Configuring groups and container runtimes"
if chroot "$MNT_ROOT" id "$USERNAME" >/dev/null 2>&1; then
  chroot "$MNT_ROOT" usermod -aG docker,wireshark "$USERNAME" 2>/dev/null || chroot "$MNT_ROOT" usermod -aG docker "$USERNAME" || true
fi
chroot "$MNT_ROOT" systemctl enable docker.service >/dev/null 2>&1 || warn "could not enable docker.service"
if [ -f "$MNT_ROOT/usr/lib/systemd/system/mullvad-daemon.service" ]; then
  chroot "$MNT_ROOT" systemctl enable mullvad-daemon.service >/dev/null 2>&1 || warn "could not enable mullvad-daemon.service"
fi
mkdir -p "$MNT_ROOT/etc/docker" "$MNT_ROOT/etc/containers"
cat > "$MNT_ROOT/etc/docker/daemon.json" <<'EOT'
{"storage-driver": "overlay2", "log-driver": "json-file", "log-opts": {"max-size": "10m", "max-file": "3"}}
EOT
cat > "$MNT_ROOT/etc/containers/storage.conf" <<'EOT'
[storage]
driver = "overlay"
EOT
if [ "$SKIP_CACHE_CLEAN" -ne 1 ]; then
  info "Cleaning target pacman cache"
  chroot "$MNT_ROOT" pacman -Scc --noconfirm
fi
check_protected_disks_untouched
snapshot_root "02-tools-installed"
sync
ok "stage 02 complete: BlackArch toolset installed ($TOOL_PROFILE)"
