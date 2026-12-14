# LatticeOps Provenance & Modifications

## Upstream Lineage

- **Base application:** [Autumn-27/ARTEX](https://github.com/Autumn-27/ARTEX), forked at commit `160fe13` under the **GNU Affero General Public License v3.0 (`AGPL-3.0`)** (see [`LICENSE`](../LICENSE)).
- **Agent runtime library (`third_party/norma/`):** [Autumn-27/Norma](https://github.com/Autumn-27/Norma) v0.4.3 (`52f17dd52d95b087265e5d5b306fe85c1ea05599`), licensed under **Apache-2.0** (see [`third_party/norma/LICENSE`](../third_party/norma/LICENSE) and [`THIRD_PARTY_NOTICES.txt`](../THIRD_PARTY_NOTICES.txt)).
- **Frontend stylesheet (`web/src/styles/shadcn.css`):** Vendored from `shadcn@4.12.0` (`dist/tailwind.css`) under the **MIT License**.

All upstream copyright notices, license files, and third-party attributions are retained.

## Summary of LatticeOps Modifications

1. **Naming, Build & Configuration:**
   - Go module set to `github.com/aozerbe/latticeops` with entrypoint `./cmd/latticeops`.
   - `LATTICEOPS_*` environment variables take precedence, with compatibility fallbacks for legacy aliases where needed.
   - Multi-target release builder (`build.sh`) embeds the exported Next.js static UI (`server/webui/dist`) into the Go binary.

2. **Native Arch / BlackArch Integration:**
   - Added unprivileged systemd deployment (`deploy/systemd/`), PostgreSQL first-boot helper (`deploy/firstboot/`), raw-socket file capability helper (`deploy/caps/`), and pacman ALPM re-application hook (`deploy/pacman/90-latticeops-caps.hook`).
   - Added host tool indexing (`hosttools/`), rolling exploit-intelligence mirror synchronization (`scripts/update_exploit_intel.py`), and the zero-dependency read-only stdio MCP server (`adapters/blackarch-mcp/`).
   - Added dormant VPN egress firewall gate scripts (`deploy/opsec/`).

3. **Runtime, LLM Routing & Patched `third_party/norma`:**
   - Added endpoint-keyed rate-limit cooldowns, same-model-first failover, and admission controls in `llmpool/` and `server/llmpool.go`.
   - Patched `third_party/norma` (`harness/streaming.go`, `harness/tools.go`, `llm/openai.go`, `noa/`, `noaadapter/`) to preserve executor timeout contexts during settlement, detect truncated OpenAI SSE streams instead of fabricating completions, and resolve unique MCP tool suffixes accurately.
   - Added optional loopback OpenAI-compatible Devin ACP bridge (`adapters/devin-acp/`).

4. **Agentic Portable USB SSD Provisioning (`scripts/ssd-v2/` + `skills/ssd-provisioner/`):**
   - Added hardware/environment discovery (`probe-host.sh`), interactive/non-interactive profile generation (`configure-profile.sh`, `profile.env.example`), Btrfs subvolume layout (`single` data by default with `dup` metadata, optional `dup` data), configurable udev protection for internal disks, BlackArch package installation profiles, and offline LatticeOps staging (`01` through `03` + `blackarch-firstboot-finish.sh`).
