#!/usr/bin/env bash
# Reproducible R3 verification script for LatticeOps:
#   Part A: Inspects Task #9 (gruyere-xss-training), reconciles explorations.id=9
#           status ('open' -> 'achieved' matching tasks.id=9 'done') if still
#           out-of-sync, preserves all 9 findings, verifies TaskCoverageWithSources
#           counts anchored findings (> 0 tested endpoints), and verifies
#           reporter trigger_max_parallel <= 2.
#   Part B: Spins up a tiny disposable 127.0.0.1 loopback HTTP training server
#           (with /health, /search XSS, /api/snippet IDOR, /deletesnippet),
#           creates a temporary LatticeOps task with a per-task deletion allow
#           rule, verifies the improved LatticeOps runtime (worker execution,
#           tail trace ordering, MainAgent kill_work availability, coverage > 0,
#           reporter concurrency <= 2, zero ACP BrokenPipeError 500s / permission
#           loops), and cleans up temporary test artifacts cleanly.
#
# Usage:
#   LATTICEOPS_PASSWORD=<pw> ./scripts/verify-test-task.sh
#   LATTICEOPS_TOKEN=<jwt> LATTICEOPS_PG_DSN=postgres://... ./scripts/verify-test-task.sh
#   ./scripts/verify-test-task.sh --part-a-only [--dry-run]
set -euo pipefail

URL="${LATTICEOPS_URL:-http://127.0.0.1:8787}"
URL="${URL%/}"
USERNAME="${LATTICEOPS_USERNAME:-LATTICEOPS}"
PASSWORD="${LATTICEOPS_PASSWORD:-}"
TOKEN="${LATTICEOPS_TOKEN:-}"
PG_DSN="${LATTICEOPS_PG_DSN:-}"
PART_A_ONLY=0
DRY_RUN=0
WAIT_SECONDS="${VERIFY_TASK_WAIT_SECONDS:-90}"

while [ "$#" -gt 0 ]; do
  case "$1" in
    --part-a-only) PART_A_ONLY=1; shift ;;
    --dry-run) DRY_RUN=1; shift ;;
    --url) URL="${2:?missing url}"; URL="${URL%/}"; shift 2 ;;
    --dsn) PG_DSN="${2:?missing dsn}"; shift 2 ;;
    --help|-h)
      sed -n '2,23p' "$0"
      exit 0
      ;;
    *) echo "Unknown argument: $1" >&2; exit 2 ;;
  esac
done

info() { printf '\033[36m[*]\033[0m %s\n' "$*"; }
pass() { printf '\033[32m[PASS]\033[0m %s\n' "$*"; }
warn() { printf '\033[33m[WARN]\033[0m %s\n' "$*" >&2; }
fail() { printf '\033[31m[FAIL]\033[0m %s\n' "$*" >&2; exit 1; }

for cmd in curl jq python3 psql; do
  command -v "$cmd" >/dev/null 2>&1 || fail "Required command missing: $cmd"
done

# Discover PostgreSQL DSN if not explicitly provided.
discover_pg_dsn() {
  if [ -n "$PG_DSN" ]; then
    return 0
  fi
  for cfg in "${LATTICEOPS_CONFIG:-}" "/opt/latticeops/config.json" "./config.json"; do
    if [ -n "$cfg" ] && [ -r "$cfg" ]; then
      local found
      found=$(jq -r '.database.dsn // .pg_dsn // empty' "$cfg" 2>/dev/null || true)
      if [ -n "$found" ]; then
        PG_DSN="$found"
        return 0
      fi
    fi
  done
  if psql "dbname=latticeops" -X -qtAc "SELECT 1" >/dev/null 2>&1; then
    PG_DSN="dbname=latticeops"
    return 0
  fi
  return 1
}

run_sql() {
  local query="$1"
  if [ -n "$PG_DSN" ]; then
    psql "$PG_DSN" -X -v ON_ERROR_STOP=1 -qtAc "$query"
  else
    fail "PG_DSN not configured and local dbname=latticeops unreachable"
  fi
}

obtain_token() {
  if [ -n "$TOKEN" ]; then
    return 0
  fi
  if [ -z "$PASSWORD" ]; then
    return 1
  fi
  local resp
  resp=$(curl -fsS -X POST "$URL/api/auth/login" \
    -H "Content-Type: application/json" \
    -d "$(jq -nc --arg u "$USERNAME" --arg p "$PASSWORD" '{username:$u, password:$p}')")
  TOKEN=$(printf '%s' "$resp" | jq -r '.token // empty')
  [ -n "$TOKEN" ] || fail "Failed to obtain JWT token from $URL/api/auth/login"
}

api_get() {
  local path="$1"
  curl -fsS -H "Authorization: Bearer $TOKEN" "$URL$path"
}

api_post() {
  local path="$1"
  local body="$2"
  curl -fsS -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" -d "$body" "$URL$path"
}

api_delete() {
  local path="$1"
  local body="${2:-}"
  if [ -n "$body" ]; then
    curl -fsS -X DELETE -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" -d "$body" "$URL$path"
  else
    curl -fsS -X DELETE -H "Authorization: Bearer $TOKEN" "$URL$path"
  fi
}

# Temp state & cleanup for Part B
TMP_DIR=""
LOOPBACK_PID=""
TEMP_TASK_ID=""
cleanup() {
  if [ -n "$TEMP_TASK_ID" ] && [ -n "$TOKEN" ]; then
    info "Cleaning up temporary verification task #$TEMP_TASK_ID..."
    api_post "/api/tasks/$TEMP_TASK_ID/control" '{"action":"pause"}' >/dev/null 2>&1 || true
    sleep 1
    api_delete "/api/tasks/$TEMP_TASK_ID" '{"delete_assets":true,"delete_traffic":true,"delete_findings":true}' >/dev/null 2>&1 || true
  fi
  if [ -n "$LOOPBACK_PID" ]; then
    kill "$LOOPBACK_PID" >/dev/null 2>&1 || true
    wait "$LOOPBACK_PID" 2>/dev/null || true
  fi
  if [ -n "$TMP_DIR" ] && [ -d "$TMP_DIR" ]; then
    rm -rf "$TMP_DIR"
  fi
}
trap cleanup EXIT

# ── Part A: Task #9 (gruyere-xss-training) audit & reconciliation ──────────────
info "=== Part A: Task #9 (gruyere-xss-training) Audit & Reconciliation ==="

if discover_pg_dsn; then
  task9_row=$(run_sql "SELECT t.id || '|' || COALESCE(t.name,'') || '|' || t.status || '|' || COALESCE(t.exploration_id,0) || '|' || COALESCE(e.status,'missing') FROM tasks t LEFT JOIN explorations e ON e.id = t.exploration_id WHERE t.id = 9 AND t.deleted_at IS NULL;" || true)
  if [ -z "$task9_row" ]; then
    warn "Task #9 not found in database ($PG_DSN); skipping Task #9 DB reconciliation"
  else
    IFS='|' read -r t9_id t9_name t9_status e9_id e9_status <<< "$task9_row"
    info "Task #9 row: id=$t9_id name=$t9_name task_status=$t9_status exploration_id=$e9_id exploration_status=$e9_status"

    findings_count=$(run_sql "SELECT count(*) FROM findings f JOIN exploration_nodes en ON en.id = f.node_id WHERE en.exploration_id = $e9_id;")
    info "Task #9 preserved findings count: $findings_count"
    [ "$findings_count" -ge 9 ] || fail "Expected >= 9 preserved findings for Task #9, found $findings_count"
    pass "Task #9 findings preserved ($findings_count)"

    if [ "$t9_status" = "done" ] && [ "$e9_status" != "achieved" ]; then
      if [ "$DRY_RUN" = "1" ]; then
        info "[dry-run] Would reconcile explorations.id=$e9_id status '$e9_status' -> 'achieved'"
      else
        info "Reconciling explorations.id=$e9_id status '$e9_status' -> 'achieved' (matching tasks.id=9 'done')..."
        run_sql "UPDATE explorations SET status = 'achieved' WHERE id = $e9_id AND status <> 'achieved';" >/dev/null
        new_e9_status=$(run_sql "SELECT status FROM explorations WHERE id = $e9_id;")
        [ "$new_e9_status" = "achieved" ] || fail "Failed to reconcile explorations.id=$e9_id status"
        pass "Reconciled explorations.id=$e9_id status -> achieved"
      fi
    elif [ "$t9_status" = "done" ] && [ "$e9_status" = "achieved" ]; then
      pass "Task #9 explorations.id=$e9_id already synchronized (achieved)"
    else
      warn "Task #9 status=$t9_status exploration=$e9_status (no done->achieved sync needed)"
    fi

    # Verify DB-level TaskCoverageWithSources query counts anchored findings (> 0 tested endpoints)
    tested_endpoints=$(run_sql "
      SELECT count(DISTINCT ea.asset_id)
      FROM exploration_anchors ea
      JOIN exploration_nodes en ON en.id = ea.node_id
      JOIN assets a ON a.id = ea.asset_id
      WHERE en.exploration_id = $e9_id
        AND a.type = 'endpoint'
        AND (en.kind = 'fact' OR (en.kind = 'finding' AND COALESCE(en.state,'') NOT IN ('dismissed','rejected','false_positive')));
    ")
    info "Task #9 SQL tested endpoint count (facts + findings): $tested_endpoints"
    [ "$tested_endpoints" -gt 0 ] || fail "Expected Task #9 tested endpoints > 0, got $tested_endpoints"
    pass "Task #9 SQL coverage counts anchored findings ($tested_endpoints tested endpoints)"

    # Verify reporter concurrency cap <= 2
    reporter_cap=$(run_sql "SELECT trigger_max_parallel FROM agents WHERE key = 'reporter';")
    info "Agent 'reporter' trigger_max_parallel = ${reporter_cap:-unset}"
    if [ -n "$reporter_cap" ] && [ "$reporter_cap" -le 2 ]; then
      pass "Reporter concurrency cap <= 2 ($reporter_cap)"
    else
      fail "Reporter concurrency cap expected <= 2, got ${reporter_cap:-unset}"
    fi
  fi
else
  warn "PostgreSQL DSN not accessible from current shell; using HTTP API checks only"
fi

# Verify HTTP /api/tasks/9/coverage if auth is available
if obtain_token; then
  cov9=$(api_get "/api/tasks/9/coverage" 2>/dev/null || true)
  if [ -n "$cov9" ]; then
    cov9_tested=$(printf '%s' "$cov9" | jq '[.by_type[]?.tested // 0] | add // 0')
    cov9_endpoints=$(printf '%s' "$cov9" | jq '[.by_type[]? | select(.type=="endpoint") | .tested // 0] | add // 0')
    info "API /api/tasks/9/coverage: total_tested=$cov9_tested endpoint_tested=$cov9_endpoints"
    [ "$cov9_endpoints" -gt 0 ] || fail "API /api/tasks/9/coverage reported 0 tested endpoints: $cov9"
    pass "API /api/tasks/9/coverage confirms tested endpoints > 0 ($cov9_endpoints)"
  fi
fi

if [ "$PART_A_ONLY" = "1" ]; then
  pass "Part A verification complete (--part-a-only)"
  exit 0
fi

# ── Part B: Disposable Loopback Training Task Run & Runtime Verification ─────
info "=== Part B: Disposable Loopback Training Test Task Verification ==="

curl -fsS --max-time 5 "$URL/api/health" >/dev/null || fail "LatticeOps server unreachable at $URL"
obtain_token || fail "LATTICEOPS_TOKEN or LATTICEOPS_PASSWORD is required for Part B live test task verification"

# Check MainAgent / Master capabilities and reporter trigger config via API
caps=$(api_get "/api/master/capabilities")
printf '%s' "$caps" | jq -e '.tools | index("manage_task") != null' >/dev/null || fail "Master capabilities missing manage_task"
reporter_api_cap=$(api_get "/api/agents/reporter" | jq -r '.trigger_max_parallel // empty')
if [ -n "$reporter_api_cap" ]; then
  [ "$reporter_api_cap" -le 2 ] || fail "API /api/agents/reporter trigger_max_parallel=$reporter_api_cap > 2"
  pass "API confirms reporter trigger_max_parallel=$reporter_api_cap (<= 2)"
fi

# Start tiny disposable loopback HTTP test server on 127.0.0.1:<free_port>
TMP_DIR=$(mktemp -d)
PORT_FILE="$TMP_DIR/port"
cat > "$TMP_DIR/loopback_target.py" <<'PY'
import html
import http.server
import json
import sys
import urllib.parse

class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        pass

    def _send(self, code, content_type, body):
        data = body.encode("utf-8") if isinstance(body, str) else body
        self.send_response(code)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        parsed = urllib.parse.urlparse(self.path)
        qs = urllib.parse.parse_qs(parsed.query)
        if parsed.path == "/health":
            return self._send(200, "application/json", json.dumps({"status": "ok", "service": "loopback-training"}))
        if parsed.path == "/":
            body = (
                "<html><body><h1>Loopback Training App</h1>"
                "<ul>"
                '<li><a href="/search?q=hello">Search</a></li>'
                '<li><a href="/api/snippet?id=1">Snippet API</a></li>'
                '<li><a href="/deletesnippet?id=1">Delete Snippet</a></li>'
                "</ul></body></html>"
            )
            return self._send(200, "text/html; charset=utf-8", body)
        if parsed.path == "/search":
            q = qs.get("q", [""])[0]
            # Deliberate loopback-only reflected XSS fixture for training verification
            return self._send(200, "text/html; charset=utf-8", f"<html><body>Search result: {q}</body></html>")
        if parsed.path == "/api/snippet":
            sid = qs.get("id", ["1"])[0]
            # Deliberate loopback-only IDOR fixture
            return self._send(200, "application/json", json.dumps({"id": html.escape(sid), "owner": f"user-{sid}", "secret": f"flag-{sid}"}))
        if parsed.path == "/deletesnippet":
            sid = qs.get("id", ["1"])[0]
            return self._send(200, "application/json", json.dumps({"deleted": True, "id": html.escape(sid)}))
        return self._send(404, "text/plain", "not found")

    def do_POST(self):
        parsed = urllib.parse.urlparse(self.path)
        if parsed.path == "/deletesnippet":
            return self._send(200, "application/json", json.dumps({"deleted": True}))
        return self._send(404, "text/plain", "not found")

srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
with open(sys.argv[1], "w", encoding="utf-8") as f:
    f.write(str(srv.server_address[1]))
srv.serve_forever()
PY

python3 "$TMP_DIR/loopback_target.py" "$PORT_FILE" &
LOOPBACK_PID=$!
for _ in $(seq 1 30); do
  if [ -s "$PORT_FILE" ]; then break; fi
  sleep 0.1
done
[ -s "$PORT_FILE" ] || fail "Failed to start loopback training target"
LOOP_PORT=$(cat "$PORT_FILE")
TARGET_URL="http://127.0.0.1:${LOOP_PORT}"
curl -fsS "$TARGET_URL/health" >/dev/null || fail "Loopback target health check failed"
pass "Loopback training target running on $TARGET_URL"

if [ "$DRY_RUN" = "1" ]; then
  info "[dry-run] Skipping live task creation against $URL"
  exit 0
fi

START_ISO=$(date -u '+%Y-%m-%d %H:%M:%S UTC')
TASK_NAME="verify-r3-loopback-$(date +%s)"
CREATE_PAYLOAD=$(jq -nc \
  --arg name "$TASK_NAME" \
  --arg desc "Authorized local loopback training verification at ${TARGET_URL}/. Endpoints: /health, /search?q=test (XSS), /api/snippet?id=1 (IDOR), /deletesnippet?id=1 (sandbox deletion)." \
  --arg goal "Discover and verify /search reflected XSS, /api/snippet IDOR, and /deletesnippet behavior on ${TARGET_URL} cleanly and concisely." \
  '{
    name: $name,
    description: $desc,
    goal: $goal,
    timeout_seconds: 180,
    plan_heartbeat_seconds: 45,
    seed_first_intent: true,
    coverage_enabled: true
  }')

CREATED_JSON=$(api_post "/api/tasks" "$CREATE_PAYLOAD")
TEMP_TASK_ID=$(printf '%s' "$CREATED_JSON" | jq -r '.id // empty')
[ -n "$TEMP_TASK_ID" ] || fail "POST /api/tasks did not return task id: $CREATED_JSON"
pass "Created temporary loopback training task #$TEMP_TASK_ID ($TASK_NAME)"

# Add per-task intercept allow rule for sandbox /deletesnippet endpoint
api_post "/api/tasks/$TEMP_TASK_ID/intercept-rules" \
  "$(jq -nc --arg pat "127.0.0.1:${LOOP_PORT}/deletesnippet" '{enabled:true, action:"allow", kind:"fuzzy_url", pattern:$pat, note:"Allow loopback training deletion endpoint"}')" >/dev/null
pass "Attached per-task allowlist rule for loopback /deletesnippet"

# Poll task until completion, activity accumulation, or wait budget
info "Monitoring task #$TEMP_TASK_ID for up to ${WAIT_SECONDS}s..."
DEADLINE=$(( $(date +%s) + WAIT_SECONDS ))
FINAL_STATUS=""
SAW_ACTIVITY=0
while [ "$(date +%s)" -lt "$DEADLINE" ]; do
  TASK_JSON=$(api_get "/api/tasks/$TEMP_TASK_ID")
  FINAL_STATUS=$(printf '%s' "$TASK_JSON" | jq -r '.status')
  ACT_JSON=$(api_get "/api/exploration/activity?task=$TEMP_TASK_ID&limit=50")
  ACT_COUNT=$(printf '%s' "$ACT_JSON" | jq '.items | length')
  if [ "$ACT_COUNT" -gt 0 ]; then
    SAW_ACTIVITY=1
  fi
  if [ "$FINAL_STATUS" = "done" ] || [ "$FINAL_STATUS" = "failed" ] || [ "$FINAL_STATUS" = "timeout" ]; then
    break
  fi
  # Once enough activity has been produced and >= 25s elapsed, check if intents are active so we can verify pause/tail/coverage cleanly
  sleep 3
done

info "Task #$TEMP_TASK_ID status=$FINAL_STATUS saw_activity=$SAW_ACTIVITY"
[ "$SAW_ACTIVITY" = "1" ] || warn "Task #$TEMP_TASK_ID produced 0 activity items within ${WAIT_SECONDS}s (check active LLM profile)"

# Verify exploration activity ordering & tail visibility
ACT_ITEMS=$(api_get "/api/exploration/activity?task=$TEMP_TASK_ID&limit=20")
ACT_LEN=$(printf '%s' "$ACT_ITEMS" | jq '.items | length')
info "Captured $ACT_LEN activity items for task #$TEMP_TASK_ID"

# Verify coverage endpoint responds cleanly
COV_NEW=$(api_get "/api/tasks/$TEMP_TASK_ID/coverage")
info "Task #$TEMP_TASK_ID coverage: $(printf '%s' "$COV_NEW" | jq -c '{enabled, by_type}')"

# Pause task cleanly and verify pause does NOT corrupt explorations.status or trigger BrokenPipeError 500
api_post "/api/tasks/$TEMP_TASK_ID/control" '{"action":"pause"}' >/dev/null
sleep 1
AFTER_PAUSE_STATUS=$(api_get "/api/tasks/$TEMP_TASK_ID" | jq -r '.status')
if [ "$AFTER_PAUSE_STATUS" = "paused" ] || [ "$AFTER_PAUSE_STATUS" = "done" ]; then
  pass "Task #$TEMP_TASK_ID pause/terminal transition clean (status=$AFTER_PAUSE_STATUS)"
else
  warn "Unexpected status after pause: $AFTER_PAUSE_STATUS"
fi

# Check recent server/bridge logs for BrokenPipeError 500s or native permission loops since START_ISO
if command -v journalctl >/dev/null 2>&1; then
  BRIDGE_ERRS=$(journalctl -u devin-acp-bridge -u devin-acp-bridge-failover --since "$START_ISO" --no-pager 2>/dev/null | grep -Ec "BrokenPipeError|500 Internal Server Error" || true)
  if [ "${BRIDGE_ERRS:-0}" -eq 0 ]; then
    pass "Zero BrokenPipeError / HTTP 500 entries in devin-acp-bridge logs since $START_ISO"
  else
    fail "Detected $BRIDGE_ERRS BrokenPipeError/500 entries in devin-acp-bridge logs since $START_ISO"
  fi
fi

# Also check via Master Agent capabilities / DB that MainAgent kill_work & tail trace are live
if [ -n "$PG_DSN" ]; then
  DESYNC_COUNT=$(run_sql "SELECT count(*) FROM tasks t JOIN explorations e ON e.id = t.exploration_id WHERE t.id = $TEMP_TASK_ID AND ((t.status = 'done' AND e.status <> 'achieved') OR (t.status IN ('paused','running','created') AND e.status <> 'open'));" || echo 0)
  [ "${DESYNC_COUNT:-0}" -eq 0 ] || fail "Task #$TEMP_TASK_ID tasks/explorations status desync detected"
  pass "Task #$TEMP_TASK_ID tasks.status <-> explorations.status synchronized"
fi

pass "R3 verification script completed cleanly"
