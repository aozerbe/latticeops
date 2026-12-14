#!/usr/bin/env bash
set -euo pipefail

DRY_RUN=0
BRIDGE_USER="${DEVIN_BRIDGE_USER:-${SUDO_USER:-}}"
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) DRY_RUN=1; shift ;;
    --bridge-user) BRIDGE_USER="${2:?missing bridge user}"; shift 2 ;;
    --help|-h)
      echo "Usage: $0 [--dry-run] [--bridge-user USER]"
      echo "Deploys and verifies the LatticeOps Devin ACP bridge on this host."
      exit 0
      ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" >/dev/null 2>&1 && pwd -P)"
REPO_ROOT="$(cd -- "$SCRIPT_DIR/.." >/dev/null 2>&1 && pwd -P)"
BRIDGE_DIR=/etc/devin-acp-bridge
BRIDGE_ENV="$BRIDGE_DIR/bridge.env"
BRIDGE_UNIT=/etc/systemd/system/devin-acp-bridge.service
LATTICEOPS_ENV=/etc/latticeops/latticeops.env

if [ "$DRY_RUN" -eq 1 ]; then
  cat <<INFO
dry run: would deploy Devin ACP bridge from $REPO_ROOT (bridge user: ${BRIDGE_USER:-<SUDO_USER>})
  1. rsync repository to /opt/latticeops-src, rebuild/install the embedded LatticeOps binary, and sync bundled skills/support files
  2. create/preserve $BRIDGE_ENV without printing or rotating an existing token
  3. render and enable devin-acp-bridge.service on 127.0.0.1:4098 for the configured non-root user
  4. ensure NMAP_PRIVILEGED=1 in $LATTICEOPS_ENV
  5. configure Devin LLM profiles, agent bindings, and runtime settings in PostgreSQL
  6. restart latticeops.service and verify process environment and HTTP health
  7. print read-only PostgreSQL summaries and run verify-blackarch.sh
INFO
  exit 0
fi

if [ "$(id -u)" -ne 0 ]; then
  echo "deploy-devin-bridge.sh must run as root (for example: sudo $0)" >&2
  exit 1
fi
if [ -z "$BRIDGE_USER" ] || [ "$BRIDGE_USER" = "root" ]; then
  echo "non-root --bridge-user (or SUDO_USER / DEVIN_BRIDGE_USER) is required for devin-acp-bridge" >&2
  exit 1
fi
BRIDGE_GROUP="$(id -gn "$BRIDGE_USER" 2>/dev/null)" || { echo "unknown bridge user: $BRIDGE_USER" >&2; exit 1; }
BRIDGE_HOME="$(getent passwd "$BRIDGE_USER" | cut -d: -f6)"
[ -n "$BRIDGE_HOME" ] || { echo "could not resolve home directory for $BRIDGE_USER" >&2; exit 1; }

for cmd in rsync openssl systemctl curl runuser psql; do
  command -v "$cmd" >/dev/null 2>&1 || { echo "required command missing: $cmd" >&2; exit 1; }
done

printf '[1/8] Syncing repository, rebuilding LatticeOps, and installing runtime support\n'
mkdir -p /opt/latticeops-src
rsync -a --delete --delete-excluded --exclude='.git/' --exclude='__pycache__/' --exclude='web/.next/' "$REPO_ROOT/" /opt/latticeops-src/
chown -R root:root /opt/latticeops-src

# The bridge-only deployment must also refresh the embedded Go/web binary and
# runtime support. Restarting the service otherwise only reuses the previously
# installed binary, which leaves the health version and backend fixes stale.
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
build_version="$(git -c safe.directory="$REPO_ROOT" -C "$REPO_ROOT" describe --tags --always --dirty 2>/dev/null || echo dev)"
build_version="${build_version#v}"
skip_npm_ci=0
if [ -d /opt/latticeops-src/web/node_modules ]; then
  skip_npm_ci=1
fi
(cd /opt/latticeops-src && PATH="/opt/go/bin:/opt/node22/bin:$PATH" LATTICEOPS_BUILD_VERSION="$build_version" LATTICEOPS_SKIP_NPM_CI="$skip_npm_ci" LATTICEOPS_OUTPUT="$tmp_bin" ./build.sh)
install -o latticeops -g latticeops -m 0755 "$tmp_bin" /opt/latticeops/latticeops
install -o latticeops -g latticeops -m 0755 /opt/latticeops-src/start.sh /opt/latticeops/start.sh
install -o root -g root -m 0644 /opt/latticeops-src/deploy/systemd/latticeops.service /etc/systemd/system/latticeops.service
rm -f "$tmp_bin"
rmdir "$tmp_build_dir"
echo "rebuilt and installed /opt/latticeops/latticeops ($build_version)"

printf '[2/8] Ensuring bridge environment\n'
install -d -o root -g "$BRIDGE_GROUP" -m 0750 "$BRIDGE_DIR"
if [ ! -e "$BRIDGE_ENV" ]; then
  TOKEN="$(openssl rand -hex 32)"
  DEVIN_CLI_RESOLVED="$(command -v devin 2>/dev/null || echo "$BRIDGE_HOME/.local/bin/devin")"
  umask 077
  cat > "$BRIDGE_ENV" <<ENVEOF
DEVIN_BRIDGE_TOKEN=$TOKEN
DEVIN_BRIDGE_BIND=127.0.0.1:4098
DEVIN_CLI_PATH=$DEVIN_CLI_RESOLVED
DEVIN_BRIDGE_MAX_SESSIONS=6
DEVIN_BRIDGE_IDLE_TTL=600
DEVIN_BRIDGE_TIMEOUT_SECONDS=600
DEVIN_BRIDGE_PROMPT_TOKENS=180000
DEVIN_BRIDGE_STATE_DIR=/tmp/devin-acp-bridge
ENVEOF
  unset TOKEN
  echo "created $BRIDGE_ENV with a new random token (not printed)"
else
  echo "preserved existing $BRIDGE_ENV"
fi
chown "$BRIDGE_USER:$BRIDGE_GROUP" "$BRIDGE_ENV"
chmod 0600 "$BRIDGE_ENV"

printf '[3/8] Installing and starting devin-acp-bridge.service\n'
sed -e "s#__BRIDGE_USER__#${BRIDGE_USER}#g" -e "s#__BRIDGE_GROUP__#${BRIDGE_GROUP}#g" \
  /opt/latticeops-src/deploy/systemd/devin-acp-bridge.service > "$BRIDGE_UNIT"
chmod 0644 "$BRIDGE_UNIT"
systemctl daemon-reload
systemctl enable --now devin-acp-bridge.service
systemctl restart devin-acp-bridge.service
# The failover bridge shares the same server.py source; when its unit is
# installed, restart it too so both accounts pick up bridge fixes together.
FAILOVER_UNIT=/etc/systemd/system/devin-acp-bridge-failover.service
if [ -f "$FAILOVER_UNIT" ] && [ -e "$BRIDGE_DIR/bridge-failover.env" ]; then
  systemctl enable --now devin-acp-bridge-failover.service
  systemctl restart devin-acp-bridge-failover.service
  failover_ok=0
  for _ in $(seq 1 60); do
    if curl -fsS --max-time 2 http://127.0.0.1:4099/health >/dev/null 2>&1; then
      failover_ok=1
      break
    fi
    sleep 0.25
  done
  if [ "$failover_ok" -ne 1 ]; then
    echo "devin-acp-bridge-failover health check did not pass within 15 seconds" >&2
    systemctl status devin-acp-bridge-failover.service --no-pager >&2 || true
    exit 1
  fi
  echo "devin-acp-bridge-failover health: OK"
fi
bridge_ok=0
for _ in $(seq 1 60); do
  if curl -fsS --max-time 2 http://127.0.0.1:4098/health >/dev/null 2>&1; then
    bridge_ok=1
    break
  fi
  sleep 0.25
done
if [ "$bridge_ok" -ne 1 ]; then
  echo "devin-acp-bridge health check did not pass within 15 seconds" >&2
  systemctl status devin-acp-bridge.service --no-pager >&2 || true
  exit 1
fi
echo "devin-acp-bridge health: OK"
python3 - <<'PYCHECK'
import json
import urllib.error
import urllib.request

base = "http://127.0.0.1:4098"
token = ""
with open("/etc/devin-acp-bridge/bridge.env", "r", encoding="utf-8") as f:
    for line in f:
        if line.startswith("DEVIN_BRIDGE_TOKEN="):
            token = line.split("=", 1)[1].strip().strip('"').strip("'")
            break
if len(token) < 32:
    raise SystemExit("bridge token is missing or weak")

def request(path, method="GET", payload=None, auth=True):
    data = None if payload is None else json.dumps(payload).encode()
    req = urllib.request.Request(base + path, data=data, method=method)
    if auth:
        req.add_header("Authorization", "Bearer " + token)
    if data is not None:
        req.add_header("Content-Type", "application/json")
    try:
        with urllib.request.urlopen(req, timeout=10) as resp:
            return resp.status, json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as e:
        body = e.read()
        try:
            parsed = json.loads(body or b"{}")
        except Exception:
            parsed = {}
        return e.code, parsed

status, _ = request("/v1/models", auth=False)
if status != 401:
    raise SystemExit(f"unauthenticated /v1/models returned {status}, want 401")
status, catalog = request("/v1/models")
if status != 200:
    raise SystemExit(f"authenticated /v1/models returned {status}, want 200")
models = {row.get("id") for row in catalog.get("data", [])}
if not {"swe-2-1-high", "swe-2-flash-high"}.issubset(models):
    raise SystemExit(f"authenticated catalog missing High/Flash models: {sorted(models)}")
if "swe-2-1-medium" in models:
    raise SystemExit("legacy swe-2-1-medium is still visible in the authenticated catalog")
status, _ = request("/v1/chat/completions", "POST", {"model": "swe-2-1-medium", "messages": [{"role": "user", "content": "ping"}]})
if status != 404:
    raise SystemExit(f"hidden Medium chat request returned {status}, want 404")
print("devin-acp-bridge auth/catalog/hidden-model policy: OK")
PYCHECK

printf '[4/8] Ensuring NMAP_PRIVILEGED=1 for LatticeOps\n'
if [ ! -e "$LATTICEOPS_ENV" ]; then
  echo "missing $LATTICEOPS_ENV" >&2
  exit 1
fi
if ! grep -Eq '^[[:space:]]*NMAP_PRIVILEGED=' "$LATTICEOPS_ENV"; then
  tail -c1 "$LATTICEOPS_ENV" 2>/dev/null | read -r _ || echo >> "$LATTICEOPS_ENV"
  printf '%s\n' 'NMAP_PRIVILEGED=1' >> "$LATTICEOPS_ENV"
  echo "added NMAP_PRIVILEGED=1"
else
  echo "NMAP_PRIVILEGED already configured"
fi
chown root:latticeops "$LATTICEOPS_ENV"
chmod 0640 "$LATTICEOPS_ENV"

printf '[5/8] Configuring Devin LLM profiles, agent bindings, and runtime settings\n'
/opt/latticeops-src/scripts/configure-devin-profiles.sh --bridge-env "$BRIDGE_ENV" --bridge-url http://127.0.0.1:4098/v1

printf '[6/8] Restarting LatticeOps and verifying runtime environment\n'
systemctl restart latticeops.service
latticeops_ok=0
for _ in $(seq 1 120); do
  if curl -fsS --max-time 2 http://127.0.0.1:8787/api/health 2>/dev/null | grep -q '"ok"[[:space:]]*:[[:space:]]*true'; then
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
if [ -z "$main_pid" ] || [ "$main_pid" = "0" ]; then
  echo "latticeops.service has no main PID" >&2
  exit 1
fi
if ! tr '\0' '\n' < "/proc/$main_pid/environ" | grep -qx 'NMAP_PRIVILEGED=1'; then
  echo "NMAP_PRIVILEGED=1 is not present in the running latticeops process environment" >&2
  exit 1
fi
health_json="$(curl -fsS --max-time 2 http://127.0.0.1:8787/api/health 2>/dev/null || true)"
if ! printf '%s' "$health_json" | grep -q "\"version\":\"${build_version}\""; then
  echo "latticeops health version does not match the newly built version $build_version: $health_json" >&2
  exit 1
fi
echo "latticeops health, version $build_version, and NMAP_PRIVILEGED process environment: OK"

printf '[7/8] PostgreSQL read-only deployment summary\n'
(cd / && runuser -u postgres -- psql -d latticeops -v ON_ERROR_STOP=1) <<'SQL'
SELECT id,name,format,base_url,model,is_default,pool_exclude,priority,context_window_k,max_tokens,llm_max_concurrent,session_header_key
FROM llm_profiles
ORDER BY priority DESC;

SELECT a.key, p.name, p.model
FROM agents a
LEFT JOIN llm_profiles p ON p.id=a.llm_profile_id
ORDER BY a.key;

SELECT key,value
FROM settings
WHERE key IN ('workers','task_concurrency_enabled','task_concurrency_limit','llm_max_concurrent','llm_pool_enabled','llm_pool_bind_fallback','python_interpreter','traffic_capture','local_llm_only')
ORDER BY key;
SQL

printf '[8/8] Running full BlackArch/LatticeOps verification\n'
verify_log="$(mktemp /tmp/verify-blackarch-deploy.XXXXXX)"
trap 'rm -f "$verify_log"' EXIT
if ! /opt/latticeops-src/scripts/verify-blackarch.sh | tee "$verify_log"; then
  echo "verify-blackarch.sh failed" >&2
  exit 1
fi
if ! grep -qE 'verification summary: [0-9]+ passed, 0 failed, 0 warnings' "$verify_log"; then
  echo "verify-blackarch.sh did not report a clean zero-failure/zero-warning summary" >&2
  exit 1
fi

printf '%s\n' '--- service states ---'
systemctl is-active devin-acp-bridge.service latticeops.service postgresql.service
printf '%s\n' 'Devin ACP bridge deployment completed successfully.'
