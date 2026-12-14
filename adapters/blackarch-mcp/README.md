# BlackArch Intelligence MCP

`blackarch-intel` is a read-only, zero-dependency Python stdio MCP server for LatticeOps/Norma. It exposes local BlackArch intelligence assets without installing packages, modifying the host, or executing exploit/vulnerability checks.

## Tools

- `blackarch_searchsploit` — structured local Exploit-DB search by query or CVE using `searchsploit -j`.
- `blackarch_nuclei_templates` — fast metadata search over local nuclei YAML templates by query, category, and severity.
- `blackarch_wordlists` — indexed lookup of installed web, DNS, password, username, fuzzing, payload, and webshell wordlists.
- `blackarch_net_interfaces` — read-only IPv4 interface, route, and neighbor discovery via `ip -j`.
- `blackarch_intel_status` — active intelligence roots, upstream/pacman source selection, generated SearchSploit config state, and mirror commit/freshness metadata.

All tools return JSON serialized inside standard MCP text content. Invalid input and execution failures return `isError: true` without terminating the stdio loop.

## Transport

The server speaks newline-delimited JSON-RPC 2.0 on stdin/stdout, matching Norma's MCP client:

1. `initialize`
2. `notifications/initialized` notification
3. `tools/list`
4. `tools/call`

## Security properties

- No `shell=True`; subprocess arguments are arrays.
- Search terms beginning with `-` are rejected to prevent flag injection.
- Nuclei template categories are restricted to safe directory names; traversal is rejected.
- The server never writes scan artifacts and never executes nuclei templates, exploits, or network attacks.
- Binary/image files are skipped during wordlist discovery.

## Environment overrides for tests

- `SEARCHSPLOIT_BIN`
- `NUCLEI_TEMPLATES_DIR`
- `WORDLIST_ROOTS` (comma-separated)
- `IP_BIN`
- `EXPLOIT_INTEL_ROOT` (defaults to `/opt/exploit-intel`)

## Upstream exploit-intelligence mirrors

The adapter prefers the root-owned rolling mirror at `/opt/exploit-intel` when it exists:

- `exploitdb/` — official Exploit-DB GitLab mirror
- `exploitdb-papers/` — optional Exploit-DB papers archive
- `exploitdb-bin-sploits/` — optional Exploit-DB binary archive, data only
- `nuclei-templates/` — official ProjectDiscovery template mirror
- `seclists/` — official SecLists mirror
- `searchsploit-home/.searchsploit_rc` — generated configuration used only by the pacman `searchsploit` executable
- `manifest.json` — commit, branch, sync-time, and validation metadata

If a mirror is absent, the adapter falls back to the pacman-owned `/usr/share` asset. Pacman files are never overwritten. Mirrored exploits, binaries, shellcode, papers, and templates are data inputs only; neither the updater nor this MCP executes them.

Manual operator update:

```bash
sudo scripts/update-exploit-intel.sh --profile full
```

Use `--profile standard` to omit the multi-GiB papers and binary archives. No systemd timer or other automatic update is installed.

## LatticeOps registration

The root setup script registers:

```json
{
  "name": "blackarch-intel",
  "transport": "stdio",
  "command": "/usr/bin/python3",
  "args": ["/opt/latticeops-src/adapters/blackarch-mcp/server.py"],
  "env": {},
  "enabled": true
}
```

## Tests

```bash
python3 -m unittest discover -s adapters/blackarch-mcp -v
```

The suite uses deterministic temp fixtures and also performs a read-only smoke test against the real BlackArch host assets.
