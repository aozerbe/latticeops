# LatticeOps Architecture

## High-Level Structure

- **`cmd/latticeops/` & `server/`** — Main Go service exposing the REST/SSE API (`:8787` default), embedded static Next.js frontend (`server/webui/dist`), task scheduler, asset graph, finding workflow, and capture proxy control.
- **`db/` & `chatstate/`** — PostgreSQL persistence (`pgx/v5`) for tasks, assets, findings, transcript cleanup, tool/MCP visibility, and LLM profiles. Includes SQLite migration/test helpers for lightweight tests.
- **`agent/` & `third_party/norma/`** — Role-based agent orchestration (`planner`, `pentest`, `worker`, `mainagent`, `goals`, `reporter`, `retester`, `auto`) built atop locally patched `Norma` (`v0.4.3`) harness and context compaction.
- **`llmpool/`** — Multi-profile model router supporting OpenAI Chat Completions, Responses API, Anthropic, native Ollama (`/api/chat` with `local_llm_only` enforcement), and loopback ACP bridges. Tracks per-endpoint rate-limit reset timestamps, cools down throttled endpoints, and fails over same-model profiles first.
- **`hosttools/`** — Discovers installed Linux/BlackArch security binaries, capabilities (`getcap`), wordlists, and packages into `host-tools-index.json` for agent lookup via `search_host_tools`.
- **`adapters/blackarch-mcp/`** — Standard-library Python stdio MCP server exposing 5 read-only tools: SearchSploit query, Nuclei template metadata search, wordlist lookup, network interface listing, and `/opt/exploit-intel` mirror status. Executes tools strictly with `argv` lists (no shell interpolation) and validates paths against traversal.
- **`adapters/devin-acp/`** — Optional Python-stdlib loopback HTTP/SSE bridge exposing `devin acp --process-model in-process` as an OpenAI-compatible API on `127.0.0.1:4098`, requiring bearer token auth (`>= 32` chars), rejecting browser `Origin` headers, pooling warm sessions via `X-LatticeOps-Session`, and denying ACP permission/filesystem/terminal callbacks fail-closed.
- **`traffic/` & `evidence/`** — Integrated `go-mitmproxy` traffic capture and artifact storage for request/response inspection during web and API tests.
- **`web/`** — Next.js static frontend providing the workspace UI, task chat, asset/finding views, traffic inspector, and settings.
- **`deploy/` & `scripts/`** — Production systemd unit files, POSIX capability helper (`latticeops-apply-caps`), pacman hook, host repair/verification scripts, dormant Mullvad egress gate (`deploy/opsec/`), and SSD v2 provisioning suite (`scripts/ssd-v2/`).

## Security Boundaries

1. **Unprivileged service execution:** `deploy/systemd/latticeops.service` runs under user/group `latticeops` rather than `root`. Only specific scanner binaries receive `cap_net_raw,cap_net_admin=eip` through `/usr/local/sbin/latticeops-apply-caps` rather than granting passwordless `sudo`.
2. **Loopback-bound auxiliary bridges:** Optional model bridges bind strictly to loopback addresses with token authentication and fail-closed permission handlers.
3. **Host disk isolation on portable SSD installs:** When provisioned via `scripts/ssd-v2/`, serial numbers discovered on internal disks can be locked `RO=1` and hidden from desktop auto-mounting via `/etc/udev/rules.d/99-disk-protect.rules`.
