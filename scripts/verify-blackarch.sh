#!/usr/bin/env bash
# Post-install verification for a native LatticeOps BlackArch deployment.
set -euo pipefail

USER_NAME="latticeops"
INSTALL_DIR="/opt/latticeops"
URL="http://127.0.0.1:8787"

usage() {
  cat <<USAGE
Usage: $0 [--user NAME] [--install-dir DIR] [--url URL]
Verifies a native BlackArch LatticeOps installation. Run as root for service-user checks.
USAGE
}
while [ $# -gt 0 ]; do
  case "$1" in
    --user) USER_NAME="${2:?missing user}"; shift 2 ;;
    --install-dir) INSTALL_DIR="${2:?missing install dir}"; shift 2 ;;
    --url) URL="${2:?missing url}"; shift 2 ;;
    --help|-h) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

pass_count=0
fail_count=0
warn_count=0
pass() { printf '\033[32m[PASS]\033[0m %s\n' "$*"; pass_count=$((pass_count+1)); }
fail() { printf '\033[31m[FAIL]\033[0m %s\n' "$*"; fail_count=$((fail_count+1)); }
warn() { printf '\033[33m[WARN]\033[0m %s\n' "$*"; warn_count=$((warn_count+1)); }
info() { printf '\033[36m[*]\033[0m %s\n' "$*"; }

info "Verifying LatticeOps native deployment (user=$USER_NAME dir=$INSTALL_DIR url=$URL)"

if systemctl is-active --quiet postgresql; then pass "postgresql service active"; else fail "postgresql service inactive"; fi
if systemctl is-enabled --quiet postgresql; then pass "postgresql service enabled"; else warn "postgresql service not enabled"; fi
if systemctl is-active --quiet latticeops.service; then pass "latticeops service active"; else fail "latticeops service inactive"; fi
if systemctl is-enabled --quiet latticeops.service; then pass "latticeops service enabled"; else warn "latticeops service not enabled"; fi

main_pid=$(systemctl show -p MainPID --value latticeops.service 2>/dev/null || echo 0)
if [ -n "$main_pid" ] && [ "$main_pid" -gt 0 ] 2>/dev/null && [ -r "/proc/$main_pid/status" ]; then
  nnp=$(awk '/^NoNewPrivs:/ {print $2}' "/proc/$main_pid/status" 2>/dev/null || true)
  if [ "$nnp" = "0" ]; then
    pass "latticeops.service process has NoNewPrivs=0 (file capabilities active)"
  else
    fail "latticeops.service process has NoNewPrivs=${nnp:-unknown} (file capabilities disabled by systemd)"
  fi
else
  warn "could not read /proc/${main_pid}/status for latticeops.service"
fi

if curl -fsS --max-time 5 "$URL/api/health" >/tmp/latticeops-health.$$ 2>/dev/null; then
  pass "/api/health reachable"
  if command -v jq >/dev/null 2>&1; then jq -c . /tmp/latticeops-health.$$ 2>/dev/null | head -c 300; echo; fi
else
  fail "/api/health unreachable at $URL"
fi
rm -f /tmp/latticeops-health.$$

for cmd in python3 rg node npm jq curl getcap; do
  if command -v "$cmd" >/dev/null 2>&1; then pass "$cmd available"; else fail "$cmd missing"; fi
done

if command -v avahi-browse >/dev/null 2>&1; then
  if systemctl is-active --quiet avahi-daemon; then
    pass "avahi-daemon service active"
  else
    warn "avahi-daemon service inactive (avahi-browse mDNS discovery unavailable)"
  fi
fi

if [ -e /usr/bin/dumpcap ]; then
  dumpcap_group=$(stat -c %G /usr/bin/dumpcap 2>/dev/null || true)
  dumpcap_mode=$(stat -c %a /usr/bin/dumpcap 2>/dev/null || echo 0)
  if [ "$dumpcap_group" = "wireshark" ] && [ $((8#$dumpcap_mode & 1)) -eq 0 ]; then
    if id "$USER_NAME" >/dev/null 2>&1; then
      if id -nG "$USER_NAME" 2>/dev/null | tr ' ' '\n' | grep -qx wireshark; then
        pass "$USER_NAME is in the wireshark group for dumpcap capture access"
      else
        fail "$USER_NAME is missing the wireshark group required for dumpcap capture access"
      fi
    elif [ "$(id -u)" -eq 0 ]; then
      fail "service user $USER_NAME does not exist for dumpcap wireshark group check"
    else
      warn "service user $USER_NAME does not exist; dumpcap wireshark group check skipped"
    fi
  fi
fi

if command -v chromium >/dev/null 2>&1; then
  if timeout 15 chromium --headless --no-sandbox --disable-gpu --dump-dom about:blank 2>/dev/null | grep -qi '<html'; then
    pass "Chromium headless smoke test"
  else
    fail "Chromium headless smoke test"
  fi
else
  fail "chromium missing"
fi

if command -v playwright-cli >/dev/null 2>&1; then
  pass "playwright-cli available"
elif command -v playwright >/dev/null 2>&1; then
  warn "playwright available but playwright-cli executable missing"
else
  fail "playwright-cli missing"
fi
if npm root -g >/dev/null 2>&1 && npm list -g --depth=0 @playwright/mcp >/dev/null 2>&1; then
  pass "@playwright/mcp installed globally"
else
  warn "@playwright/mcp not confirmed globally"
fi

if [ -d "$INSTALL_DIR/skills/api-recon/scripts" ]; then
  if (cd "$INSTALL_DIR/skills/api-recon/scripts" && node -e "require('puppeteer-core'); console.log('ok')" >/dev/null 2>&1); then
    pass "api-recon puppeteer-core dependency"
  else
    fail "api-recon puppeteer-core dependency missing"
  fi
else
  fail "api-recon scripts directory missing"
fi

if command -v getcap >/dev/null 2>&1; then
  shown=0
  for tool in nmap masscan tcpdump dumpcap arp-scan netdiscover hping3 bettercap ettercap naabu; do
    path=$(command -v "$tool" 2>/dev/null || true)
    [ -n "$path" ] || continue
    resolved=$(readlink -f "$path")
    caps=$(getcap "$resolved" 2>/dev/null || true)
    if [ -n "$caps" ]; then
      pass "capabilities: $caps"
      shown=1
    else
      warn "no file capabilities on $resolved"
    fi
  done
  [ "$shown" -eq 1 ] || warn "no supported raw-socket tools with capabilities found"
fi

if [ "$(id -u)" -eq 0 ] && id "$USER_NAME" >/dev/null 2>&1; then
  if command -v nmap >/dev/null 2>&1; then
    scan_out=$(mktemp)
    if timeout 20 runuser -u "$USER_NAME" -- env NMAP_PRIVILEGED=1 nmap -sS -Pn -p 8787 127.0.0.1 >"$scan_out" 2>&1; then
      pass "unprivileged nmap SYN loopback scan as $USER_NAME"
    else
      fail "unprivileged nmap SYN scan failed as $USER_NAME"
      sed -n '1,8p' "$scan_out"
    fi
    rm -f "$scan_out"
  else
    warn "nmap not installed; capability scan check skipped"
  fi

  if command -v sudo >/dev/null 2>&1; then
    if runuser -u "$USER_NAME" -- sudo -n true >/dev/null 2>&1; then
      fail "service user can run passwordless sudo"
    else
      pass "service user has no passwordless sudo"
    fi
  else
    pass "sudo absent; service user cannot use sudo"
  fi
else
  warn "not root or service user missing; skipped service-user checks"
fi

index="$INSTALL_DIR/data/host-tools-index.json"
if [ -f "$index" ]; then
  if jq -e '.total_tools >= 0 and (.wordlists|type=="array")' "$index" >/dev/null 2>&1; then
    tools=$(jq -r '.total_tools // 0' "$index")
    binaries=$(jq -r '.total_binaries // 0' "$index")
    words=$(jq -r '(.wordlists // []) | length' "$index")
    distro=$(jq -r '.distro // "unknown"' "$index")
    pass "host tool index present: distro=$distro tools=$tools binaries=$binaries wordlists=$words"
  else
    fail "host tool index is invalid JSON shape: $index"
  fi
else
  warn "host tool index absent (service may still be warming it): $index"
fi

echo
printf 'verification summary: %d passed, %d failed, %d warnings\n' "$pass_count" "$fail_count" "$warn_count"
[ "$fail_count" -eq 0 ]
