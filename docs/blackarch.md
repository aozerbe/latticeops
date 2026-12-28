# Native BlackArch deployment

This guide installs LatticeOps directly on an Arch/BlackArch host — for example a BlackArch Full ISO installation on a dedicated SSD — without Docker. The native layout gives agents direct access to BlackArch packages, system Chromium, wordlists, PostgreSQL, and Linux raw-socket capabilities.

> Run installation only on a machine you control. LatticeOps is a security-testing platform; keep its UI bound to localhost or a trusted management network.

## Layout

| Path | Purpose |
|---|---|
| `/opt/latticeops/latticeops` | Embedded Go + web UI binary |
| `/opt/latticeops/start.sh` | supervised service launcher |
| `/opt/latticeops/config.json` | PostgreSQL and skill-directory configuration, mode `0600` |
| `/opt/latticeops/skills/` | bundled skills plus user-created custom skills, including `blackarch-toolkit` |
| `/opt/latticeops/data/` | runtime state and `host-tools-index.json` |
| `/etc/latticeops/latticeops.env` | service environment, mode `0640` and readable by the service group |
| `/etc/systemd/system/latticeops.service` | native systemd unit |
| `/usr/local/sbin/latticeops-apply-caps` | root helper for file capabilities |
| `/usr/share/libalpm/hooks/90-latticeops-caps.hook` | pacman hook that reapplies capabilities |
| `/opt/exploit-intel/` | optional root-owned rolling exploit intelligence mirror; pacman `/usr/share` copies remain fallbacks |

The service runs as the unprivileged `latticeops` user. It does not need passwordless sudo.

## Install

Clone or copy this repository to the BlackArch machine, then run:

```bash
cd /path/to/latticeops
sudo scripts/install-blackarch.sh --yes
```

### BlackArch Full ISO 2023.04.01: refresh keyrings first

The 2023.04.01 Full ISO is old enough that its preinstalled pacman keyring may contain expired packager keys. If this is a first installation from that ISO, use `--refresh-keyrings` so the installer runs `pacman-key --init`, repopulates the Arch/BlackArch keyrings, and reinstalls `archlinux-keyring`/`blackarch-keyring` before the main package transaction:

```bash
sudo scripts/install-blackarch.sh --refresh-keyrings --yes
```

The installer also refreshes missing keyrings automatically and retries once with refreshed keyrings if the main `pacman` transaction fails. If the keyring refresh itself fails, check network connectivity, system time (`timedatectl`), and the BlackArch mirror configuration before retrying. Correct system time matters because key expiration validation depends on it.

Useful variants:

```bash
# Custom service user or install root
sudo scripts/install-blackarch.sh --user latticeops --install-dir /opt/latticeops --yes

# Install a prebuilt embedded binary instead of compiling
sudo scripts/install-blackarch.sh --binary /tmp/latticeops --yes

# Do not modify file capabilities (not recommended on a scanner host)
sudo scripts/install-blackarch.sh --skip-caps --yes

# Print actions without changing the system
sudo scripts/install-blackarch.sh --dry-run --yes
```

The installer:

1. verifies Arch/pacman and root execution;
2. installs native runtime/build dependencies;
3. creates a non-root service account with writable home `/opt/latticeops`;
4. initializes and enables native PostgreSQL if needed;
5. creates the `latticeops` role and database idempotently;
6. writes a generated database password only to `/opt/latticeops/config.json` (mode `0600`) on first install;
7. builds or installs the embedded binary;
8. installs skills, JavaScript helper dependencies, the systemd unit, capability helper, and pacman hook;
9. starts `latticeops.service` and waits for `/api/health`.

The installer copies only explicit release artifacts into the installation directory: the `latticeops` binary, `start.sh`, and `skills/`. It never copies the whole repository root or local files such as installer ISO images.

Existing `config.json` is never overwritten. Reinstalling or upgrading therefore preserves database credentials and operator edits.

## Offline SSD provisioning (no ISO boot)

`scripts/provision-blackarch-ssd.sh` installs BlackArch onto a target disk entirely from a running Linux system — without booting the installer ISO — and pre-stages LatticeOps so the disk boots ready-to-run. Use it when the target machine cannot boot right now, when you build the SSD on a different machine than it will boot in, or when you want a portable full-toolkit disk.

```bash
sudo scripts/provision-blackarch-ssd.sh \
  --iso /path/to/blackarch-linux-full-2023.04.01-x86_64.iso \
  --device /dev/sdX \
  --binary /path/to/prebuilt/latticeops
```

How it works:

1. Verifies the target device identity (model/serial/size/bus) and requires typing the device name to confirm; refuses non-USB devices unless `--i-know-what-i-am-doing` is given. It never references NVMe devices.
2. Repartitions the disk as GPT with a 1 MiB BIOS-boot partition, a 512 MiB EFI system partition, and an ext4 root filling the remainder.
3. Extracts `airootfs.sfs` from the ISO with `bsdtar` (pure userspace — no loop devices or kernel squashfs required, so it works even on hosts with mismatching kernel modules), bootstraps the real `unsquashfs` binary out of the image itself, and extracts the live system with full xattr/capability fidelity.
4. Converts the live system into an installed one: removes the `archiso` mkinitcpio hook, regenerates the initramfs with a generic (non-`autodetect`) hook set so the disk boots on other machines, writes fstab, resets machine-id, and installs GRUB for **both** UEFI (`--removable --no-nvram`, boots anywhere without NVRAM entries) and BIOS.
5. Enables NetworkManager, pins `/etc/pacman.d/mirrorlist` to the Arch Archive snapshot matching the ISO so package operations stay version-consistent with the 2023 base, and copies this repository (minus ISOs) to `/opt/latticeops-src`.
6. Runs `install-blackarch.sh --no-start --skip-npm` inside a chroot: services are enabled but not started, and PostgreSQL is provisioned by a manual `pg_ctl` bootstrap. If that cannot run in the chroot, a self-disabling `latticeops-firstboot.service` finishes role/database creation on the first real boot instead.

The 2023.04 snapshot predates the Go toolchain LatticeOps needs, so the binary must be built on a modern host (`./build.sh`) and passed with `--binary`. npm/Playwright helper packages are skipped during offline staging because they pull latest versions from the network; re-run `scripts/install-blackarch.sh` once booted to add them (it is idempotent and preserves `config.json`).

First boot checklist:

1. Log in as root (BlackArch live default credentials) and set new passwords immediately; create a personal user if desired. The provisioner configures XFCE as the default LXDM session — the stock live image would otherwise boot into barebones fluxbox, and the ISO ships no xsessions entry for XFCE at all. When creating users or copying files into the target from the host, always `chown` with **numeric** uid/gid of the *target* system (or chown inside the chroot): a name like `chown -R user:user` run on the host resolves against the host's user database and silently stamps the wrong numeric owner, which breaks logins in non-obvious ways. If you create users, remember that Arch's stock `/etc/sudoers` leaves the `%wheel` line commented out — wheel membership alone grants nothing; enable it via a `/etc/sudoers.d/10-wheel` drop-in (`%wheel ALL=(ALL:ALL) ALL`, mode 0440) rather than editing the main file, and validate with `visudo -c`.
2. `systemctl status postgresql latticeops` — both should be active; if PostgreSQL objects are missing, check `journalctl -u latticeops-firstboot`.
3. Run `/opt/latticeops-src/scripts/verify-blackarch.sh`.
4. When ready to update the system itself, replace the archive-pinned mirrorlist with current mirrors and run a full `pacman -Syu` — expect a very large download because the snapshot is from 2023.

## First login and LLM configuration

Open:

```text
http://127.0.0.1:8787
```

Complete the initial password setup in the UI, then configure an LLM provider in **Settings**.

### Cloud LLM

Use the UI settings page to select the provider, model, and API key. This is preferred for secrets because they do not need to be written to the systemd environment file.

### Local Ollama

If Ollama runs on the same host, a typical profile is:

- Provider: `ollama`
- Base URL: `http://127.0.0.1:11434`
- Model: an already downloaded tool-capable model such as `qwen2.5-coder:14b`
- Context window: choose a value the model and GPU/CPU memory can support (the toolkit workflow is compact enough for 32K contexts)

You can also place non-secret defaults in `/etc/latticeops/latticeops.env`; see `/etc/latticeops/latticeops.env` comments. After editing that file:

```bash
sudo systemctl restart latticeops
```

## Browser MCP with system Chromium

The installer configures these defaults in the environment template:

```bash
CHROMIUM=/usr/bin/chromium
PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH=/usr/bin/chromium
PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1
```

Enable the browser MCP server in the LatticeOps UI if it is not already enabled. Use the system Chromium executable `/usr/bin/chromium`; do not download a second browser bundle. The installer also installs the Playwright command-line and MCP packages globally with browser download disabled.

Verify Chromium independently with:

```bash
chromium --headless --no-sandbox --disable-gpu --dump-dom about:blank | head
```

## Host tool index

LatticeOps scans the host and stores a JSON catalog at:

```text
/opt/latticeops/data/host-tools-index.json
```

Agents use the `search_host_tools` host tool rather than guessing package names or wordlist paths. It supports:

- `kind="categories"` — BlackArch category counts;
- `kind="tools"` — package, binary, description, and category search;
- `kind="wordlists"` — SecLists/BlackArch wordlist discovery;
- `kind="capabilities"` — raw-socket and packet-capture capability state.

### Refresh after installing packages

The index is cached for up to 24 hours. Refresh it after installing or removing security tools. These management endpoints require the same JWT as the UI; export it as `TOKEN` after logging in through `/api/auth/login`, then run:

```bash
curl -X POST -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8787/api/tools/host/refresh
```

To also seed newly detected core shell hints without overwriting existing rows:

```bash
curl -X POST -H "Authorization: Bearer $TOKEN" 'http://127.0.0.1:8787/api/tools/host/refresh?seed=1'
```

Equivalent POST body:

```json
{"seed": true}
```

The status endpoint is:

```bash
curl -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8787/api/tools/host/status | jq
```

Installing or upgrading raw-socket packages through pacman triggers the ALPM hook, reapplies file capabilities, and marks the host tool index stale.

## Exploit intelligence mirrors

Pacman-owned copies under `/usr/share/exploitdb`, `/usr/share/nuclei-templates`, and `/usr/share/seclists` are useful fallbacks but can lag upstream. LatticeOps therefore supports a separate root-owned, world-readable rolling mirror at `/opt/exploit-intel`. The mirror is product-independent and never overwrites pacman files.

`sudo scripts/update-exploit-intel.sh --profile full` shallow-syncs these official sources:

| Mirror | Official upstream | Branch |
|---|---|---|
| `exploitdb/` | `https://gitlab.com/exploit-database/exploitdb.git` | `main` |
| `exploitdb-papers/` | `https://gitlab.com/exploit-database/exploitdb-papers.git` | `main` |
| `exploitdb-bin-sploits/` | `https://gitlab.com/exploit-database/exploitdb-bin-sploits.git` | `main` |
| `nuclei-templates/` | `https://github.com/projectdiscovery/nuclei-templates.git` | `main` |
| `seclists/` | `https://github.com/danielmiessler/SecLists.git` | `master` |

The default `standard` profile contains only Exploit-DB core, nuclei-templates, and SecLists. `full` adds the multi-GiB papers and binary archives. A first full sync can download more than 4 GiB and use roughly 10–12 GiB with shallow git metadata plus working trees; later updates are normally incremental.

The updater uses fixed HTTPS upstreams, refuses wrong remotes or locally modified mirrors unless `--force-clean` is explicit, writes `/opt/exploit-intel/manifest.json`, and generates `searchsploit-home/.searchsploit_rc`. It does not execute mirrored exploits, shellcode, binaries, templates, papers, or repository scripts. `blackarch-intel` automatically prefers the mirror and falls back to pacman assets when a mirror is absent. Agents can inspect active paths and freshness through the read-only `blackarch_intel_status` MCP tool.

Manual commands:

```bash
# Full mirror sync and deployment of the updated MCP adapter
sudo scripts/update-exploit-intel.sh --profile full

# Smaller core/templates/wordlists-only sync
sudo scripts/update-exploit-intel.sh --profile standard

# Read-only validation and freshness report
python3 /opt/latticeops-src/scripts/update_exploit_intel.py \
  --root /opt/exploit-intel --profile full --check --json
```

No systemd timer or automatic recurring upstream pull is installed. In-place git updates can make a query exactly during the operator-triggered sync see a briefly inconsistent tree; rerun the query after the sync finishes. Metasploit is intentionally not partially mirrored because modules are coupled to the framework runtime; keep it pacman-managed.

## Raw-socket capabilities

The installer applies least-privilege file capabilities instead of running scanning tools as root:

- `nmap`, `masscan`, `hping3`, `bettercap`, `ettercap`, `naabu`: `cap_net_raw,cap_net_admin,cap_net_bind_service+eip`
- `tcpdump`, `dumpcap`, `arp-scan`: `cap_net_raw,cap_net_admin+eip`

To reapply manually:

```bash
sudo /usr/local/sbin/latticeops-apply-caps
```

Verify as the service user:

```bash
sudo -u latticeops nmap -sS -Pn -p 8787 127.0.0.1
```

Do not give the `latticeops` account sudo access. Agents are instructed never to run interactive sudo.

## Verify the installation

Run:

```bash
sudo scripts/verify-blackarch.sh
```

For custom installations:

```bash
sudo scripts/verify-blackarch.sh \
  --user latticeops \
  --install-dir /opt/latticeops \
  --url http://127.0.0.1:8787
```

The verifier checks PostgreSQL, systemd state, `/api/health`, Python, ripgrep, Node.js, Chromium headless operation, Playwright, `puppeteer-core`, file capabilities, an unprivileged `nmap -sS` loopback scan, host-index statistics, and the absence of passwordless sudo.

## Upgrade

A source-tree upgrade is normally:

```bash
cd /path/to/latticeops
git pull --ff-only
sudo scripts/install-blackarch.sh --yes
```

The installer rebuilds and replaces the binary and refreshes only bundled skill directories, while preserving user-created custom skills in `/opt/latticeops/skills/` and preserving:

- `/opt/latticeops/config.json`
- `/opt/latticeops/data/`
- PostgreSQL roles, databases, and application data
- `/etc/latticeops/latticeops.env` (mode `0640`; existing values are kept unless `--addr` or `--proxy` is explicit)

For a prebuilt binary:

```bash
sudo scripts/install-blackarch.sh --binary /path/to/new/latticeops --yes
```


## VPN pentest egress / OPSEC (Mullvad, WireGuard, OpenVPN)

The repository includes an optional fail-closed egress gate in `deploy/opsec/` for hosts that use a VPN tunnel (such as Mullvad, WireGuard `wg0`, or OpenVPN `tun0`) during authorized testing. It is intentionally **dormant** until explicitly activated. Before the VPN tunnel is connected and the gate is activated, there is no OS-level home-IP protection.

The Mullvad Linux app does not support inverse split tunneling. While the app is connected, it routes the whole host through Mullvad; it can only exclude selected applications, not include only LatticeOps/ScopeWeaver. The operational model here is therefore simple: connect your VPN for pentest sessions, and use the dedicated service-user gate to ensure the testing service can never fall back to the direct home connection.

### What the gate does

When activated, the gate applies only to the configured target service user(s) (`TARGET_USERS`, defaulting to existing accounts among `latticeops` and legacy `scopeweaver`; operators in dev setups can also target e.g. `operator` or a custom install user via `--users` or `/etc/pentest-egress/target-users`). Personal traffic belonging to other users is not controlled by it. Target service user(s) may use:

1. **loopback (`oifname "lo"`)** for local control-plane services (UI on `8787`, PostgreSQL on `5432`, local capture proxy, and bridges) — **with `DNS_LOCKDOWN=1` (enabled by default)** blocking `udp/tcp` port `53` on `lo` (such as `127.0.0.53` `systemd-resolved` or `127.0.0.1` stub resolvers) unless explicitly exempted via `DNS_EXEMPT_CIDRS` / `/etc/pentest-egress/dns-exempt-cidrs` so target DNS queries cannot leak off-VPN through a root-owned stub resolver;
2. **the configured or auto-detected VPN tunnel interface** (`VPN_IFACE` / `--iface` / `/etc/pentest-egress/tunnel-interface`), supporting `wg0-mullvad`, `wg0`, `tun0`, `mullvad`, or `"auto"` (which selects an active `UP` non-loopback `wg*` / `mullvad*` / `tun*` / `tap*` / `ppp*` tunnel with a routable non-link-local IP, prioritizing `wg0-mullvad`);
3. **explicitly allowlisted local/lab subnets (`ALLOW_LOCAL_CIDRS`)**: `STRICT_RFC1918=1` is enabled by default so `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, and `fc00::/7` do **not** unconditionally bypass the VPN (preventing leaks to VPN-internal corporate ranges). Add specific local Docker/Podman/lab subnets via `ALLOW_LOCAL_CIDRS` / `--allow-local-cidrs` (e.g. `172.17.0.0/16`), or pass `--no-strict-rfc1918` (`STRICT_RFC1918=0`) for general home-lab access. Direct port-53 DNS outside the tunnel is always rejected.

All other service-account egress is rejected. Raw sockets, UDP, ICMP, child scanners, browser automation, and cloud LLM requests all inherit the same service-user boundary. This is why the gate is preferable to relying only on HTTP/SOCKS proxy environment variables, which many scanners ignore or cannot use. In addition, LatticeOps supports an application-level **VPN-only work mode** (`vpn_only_mode`) in **Settings** (`GET /api/vpn/status`, `POST /api/vpn/verify`) that fails closed before launching or expanding non-loopback tasks when the tunnel is down.

### Install-time state

The helper scripts are installed in a prepared but dormant state:

- `/usr/local/sbin/pentest-egress-gate`
- `/usr/local/sbin/pentest-egress-activate`
- `/usr/local/sbin/pentest-egress-verify`
- `/etc/systemd/system/pentest-egress-gate.service`

Dormant means the enforce marker `/etc/pentest-egress/enforce` is absent and no `inet pentest_opsec` nftables table is loaded. Do not interpret installation as active protection.

### Activate after the VPN tunnel is ready

For Mullvad (or bring up your `wg0` / `tun0` WireGuard/OpenVPN tunnel):

```bash
mullvad lan set allow       # optional, needed if ALLOW_LOCAL_CIDRS / home-lab targets are used
mullvad connect
mullvad status
sudo pentest-egress-activate
sudo pentest-egress-verify
```

To pin a specific interface, user list, or local lab subnet during activation:

```bash
sudo pentest-egress-activate --iface wg0 --users latticeops --allow-local-cidrs 172.17.0.0/16
```

The activation command creates `/etc/pentest-egress/enforce`, persists any CLI configuration overrides under `/etc/pentest-egress/`, loads the dedicated `inet pentest_opsec` table, and enables boot-time restoration. It does not modify Mullvad's own `inet mullvad` table, routes, or account settings.

You can also write configuration files directly under `/etc/pentest-egress/` before activating:

- `/etc/pentest-egress/tunnel-interface` (e.g. `wg0-mullvad`, `wg0`, `tun0`, or `auto`)
- `/etc/pentest-egress/target-users` (e.g. `latticeops` or `operator`)
- `/etc/pentest-egress/allow-local-cidrs` (e.g. `172.17.0.0/16,192.168.50.0/24`)
- `/etc/pentest-egress/strict-rfc1918` (`1` default, `0` for broad RFC1918 home-lab bypass)
- `/etc/pentest-egress/dns-lockdown` (`1` default, `0` to allow loopback DNS)
- `/etc/pentest-egress/dns-exempt-cidrs` (optional loopback IP/CIDR of a tunnel-bound local DNS forwarder)

### Optional host-wide lockdown

Mullvad also provides a host-wide lockdown mode:

```bash
mullvad lockdown-mode set on
```

This blocks all host internet traffic while disconnected, not just testing-service traffic. It is stricter, but it is not required for the service-user gate and may be undesirable on a mixed-use home machine.

### Verification and shutdown checks

After connecting your VPN and activating the gate:

```bash
ip -brief addr show
sudo nft list table inet pentest_opsec
sudo pentest-egress-verify
```

`pentest-egress-verify` runs offline configuration and rule checks only and never initiates external network traffic by default. To run an explicit benign external probe (`https://example.com/`) as the target service user (which should fail closed when the tunnel is down and succeed only through the tunnel when connected), pass `--probe` explicitly:

```bash
sudo pentest-egress-verify --probe
```

The loopback health endpoint must remain available:

```bash
curl http://127.0.0.1:8787/api/health
```

To remove enforcement intentionally:

```bash
sudo /usr/local/sbin/pentest-egress-gate disable
```

### Mullvad API reachability

The egress gate does not affect the root-owned `mullvad-daemon`, even when activated. If the app cannot log in because `api.mullvad.net` or `mullvad.net` is unreachable from the local network, use the app's **Settings → API access** view to test Direct, Mullvad Bridges, and other built-in access methods. ISP/router blocking of Mullvad infrastructure is a network-egress problem, not a service-user gate problem.

### Operational caveats

- A VPN can hide the residential IP from targets, but it does not make activity inherently anonymous or authorized.
- Cloud LLM providers still see prompts, artifacts, and API-key identity even when network traffic exits through the tunnel. Use local models or engagement-appropriate credentials when that exposure matters.
- WireGuard and TUN tunnels carry IP traffic, so raw scans can traverse them, unlike HTTP/SOCKS application proxies. Scanner behavior through tunnels can still be noisy, rate-limited, or fragile; failure is preferable to direct leakage.
- With `DNS_LOCKDOWN=1` (the default), hostnames that rely on `127.0.0.53` (`systemd-resolved`) or a LAN resolver cannot resolve via loopback while enforcement is active. Configure `/etc/resolv.conf` to point at a tunnel-routed DNS server (e.g. Mullvad's tunnel DNS) or use IP literals.
- Behavioral fingerprinting remains possible through scan timing, tool selection, authentication artifacts, browser fingerprints, reports, and reused infrastructure. Rotating an exit IP is not a complete OPSEC strategy.

## Operations and troubleshooting

### Service logs

```bash
journalctl -u latticeops -xe
journalctl -u latticeops -f
```

### Service restart

```bash
sudo systemctl restart latticeops
systemctl status latticeops
```

### PostgreSQL failed to start

Check:

```bash
systemctl status postgresql
ls -la /var/lib/postgres/data
journalctl -u postgresql -xe
```

The installer initializes the cluster only when `/var/lib/postgres/data/PG_VERSION` is absent. Do not delete an existing cluster unless you have backups and intentionally want a clean database.

### Health check fails

Confirm the service and listening address:

```bash
systemctl status latticeops
ss -ltnp | grep 8787
curl -v http://127.0.0.1:8787/api/health
```

If you changed `LATTICEOPS_ADDR`, use the same host and port in the URL.

### Chromium or Playwright fails

Check the environment file and executable path:

```bash
ls -l /usr/bin/chromium
grep -E 'CHROMIUM|PLAYWRIGHT' /etc/latticeops/latticeops.env
sudo scripts/verify-blackarch.sh
```

BlackArch/Arch package upgrades can replace Chromium. Reinstall with `sudo pacman -S chromium` if missing.

### Tool missing from `search_host_tools`

1. Confirm the package is installed: `pacman -Qi <package>`.
2. Refresh the index with an authorized `POST` to `/api/tools/host/refresh`.
3. Inspect status with an authorized `GET` to `/api/tools/host/status`.
4. For capability-sensitive tools, run `sudo /usr/local/sbin/latticeops-apply-caps` and refresh again.

### Capability check fails after a package upgrade

Pacman replaces binaries and can discard file capabilities. The ALPM hook should normally reapply them. Manually run:

```bash
sudo /usr/local/sbin/latticeops-apply-caps
getcap $(readlink -f /usr/bin/nmap)
```

Then refresh the host index.

### Proxy-aware tools do not appear in recorded traffic

Different tools use different proxy flags. The bundled `blackarch-toolkit` skill contains the routing matrix. Examples: `sqlmap --proxy="$HTTP_PROXY" --batch`, `ffuf -x "$HTTP_PROXY"`, `nuclei -proxy "$HTTP_PROXY"`, and `httpx -http-proxy "$HTTP_PROXY"`. Tools without native proxy support may need `proxychains4`; raw sockets, ICMP, and UDP do not traverse HTTP proxies.
