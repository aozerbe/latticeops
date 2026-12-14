# Devin ACP OpenAI Loopback Bridge

This adapter exposes Devin's documented `devin acp` stdio protocol as a small
OpenAI Chat Completions-compatible loopback API for LatticeOps's Norma runtime.

## Architecture

```text
LatticeOps → OpenAI HTTP/SSE → devin-acp bridge → devin acp → Devin model
```

The bridge renders the OpenAI message transcript into a deterministic prompt,
keeps compatible Devin ACP sessions alive across turns, sends only newly arrived
turns when possible, and converts Devin output back into standard OpenAI JSON or
SSE. LatticeOps host tools are represented textually as `<sw_tool>` blocks (legacy
`<tool_call>` output is accepted during migration). The bridge filters partial
or repairable complete blocks out of streamed prose and returns structured
OpenAI `tool_calls` only after validating the declared tool name and JSON
arguments. Blocks whose payloads cannot be decoded or safely completed — and
blocks naming tools not declared in the request — are preserved as visible
assistant content and logged without payload contents, rather than silently
turning the turn into an empty response. This deployment deliberately hides
`swe-2-1-medium` from `/v1/models` and rejects chat completion requests for it
with `model_not_available`; LatticeOps's PostgreSQL routing exclusion is the
routing control, while the bridge filter prevents accidental use through this
loopback deployment.

## Security boundary

- The bridge never reads Devin credential files. It passes a minimal environment
  preserving `HOME` and `PATH` so the documented `devin` CLI can use its own
  existing `devin auth login` state; bridge secrets are not inherited by the
  child process.
- It writes an isolated minimal Devin config under `DEVIN_BRIDGE_STATE_DIR`
  (default `/tmp/devin-acp-bridge`) with imported-agent configs, subagents, and
  auto-update disabled. The config is mode `0600`; scratch directories are
  mode `0700`.
- Every ACP permission request is cancelled. Filesystem, terminal, and other
  server-to-client capability requests receive a JSON-RPC `-32601` denial.
- HTTP binds only to loopback. `/v1/*` requires a bearer token of at least 32
  non-whitespace characters. Browser-originated requests with an `Origin` header
  are rejected, and request bodies are capped at 16 MiB.
- `GET /health` is unauthenticated but exposes only service status and the count
  of currently live ACP child processes. Closed or exited warm-session entries
  do not count as active.
- Bridge failures are logged as bounded single-line JSON diagnostics containing
  the model, a hashed session fingerprint, error class/kind, active session
  count, and a short redacted ACP stderr tail. Bearer tokens, credentials,
  prompt contents, tool command text, and malformed tool payload contents are
  not logged. OpenAI error responses include the coarse failure kind so LatticeOps
  can distinguish handshake, process-exit, timeout, refusal/permission, and
  generic turn errors.

For `devin 3000.16.11`, the validated argv order is global flags first, then the
`acp` subcommand and its flags:

```text
devin --config <isolated-config> --respect-workspace-trust false \
  acp --process-model in-process --model <model-uid>
```

## Configuration

Required/optional environment variables:

| Variable | Default | Purpose |
| --- | --- | --- |
| `DEVIN_BRIDGE_TOKEN` | required | Bearer token; minimum 32 non-whitespace characters |
| `DEVIN_BRIDGE_BIND` | `127.0.0.1:4098` | Loopback host/port only (`127.0.0.1`, `::1`, or `localhost`) |
| `DEVIN_CLI_PATH` | `devin` on `PATH` / `~/.local/bin/devin` | Devin CLI executable |
| `DEVIN_BRIDGE_MAX_SESSIONS` | `6` | Maximum concurrent kept-alive ACP sessions |
| `DEVIN_BRIDGE_IDLE_TTL` | `600` | Idle session TTL in seconds |
| `DEVIN_BRIDGE_TIMEOUT_SECONDS` | `600` | Maximum ACP turn wait |
| `DEVIN_BRIDGE_PROMPT_TOKENS` | `180000` | Approximate transcript prompt budget |
| `DEVIN_BRIDGE_STATE_DIR` | `/tmp/devin-acp-bridge` | Isolated config/scratch state |

Session continuity is keyed by the `X-LatticeOps-Session` header and model UID.
Requests without that header use a random ephemeral key and close the session
after the turn. Sessions deliberately remain warm until `DEVIN_BRIDGE_IDLE_TTL`
so multi-turn agents do not pay process/authentication startup on every turn;
idle Devin processes after a paused or finished task are therefore expected for
up to the TTL. They are closed on service shutdown and reaped in the background.
The pool enforces `DEVIN_BRIDGE_MAX_SESSIONS` by evicting idle sessions first
and returning OpenAI-compatible HTTP 503 (`server_busy`) only when every slot is
actively locked.

## systemd

`deploy/systemd/devin-acp-bridge.service` is a template rendered by
`scripts/deploy-devin-bridge.sh --bridge-user <user>` to run the bridge from
`/opt/latticeops-src/adapters/devin-acp` with secrets supplied through
`/etc/devin-acp-bridge/bridge.env`. Installation and activation are deployment
steps, not part of repository unit testing.

## LatticeOps profile setup

After deployment, `scripts/configure-devin-profiles.sh` can upsert the Devin
OpenAI profiles and agent bindings in PostgreSQL. It reads the bridge token at
runtime, never prints it, supports `--dry-run`, and does not touch users,
passwords, or auth tables.

## Tests

The test suite uses a deterministic fake ACP executable and requires only the
Python standard library:

```bash
python3 -m unittest discover -s adapters/devin-acp -v
```
