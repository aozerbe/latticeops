# LatticeOps (Archived AGPL-3.0 Prototype)

> [!IMPORTANT]
> **Archived Repository:** **LatticeOps** is a frozen, read-only open-source prototype derived from [Autumn-27/ARTEX](https://github.com/Autumn-27/ARTEX) under the GNU Affero General Public License v3.0 (`AGPL-3.0`). No further development or commercial licensing takes place on this repository.
>
> Öztek Mühəndislik MMC's commercial autonomous security validation appliance is **LatticeWeave**, an independent clean-room Go platform developed separately from this archived AGPL-3.0 prototype.

**LatticeOps** (`v0.3.0`) is an Arch/BlackArch-native multi-agent security operations console (Go backend, PostgreSQL state/graph storage, embedded Next.js static frontend) derived from [Autumn-27/ARTEX](https://github.com/Autumn-27/ARTEX) under the GNU Affero General Public License v3.0 (`AGPL-3.0`).

It pairs an autonomous multi-agent execution engine and unified Workspace IDE with LLM-agnostic multi-provider failover, session-scoped MCP pooling, fail-closed VPN-only OPSEC enforcement (`deploy/opsec/` + application preflight gates), unprivileged BlackArch service hardening, read-only local exploit-intelligence MCP tooling, and a guarded 3-stage portable USB SSD provisioner (`scripts/ssd-v2/`).

---

## Core Capabilities

### 1. Master Agent Orchestration & Task Lifecycle

LatticeOps supports structured multi-agent workflows across four first-class engagement modes (`task_kind`):

- **`pentest`** — Network/web/API reconnaissance, asset discovery, hypothesis planning, exploitation verification, traffic correlation, and finding/retest reporting.
- **`reverse_engineering`** — Binary analysis and triage bound to a workspace folder (`source_dir`), streamlined without unnecessary web-coverage noise.
- **`source_audit`** — Source-code review and vulnerability verification anchored in a dedicated or existing workspace directory.
- **`general`** — Flexible operator-guided tasks, research, and custom skill/tool execution.

Key lifecycle & Master Agent guarantees:

- **Atomic task creation & bootstrap serialization:** `POST /api/tasks`, `manage_task`, and `spawn_task` persist `task_kind`, `source_dir`, initial `constraints`, and initial `scope` in PostgreSQL before Round 0 goal decomposition runs, preventing workers from claiming seed intents before constraints and goals are established.
- **Idempotent start & accurate status derivation:** `manage_task action="start"` admits idle `"created"` tasks, resumes `"paused"` tasks, and treats already-bootstrapping/running tasks idempotently without spurious `409` errors. Task status exposes `"bootstrapping": true` (`"phase": "initializing_goals"`) while Round 0 goal initialization is in flight, and `first_run_at` is stamped reliably even when `timeout_seconds <= 0`.
- **Clean worker settlement & live inspection:** Goal completion (`prove_goal` / `AbortGoalMet`) stops active workers cleanly with non-error settlement records, while `get_worker_output` returns bounded live step previews while workers are still running.
- **Accurate error signaling & tokenized API discovery:** HTTP `>= 400` responses from `latticeops_api` and `manage_task` propagate `is_error = true` with structured error JSON, `inspect_logs` queries PostgreSQL `activity` directly, `/api/asset-intercept/rules` normalizes empty actions to `"block"`, and `latticeops_api_catalog` supports multi-token keyword search across endpoint metadata.

### 2. LLM-Agnostic Provider & Failover Pool (`llmpool/`)

LatticeOps decouples agent orchestration from any single model vendor and supports seven provider formats/adapters:

| Provider Key | Transport / Backend | Notes |
|---|---|---|
| `openai` | OpenAI Chat Completions | Parallel tool-call ID fallback when `index` is omitted; `string` or `[]ContentPart` handling; optional `stream_options` / `max_tokens_field` (`max_tokens` vs `max_completion_tokens`) |
| `openai-responses` | OpenAI Responses API | Enforces terminal `response.completed` check (errors on premature EOF), sanitizes `function_call` / `function_call_output` pairing, extracts `output_item.done` fallback args |
| `anthropic` | Anthropic Messages API | Respects `thinking=disabled` by stripping `BlockThinking`, sanitizes `tool_use` / `tool_result` pairing, fails explicitly on premature SSE EOF before `message_stop` |
| `ollama` | Native Ollama (`/api/chat`) | Supports `keep_alive`, `context_window_k`, `llm_max_concurrent`, and `local_llm_only` CIDR enforcement |
| `opencode-go` | OpenCode Go endpoint | OpenCode Go hosted API routing |
| `opencode-sdk` | `adapters/opencode-sdk/` | Loopback-only (`127.0.0.1:4097`) Bun bridge for OpenCode CLI/SDK (`2.3.0` / `1.19.4` compatible), bearer token (`>= 32` chars), `Origin` rejection |

Pool & compatibility invariants:

- **Per-profile runtime resolution:** `server/task_llm.go` and `llmpool/pool.go` apply each candidate member's own `nonStreaming`, `max_tokens`, `max_tokens_field`, `session_header_key`, and format rules during fallback rather than inheriting the primary profile's flags.
- **Safe-window failover & quota cooldowns:** Failures occurring before any stream event is emitted (HTTP `401`, `402`, `429`, `5xx`, quota exhaustion, or provider-specific `400` parameter mismatches across heterogeneous backups) trigger endpoint-keyed cooldowns and same-model-first failover without duplicating partial turns.
- **Cross-provider sanitization:** Orphaned tool-use/tool-result blocks and unsupported thinking/reasoning fields are stripped cleanly across compaction, truncation, and failover boundaries.

### 3. Tool Catalog, Agent Usage Tutorials & Session-Scoped MCP Pooling

LatticeOps ships **74+ built-in tools** across agent execution, orchestration, host discovery, finding/retest workflows, HTTP traffic inspection, and embedded `norma/tool` primitives, alongside dynamic MCP and custom tools.

#### Tool Catalog Overview

- **Core harness & shell (`third_party/norma/tool/` & `skill/`):** `Bash`, `Monitor`, `shell_open`, `shell_send`, `shell_read`, `shell_list`, `shell_close`, `Read`, `Write`, `Edit`, `MultiEdit`, `LS`, `Glob`, `Grep`, `WebFetch`, `web_search`, `TodoWrite`, `TaskList`, `TaskOutput`, `TaskStop`, `AskUserQuestion`, `sleep`, `Skill`, `SearchExtraTools`, `ExecuteExtraTool`.
- **Exploration, graph & findings (`agent/`):** `graph_overview`, `node_detail`, `expand_digest`, `insert_assets`, `list_assets`, `list_untested_assets`, `list_companies`, `add_company_scope`, `add_task_scope`, `record_fact`, `list_facts`, `set_goals`, `list_goals`, `prove_goal`, `goal_met`, `set_constraints`, `add_intent`, `add_hint`, `kill_work`, `steer_work`, `get_worker_output`, `get_worker_trace`, `list_worker_traces`, `search_all_worker_traces`, `report_finding`, `list_findings`.
- **Master & cross-task orchestration (`server/`):** `manage_task`, `manage_agent`, `manage_chat_queue`, `manage_settings`, `latticeops_api_catalog`, `latticeops_api`, `latticeops_stream_tail`, `inspect_logs`, `db_schema_overview`, `query_db_readonly`, `list_tasks`, `spawn_task`, `pause_task`, `get_task_graph`, `get_task_node_detail`, `list_task_findings`, `add_task_hint`, `get_task_worker_trace`, `list_task_worker_traces`, `search_task_worker_traces`, `update_finding_report`, `list_llm_profiles`.
- **Platform, traffic, host & retest (`server/`, `traffic/`):** `create_mcp`, `update_mcp`, `create_custom_tool`, `update_custom_tool`, `create_skill`, `update_skill_file`, `delete_assets_by_host`, `search_host_tools`, `get_finding_retest_context`, `record_finding_retest_result`, `get_finding_traffic`, `bind_finding_traffic`, `traffic_search`, `traffic_get`, `traffic_blob`.
- **Read-only BlackArch intelligence MCP (`adapters/blackarch-mcp/`):** `blackarch_searchsploit`, `blackarch_nuclei_templates`, `blackarch_wordlists`, `blackarch_net_interfaces`, `blackarch_intel_status`.
- **External coding-agent adapter (`adapters/agent/`):** Exposes `latticeops_*` tools (including `latticeops_create_task` with `task_kind`, `source_dir`, `constraints`, `scope` and `latticeops_control_task`) over stdio MCP for Claude Code/Codex or as a native Pi extension.

#### Agent Usage Tutorials & Custom-Edit Safety

- Every built-in tool embeds a concise **Usage** tutorial (`When to call`, `Example JSON input`, `Pitfalls / next step`) and strict JSON Schema `enum`/property definitions directly in its metadata.
- Startup seeding (`db/tools.go`, `agent/tool_legacy_metadata.go`, `agent/tool_stock_schema.go`, `server/orchestration.go`) upgrades untouched stock rows cleanly while **preserving operator-customized** `tools.description` and `tools.schema` entries in PostgreSQL.

#### Session-Scoped MCP Pooling & Diagnostics (`server/assembly.go`, `mcphttp/`, `third_party/norma/mcp/`)

- **Stateful isolation:** Stateful `stdio` and `sse` MCP servers (such as Playwright browser sessions) are pooled **per task/intent/session** and serialized with a per-client mutex—preventing cross-worker tab/pipe corruption and eliminating per-turn process respawn overhead. Stateless `http` streamable MCP servers share a concurrency-safe global pool.
- **Process & transport hardening:** `stdio` transports bind child lifetimes to `exec.CommandContext`, capture bounded `stderr` ring buffers for diagnostics, deduplicate overridden environment variables, and terminate process groups cleanly on close. Both `stdio` and `http`/`sse` clients paginate `tools/list` via `nextCursor` and default empty args to `{}`.
- **Deterministic tool naming & lifecycle invalidation:** MCP tools are registered as `mcp__<sanitized_server>__<tool>` (`[a-zA-Z0-9_-]`) with deterministic `_<id>` disambiguation on collisions while keeping skill gating (`s.MCPs`) keyed on canonical server names. Saving, updating, or deleting an MCP server synchronously invalidates pooled connections (`mcpPool.Invalidate`), re-discovers tools, and records structured diagnostics (`healthy`, `last_error`, `last_checked_at`, `latency_ms`) exposed on `/api/mcp` and the UI.

### 4. VPN-Only OPSEC Work Mode & OS Egress Gate

LatticeOps combines application-layer fail-closed gating with an optional OS-layer `nftables`/`iptables` egress firewall (`deploy/opsec/pentest-egress-gate`):

- **Application VPN-only mode (`server/vpn.go`):**
  - Persists `vpn_only_mode`, `vpn_interface` (`"auto"` or explicit interface such as `wg0-mullvad`, `wg0`, `tun0`, `mullvad`), `vpn_require_egress_gate`, and `vpn_exempt_cidrs` (default `["127.0.0.0/8", "::1/128"]`) via `/api/settings` and `manage_settings` (`vpn_status`, `vpn_verify`).
  - Auto-detection verifies tunnel interfaces (`wg*`, `tun*`, `tap*`, `mullvad*`, `ppp*`) are `UP`, non-loopback, and hold a routable non-link-local IP address.
  - **Fail-closed preflight & mid-run gates:** When `vpn_only_mode` is enabled, LatticeOps blocks non-loopback/non-exempt task launches (`launchTask`, `admitTaskWhen`, `spawn_task`), mid-run scope/asset additions (`add_task_scope`, `insert_assets`, `POST /api/tasks/{id}/scope`), and external `/chat`, `/master`, or `finding_retest` network operations if the tunnel (or required egress gate) is down.
  - **Live API & UI indicator:** `GET /api/vpn/status` and `POST /api/vpn/verify` power a live header status pill (`Protected` / `Degraded` / `Off`) and Settings controls.
- **OS-level `pentest-egress-gate` (`deploy/opsec/`):**
  - Dormant until activated (`pentest-egress-activate` creates `/etc/pentest-egress/enforce` and loads `inet pentest_opsec`).
  - Supports configurable `--iface <name|auto>`, `--users <u1,u2>` (including `latticeops`, `scopeweaver`, or a local dev user), `DNS_LOCKDOWN=1` (default, blocking off-VPN DNS queries via loopback stub resolvers such as `127.0.0.53:53` unless explicitly exempted via `DNS_EXEMPT_CIDRS`), and `STRICT_RFC1918=1` (default, blocking unallowlisted private subnets while letting operators permit specific lab CIDRs via `ALLOW_LOCAL_CIDRS`).
  - `pentest-egress-verify` performs offline configuration and rule inspection by default; external connectivity probing runs only when `--probe` is explicitly requested.

### 5. Unified Workspace IDE UI/UX

LatticeOps replaces disconnected file, task, and chat views with a workspace-centric workflow:

- **Cohesive Task Creation (`web/src/components/task-create-sheet.tsx`):** Select engagement `task_kind` (`Pentest`, `Reverse Engineering`, `Source Audit`, `General`), create or pick a `source_dir` workspace folder, drag-and-drop binaries/archives directly into the target folder, and declare structured initial `constraints` before launch.
- **Split Workspace IDE (`/function/workspace`):** Resizable 3-pane workspace with a **Left Rail** (directory tree + active Task Workspaces switcher), **Center Pane** (file browser, inline code/text editor, upload/download/mkdir, and bounded **4 KiB binary header + hex/ASCII inspector** identifying ELF, PE/MZ, Mach-O, and archive metadata even on large binaries `> 2 MiB`), and **Right Context Panel** (bound tasks, linked chats, and one-click *"New Chat in This Workspace"* / *"Ask Master About This Workspace"* / *"Launch Task on This Folder"* deep-links).
- **Task Detail Workspace Tab & Safe Deletion:** `/function/tasks/detail` includes a dedicated `Workspace` tab backed by `GET /api/tasks/{id}/workspace` and `GET /api/workspace/context`. Path resolution (`server/workspace.go`) enforces strict `EvalSymlinks` containment inside the workspace root, and deleting a task with `delete_files: true` cleans only `tasks/<id>/` and task transcripts without removing shared `source_dir` folders.

---

## Prerequisites

- **Local build / console runtime:** Go `1.26+`, Node.js `22+`, `npm`, `rsync`, PostgreSQL `15+` (with `createdb` / `dropdb` for DB tests).
- **Release packaging (`./build.sh --release`):** `zip`, `sha256sum` (or `shasum`), optional `upx`.
- **Adapters & verification:** Python `3.11+` (stdlib only for `adapters/blackarch-mcp`), Bun `1.3.14` (for `adapters/opencode-sdk`), Playwright/Chromium for browser E2E checks.
- **Native Arch / BlackArch & SSD provisioning:** Arch or BlackArch Linux host with `pacman`, `btrfs-progs`, `parted`, `udevadm`, `nftables`/`iptables` (for `deploy/opsec/`).

---

## Quick Start

### 1. Build Locally (Linux / macOS / Windows)

```bash
git clone https://github.com/aozerbe/latticeops.git
cd latticeops
cp config.example.json config.json   # edit PostgreSQL credentials if needed
./build.sh                           # builds web static export + ./latticeops (-tags embedui)
./start.sh                           # starts supervised server on http://127.0.0.1:8787
```

Cross-compile or build multi-platform release archives (`linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64`, `windows/amd64`) with `SHA256SUMS`:

```bash
LATTICEOPS_BUILD_VERSION=0.2.0 ./build.sh --release
```

See `./build.sh --help` for single-target (`--target OS/ARCH`), UPX (`--upx` / `--no-compress`), and `LATTICEOPS_*` environment overrides.

### 2. Interactive Installer / Docker Compose

Use `./install.sh` for guided Docker or local source setup, or launch Docker Compose directly:

```bash
cp .env.example .env   # set POSTGRES_PASSWORD and optional provider keys / LATTICEOPS_LOCAL_LLM_ONLY
docker compose up --build
```

Include `--profile local-llm` (`docker compose --profile local-llm up --build`) to run the bundled Ollama container alongside LatticeOps.

### 3. Native Arch / BlackArch Installation

On an Arch or BlackArch Linux host:

```bash
sudo ./scripts/install-blackarch.sh --yes
sudo ./scripts/configure-blackarch-full.sh
sudo ./scripts/verify-blackarch.sh
```

See [docs/BLACKARCH_DEPLOY.md](docs/BLACKARCH_DEPLOY.md) and [docs/blackarch.md](docs/blackarch.md) for service layout, capability ALPM hooks, `/opt/exploit-intel` mirrors, VPN egress gate activation, and troubleshooting.

### 4. Portable USB SSD Provisioning (`scripts/ssd-v2/`)

On an Arch/BlackArch host, preview the 3-stage Btrfs provisioning plan without touching disks, then provision a dual-bootable (UEFI + BIOS) BlackArch workstation onto a target USB SSD:

```bash
./scripts/ssd-v2/run-all.sh --device /dev/sdX --dry-run
sudo ./scripts/ssd-v2/run-all.sh --device /dev/sdX
```

See [docs/SSD_PROVISIONING.md](docs/SSD_PROVISIONING.md) and `./scripts/ssd-v2/run-all.sh --help` for stage options (`--hostname`, `--timezone`, `--skip-intel`, `--skip-passwd`, `--allow-any-usb-serial`) and internal-disk `udev` protections.

---

## Testing & Verification

Run the automated test suites against throwaway PostgreSQL databases and loopback fixtures (never against a production database):

```bash
# 1. Go compile check & unit tests (non-DB packages)
go test -run '^$' ./...
go test ./llmpool/... ./mcphttp/... ./third_party/norma/...

# 2. Database-backed Go suites (creates & drops disposable latticeops_test_<pid>)
TEST_DB_ROLE=latticeops TEST_DB_HOST=127.0.0.1 ./scripts/test-db.sh

# 3. Frontend unit tests, TypeScript check, Biome lint, and static export
(cd web && npm test && npx tsc --noEmit && npm run lint && npm run build:static)

# 4. Node & Python adapter/script test suites
node --test adapters/agent/test/client.test.js
python3 -m unittest discover -s adapters/blackarch-mcp -p "test_*.py"
python3 -m unittest discover -s scripts -p "test_*.py"

# 5. OPSEC egress gate shell tests
bash deploy/opsec/test_egress_gate.sh
```

---

## Documentation Index

- [docs/PROVENANCE.md](docs/PROVENANCE.md) — Upstream lineage (`ARTEX`, `Norma`, `shadcn`) and modification summary
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) — Subsystems, runtime security boundaries, LLM pool, MCP pooling, and Workspace IDE
- [docs/BLACKARCH_DEPLOY.md](docs/BLACKARCH_DEPLOY.md) — Native BlackArch installation, capability hooks, exploit-intel mirrors, and bridges
- [docs/blackarch.md](docs/blackarch.md) — Detailed native BlackArch operations & `pentest-egress-gate` OPSEC guide
- [docs/SSD_PROVISIONING.md](docs/SSD_PROVISIONING.md) — Guarded 3-stage portable USB SSD provisioning (`scripts/ssd-v2/`)
- [adapters/agent/README.md](adapters/agent/README.md) — Claude Code / Codex MCP & Pi extension setup
- [adapters/blackarch-mcp/README.md](adapters/blackarch-mcp/README.md) — Read-only BlackArch intelligence stdio MCP server
- [adapters/opencode-sdk/README.md](adapters/opencode-sdk/README.md) — Loopback OpenCode SDK bridge

---

## Licensing & Attribution

- **LatticeOps** is distributed under the **GNU Affero General Public License v3.0 (`AGPL-3.0`)**. See [LICENSE](LICENSE).
- Derived from [Autumn-27/ARTEX](https://github.com/Autumn-27/ARTEX) (commit `160fe13`).
- Embeds a locally patched copy of [Autumn-27/Norma](https://github.com/Autumn-27/Norma) `v0.4.3` under **Apache-2.0** in `third_party/norma/`, plus **MIT**-licensed `shadcn` `4.12.0` CSS assets. See [THIRD_PARTY_NOTICES.txt](THIRD_PARTY_NOTICES.txt) and [docs/PROVENANCE.md](docs/PROVENANCE.md).
