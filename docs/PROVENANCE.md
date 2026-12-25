# LatticeOps Provenance & Modifications

## Upstream Lineage

- **Base application:** [Autumn-27/ARTEX](https://github.com/Autumn-27/ARTEX), forked at commit `160fe13` under the **GNU Affero General Public License v3.0 (`AGPL-3.0`)** (see [`LICENSE`](../LICENSE)).
- **Agent runtime library (`third_party/norma/`):** [Autumn-27/Norma](https://github.com/Autumn-27/Norma) v0.4.3 (`52f17dd52d95b087265e5d5b306fe85c1ea05599`), licensed under **Apache-2.0** (see [`THIRD_PARTY_NOTICES.txt`](../THIRD_PARTY_NOTICES.txt)).
- **Frontend stylesheet (`web/src/styles/shadcn.css`):** Vendored from `shadcn@4.12.0` (`dist/tailwind.css`) under the **MIT License**.

All upstream copyright notices, license files, and third-party attributions are retained.

## Summary of LatticeOps Modifications

1. **Naming, Build & Configuration:**
   - Go module set to `github.com/aozerbe/latticeops` with entrypoint `./cmd/latticeops`.
   - `LATTICEOPS_*` environment variables take precedence, with compatibility fallbacks for legacy aliases where needed.
   - Multi-target release builder (`build.sh`) embeds the exported Next.js static UI (`server/webui/dist`) into the Go binary.

2. **Native Arch / BlackArch Integration & OPSEC:**
   - Added unprivileged systemd deployment (`deploy/systemd/`), PostgreSQL first-boot helper (`deploy/firstboot/`), raw-socket file capability helper (`deploy/caps/`), and pacman ALPM re-application hook (`deploy/pacman/90-latticeops-caps.hook`).
   - Added host tool indexing (`hosttools/`), rolling exploit-intelligence mirror synchronization (`scripts/update_exploit_intel.py`), and the zero-dependency read-only stdio MCP server (`adapters/blackarch-mcp/`).
   - Added configurable VPN egress firewall gate scripts (`deploy/opsec/`) with DNS leak lockdown, strict RFC1918 controls, and application-level `vpn_only_mode` preflight/mid-run gates (`server/vpn.go`).

3. **Runtime, LLM Routing, Tooling/MCP & Patched `third_party/norma`:**
   - Added endpoint-keyed rate-limit/quota cooldowns, same-model-first failover, heterogeneous per-profile runtime resolution, and admission controls in `llmpool/`, `server/llmpool.go`, and `server/task_llm.go`.
   - Patched `third_party/norma` (`harness/`, `llm/`, `mcp/`, `tool/`, `noa/`, `noaadapter/`) to enforce tool pairing sanitization across failover/compaction, detect truncated Anthropic/OpenAI/Responses SSE streams, guard `stdio` subprocess lifecycles and stderr capture, enforce permission checks on deferred tools, and resolve unique MCP tool names cleanly.
   - Added session-scoped MCP connection pooling (`server/assembly.go`), custom-edit-safe built-in tool schema/tutorial seeding (`db/tools.go`, `agent/tool_legacy_metadata.go`, `agent/tool_stock_schema.go`), Master Agent reliability fixes, and optional loopback bridges (`adapters/devin-acp/`, `adapters/opencode-sdk/`, `adapters/agent/`).

4. **Unified Workspace IDE & Portable USB SSD Provisioning:**
   - Added symlink-confined workspace inspection (`server/workspace.go` with 4 KiB binary header/hex preview), `task_kind` / `source_dir` / `workspace_path` context linking, and a split-pane Workspace IDE (`web/`).
   - Added the guarded 3-stage portable USB SSD provisioning suite (`scripts/ssd-v2/run-all.sh`, `01-partition-and-bootstrap.sh`, `02-install-blackarch-tools.sh`, `03-sync-intel-and-migrate.sh`, `blackarch-firstboot-finish.sh`, `common.sh`) with Btrfs DUP subvolumes (`@postgres` `+C` `nodatacow`), `udev` read-only protection for internal NVMe disks, BlackArch package installation, offline LatticeOps staging, and post-boot verification.
