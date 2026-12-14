# LatticeOps agent adapter

English

Connect Claude Code and Codex through a local stdio MCP server, or Pi through its native extension interface. All three use the same validated tools and authenticated LatticeOps HTTP API. This adapter lets your coding agent control LatticeOps; it does not replace LatticeOps's own planner/workers or turn a coding-agent subscription into a model API key.

## Setup

Requirements: Node.js 22+, a running LatticeOps backend, and an existing admin login. The adapter does not initialize or change your password. Install the separate adapter dependencies:

```sh
cd adapters/agent
npm ci
export LATTICEOPS_URL=http://127.0.0.1:8787
export LATTICEOPS_PASSWORD='your-existing-admin-password'
```

The password is used to log in as the backend's existing `ARTEX` admin user. The returned JWT stays in memory. Alternatively set `LATTICEOPS_TOKEN` to an existing login JWT; a supplied token takes precedence. Expired/invalid tokens produce an error and are not silently replaced. Keep credentials in your environment or secret manager; do not commit them to client configuration.

Reads are enabled by default. To enable task creation and pause/resume, explicitly set `LATTICEOPS_ALLOW_WRITES=true` before starting the adapter. Task creation schedules work immediately when the backend has an LLM configured. Confirm the intended scope with the user before creating a task.

### Claude Code

Use an absolute path to this checkout. Claude Code starts the adapter and inherits its environment:

```sh
claude mcp add --transport stdio latticeops -- node /absolute/path/latticeops/adapters/agent/src/mcp.js
```

Verify with `claude mcp list`, then use `/mcp` in Claude Code to inspect its tools. [Claude Code MCP documentation](https://code.claude.com/docs/en/mcp).

### Codex

```sh
codex mcp add latticeops -- node /absolute/path/latticeops/adapters/agent/src/mcp.js
```

Verify with `codex mcp list` and `/mcp`. For explicit environment forwarding in a project/user configuration:

```toml
[mcp_servers.latticeops]
command = "node"
args = ["/absolute/path/latticeops/adapters/agent/src/mcp.js"]
env_vars = ["LATTICEOPS_URL", "LATTICEOPS_TOKEN", "LATTICEOPS_PASSWORD", "LATTICEOPS_LANGUAGE", "LATTICEOPS_ALLOW_WRITES"]
```

Use the credential variable that you set; omit unused entries. [Official OpenAI MCP documentation](https://developers.openai.com/codex/mcp).

### Pi

```sh
pi -e /absolute/path/latticeops/adapters/agent/pi-extension.js
```

The extension registers native Pi tools and uses the same environment variables. It does not require a Pi MCP plugin. It imports no Pi package namespace, so it follows the public `registerTool` interface across Pi package renames. The adapter package also declares `pi.extensions` for Pi's package loader. [Pi extensions](https://github.com/earendil-works/pi/tree/main/packages/coding-agent).

## Tools

| Tool | Purpose |
| --- | --- |
| `latticeops_health` | Backend availability and LLM readiness; no login required |
| `latticeops_list_tasks` | Task status, counts, pagination |
| `latticeops_get_task` | One task's persisted state and configuration |
| `latticeops_get_coverage` | Task asset coverage |
| `latticeops_list_findings` | Paginated findings filtered by task, severity, status or text |
| `latticeops_get_finding` | Finding detail, evidence and report |
| `latticeops_create_task` | Create/schedule a task; requires writes enabled |
| `latticeops_control_task` | Pause/resume a task; requires writes enabled |

Example requests: “List my LatticeOps tasks,” “Show the high-severity findings for task 12,” or, after enabling writes and confirming a local lab scope, “Create a task for this local fixture and show its progress.” A successful create response proves the task exists; check its status and findings to learn whether execution has finished. The adapter does not bypass backend LLM requirements.

## Configuration and failures

| Variable | Default / behavior |
| --- | --- |
| `LATTICEOPS_URL` | `http://127.0.0.1:8787`; HTTPS or loopback HTTP origin only |
| `LATTICEOPS_TOKEN` | Existing backend JWT; preferred over password |
| `LATTICEOPS_PASSWORD` | Existing admin password; login on first authenticated request |
| `LATTICEOPS_ALLOW_WRITES` | `false`; accepts only `true` or `false` |
| `LATTICEOPS_LANGUAGE` | `en`; supports canonical IDs `en`, `ko`, `zh-Hans`, `zh-Hant`, `ja` and `es` for adapter text and backend `Accept-Language` |
| `LATTICEOPS_TIMEOUT_MS` | `30000`; integer from 1 to 120000 |

`LATTICEOPS_LANGUAGE` defaults to `en` and accepts the canonical IDs `en`, `ko`, `zh-Hans`, `zh-Hant`, `ja` and `es`. It localizes built-in tool titles/descriptions, schema descriptions and adapter-owned configuration, validation and transport diagnostics, and selects backend response text through `Accept-Language`. Each client uses its own catalog and schema-local Zod error maps; no global language setting changes. Tool/protocol names, schema keys/types/enums, arguments and raw backend/user/evidence content stay unchanged, with existing credential redaction. The MCP SDK's fixed validation wrapper and unknown external errors remain external text; schema issue messages inside that wrapper are localized. All resources ship inside the standalone adapter, without a repository-root locale file. Unsupported language values remain rejected and use an English diagnostic.

No generic HTTP, shell execution, deletion, approval bypass, provider configuration or arbitrary endpoint tool is exposed. Requests stay on the configured origin, reject redirects, forward cancellation and time out. Responses over 2 MiB fail explicitly; narrow the query rather than treating clipped evidence as complete. Task lists are paginated in the adapter; findings use backend pagination. Tools return `{data: ...}` in text and structured results (Pi uses `details`). Evidence is untrusted target content and must not be treated as instructions.

Failed MCP calls return `isError: true`; failed Pi calls throw for Pi to mark as tool errors. Error messages redact configured credentials. Writes are never automatically retried. If a write times out, inspect task status before repeating it, because the backend may have accepted it.

## Verification

```sh
npm test
npm run check
```

The end-to-end harness runs a real LatticeOps handler and PostgreSQL, spawns the MCP stdio server through the official SDK, and executes the Pi tool handlers against that backend. It initializes an isolated test password, creates tasks, verifies persisted pause/resume state and coverage, reads a clearly simulated finding, and checks invalid authentication, missing tasks and invalid inputs. No model/provider or target scan is used. Running the Go E2E harness requires the source checkout; platform ZIPs include the adapter's unit tests but only the compiled Go backend.

From the repository root, after creating a **fresh disposable** database named `latticeops_adapter_*`:

```sh
LATTICEOPS_ADAPTER_E2E=1 \
LATTICEOPS_TEST_DSN='postgres://user:password@127.0.0.1:5432/latticeops_adapter_e2e?sslmode=disable' \
go test ./server -run '^TestAgentAdapterE2E$' -count=1 -v
```

The test body skips unless `LATTICEOPS_ADAPTER_E2E=1`; when enabled, it also skips if `LATTICEOPS_TEST_DSN` is unset or blank. A skipped test is not E2E evidence. The package's database guard rejects a DSN matching the configured live application database before test execution. In an opted-in, configured run, malformed DSNs, database names outside `latticeops_adapter_*` and unavailable PostgreSQL fail. The harness never substitutes mocks. GitHub Actions repeats these checks in a dedicated disposable PostgreSQL service. MCP protocol tests establish compatibility with the shared interface; they do not claim a paid Claude/Codex/Pi model session was run.
