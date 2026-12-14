# Native Arch / BlackArch Deployment

This guide covers installing and verifying LatticeOps natively on Arch Linux or BlackArch Linux.

## Directory Layout

- `/opt/latticeops/` — Installed `latticeops` binary, `start.sh`, `skills/`, and `data/` (working state, logs, host tool index).
- `/opt/latticeops-src/` — Synced source tree used for rebuilds, capability helpers, and Python MCP adapters.
- `/etc/latticeops/latticeops.env` — Service environment variables (`LATTICEOPS_DB_*`, `NMAP_PRIVILEGED=1`, `PATH`).
- `/opt/exploit-intel/` — Rolling local mirrors (`searchsploit-home`, `nuclei-templates`, wordlists) used by `adapters/blackarch-mcp`.

## Installation

1. Run the installer as `root`:

   ```bash
   sudo ./scripts/install-blackarch.sh
   ```

   This compiles (or installs) the binary, ensures PostgreSQL is initialized with the `latticeops` database, creates the `latticeops` system user, installs `latticeops.service`, applies raw-socket capabilities, and installs the pacman upgrade hook (`/etc/pacman.d/hooks/90-latticeops-caps.hook`).

2. Enrich the host with BlackArch MCP/skill bindings, isolated Node.js 22 (for Playwright CLI/MCP), and isolated Go:

   ```bash
   sudo ./scripts/configure-blackarch-full.sh
   ```

3. Verify services, PostgreSQL connectivity, capabilities, MCP servers, and tool discovery:

   ```bash
   sudo ./scripts/verify-blackarch.sh
   ```

All deployment scripts support `--dry-run` to inspect planned actions before applying changes.

## Capability & Package Maintenance

When `pacman` upgrades network scanners (`nmap`, `masscan`, `dumpcap`, `hping`, `arp-scan`, `netdiscover`), `90-latticeops-caps.hook` automatically invokes `/usr/local/sbin/latticeops-apply-caps` so the `latticeops` service user retains `cap_net_raw`/`cap_net_admin` without running as `root`.

To diagnose package/library consistency or trigger a manual capability re-apply, use:

```bash
python3 scripts/blackarch_repair.py audit
```

## Exploit-Intel Mirrors

Synchronize or verify local intelligence mirrors cleanly:

```bash
sudo python3 scripts/update_exploit_intel.py --root /opt/exploit-intel --profile standard
python3 scripts/update_exploit_intel.py --root /opt/exploit-intel --profile standard --check --json
```

## Optional Dormant Egress Gate (Mullvad VPN)

`deploy/opsec/` provides a fail-closed nftables/iptables egress firewall (`pentest-egress-gate`) that stays dormant until explicitly activated. Once `mullvad account login` is configured on the host:

```bash
sudo /opt/latticeops-src/deploy/opsec/pentest-egress-activate
sudo /opt/latticeops-src/deploy/opsec/pentest-egress-verify
```

## Optional Loopback Devin ACP Bridge

If you use Devin CLI sessions as an OpenAI-compatible backend, see [adapters/devin-acp/README.md](../adapters/devin-acp/README.md) and run:

```bash
sudo ./scripts/deploy-devin-bridge.sh --bridge-user <your-user>
sudo ./scripts/configure-devin-profiles.sh
```
