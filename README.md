# LatticeOps

**LatticeOps** is an Arch/BlackArch-native multi-agent security testing console (Go backend, PostgreSQL state/graph storage, embedded Next.js static frontend) derived from [Autumn-27/ARTEX](https://github.com/Autumn-27/ARTEX) under the GNU Affero General Public License v3.0 (`AGPL-3.0`).

It pairs the web console and LLM execution runtime with native Arch/BlackArch service hardening, read-only local exploit-intelligence MCP tooling, multi-account LLM failover, an optional dormant VPN egress kill switch, and an agentic, profile-driven 4-stage portable USB SSD provisioner (`scripts/ssd-v2/`).

---

## Key Capabilities

- **Unprivileged native BlackArch deployment** — runs under a dedicated `latticeops` system account with file capabilities (`cap_net_raw`, `cap_net_admin`) re-applied automatically by a pacman ALPM hook (`deploy/pacman/90-latticeops-caps.hook`).
- **Host tool & exploit-intel indexing** — discovers local security binaries, wordlists, and rolling `/opt/exploit-intel` mirrors, exposed to agents over the read-only stdio MCP server (`adapters/blackarch-mcp/`).
- **Resilient LLM routing & failover (`llmpool/`)** — supports native Ollama, OpenAI-compatible, Anthropic, and optional loopback Devin ACP bridges (`adapters/devin-acp/`), with same-model failover, rate-limit reset cooldowns, and SSE truncation guards.
- **Traffic & browser capture** — embedded `go-mitmproxy` capture recorder alongside isolated Playwright CLI/MCP browser execution.
- **Agentic USB SSD provisioning (`scripts/ssd-v2/` + `skills/ssd-provisioner/`)** — probes the user's host hardware, generates a tailored `profile.env`, protects internal host disks with `udev` read-only rules, and builds a dual-bootable Btrfs portable workstation (`single` data by default, opt-in `dup` for aging drives).
- **Dormant egress gate (`deploy/opsec/`)** — optional fail-closed nftables/iptables firewall rules restricting external scanning traffic through Mullvad WireGuard (`wg0-mullvad`), disabled until explicitly activated.

---

## Quick Start

### 1. Build Locally (Linux / macOS / Windows)

Prerequisites: Go `1.26+`, Node.js `22+`, PostgreSQL `15+`.

```bash
git clone https://github.com/aozerbe/latticeops.git
cd latticeops
./build.sh
./start.sh
```

See `config.example.json` and `./build.sh --help` for environment variables (`LATTICEOPS_BUILD_VERSION`, `LATTICEOPS_TARGET_OS`, `LATTICEOPS_PACKAGE=1`).

### 2. Docker Compose

```bash
cp .env.example .env   # if customizing passwords/ports, or export POSTGRES_PASSWORD / LATTICEOPS_DB_PASSWORD
docker compose up --build
```

### 3. Native Arch / BlackArch Installation

On an Arch or BlackArch Linux host:

```bash
sudo ./scripts/install-blackarch.sh
sudo ./scripts/configure-blackarch-full.sh
sudo ./scripts/verify-blackarch.sh
```

See [docs/BLACKARCH_DEPLOY.md](docs/BLACKARCH_DEPLOY.md) for capability notes, exploit-intel mirroring, and troubleshooting.

### 4. Agentic Portable USB SSD Provisioning

On an Arch/BlackArch host, inspect attached hardware (non-destructive, runs without root), generate a tailored profile, and preview the dry run:

```bash
./scripts/ssd-v2/probe-host.sh
./scripts/ssd-v2/configure-profile.sh
./scripts/ssd-v2/run-all.sh --profile ./scripts/ssd-v2/profile.env --dry-run
```

AI coding agents can follow [skills/ssd-provisioner/SKILL.md](skills/ssd-provisioner/SKILL.md) to probe hardware, confirm options with the operator, generate `profile.env` non-interactively, and require explicit approval before writing to disk. See [docs/SSD_PROVISIONING.md](docs/SSD_PROVISIONING.md).

---

## Documentation Index

- [docs/PROVENANCE.md](docs/PROVENANCE.md) — Upstream lineage (`ARTEX`, `Norma`, `shadcn`) and licensing summary
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) — Subsystems, runtime boundaries, LLM pool, and MCP adapters
- [docs/BLACKARCH_DEPLOY.md](docs/BLACKARCH_DEPLOY.md) — Native BlackArch service installation, verification, and egress gate
- [docs/SSD_PROVISIONING.md](docs/SSD_PROVISIONING.md) — Hardware-tailored and agentic USB SSD provisioning (`scripts/ssd-v2/`)

---

## Licensing & Attribution

- **LatticeOps** is distributed under the **GNU Affero General Public License v3.0 (`AGPL-3.0`)**. See [LICENSE](LICENSE).
- Derived from [Autumn-27/ARTEX](https://github.com/Autumn-27/ARTEX) (commit `160fe13`).
- Embeds a locally patched copy of [Autumn-27/Norma](https://github.com/Autumn-27/Norma) `v0.4.3` under **Apache-2.0** in `third_party/norma/`, plus **MIT**-licensed `shadcn` `4.12.0` CSS assets. See [THIRD_PARTY_NOTICES.txt](THIRD_PARTY_NOTICES.txt) and [docs/PROVENANCE.md](docs/PROVENANCE.md).
