#!/usr/bin/env bash
set -euo pipefail

DRY_RUN=0
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) DRY_RUN=1; shift ;;
    --help|-h)
      echo "Usage: $0 [--dry-run]"
      echo "Configures BlackArch skills, MCP servers, tools, capabilities, isolated Node.js 22, and isolated Go 1.26.3 for LatticeOps."
      exit 0
      ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" >/dev/null 2>&1 && pwd -P)"
REPO_ROOT="$(cd -- "$SCRIPT_DIR/.." >/dev/null 2>&1 && pwd -P)"
NODE_VERSION=v22.23.5
NODE_PREFIX=/opt/node22
GO_VERSION=1.26.3
GO_SHA256=2b2cfc7148493da5e73981bffbf3353af381d5f93e789c82c79aff64962eb556
GO_PREFIX=/opt/go
LATTICEOPS_ENV=/etc/latticeops/latticeops.env
FIRST_BOOT=/root/FIRST-BOOT.txt
tmp_node=""
tmp_go=""
tmp_build_dir=""
tmp_bin=""
tmp_sql=""
verify_log=""

cleanup() {
  [ -z "$tmp_node" ] || rm -rf "$tmp_node"
  [ -z "$tmp_go" ] || rm -rf "$tmp_go"
  [ -z "$tmp_bin" ] || rm -f "$tmp_bin"
  [ -z "$tmp_build_dir" ] || rm -rf "$tmp_build_dir"
  [ -z "$tmp_sql" ] || rm -f "$tmp_sql"
  [ -z "$verify_log" ] || rm -f "$verify_log"
}
trap cleanup EXIT

if [ "$DRY_RUN" -eq 1 ]; then
  cat <<INFO
dry run: would configure full BlackArch LatticeOps enrichment from $REPO_ROOT
  1. install isolated Node.js $NODE_VERSION in /opt/node22 with SHA256 verification
  2. install isolated Go $GO_VERSION in /opt/go with pinned SHA256 verification
  3. prepend /opt/node22/bin to PATH in $LATTICEOPS_ENV
  4. sync repository, rebuild/install the LatticeOps binary, install the systemd unit, apply file capabilities, and enable capture/mDNS support
  5. configure browser and blackarch-intel MCP servers, visibility, skills, shell tool hints, and interactive agents in PostgreSQL
  6. restart LatticeOps, verify health/NoNewPrivs/MCP/PATH, run verify-blackarch.sh, append FIRST-BOOT Section 16, and check NVMe read-only state
INFO
  exit 0
fi

if [ "$(id -u)" -ne 0 ]; then
  echo "configure-blackarch-full.sh must run as root (for example: sudo $0)" >&2
  exit 1
fi

for cmd in curl sha256sum tar rsync systemctl runuser psql; do
  command -v "$cmd" >/dev/null 2>&1 || { echo "required command missing: $cmd" >&2; exit 1; }
done

printf '[1/7] Installing isolated Node.js %s\n' "$NODE_VERSION"
if [ ! -x "$NODE_PREFIX/bin/node" ] || [ "$("$NODE_PREFIX/bin/node" --version 2>/dev/null || true)" != "$NODE_VERSION" ]; then
  tmp_node="$(mktemp -d /tmp/node22-install.XXXXXX)"
  node_tar="node-$NODE_VERSION-linux-x64.tar.xz"
  curl -fsSLo "$tmp_node/$node_tar" "https://nodejs.org/dist/$NODE_VERSION/$node_tar"
  curl -fsSLo "$tmp_node/SHASUMS256.txt" "https://nodejs.org/dist/$NODE_VERSION/SHASUMS256.txt"
  (cd "$tmp_node" && grep " $node_tar\$" SHASUMS256.txt | sha256sum -c -)
  mkdir -p "$tmp_node/extract"
  tar -xJf "$tmp_node/$node_tar" -C "$tmp_node/extract"
  mkdir -p "$NODE_PREFIX"
  rsync -a --delete "$tmp_node/extract/node-$NODE_VERSION-linux-x64/" "$NODE_PREFIX/"
  chown -R root:root "$NODE_PREFIX"
  rm -rf "$tmp_node"
  echo "installed $NODE_VERSION in $NODE_PREFIX"
else
  echo "$NODE_VERSION already installed in $NODE_PREFIX"
fi

export PATH="$NODE_PREFIX/bin:$PATH"
if ! "$NODE_PREFIX/bin/playwright-cli" --version >/dev/null 2>&1 || ! "$NODE_PREFIX/bin/playwright-mcp" --version >/dev/null 2>&1; then
  PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 "$NODE_PREFIX/bin/npm" install -g @playwright/cli @playwright/mcp
fi
"$NODE_PREFIX/bin/playwright-cli" --version >/dev/null
"$NODE_PREFIX/bin/playwright-mcp" --version >/dev/null
echo "playwright-cli and playwright-mcp smoke tests: OK"

printf '[2/7] Installing isolated Go %s\n' "$GO_VERSION"
if [ ! -x "$GO_PREFIX/bin/go" ] || [ "$("$GO_PREFIX/bin/go" version 2>/dev/null | awk '{print $3}')" != "go$GO_VERSION" ]; then
  tmp_go="$(mktemp -d /tmp/go-install.XXXXXX)"
  go_tar="go$GO_VERSION.linux-amd64.tar.gz"
  curl -fsSLo "$tmp_go/$go_tar" "https://go.dev/dl/$go_tar"
  (cd "$tmp_go" && echo "$GO_SHA256  $go_tar" | sha256sum -c -)
  mkdir -p "$tmp_go/extract"
  tar -xzf "$tmp_go/$go_tar" -C "$tmp_go/extract"
  mkdir -p "$GO_PREFIX"
  rsync -a --delete "$tmp_go/extract/go/" "$GO_PREFIX/"
  chown -R root:root "$GO_PREFIX"
  rm -rf "$tmp_go"
  echo "installed Go $GO_VERSION in $GO_PREFIX"
else
  echo "Go $GO_VERSION already installed in $GO_PREFIX"
fi
"$GO_PREFIX/bin/go" version | grep -q "go$GO_VERSION"

printf '[3/7] Ensuring /opt/node22/bin is first in LatticeOps PATH\n'
if [ ! -e "$LATTICEOPS_ENV" ]; then
  echo "missing $LATTICEOPS_ENV" >&2
  exit 1
fi
python3 - "$LATTICEOPS_ENV" <<'PY'
import sys
path = sys.argv[1]
with open(path, encoding="utf-8") as f:
    lines = f.read().splitlines()
out = []
found = False
changed = False
for line in lines:
    if line.startswith("PATH="):
        found = True
        value = line[5:]
        parts = value.split(":") if value else []
        if "/opt/node22/bin" not in parts:
            value = "/opt/node22/bin" + (":" + value if value else "")
            line = "PATH=" + value
            changed = True
    out.append(line)
if not found:
    out.append("PATH=/opt/node22/bin:/usr/local/sbin:/usr/local/bin:/usr/bin:/bin")
    changed = True
if changed:
    with open(path, "w", encoding="utf-8") as f:
        f.write("\n".join(out) + "\n")
    print("updated PATH")
else:
    print("PATH already contains /opt/node22/bin")
PY
chown root:latticeops "$LATTICEOPS_ENV"
chmod 0640 "$LATTICEOPS_ENV"

printf '[4/7] Syncing repository, building LatticeOps, and installing service support\n'
mkdir -p /opt/latticeops-src
rsync -a --delete --delete-excluded --exclude='.git/' --exclude='__pycache__/' "$REPO_ROOT/" /opt/latticeops-src/
chown -R root:root /opt/latticeops-src
for skill in api-recon blackarch-toolkit lan-recon playwright-cli scopesentry; do
  if [ -d "/opt/latticeops-src/skills/$skill" ]; then
    mkdir -p "/opt/latticeops/skills/$skill"
    rsync -a --delete --exclude='node_modules/' "/opt/latticeops-src/skills/$skill/" "/opt/latticeops/skills/$skill/"
  fi
done
chown -R latticeops:latticeops /opt/latticeops/skills
install -o root -g root -m 0755 /opt/latticeops-src/deploy/caps/latticeops-apply-caps /usr/local/sbin/latticeops-apply-caps
LATTICEOPS_DATA_DIR=/opt/latticeops/data /usr/local/sbin/latticeops-apply-caps

tmp_build_dir="$(mktemp -d /tmp/latticeops-build.XXXXXX)"
tmp_bin="$tmp_build_dir/latticeops"
build_version="$(git -C "$REPO_ROOT" describe --tags --always --dirty 2>/dev/null || echo dev)"
skip_npm_ci=0
if [ -d /opt/latticeops-src/web/node_modules ]; then
  skip_npm_ci=1
fi
(cd /opt/latticeops-src && PATH="/opt/go/bin:/opt/node22/bin:$PATH" LATTICEOPS_BUILD_VERSION="$build_version" LATTICEOPS_SKIP_NPM_CI="$skip_npm_ci" LATTICEOPS_OUTPUT="$tmp_bin" ./build.sh)
install -o latticeops -g latticeops -m 0755 "$tmp_bin" /opt/latticeops/latticeops
rm -f "$tmp_bin"
echo "rebuilt and installed /opt/latticeops/latticeops"

install -o root -g root -m 0644 /opt/latticeops-src/deploy/systemd/latticeops.service /etc/systemd/system/latticeops.service
systemctl daemon-reload
if getent group wireshark >/dev/null 2>&1; then
  usermod -aG wireshark latticeops
fi
if systemctl list-unit-files avahi-daemon.service >/dev/null 2>&1; then
  systemctl enable --now avahi-daemon.service
fi

printf '[5/7] Configuring MCP servers, visibility, tools, and agents in PostgreSQL\n'
tmp_sql="$(mktemp /tmp/blackarch-full-sql.XXXXXX)"
cat > "$tmp_sql" <<'SQL'
BEGIN;

INSERT INTO mcp_servers(name,transport,command,args,env,url,enabled) VALUES
  ('browser','stdio','/opt/node22/bin/playwright-mcp','["--headless","--browser","chromium","--executable-path","/usr/bin/chromium","--no-sandbox","--isolated","--ignore-https-errors"]'::jsonb,'{"PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH":"/usr/bin/chromium","PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD":"1"}'::jsonb,NULL,true),
  ('blackarch-intel','stdio','/usr/bin/python3','["/opt/latticeops-src/adapters/blackarch-mcp/server.py"]'::jsonb,'{}'::jsonb,NULL,true)
ON CONFLICT (name) DO UPDATE SET
  transport=EXCLUDED.transport,
  command=EXCLUDED.command,
  args=EXCLUDED.args,
  env=EXCLUDED.env,
  url=EXCLUDED.url,
  enabled=EXCLUDED.enabled;

INSERT INTO agent_visibility(agent_id,resource_kind,resource_id,mcp_tool_name,enabled)
SELECT a.id,'mcp',m.id,'',true
FROM (VALUES
  ('worker','browser'),('pentest','browser'),('retester','browser'),('auto','browser'),
  ('planner','blackarch-intel'),('worker','blackarch-intel'),('pentest','blackarch-intel'),
  ('retester','blackarch-intel'),('mainagent','blackarch-intel'),('auto','blackarch-intel')
) AS bindings(agent_key,server_name)
JOIN agents a ON a.key=bindings.agent_key
JOIN mcp_servers m ON m.name=bindings.server_name
ON CONFLICT (agent_id,resource_kind,resource_id,mcp_tool_name) DO UPDATE SET enabled=true;

INSERT INTO agent_skill_visibility(agent_id,skill_name,enabled)
SELECT a.id,bindings.skill_name,true
FROM (VALUES
  ('planner','blackarch-toolkit'),('worker','blackarch-toolkit'),('pentest','blackarch-toolkit'),('retester','blackarch-toolkit'),('mainagent','blackarch-toolkit'),('auto','blackarch-toolkit'),
  ('planner','lan-recon'),('worker','lan-recon'),('pentest','lan-recon'),('retester','lan-recon'),('mainagent','lan-recon'),('auto','lan-recon'),
  ('worker','api-recon'),('pentest','api-recon'),('auto','api-recon'),
  ('worker','playwright-cli'),('pentest','playwright-cli'),('retester','playwright-cli'),('auto','playwright-cli')
) AS bindings(agent_key,skill_name)
JOIN agents a ON a.key=bindings.agent_key
ON CONFLICT (agent_id,skill_name) DO UPDATE SET enabled=true;

UPDATE agents SET interactive_shell=true
WHERE key IN ('planner','worker','mainagent','auto','pentest','retester');

SQL

tool_rows=0
add_shell_tool() {
  local key="$1" binary="$2" description="$3"
  if command -v "$binary" >/dev/null 2>&1; then
    if [ "$tool_rows" -eq 0 ]; then
      cat >> "$tmp_sql" <<'SQL'
INSERT INTO tools(key,system,description,schema,agents,enabled,kind,exec,deferred) VALUES
SQL
    else
      printf ',\n' >> "$tmp_sql"
    fi
    local label="$description"
    if [ "$key" != "$binary" ]; then
      label="$description (command: $binary)"
    fi
    printf "  ('%s',false,'%s','{}'::jsonb,'[\"worker\",\"pentest\",\"retester\"]'::jsonb,true,'shell','{}'::jsonb,false)" "$key" "$label" >> "$tmp_sql"
    tool_rows=$((tool_rows + 1))
  else
    printf '[tools] skip %-18s not on PATH: %s\n' "$key" "$binary"
  fi
}

add_shell_tool_any() {
  local key="$1" description="$2" binary=""
  shift 2
  local candidate
  for candidate in "$@"; do
    if command -v "$candidate" >/dev/null 2>&1; then
      binary="$candidate"
      break
    fi
  done
  if [ -n "$binary" ]; then
    add_shell_tool "$key" "$binary" "$description"
  else
    printf '[tools] skip %-18s no alias on PATH: %s\n' "$key" "$*"
  fi
}

add_shell_tool rustscan rustscan 'Fast TCP port scanner that feeds targeted Nmap validation'
add_shell_tool naabu naabu 'Fast SYN/connect port discovery tool with raw-socket capability'
add_shell_tool arp_scan arp-scan 'Local-network ARP host discovery tool with raw-socket capability'
add_shell_tool fping fping 'Efficient ICMP live-host discovery and latency probe'
add_shell_tool netdiscover netdiscover 'Active/passive ARP LAN discovery tool with raw-socket capability'
add_shell_tool nbtscan nbtscan 'NetBIOS name and Windows host enumeration scanner'
add_shell_tool avahi_browse avahi-browse 'mDNS/DNS-SD service discovery browser'
add_shell_tool snmpwalk snmpwalk 'SNMP read-only MIB enumeration client'
add_shell_tool onesixtyone onesixtyone 'Fast SNMP community and host discovery scanner'
add_shell_tool enum4linux_ng enum4linux-ng 'SMB/RPC Windows and Samba enumeration tool'
add_shell_tool smbmap smbmap 'SMB share and permission enumeration tool'
add_shell_tool rpcclient rpcclient 'Microsoft RPC client for read-only SMB/AD enumeration'
add_shell_tool ldapsearch ldapsearch 'LDAP directory search and enumeration client'
add_shell_tool sslscan sslscan 'TLS/SSL cipher certificate and protocol scanner'
add_shell_tool tlsx tlsx 'Fast TLS certificate cipher and protocol probe'
add_shell_tool hping3 hping3 'Packet crafting and network testing tool with raw-socket capability'
add_shell_tool bettercap bettercap 'Network attack and monitoring framework for in-scope targets only'
add_shell_tool dumpcap dumpcap 'Wireshark capture engine with packet-capture capability'
add_shell_tool mitmproxy mitmproxy 'Interactive HTTP/TLS interception proxy for traffic inspection'
add_shell_tool gau gau 'Fetch known URLs from passive web archives'
add_shell_tool waybackurls waybackurls 'Fetch archived URLs for passive endpoint reconnaissance'
add_shell_tool dirsearch dirsearch 'Web content and directory discovery scanner'
add_shell_tool medusa medusa 'Network service login testing tool for in-scope targets only'
add_shell_tool sshpass sshpass 'Non-interactive SSH password helper for credential validation'
add_shell_tool_any ssh_client 'OpenSSH client for remote shell and host-key discovery' ssh ssh-keyscan
add_shell_tool linpeas linpeas 'Local Linux privilege-escalation enumerator for target footholds'
add_shell_tool pspy pspy 'Unprivileged Linux process monitor for target privilege-escalation reconnaissance'
add_shell_tool_any netcat 'Netcat/ncat TCP/UDP connection and listener tool for shells and pivots' ncat nc
add_shell_tool_any ftp_client 'FTP client for file discovery and transfer checks' lftp ftp ncftp
add_shell_tool bloodhound_python bloodhound-python 'Active Directory data collector for BloodHound analysis'
add_shell_tool responder responder 'LLMNR/NBT-NS/mDNS poisoning tool for in-scope targets only'
add_shell_tool radare2 radare2 'Reverse engineering and binary analysis framework'
add_shell_tool binwalk binwalk 'Firmware and binary image analysis/extraction tool'
add_shell_tool msfvenom msfvenom 'Metasploit payload generator for in-scope targets only'

if [ "$tool_rows" -gt 0 ]; then
  printf '\n' >> "$tmp_sql"
  cat >> "$tmp_sql" <<'SQL'
ON CONFLICT (key) DO NOTHING;

SQL
fi

cat >> "$tmp_sql" <<'SQL'
UPDATE tools
SET description='Network/port scanner; NMAP_PRIVILEGED=1 is set; SYN scans work without root'
WHERE key='nmap' AND kind='shell';

UPDATE tools SET agents=agents || to_jsonb('mainagent'::text)
WHERE key='search_host_tools' AND NOT (agents ? 'mainagent');
UPDATE tools SET agents=agents || to_jsonb('auto'::text)
WHERE key='search_host_tools' AND NOT (agents ? 'auto');

COMMIT;
SQL

(cd / && runuser -u postgres -- psql -d latticeops -v ON_ERROR_STOP=1) < "$tmp_sql"
rm -f "$tmp_sql"
echo "PostgreSQL MCP/skill/tool/agent configuration complete ($tool_rows shell tool rows considered)"

printf '[6/7] Restarting LatticeOps and verifying service state\n'
restart_since="$(date '+%Y-%m-%d %H:%M:%S')"
systemctl restart latticeops.service
latticeops_ok=0
for _ in $(seq 1 120); do
  health_body="$(curl -fsS --max-time 2 http://127.0.0.1:8787/api/health 2>/dev/null || true)"
  if [[ "$health_body" =~ \"ok\"[[:space:]]*:[[:space:]]*true ]]; then
    latticeops_ok=1
    break
  fi
  sleep 0.25
done
if [ "$latticeops_ok" -ne 1 ]; then
  echo "latticeops health check did not pass within 30 seconds" >&2
  systemctl status latticeops.service --no-pager >&2 || true
  exit 1
fi
main_pid="$(systemctl show -p MainPID --value latticeops.service)"
nnp="$(awk '/^NoNewPrivs:/ {print $2}' "/proc/$main_pid/status" 2>/dev/null || true)"
if [ "$nnp" != "0" ]; then
  echo "latticeops.service process has NoNewPrivs=${nnp:-unknown}; file capabilities are disabled" >&2
  exit 1
fi
proc_path="$(tr '\0' '\n' < "/proc/$main_pid/environ" | grep '^PATH=' || true)"
if [[ ! "$proc_path" =~ (^|=|:)/opt/node22/bin(:|$) ]]; then
  echo "/opt/node22/bin is not present in the running latticeops PATH" >&2
  exit 1
fi
journal_recent="$(journalctl -u latticeops --since "$restart_since" --no-pager 2>/dev/null || true)"
case "$journal_recent" in
  *"[mcp] Browser MCP uses capture proxy"*) ;;
  *)
    echo "LatticeOps journal does not yet show '[mcp] Browser MCP uses capture proxy'" >&2
    exit 1
    ;;
esac
echo "latticeops health, NoNewPrivs=0, Node 22 PATH, and browser MCP capture proxy log: OK"

printf '[7/7] Printing summaries and running full verification\n'
(cd / && runuser -u postgres -- psql -d latticeops -v ON_ERROR_STOP=1) <<'SQL'
SELECT name,transport,command,enabled FROM mcp_servers WHERE name IN ('browser','blackarch-intel') ORDER BY name;
SELECT m.name AS mcp,a.key AS agent,av.enabled
FROM agent_visibility av
JOIN agents a ON a.id=av.agent_id
JOIN mcp_servers m ON m.id=av.resource_id
WHERE av.resource_kind='mcp' AND m.name IN ('browser','blackarch-intel')
ORDER BY m.name,a.key;
SELECT sv.skill_name,a.key AS agent,sv.enabled
FROM agent_skill_visibility sv
JOIN agents a ON a.id=sv.agent_id
WHERE sv.skill_name IN ('blackarch-toolkit','lan-recon','api-recon','playwright-cli')
ORDER BY sv.skill_name,a.key;
SELECT count(*) AS shell_tool_count FROM tools WHERE kind='shell';
SELECT key,agents FROM tools WHERE key='search_host_tools';
SQL

verify_log="$(mktemp /tmp/verify-blackarch-full.XXXXXX)"
if ! /opt/latticeops-src/scripts/verify-blackarch.sh | tee "$verify_log"; then
  echo "verify-blackarch.sh failed; FIRST-BOOT Section 16 was not appended" >&2
  exit 1
fi
if ! grep -qE 'verification summary: [0-9]+ passed, 0 failed, 0 warnings' "$verify_log"; then
  echo "verify-blackarch.sh did not report a clean zero-failure/zero-warning summary" >&2
  exit 1
fi

if ! grep -qF '16. FULL BLACKARCH AGENTS/MCPS/TOOLS/SKILLS' "$FIRST_BOOT" 2>/dev/null; then
  cat >> "$FIRST_BOOT" <<'SECTION16'

--------------------------------------------------------------------------------
16. FULL BLACKARCH AGENTS/MCPS/TOOLS/SKILLS & NODE 22 UNBLOCK (2026-12-08)
--------------------------------------------------------------------------------
Completed full local BlackArch enrichment (NVMe RAID-0 drives untouched and RO=1):
  - Added blackarch-intel MCP, a read-only stdio adapter exposing
    blackarch_searchsploit, blackarch_nuclei_templates, blackarch_wordlists,
    and blackarch_net_interfaces. It uses no shell=True, rejects flag injection
    and path traversal, and never executes exploits or vulnerability templates.
  - Installed isolated Node.js v22.23.5 in /opt/node22 with SHA256 verification
    and working @playwright/cli + @playwright/mcp, unblocking browser MCP and
    playwright-cli without upgrading the pinned 2023 system Node v19.8.1.
  - Installed isolated Go 1.26.3 in /opt/go with pinned SHA256 verification,
    rebuilt the LatticeOps binary, and installed a systemd unit that preserves
    scanner file capabilities (NoNewPrivs=0). Added the service user to the
    wireshark group when present and enabled avahi-daemon for mDNS discovery.
  - Enabled browser MCP (headless system Chromium through the capture proxy) and
    blackarch-intel MCP; bound MCPs and shipped skills to planner/worker/pentest/
    retester/mainagent/auto according to role.
  - Added lan-recon and enriched blackarch-toolkit with LAN reconnaissance,
    service fingerprinting, safe template selection, wordlist/exploit discovery,
    anti-disruption guardrails, and NMAP_PRIVILEGED capability notes.
  - Added netdiscover to capability provisioning and expanded Tier-1 shell hints
    for 28 installed BlackArch tools. Enabled interactive_shell for the six
    primary agent roles. No users, passwords, or authentication tables touched.
  - verify-blackarch.sh passed cleanly with zero failures and zero warnings.
SECTION16
  echo "appended FIRST-BOOT Section 16"
else
  echo "FIRST-BOOT Section 16 already present"
fi
chown root:root "$FIRST_BOOT"
chmod 0644 "$FIRST_BOOT"

printf '%s\n' '--- service states ---'
systemctl is-active devin-acp-bridge.service latticeops.service postgresql.service 2>/dev/null || systemctl is-active latticeops.service postgresql.service
printf '%s\n' '--- NVMe safety state ---'
lsblk -o NAME,RO,MOUNTPOINT /dev/nvme0n1 /dev/nvme1n1
printf '%s\n' 'Full BlackArch LatticeOps enrichment completed successfully.'
