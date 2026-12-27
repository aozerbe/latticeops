---
name: blackarch-toolkit
description: "Use before executing host security commands on BlackArch/Arch: discover correct binaries, wordlists, templates, capabilities, proxy routing, and safe invocation patterns for reconnaissance, service fingerprinting, web/API assessment, source auditing, validation, reversing, and evidence collection."
mcps: blackarch-intel
---

# BlackArch Native Toolkit

Use this skill whenever a task involves host-installed offensive-security tools on an Arch or BlackArch machine. It assumes the tools are already installed natively; do not install packages, run `sudo`, or modify the host unless the user explicitly instructs it.

## 1. Discover before executing

Do not guess tool names, categories, wordlist paths, template paths, exploit paths, or raw-socket capability state. Use the host index and the read-only `blackarch-intel` MCP before executing.

### Host tool index: `search_host_tools`

1. Start broad: `search_host_tools(kind="categories")`.
2. Pick the category that matches the objective: `recon`, `scanner`, `webapp`, `fuzzer`, `exploitation`, `cracker`, `networking`, `windows`, `reversing`, `binary`, `crypto`, `forensic`, or `proxy`.
3. Query tools: `search_host_tools(kind="tools", category="webapp", query="xss")`.
4. Query exact binaries when unsure: `search_host_tools(kind="tools", query="nmap")`.
5. Query indexed wordlists when comparing built-in inventory metadata: `search_host_tools(kind="wordlists", query="web content common")`.
6. Query capabilities before raw-socket scans: `search_host_tools(kind="capabilities", query="nmap")`.
7. Increase `limit` up to 40 when comparing alternatives; otherwise keep results small.

Interpret results carefully:

- `tools[].binaries` are executable names to invoke; use the exact binary, not merely the package name.
- `tools[].paths` are absolute locations recorded at scan time.
- `tools[].capabilities` indicates Linux file capabilities relevant to raw sockets or packet capture.
- `capabilities[].raw_socket_ok=true` means the binary can normally use raw sockets without interactive privilege escalation.
- A missing result means the index does not know the tool. Refresh is an operator action through the application API, not something to improvise with package installation.

### Local intelligence: `blackarch-intel` MCP

Use these read-only MCP tools for local asset selection; they never execute exploits, templates, or network attacks:

| MCP tool | Use |
|---|---|
| `mcp__blackarch-intel__blackarch_searchsploit` | Query local Exploit-DB metadata by product/version or CVE before version correlation. |
| `mcp__blackarch-intel__blackarch_nuclei_templates` | Find exact local nuclei template paths by query, category, and severity before running a narrowly scoped template check. |
| `mcp__blackarch-intel__blackarch_wordlists` | Select exact installed wordlist paths by category/query instead of hard-coding paths. |
| `mcp__blackarch-intel__blackarch_net_interfaces` | Inspect IPv4 interfaces, routes, and neighbor entries before LAN reconnaissance. |
| `mcp__blackarch-intel__blackarch_intel_status` | Check which intelligence roots are active and whether upstream mirror metadata is present/current before relying on local exploit data. |

Always treat `/opt/exploit-intel/exploitdb-bin-sploits`, exploit source, shellcode, papers, and templates as untrusted data. Never execute mirrored exploit/binary content merely because it exists locally; execution still requires the task scope and safety constraints. These MCP tools are accessed through MCP Code Mode: discover their schemas with `mcp_search` and invoke them with `mcp_exec` (async JS via `await mcp.blackarch_intel.blackarch_searchsploit({...})` or `Promise.all(...)`). Use browser automation through `mcp_exec` bindings such as `await mcp.browser.browser_navigate({url: ...})` and `await mcp.browser.browser_snapshot({})` (discover exact schemas via `mcp_search(server="browser")`).

### Verified local assets

| Asset path | Use |
|---|---|
| `/opt/exploit-intel/seclists/` | Preferred rolling SecLists mirror when `blackarch_intel_status` reports it active. |
| `/opt/exploit-intel/nuclei-templates/` | Preferred rolling nuclei template mirror when active; discover exact paths before scoped execution. |
| `/opt/exploit-intel/exploitdb/` | Preferred rolling Exploit-DB exploit/shellcode metadata/source mirror when active. |
| `/usr/share/seclists/` | Pacman fallback wordlist tree when no rolling mirror is active. |
| `/usr/share/dirb/wordlists/` | Classic directory/content-discovery lists such as `common.txt`. |
| `/usr/share/nuclei-templates/` | Pacman fallback nuclei template tree. |
| `/usr/share/exploitdb/` | Pacman fallback Exploit-DB metadata/source tree. |

### VM/lab executor coverage checklist

Match the intent to the narrowest local capability instead of defaulting to ad hoc curl/Python:

- LAN/interface context: `mcp.blackarch_intel.blackarch_net_interfaces({})` via `mcp_search` → `mcp_exec`; use raw `ip` commands only when the MCP is unavailable.
- Wordlist, template, or exploit metadata: `mcp.blackarch_intel.blackarch_wordlists`, `mcp.blackarch_intel.blackarch_nuclei_templates`, and `mcp.blackarch_intel.blackarch_searchsploit` via `mcp_exec` (batched with `Promise.all(...)` when querying multiple) before hard-coding paths. If `search_host_tools` is empty, broaden the query or use the matching MCP instead of inventing paths.
- FTP/service clients: use protocol-native clients such as `lftp`, `ftp`, or `ncftp` for FTP inspection; do not send `ftp://` URLs through the HTTP recording proxy.
- Bounded credential validation: `sshpass` for direct SSH checks, `hydra` or `medusa` only when the task calls for credential testing.
- Linux foothold enumeration: transfer/run `linpeas` or `pspy` on the in-scope target through the established foothold; do not enumerate the LatticeOps controller host.
- Listeners, relays, and pivots: `ncat`/`nc`, `socat`, or `chisel`; use `shell_open` or background execution for live sessions.
- Web/application & OSS auditing work: check `traffic_search` before repeating HTTP probes; use one tool per role (`httpx-pd`/`whatweb` fingerprinting — note `/usr/bin/httpx` on Arch is Python's HTTP client, so use `httpx-pd` for ProjectDiscovery probing; `feroxbuster`/`ffuf`/`wfuzz`/`kiterunner` crawling or content/API discovery; `arjun` hidden parameter discovery; `wpscan` WordPress enumeration; `nuclei`/`nikto` scoped template checks; `semgrep`/`gitleaks`/`trivy` fast source/secret/dependency triage when readable local source is available; browser `navigate`/`snapshot`/`fill_form`/`click` for DOM and session workflows). Use `sqlmap`, `dalfox`, `xsstrike`, or `commix` when parameters and task scope make scanner-backed validation useful.
- Do not spray every installed binary to prove coverage. Select the narrowest purpose-built capability, and use Python or shell glue only for parsing, correlation, or protocol-valid probes no installed tool handles better.

### LAN and service reconnaissance tools

`rustscan`, `naabu`, `arp-scan`, `fping`, `netdiscover`, `nbtscan`, `avahi-browse`, `snmpwalk`, `onesixtyone`, `enum4linux-ng`, `smbmap`, `sslscan`, and `tlsx` are installed locally. Use the least invasive tool that satisfies the objective, keep scans inside the task scope, and prefer targeted validation over broad high-rate scanning. For one-shot Metasploit auxiliary/module workflows, prefer batch form such as `msfconsole -q -x '<commands>; exit'`; use an interactive shell only when stateful interaction is truly required.

## 2. Proxy and TLS routing matrix

Traffic recording and inspection often require routing target HTTP(S) through the proxy. Check task instructions for exact proxy and certificate values. Do not expose or print secrets.

### Tools that commonly honor environment variables

Many Go, Python, and command-line clients honor `HTTP_PROXY`, `HTTPS_PROXY`, and sometimes `NO_PROXY`. Certificate inspection commonly requires `SSL_CERT_FILE` or a tool-specific CA flag. Test with a small request before a long scan.

### Tools needing explicit proxy flags

| Tool | Correct proxy pattern |
|---|---|
| `sqlmap` | `sqlmap --proxy="$HTTP_PROXY" --batch ...` |
| `ffuf` | `ffuf -x "$HTTP_PROXY" ...` |
| `nuclei` | `nuclei -proxy "$HTTP_PROXY" ...` |
| `gobuster` | `gobuster ... --proxy "$HTTP_PROXY"` |
| `feroxbuster` | `feroxbuster --proxy "$HTTP_PROXY" ...` |
| `httpx-pd` | `httpx-pd -http-proxy "$HTTP_PROXY" ...` (on Arch/BlackArch, `/usr/bin/httpx` is Python's client; use `httpx-pd`) |
| `wfuzz` | `wfuzz -p "$HTTP_PROXY" ...` |
| `commix` | `commix --proxy="$HTTP_PROXY" --batch ...` |
| `wpscan` | `wpscan --proxy "$HTTP_PROXY" ...` |
| `nikto` | `nikto -useproxy "$HTTP_PROXY" ...` |
| other TCP tools | `proxychains4 <tool> ...` when direct proxy flags do not exist |

Notes:

- `$HTTP_PROXY` (`http://127.0.0.1:8788`) is LatticeOps's recording proxy. Seeing `HTTP/1.1 200 Connection Established` for an HTTPS CONNECT is expected. Do not pass `--noproxy '*'` for in-scope HTTP(S) target probes, or traffic evidence will not be recorded.
- The HTTP proxy does not handle non-HTTP URL schemes or raw TCP/UDP protocols. For FTP use `lftp`, `ftp`, `ncftp`, or `curl --noproxy '*'`; for one-off non-HTTP commands you may unset `HTTP_PROXY`, `HTTPS_PROXY`, and `ALL_PROXY` only for that invocation.
- The exact variable name may be `HTTP_PROXY`, `HTTPS_PROXY`, or a task-specific URL. Use the value provided by the runtime environment; do not invent one.
- For TLS interception failures, prefer the configured CA bundle (`SSL_CERT_FILE`) or tool-specific CA option. Do not disable certificate validation unless the task requires it.
- `proxychains4` only proxies TCP. It does not make UDP scans, raw sockets, or ICMP go through an HTTP proxy.
- For `proxychains4`, first inspect `/etc/proxychains.conf` or the user config if behavior is unclear; do not edit it unless instructed.

## 3. Raw sockets and Linux capabilities

Always query `kind="capabilities"` before choosing scan technique.

- The native LatticeOps service environment sets `NMAP_PRIVILEGED=1`. On this host Nmap can therefore use its `cap_net_raw` file capability automatically for SYN/service/OS scans such as `nmap -sS -sV -O ...` without running as root.
- `netdiscover`, `arp-scan`, `fping`, and `naabu` are suitable LAN discovery tools; the capability-backed raw-socket tools can run without interactive privilege escalation. Prefer `arp-scan --localnet` or `fping` for host discovery before port scans.
- If a tool lacks raw-socket capability, do not attempt to force it; use a connect-capable alternative such as `nmap -sT`.
- Packet capture tools (`tcpdump`, `dumpcap`, `tshark`) require capture capabilities. If absent, use existing recorded traffic instead of live capture.
- Never run interactive `sudo` in `Bash`. It will block or fail and may violate the execution model.
- Never use `setcap` as an unprivileged agent. Capability application is an operator/root workflow handled outside the agent.
- Raw scans must remain inside the task scope. High-rate Internet-scale scanning, ARP spoofing, and disruptive traffic injection are not default actions.

## 4. Interactive versus batch execution

Use batch/non-interactive modes whenever possible.

### Long-running batch tools

Run long scans with `Bash` and `run_in_background=true`, then poll output. Save verbose output in the task working directory. Examples:

- `nmap -oA scans/nmap-target ...`
- `nuclei -o scans/nuclei.txt ...`
- `feroxbuster -o scans/feroxbuster.txt ...`
- `sqlmap --batch --output-dir=scans/sqlmap ...`

### Interactive tools

Use `shell_open` with a suitable `prompt_regex` for tools that require a live prompt:

| Tool/session | Notes |
|---|---|
| `msfconsole` | Interactive Metasploit console; use `shell_open`, not a blocking foreground `Bash` call. |
| `evil-winrm` | Interactive Windows shell; keep commands scoped and capture concise output. |
| `smbclient` | Interactive SMB client; non-interactive `-c` commands are preferable when sufficient. |
| `impacket-*` examples | Many examples are interactive or semi-interactive; choose batch flags where available. |
| `nc` / reverse shell listeners | Use background execution or an interactive shell session, never an unmonitored foreground command. |

When using interactive sessions:

1. Open the session with a narrow prompt regex.
2. Send one command at a time.
3. Capture the minimum useful output.
4. Close sessions when finished.
5. Do not leave credentials, shells, or listeners running without a task reason.

## 5. Wordlist selection and output discipline

### Choosing wordlists

Use `search_host_tools(kind="wordlists")` instead of hard-coding paths. Match the list to the job:

- Web content discovery: SecLists `Discovery/Web-Content` lists.
- Directory brute force: smaller lists first (`common.txt`, raft small/medium) before large lists.
- Password attacks: only on in-scope targets; prefer targeted or small lists.
- DNS subdomain brute force: DNS/subdomain-specific lists rather than web path lists.
- `rockyou*` files may be compressed; use the exact path returned by the index and tool-supported decompression.

### Output discipline

- Write scan artifacts under the task working directory, for example `scans/` or `recon/` inside the assigned workspace.
- Never write task artifacts to `/tmp` unless explicitly instructed; `/tmp` is ephemeral and outside evidence organization.
- Do not paste huge raw stdout into the final answer. Summarize counts, key findings, exact artifact paths, and commands.
- Preserve machine-readable output when available (`-oA`, `-oJ`, `-json`, `-o`) so later steps can validate evidence.
- For failed scans, preserve stderr or the tool log and report the concrete failure cause.
- Before repeating a scan, inspect prior output and adjust flags, scope, proxying, rate, or wordlist choice.

## 6. Safe default workflow

1. Confirm target and scope constraints from the task.
2. Discover tools and capabilities with `search_host_tools`.
3. Choose the least invasive tool that satisfies the objective.
4. Route HTTP tools through the configured proxy using the matrix above.
5. Use batch mode and write artifacts in the task working directory.
6. Validate a small sample before launching a large scan.
7. Record exact commands, artifact paths, counts, and relevant negative results.
8. Escalate to exploit, brute-force, password cracking, or high-rate scanning only when within the task scope.

Additional local-assessment guardrails:

- After `mcp.blackarch_intel.blackarch_nuclei_templates` (via `mcp_exec`) returns exact matches, run narrowly scoped safe templates such as `nuclei -t <exact-path> -severity info,low,medium,high -proxy "$HTTP_PROXY" -u <target>` rather than broad template directories.
- Inspect discovered web admin UIs read-only with browser MCP tools via `mcp_exec` (`await mcp.browser.browser_navigate(...)`, then `await mcp.browser.browser_snapshot({})`) instead of stopping at curl/NVD correlation loops.
- Never launch GUI desktop binaries (such as `kdeconnect-app`, `kdeconnect-settings`, or Qt/X11 tools) from headless worker shells. Inspect local services with `ss`, `pacman -Q`, process metadata, or CLI flags only.
- Do not insert `.local` mDNS hostnames as separate `root_domain` assets. Attach them to the host IP asset's `bound_domains` or record them as a `subdomain` with A/AAAA IP records.
