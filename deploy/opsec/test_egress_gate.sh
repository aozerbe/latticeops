#!/usr/bin/env bash
# Automated lint, dry-run rendering, nftables grammar, and policy tests for deploy/opsec/*.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
GATE="$SCRIPT_DIR/pentest-egress-gate"
ACTIVATE="$SCRIPT_DIR/pentest-egress-activate"
VERIFY="$SCRIPT_DIR/pentest-egress-verify"

PASS_COUNT=0
FAIL_COUNT=0

pass() {
  PASS_COUNT=$((PASS_COUNT + 1))
  printf 'PASS: %s\n' "$1"
}

fail_test() {
  FAIL_COUNT=$((FAIL_COUNT + 1))
  printf 'FAIL: %s\n' "$1" >&2
}

assert_contains() {
  local haystack="$1" needle="$2" label="$3"
  if printf '%s' "$haystack" | grep -Fq -- "$needle"; then
    pass "$label"
  else
    fail_test "$label (missing: $needle)"
  fi
}

assert_not_contains() {
  local haystack="$1" needle="$2" label="$3"
  if printf '%s' "$haystack" | grep -Fq -- "$needle"; then
    fail_test "$label (unexpectedly found: $needle)"
  else
    pass "$label"
  fi
}

assert_line_order() {
  local haystack="$1" first="$2" second="$3" label="$4"
  local l1 l2
  l1="$(printf '%s\n' "$haystack" | grep -Fn -- "$first" | head -n1 | cut -d: -f1 || true)"
  l2="$(printf '%s\n' "$haystack" | grep -Fn -- "$second" | head -n1 | cut -d: -f1 || true)"
  if [ -n "$l1" ] && [ -n "$l2" ] && [ "$l1" -lt "$l2" ]; then
    pass "$label"
  else
    fail_test "$label (order check failed: '$first' @ line '${l1:-none}', '$second' @ line '${l2:-none}')"
  fi
}

TMP_ROOT="$(mktemp -d)"
trap 'rm -rf "$TMP_ROOT"' EXIT

MOCK_BIN="$TMP_ROOT/bin"
CONF_DIR="$TMP_ROOT/conf"
mkdir -p "$MOCK_BIN" "$CONF_DIR"

# 1. Syntax checks
for f in "$GATE" "$ACTIVATE" "$VERIFY" "$0"; do
  if bash -n "$f"; then
    pass "bash -n $(basename "$f")"
  else
    fail_test "bash -n $(basename "$f")"
  fi
done

# Create mock 'id' supporting operator(1000), latticeops(1001), customsvc(1002), and configurable uid=0 simulation
cat >"$MOCK_BIN/id" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
if [ "${1:-}" = "-u" ] && [ "$#" -eq 1 ]; then
  printf '%s\n' "${MOCK_EUID:-1000}"
  exit 0
fi
if [ "${1:-}" = "-un" ] && [ "$#" -eq 1 ]; then
  printf '%s\n' "${MOCK_CUR_USER:-operator}"
  exit 0
fi
if [ "${1:-}" = "-u" ] && [ "$#" -eq 2 ]; then
  target="$2"
else
  target="${1:-}"
fi
case "$target" in
  operator) [ "${MOCK_HAS_OPERATOR:-1}" = "1" ] || exit 1; printf '1000\n' ;;
  latticeops) [ "${MOCK_HAS_LATTICEOPS:-1}" = "1" ] || exit 1; printf '1001\n' ;;
  customsvc) [ "${MOCK_HAS_CUSTOMSVC:-1}" = "1" ] || exit 1; printf '1002\n' ;;
  scopeweaver) [ "${MOCK_HAS_SCOPEWEAVER:-0}" = "1" ] || exit 1; printf '1003\n' ;;
  *) exit 1 ;;
esac
EOF
chmod +x "$MOCK_BIN/id"

# Create mock 'ip' supporting test scenarios via MOCK_IP_SCENARIO
cat >"$MOCK_BIN/ip" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
scenario="${MOCK_IP_SCENARIO:-mullvad_and_tun0}"
cmd="${1:-}"
if [ "$cmd" = "-o" ]; then
  shift
  sub="${1:-}"
  shift || true
  if [ "$sub" = "link" ] && [ "${1:-}" = "show" ]; then
    dev="${2:-}"
    case "$scenario" in
      mullvad_and_tun0)
        lines=(
          "1: lo: <LOOPBACK,UP,LOWER_UP> mtu 65536 qdisc noqueue state UNKNOWN mode DEFAULT"
          "7: wg0-mullvad: <POINTOPOINT,NOARP,UP,LOWER_UP> mtu 1420 qdisc noqueue state UNKNOWN mode DEFAULT"
          "8: tun0: <POINTOPOINT,MULTICAST,NOARP,UP,LOWER_UP> mtu 1500 qdisc fq_codel state UNKNOWN mode DEFAULT"
        )
        ;;
      wg0_down_tun0_up)
        lines=(
          "1: lo: <LOOPBACK,UP,LOWER_UP> mtu 65536 qdisc noqueue state UNKNOWN mode DEFAULT"
          "7: wg0: <NO-CARRIER,POINTOPOINT,NOARP,UP> mtu 1420 qdisc noqueue state DOWN mode DEFAULT"
          "8: tun0: <POINTOPOINT,MULTICAST,NOARP,UP,LOWER_UP> mtu 1500 qdisc fq_codel state UNKNOWN mode DEFAULT"
          "9: wg1: <POINTOPOINT,NOARP,UP,LOWER_UP> mtu 1420 qdisc noqueue state UNKNOWN mode DEFAULT"
        )
        ;;
      mullvad0_and_tun0)
        lines=(
          "1: lo: <LOOPBACK,UP,LOWER_UP> mtu 65536 qdisc noqueue state UNKNOWN mode DEFAULT"
          "7: tun0: <POINTOPOINT,MULTICAST,NOARP,UP,LOWER_UP> mtu 1500 qdisc fq_codel state UNKNOWN mode DEFAULT"
          "8: mullvad0: <POINTOPOINT,NOARP,UP,LOWER_UP> mtu 1420 qdisc noqueue state UNKNOWN mode DEFAULT"
        )
        ;;
      none)
        lines=(
          "1: lo: <LOOPBACK,UP,LOWER_UP> mtu 65536 qdisc noqueue state UNKNOWN mode DEFAULT"
          "2: eth0: <BROADCAST,MULTICAST,UP,LOWER_UP> mtu 1500 qdisc fq_codel state UP mode DEFAULT"
        )
        ;;
    esac
    for l in "${lines[@]}"; do
      if [ -z "$dev" ] || printf '%s' "$l" | grep -Eq "^[0-9]+: ${dev}:"; then
        printf '%s\n' "$l"
      fi
    done
    if [ -n "$dev" ]; then
      printf '%s\n' "${lines[@]}" | grep -Eq "^[0-9]+: ${dev}:"
    fi
    exit 0
  elif [ "$sub" = "addr" ] && [ "${1:-}" = "show" ]; then
    dev=""
    if [ "${1:-}" = "dev" ]; then dev="${2:-}"; fi
    case "$scenario" in
      mullvad_and_tun0)
        lines=(
          "1: lo    inet 127.0.0.1/8 scope host lo"
          "7: wg0-mullvad    inet 10.64.10.2/32 scope global wg0-mullvad"
          "8: tun0    inet 10.8.0.6/24 scope global tun0"
        )
        ;;
      wg0_down_tun0_up)
        lines=(
          "1: lo    inet 127.0.0.1/8 scope host lo"
          "7: wg0    inet 10.70.0.2/32 scope global wg0"
          "8: tun0    inet 10.8.0.6/24 scope global tun0"
          "9: wg1    inet6 fe80::1/64 scope link wg1"
        )
        ;;
      mullvad0_and_tun0)
        lines=(
          "7: tun0    inet 10.8.0.6/24 scope global tun0"
          "8: mullvad0    inet 10.64.10.2/32 scope global mullvad0"
        )
        ;;
      none)
        lines=(
          "1: lo    inet 127.0.0.1/8 scope host lo"
          "2: eth0    inet 192.168.1.50/24 scope global eth0"
        )
        ;;
    esac
    for l in "${lines[@]}"; do
      if [ -z "$dev" ] || printf '%s' "$l" | grep -Eq "^[0-9]+: ${dev}[[:space:]]"; then
        printf '%s\n' "$l"
      fi
    done
    exit 0
  fi
fi
exit 1
EOF
chmod +x "$MOCK_BIN/ip"

# Create mock 'curl' spy logging every URL requested
CURL_LOG="$TMP_ROOT/curl.log"
cat >"$MOCK_BIN/curl" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"$CURL_LOG"
exit 0
EOF
chmod +x "$MOCK_BIN/curl"

# Create mock 'runuser' executing command directly in test sandbox
cat >"$MOCK_BIN/runuser" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
while [ "$#" -gt 0 ]; do
  case "$1" in
    -u) shift 2 ;;
    --) shift; break ;;
    *) shift ;;
  esac
done
exec "$@"
EOF
chmod +x "$MOCK_BIN/runuser"

# Create mock 'nft' for non-root verify test when simulating enforced table
cat >"$MOCK_BIN/nft" <<'EOF'
#!/usr/bin/env bash
if [ "${1:-}" = "list" ] && [ "${2:-}" = "table" ]; then
  cat <<'RULES'
table inet pentest_opsec {
  chain output {
    type filter hook output priority 10; policy accept;
    meta skuid @service_uids oifname "lo" udp dport 53 counter reject with icmpx type admin-prohibited
    meta skuid @service_uids oifname "lo" tcp dport 53 counter reject with icmpx type admin-prohibited
    meta skuid @service_uids oifname "lo" accept
  }
}
RULES
  exit 0
fi
exit 0
EOF
chmod +x "$MOCK_BIN/nft"

# Check if real nft + unshare -Urn works for grammar validation
REAL_NFT=""
if command -v nft >/dev/null 2>&1 && printf 'table inet t {\n  chain c {\n    type filter hook output priority 10; policy accept;\n  }\n}\n' | unshare -Urn nft -c -f - >/dev/null 2>&1; then
  REAL_NFT="$(command -v nft)"
fi

validate_nft_grammar() {
  local rules="$1" label="$2"
  if [ -n "$REAL_NFT" ]; then
    if printf '%s\n' "$rules" | unshare -Urn "$REAL_NFT" -c -f - >/dev/null 2>&1; then
      pass "nft -c grammar valid: $label"
    else
      fail_test "nft -c grammar invalid: $label"
    fi
  fi
}

export PATH="$MOCK_BIN:$PATH"
export PENTEST_EGRESS_CONF_DIR="$CONF_DIR"

# 2. Configurable VPN_IFACE & --iface (and auto-detection)
for iface in wg0-mullvad wg0 tun0 mullvad; do
  out="$(VPN_IFACE="$iface" "$GATE" render)"
  assert_contains "$out" "oifname \"$iface\" accept" "VPN_IFACE=$iface renders tunnel rule"
  validate_nft_grammar "$out" "VPN_IFACE=$iface"
done

out="$("$GATE" --iface tun0 render)"
assert_contains "$out" 'oifname "tun0" accept' "--iface tun0 overrides default"

out="$(MOCK_IP_SCENARIO=mullvad_and_tun0 VPN_IFACE=auto "$GATE" render)"
assert_contains "$out" 'oifname "wg0-mullvad" accept' "auto prefers wg0-mullvad over tun0"

out="$(MOCK_IP_SCENARIO=wg0_down_tun0_up VPN_IFACE=auto "$GATE" render)"
assert_contains "$out" 'oifname "tun0" accept' "auto skips DOWN wg0 and link-local-only wg1, selects tun0"

out="$(MOCK_IP_SCENARIO=mullvad0_and_tun0 VPN_IFACE=auto "$GATE" render)"
assert_contains "$out" 'oifname "mullvad0" accept' "auto uses lexicographic tie-break (mullvad0 < tun0)"

stderr_file="$TMP_ROOT/auto_none.err"
out="$(MOCK_IP_SCENARIO=none VPN_IFACE=auto "$GATE" render 2>"$stderr_file")"
assert_contains "$out" 'oifname "wg0-mullvad" accept' "auto with no active tunnel falls back fail-closed to wg0-mullvad"
assert_contains "$(cat "$stderr_file")" "falling back to fail-closed rule" "auto fallback logs warning to stderr"

if "$GATE" --iface 'wg0;rm' render >/dev/null 2>&1; then
  fail_test "invalid interface name rejected"
else
  pass "invalid interface name rejected"
fi

# 3. Configurable TARGET_USERS without failing when scopeweaver does not exist
out="$(MOCK_HAS_SCOPEWEAVER=0 MOCK_HAS_LATTICEOPS=1 "$GATE" --iface wg0 render)"
assert_contains "$out" "elements = { 1001 }" "default resolves latticeops when scopeweaver absent"

out="$(MOCK_HAS_SCOPEWEAVER=0 MOCK_HAS_LATTICEOPS=0 TARGET_USERS=operator "$GATE" --iface wg0 render)"
assert_contains "$out" "elements = { 1000 }" "TARGET_USERS=operator succeeds without scopeweaver/latticeops"

out="$("$GATE" --iface wg0 --users "operator,customsvc" render)"
assert_contains "$out" "elements = { 1000, 1002 }" "--users comma list resolves multiple users"
validate_nft_grammar "$out" "multi-user"

if TARGET_USERS=nonexistent_user "$GATE" --iface wg0 render >/dev/null 2>&1; then
  fail_test "nonexistent TARGET_USERS fails"
else
  pass "nonexistent TARGET_USERS fails"
fi

# 4. DNS_LOCKDOWN (loopback DNS leak vector fix)
out="$("$GATE" --iface wg0 render)"
assert_contains "$out" 'oifname "lo" udp dport 53 counter reject' "default DNS_LOCKDOWN=1 blocks loopback UDP DNS"
assert_contains "$out" 'oifname "lo" tcp dport 53 counter reject' "default DNS_LOCKDOWN=1 blocks loopback TCP DNS"
assert_line_order "$out" 'oifname "lo" udp dport 53 counter reject' 'oifname "lo" accept' "loopback UDP DNS block precedes lo accept"
assert_line_order "$out" 'oifname "lo" tcp dport 53 counter reject' 'oifname "lo" accept' "loopback TCP DNS block precedes lo accept"
validate_nft_grammar "$out" "DNS_LOCKDOWN=1"

out="$(DNS_LOCKDOWN=0 "$GATE" --iface wg0 render)"
assert_not_contains "$out" 'oifname "lo" udp dport 53' "DNS_LOCKDOWN=0 omits loopback UDP DNS block"
assert_contains "$out" 'meta skuid @service_uids udp dport 53 counter reject' "DNS_LOCKDOWN=0 still blocks non-tunnel direct DNS"
validate_nft_grammar "$out" "DNS_LOCKDOWN=0"

out="$(DNS_LOCKDOWN=1 DNS_EXEMPT_CIDRS="127.0.0.2,::1" "$GATE" --iface wg0 render)"
assert_contains "$out" 'set dns_exempt4' "DNS_EXEMPT_CIDRS emits dns_exempt4 set"
assert_contains "$out" 'set dns_exempt6' "DNS_EXEMPT_CIDRS emits dns_exempt6 set"
assert_line_order "$out" 'ip daddr @dns_exempt4 udp dport 53 accept' 'oifname "lo" udp dport 53 counter reject' "DNS exemption precedes loopback DNS reject"
validate_nft_grammar "$out" "DNS_EXEMPT_CIDRS"

# 5. STRICT_RFC1918 & ALLOW_LOCAL_CIDRS separation
out="$("$GATE" --iface wg0 render)"
assert_not_contains "$out" '10.0.0.0/8' "default STRICT_RFC1918=1 does not bypass 10.0.0.0/8"
assert_not_contains "$out" '172.16.0.0/12' "default STRICT_RFC1918=1 does not bypass 172.16.0.0/12"
assert_not_contains "$out" '192.168.0.0/16' "default STRICT_RFC1918=1 does not bypass 192.168.0.0/16"

out="$(STRICT_RFC1918=1 ALLOW_LOCAL_CIDRS="172.17.0.0/16,fd00:dead::/64" "$GATE" --iface wg0 render)"
assert_contains "$out" 'elements = { 172.17.0.0/16 }' "ALLOW_LOCAL_CIDRS adds explicit IPv4 subnet only"
assert_contains "$out" 'elements = { fd00:dead::/64 }' "ALLOW_LOCAL_CIDRS adds explicit IPv6 subnet only"
assert_not_contains "$out" '10.0.0.0/8' "ALLOW_LOCAL_CIDRS does not widen to 10.0.0.0/8"
validate_nft_grammar "$out" "ALLOW_LOCAL_CIDRS"

out="$(STRICT_RFC1918=0 "$GATE" --iface wg0 render)"
assert_contains "$out" '10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16' "STRICT_RFC1918=0 enables home-lab RFC1918 bypass"
validate_nft_grammar "$out" "STRICT_RFC1918=0"

if ALLOW_LOCAL_CIDRS="999.1.2.3/24" "$GATE" --iface wg0 render >/dev/null 2>&1; then
  fail_test "invalid CIDR rejected"
else
  pass "invalid CIDR rejected"
fi

# 6. Verify --probe NEVER runs implicitly
: >"$CURL_LOG"
PENTEST_EGRESS_GATE="$GATE" "$VERIFY" >/dev/null
assert_not_contains "$(cat "$CURL_LOG")" "example.com" "pentest-egress-verify (dormant, no --probe) makes zero external requests"

touch "$CONF_DIR/enforce"
: >"$CURL_LOG"
MOCK_EUID=0 MOCK_IP_SCENARIO=mullvad_and_tun0 PENTEST_EGRESS_GATE="$GATE" "$VERIFY" >/dev/null
assert_not_contains "$(cat "$CURL_LOG")" "example.com" "pentest-egress-verify (enforced, no --probe) makes zero external requests"

: >"$CURL_LOG"
MOCK_EUID=0 MOCK_IP_SCENARIO=mullvad_and_tun0 PENTEST_EGRESS_GATE="$GATE" "$VERIFY" --probe >/dev/null
assert_contains "$(cat "$CURL_LOG")" "https://example.com/" "pentest-egress-verify --probe runs external probe only when requested"

# 7. Status output check
status_out="$(MOCK_IP_SCENARIO=mullvad_and_tun0 "$GATE" status)"
assert_contains "$status_out" "mode: enforced" "status reports enforced mode"
assert_contains "$status_out" "tunnel-interface: wg0-mullvad" "status reports auto-detected tunnel"
assert_contains "$status_out" "dns-lockdown: 1" "status reports dns-lockdown"
assert_contains "$status_out" "strict-rfc1918: 1" "status reports strict-rfc1918"

printf '\nSummary: %d passed, %d failed\n' "$PASS_COUNT" "$FAIL_COUNT"
[ "$FAIL_COUNT" -eq 0 ]
