---
name: lan-recon
description: Use for LAN/router/embedded-device discovery, service fingerprinting, protocol enumeration, and safe non-destructive vulnerability auditing on explicitly in-scope local targets.
mcps: blackarch-intel
---

# LAN Reconnaissance

Use this skill only for in-scope local-network assessment. Prefer passive/read-only evidence first, scan narrowly, preserve artifacts, and never disrupt network availability.

## 1. Interface and neighbor discovery

Establish the local network context before scanning:

- Use `mcp_search` + `mcp_exec` (`await mcp.blackarch_intel.blackarch_net_interfaces({})`) or `ip -4 addr show` and `ip -4 route show` to identify interfaces, IPv4 CIDRs, gateways, and neighbor entries. Discover MCP tool schemas with `mcp_search` and invoke them with `mcp_exec`.
- Record the exact in-scope CIDRs and exclusions. Do not scan outside the in-scope range.

## 2. Host discovery

Choose the least disruptive method appropriate to the network:

- `arp-scan --localnet` for local-layer host discovery.
- `fping -a -g <cidr>` for concise live-host discovery.
- `nmap -sn <cidr>` when ARP/ICMP/host-discovery behavior needs Nmap's correlation.

Save output under the task workspace, for example `scans/lan-discovery.txt`.

## 3. Fast port and service discovery

Start fast, then validate with targeted Nmap:

1. Use `naabu` or `rustscan` for initial TCP port discovery on confirmed in-scope hosts.
2. Follow with targeted service fingerprinting, for example:
   `nmap -sS -sV -sC -oA scans/nmap-<host> <host>`
3. The service environment sets `NMAP_PRIVILEGED=1`, so capability-backed SYN scans work without root. Remain within rate and scope limits.

## 4. Non-intrusive LAN protocol enumeration

Use protocol-specific evidence collection only for responsive in-scope services:

- mDNS: `avahi-browse -a -t -r`
- NetBIOS: `nbtscan <host-or-cidr>`
- SMB: `smbclient -L //<host>` or `enum4linux-ng <host>` for read-only enumeration
- SNMP: read-only community/public information with `snmpwalk` or fast discovery with `onesixtyone`
- HTTP/TLS: `httpx`, `whatweb`, `sslscan`, or `tlsx`; inspect discovered web admin UIs read-only with the browser MCP via `mcp_exec` (`await mcp.browser.browser_navigate({url})` and `await mcp.browser.browser_snapshot({})`, discovering schemas with `mcp_search(server="browser")`) when page behavior or authentication workflow evidence matters rather than stopping at curl/NVD loops

Avoid brute force, password guessing, account lockout, and write operations.

## 5. Targeted safe vulnerability checks

Correlate versions before testing:

1. Use `mcp.blackarch_intel.blackarch_nuclei_templates` (via `mcp_exec`) to discover exact matching local template paths.
2. Run only narrowly scoped, relevant safe templates, for example:
   `nuclei -t <exact-path> -severity info,low,medium,high -proxy "$HTTP_PROXY" -u <target>`
3. Prefer safe NSE categories (`--script=safe,default`) or safe checks the task calls for.
4. Use `mcp.blackarch_intel.blackarch_searchsploit` (via `mcp_exec`) for version/CVE correlation. Treat exploit availability as intelligence, not a directive to exploit.
5. Do not run disruptive, crashing, credential-changing, or exploit modules unless the task calls for them.

## 6. Evidence write-back and guardrails

- `$HTTP_PROXY` (`http://127.0.0.1:8788`) is LatticeOps's recording proxy. Seeing `HTTP/1.1 200 Connection Established` for an HTTPS CONNECT is expected. Do not pass `--noproxy '*'` for in-scope HTTP(S) target probes, or traffic evidence will not be recorded.
- Use `insert_assets` for verified live hosts, services, domains, and network assets.
- Do not insert `.local` mDNS hostnames as separate `root_domain` assets. Attach them to the host IP asset's `bound_domains` or record them as a `subdomain` with A/AAAA IP records.
- Use `record_fact` for concise evidence-backed facts.
- Use `report_finding` only when evidence verifies impact or exposure; include commands, affected asset, severity rationale, and artifact paths.
- Preserve machine-readable scan output in the task workspace and summarize rather than pasting large output.

Strict anti-disruption guardrails:

- No ARP spoofing or man-in-the-middle positioning.
- No credential brute-forcing or password spraying.
- No denial-of-service, fuzzing against fragile infrastructure, or high-rate scanning.
- No exploitation, privilege escalation, lateral movement, credential dumping, or persistence unless the task calls for them.
- Never launch GUI desktop binaries (such as `kdeconnect-app`, `kdeconnect-settings`, or Qt/X11 tools) from headless worker shells. Inspect local services with `ss`, `pacman -Q`, process metadata, or CLI flags only.
