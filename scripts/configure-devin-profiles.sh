#!/usr/bin/env bash
set -euo pipefail

DRY_RUN=0
BRIDGE_ENV=/etc/devin-acp-bridge/bridge.env
FAILOVER_ENV=/etc/devin-acp-bridge/bridge-failover.env
BRIDGE_URL=http://127.0.0.1:4098/v1
FAILOVER_URL=http://127.0.0.1:4099/v1

usage() {
  cat <<USAGE
Usage: $0 [--dry-run] [--bridge-env PATH] [--failover-env PATH] [--bridge-url URL] [--failover-url URL]

Configures the LatticeOps 2-account LLM profile matrix for the loopback Devin
ACP bridges:
  - heavy tier (swe-2-1-high) on both accounts, worker/pentest/planner bound to it
  - fast tier (swe-2-flash-high) on both accounts, goals/reporter/retester/auto/mainagent bound to it
  - per-account pacing, concurrency, and retry_connect_attempts=-1 so a rate-limited
    account fails over to the second account instead of retrying into the same wall
  - when the failover env file is absent, only the secondary (single-account) pair
    is configured.
USAGE
}

while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) DRY_RUN=1; shift ;;
    --bridge-env) BRIDGE_ENV="${2:?missing bridge env path}"; shift 2 ;;
    --failover-env) FAILOVER_ENV="${2:?missing failover env path}"; shift 2 ;;
    --bridge-url) BRIDGE_URL="${2:?missing bridge URL}"; shift 2 ;;
    --failover-url) FAILOVER_URL="${2:?missing failover URL}"; shift 2 ;;
    --help|-h) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

if [ "$(id -u)" -ne 0 ]; then
  echo "configure-devin-profiles.sh must run as root" >&2
  exit 1
fi

loopback_ok() {
  case "$1" in
    http://127.0.0.1:*/v1|http://localhost:*/v1|http://\[::1\]:*/v1) return 0 ;;
    *) return 1 ;;
  esac
}
loopback_ok "$BRIDGE_URL" || { echo "bridge URL must be a loopback /v1 URL" >&2; exit 2; }
loopback_ok "$FAILOVER_URL" || { echo "failover URL must be a loopback /v1 URL" >&2; exit 2; }

read_token() {
  local env_file="$1" key value
  [ -r "$env_file" ] || return 1
  while IFS='=' read -r key value; do
    if [ "$key" = "DEVIN_BRIDGE_TOKEN" ]; then
      value="${value%$'\r'}"
      if [[ "$value" == \"*\" && "$value" == *\" ]]; then
        value="${value:1:${#value}-2}"
      elif [[ "$value" == \'*\' && "$value" == *\' ]]; then
        value="${value:1:${#value}-2}"
      fi
      if [ ${#value} -ge 32 ] && [[ ! "$value" =~ [[:space:]] ]]; then
        printf '%s' "$value"
        return 0
      fi
      return 1
    fi
  done < "$env_file"
  return 1
}

TOKEN_PRIMARY=""
if TOKEN_PRIMARY="$(read_token "$BRIDGE_ENV")"; then
  :
else
  echo "DEVIN_BRIDGE_TOKEN in $BRIDGE_ENV is missing, unreadable, or weak" >&2
  exit 1
fi
HINT_PRIMARY="${TOKEN_PRIMARY:0:4}...${TOKEN_PRIMARY: -4}"

HAVE_FAILOVER=0
TOKEN_FAILOVER=""
HINT_FAILOVER=""
if [ -r "$FAILOVER_ENV" ] && TOKEN_FAILOVER="$(read_token "$FAILOVER_ENV")"; then
  HAVE_FAILOVER=1
  HINT_FAILOVER="${TOKEN_FAILOVER:0:4}...${TOKEN_FAILOVER: -4}"
else
  echo "note: failover env $FAILOVER_ENV unavailable — configuring single-account profiles only" >&2
fi

cat <<INFO
Devin 2-account profile configuration target:
  database: latticeops
  bridge URL (secondary):  $BRIDGE_URL  key $HINT_PRIMARY
  failover URL (primary):  $([ "$HAVE_FAILOVER" -eq 1 ] && echo "$FAILOVER_URL  key $HINT_FAILOVER" || echo "disabled")
  dry run: $DRY_RUN
INFO

if [ "$DRY_RUN" -eq 1 ]; then
  if [ "$HAVE_FAILOVER" -eq 1 ]; then
    echo "dry run: would upsert 4 LLM profiles (2 accounts x 2 tiers), bind 8 agents, exclude legacy rows, and update runtime settings"
  else
    echo "dry run: would upsert 2 LLM profiles (single account, 2 tiers), bind 8 agents, exclude legacy rows, and update runtime settings"
  fi
  exit 0
fi

TOKEN_PRIMARY_B64="$(printf '%s' "$TOKEN_PRIMARY" | base64 -w0)"
HINT_PRIMARY_B64="$(printf '%s' "$HINT_PRIMARY" | base64 -w0)"
BRIDGE_URL_B64="$(printf '%s' "$BRIDGE_URL" | base64 -w0)"
TOKEN_FAILOVER_B64="$(printf '%s' "$TOKEN_FAILOVER" | base64 -w0)"
HINT_FAILOVER_B64="$(printf '%s' "$HINT_FAILOVER" | base64 -w0)"
FAILOVER_URL_B64="$(printf '%s' "$FAILOVER_URL" | base64 -w0)"
HAVE_FAILOVER_SQL="$HAVE_FAILOVER"

{
  printf '\\set token_primary_b64 %s\n' "$TOKEN_PRIMARY_B64"
  printf '\\set hint_primary_b64 %s\n' "$HINT_PRIMARY_B64"
  printf '\\set bridge_url_b64 %s\n' "$BRIDGE_URL_B64"
  printf '\\set token_failover_b64 %s\n' "$TOKEN_FAILOVER_B64"
  printf '\\set hint_failover_b64 %s\n' "$HINT_FAILOVER_B64"
  printf '\\set failover_url_b64 %s\n' "$FAILOVER_URL_B64"
  printf '\\set have_failover %s\n' "$HAVE_FAILOVER_SQL"
  cat <<'SQL'
BEGIN;

-- The heavy-tier Secondary profile is the sole default; clear first so
-- uq_llm_one_default cannot conflict with the upserts below.
UPDATE llm_profiles SET is_default=false WHERE is_default;

-- Profile matrix: 2 tiers x up to 2 accounts. All rows:
--   - retry_connect_attempts=-1: the SDK must not retry a rate-limited account 3x
--     with backoff before llmpool can fail over to the second account.
--   - llm_max_concurrent=3: per-endpoint shared gate budget, leaving headroom
--     under DEVIN_BRIDGE_MAX_SESSIONS=6.
--   - pacing: heavy tier 1 rps / 30 rpm, fast tier 2 rps / 45 rpm — smoothing
--     bursts below the account usage-limit windows.
INSERT INTO llm_profiles(
  name,format,base_url,proxy,model,api_key,api_key_hint,
  rate_per_second,rate_per_minute,context_window_k,reasoning_effort,
  priority,pool_exclude,thinking_type,streaming,max_tokens,max_tokens_field,
  session_header_key,is_default,llm_max_concurrent,
  retry_connect_attempts,retry_empty_attempts
) VALUES
  ('Devin SWE-2.1 High (Secondary)','openai',convert_from(decode(:'bridge_url_b64','base64'),'UTF8'),NULL,'swe-2-1-high',convert_from(decode(:'token_primary_b64','base64'),'UTF8'),convert_from(decode(:'hint_primary_b64','base64'),'UTF8'),
   1,30,180,'',30,false,'',true,32768,'','X-LatticeOps-Session',true,3,-1,0),
  ('Devin SWE-2 Flash High (Secondary)','openai',convert_from(decode(:'bridge_url_b64','base64'),'UTF8'),NULL,'swe-2-flash-high',convert_from(decode(:'token_primary_b64','base64'),'UTF8'),convert_from(decode(:'hint_primary_b64','base64'),'UTF8'),
   2,45,180,'',15,false,'',true,16384,'','X-LatticeOps-Session',false,3,-1,0)
ON CONFLICT (name) DO UPDATE SET
  format=EXCLUDED.format,
  base_url=EXCLUDED.base_url,
  proxy=EXCLUDED.proxy,
  model=EXCLUDED.model,
  api_key=EXCLUDED.api_key,
  api_key_hint=EXCLUDED.api_key_hint,
  rate_per_second=EXCLUDED.rate_per_second,
  rate_per_minute=EXCLUDED.rate_per_minute,
  context_window_k=EXCLUDED.context_window_k,
  reasoning_effort=EXCLUDED.reasoning_effort,
  priority=EXCLUDED.priority,
  pool_exclude=EXCLUDED.pool_exclude,
  thinking_type=EXCLUDED.thinking_type,
  streaming=EXCLUDED.streaming,
  max_tokens=EXCLUDED.max_tokens,
  max_tokens_field=EXCLUDED.max_tokens_field,
  session_header_key=EXCLUDED.session_header_key,
  is_default=EXCLUDED.is_default,
  llm_max_concurrent=EXCLUDED.llm_max_concurrent,
  retry_connect_attempts=EXCLUDED.retry_connect_attempts,
  retry_empty_attempts=EXCLUDED.retry_empty_attempts;

-- Second-account rows, inserted/updated only when the failover bridge is configured.
INSERT INTO llm_profiles(
  name,format,base_url,proxy,model,api_key,api_key_hint,
  rate_per_second,rate_per_minute,context_window_k,reasoning_effort,
  priority,pool_exclude,thinking_type,streaming,max_tokens,max_tokens_field,
  session_header_key,is_default,llm_max_concurrent,
  retry_connect_attempts,retry_empty_attempts
)
SELECT
  x.name,'openai',convert_from(decode(:'failover_url_b64','base64'),'UTF8'),NULL,x.model,convert_from(decode(:'token_failover_b64','base64'),'UTF8'),convert_from(decode(:'hint_failover_b64','base64'),'UTF8'),
  x.rps,x.rpm,180,'',x.priority,false,'',true,x.max_tokens,'','X-LatticeOps-Session',false,3,-1,0
FROM (VALUES
  ('Devin SWE-2.1 High (Primary Failover)','swe-2-1-high',1,30,20,32768),
  ('Devin SWE-2 Flash High (Primary Failover)','swe-2-flash-high',2,45,10,16384)
) AS x(name,model,rps,rpm,priority,max_tokens)
WHERE :have_failover = 1
ON CONFLICT (name) DO UPDATE SET
  format=EXCLUDED.format,
  base_url=EXCLUDED.base_url,
  proxy=EXCLUDED.proxy,
  model=EXCLUDED.model,
  api_key=EXCLUDED.api_key,
  api_key_hint=EXCLUDED.api_key_hint,
  rate_per_second=EXCLUDED.rate_per_second,
  rate_per_minute=EXCLUDED.rate_per_minute,
  context_window_k=EXCLUDED.context_window_k,
  reasoning_effort=EXCLUDED.reasoning_effort,
  priority=EXCLUDED.priority,
  pool_exclude=EXCLUDED.pool_exclude,
  thinking_type=EXCLUDED.thinking_type,
  streaming=EXCLUDED.streaming,
  max_tokens=EXCLUDED.max_tokens,
  max_tokens_field=EXCLUDED.max_tokens_field,
  session_header_key=EXCLUDED.session_header_key,
  is_default=EXCLUDED.is_default,
  llm_max_concurrent=EXCLUDED.llm_max_concurrent,
  retry_connect_attempts=EXCLUDED.retry_connect_attempts,
  retry_empty_attempts=EXCLUDED.retry_empty_attempts;

-- When the failover bridge is NOT configured, keep any stale failover rows out of
-- the pool rather than deleting them (usage records keep joining by name).
UPDATE llm_profiles
SET pool_exclude=true, priority=0, is_default=false
WHERE :have_failover = 0
  AND name IN ('Devin SWE-2.1 High (Primary Failover)','Devin SWE-2 Flash High (Primary Failover)');

-- Agent bindings: high-stakes exploit verification/planning stays on the heavy
-- tier; mechanical orchestration/synthesis rides the fast tier. The chain head
-- is always the Secondary account; llmpool fails over to the Primary Failover
-- account with same-model affinity.
UPDATE agents a
SET llm_profile_id=p.id
FROM (
  VALUES
    ('planner','Devin SWE-2.1 High (Secondary)'),
    ('pentest','Devin SWE-2.1 High (Secondary)'),
    ('worker','Devin SWE-2.1 High (Secondary)'),
    ('mainagent','Devin SWE-2 Flash High (Secondary)'),
    ('goals','Devin SWE-2 Flash High (Secondary)'),
    ('reporter','Devin SWE-2 Flash High (Secondary)'),
    ('retester','Devin SWE-2 Flash High (Secondary)'),
    ('auto','Devin SWE-2 Flash High (Secondary)')
) AS bindings(agent_key,profile_name)
JOIN llm_profiles p ON p.name=bindings.profile_name
WHERE a.key=bindings.agent_key;

-- Legacy single-bridge rows (pre-2-account naming) stay in the table for
-- usage/audit joins but leave every routing path: no binding, no pool admission.
UPDATE agents a
SET llm_profile_id=NULL
FROM llm_profiles p
WHERE a.llm_profile_id=p.id
  AND p.name IN ('Devin SWE-2.1 High','Devin SWE-2 Flash High','Devin SWE-2.1 Medium');
UPDATE llm_profiles
SET pool_exclude=true, priority=0, is_default=false
WHERE name IN ('Devin SWE-2.1 High','Devin SWE-2 Flash High','Devin SWE-2.1 Medium');

INSERT INTO settings(key,value) VALUES
  ('workers','3'),
  ('task_concurrency_enabled','true'),
  ('task_concurrency_limit','2'),
  ('llm_max_concurrent','6'),
  ('llm_pool_enabled','true'),
  ('llm_pool_bind_fallback','true'),
  ('python_interpreter','/usr/bin/python3'),
  ('traffic_capture','true'),
  ('local_llm_only','false')
ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now();

COMMIT;
SQL
} | (cd / && runuser -u postgres -- psql -d latticeops -v ON_ERROR_STOP=1)

echo "Devin 2-account LLM profiles, 2-tier agent bindings, and runtime settings configured."
