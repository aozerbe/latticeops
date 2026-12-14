#!/usr/bin/env python3
"""Summarize LatticeOps task tool utilization without storing or printing command text.

The report is intentionally dimension-only: skill loads, catalog/MCP tool counts,
and executable binary names recovered from worker command inputs. It never prints
shell commands, arguments, target output, tokens, or evidence content.
"""

import argparse
import json
import os
import re
import shlex
import sys
from collections import Counter

HEREDOC_START = re.compile(r"<<-?\s*['\"]?([A-Za-z_][A-Za-z0-9_]*)['\"]?")
ASSIGNMENT = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*=")
SHELL_BUILTINS = {
    "cd", "pwd", "echo", "printf", "test", "[", "export", "set", "unset", "local",
    "readonly", "shift", "umask", "wait", "trap", "exec", "eval", "source", ".",
    "if", "then", "else", "elif", "fi", "for", "while", "until", "do", "done", "case", "esac",
}
WRAPPER_COMMANDS = {"sudo", "env", "command", "timeout", "nice", "ionice", "time", "nohup", "setsid", "proxychains4", "proxychains", "sshpass"}
WRAPPER_OPTION_VALUES = {
    "sudo": {"-u", "--user", "-g", "--group", "-h", "--host", "-p", "--prompt", "-C", "--close-from", "-T", "--command-timeout", "-D", "--chdir", "-R", "--role", "-t", "--type"},
    "ssh": {"-b", "-c", "-D", "-E", "-e", "-F", "-I", "-i", "-J", "-L", "-l", "-m", "-O", "-o", "-p", "-Q", "-R", "-S", "-W", "-w"},
    "sshpass": {"-p", "-f", "-d", "-P", "-o"},
    "timeout": {"-s", "--signal", "-k", "--kill-after"},
    "nice": {"-n", "--adjustment"},
    "ionice": {"-c", "-n", "-p"},
    "env": {"-u", "--unset", "-C", "--chdir", "-S", "--split-string"},
    "proxychains4": {"-f"},
    "proxychains": {"-f"},
}

# Executable telemetry is a bounded inventory, not arbitrary token extraction.
# Bash input can contain scripts, endpoint names, identifiers, and binary data;
# only these known operational/security executables are counted so sensitive text
# cannot leak into a utilization report as a fake executable name.
TRACKED_BINARIES = {
    "python", "python2", "python3", "curl", "wget", "git", "jq", "cat", "openssl", "lftp", "ftp", "ncftp",
    "sqlite3", "ss", "ip", "lsof", "ps", "file", "base64", "tar", "gzip", "gunzip",
    "unzip", "scp", "ssh-keygen", "npx", "node", "playwright-cli",
    "nmap", "masscan", "rustscan", "naabu", "nuclei", "searchsploit", "dig", "host", "whois",
    "hping3", "tcpdump", "dumpcap", "sslscan", "tlsx", "fpdns", "arp-scan", "fping",
    "netdiscover", "nbtscan", "avahi-browse", "snmpwalk", "onesixtyone", "enum4linux-ng",
    "smbmap", "rpcclient", "ldapsearch", "bettercap", "mitmproxy", "responder",
    "gau", "waybackurls", "dirsearch", "medusa", "bloodhound-python",
    "subfinder", "amass", "httpx", "dnsx", "whatweb", "wafw00f", "ffuf", "feroxbuster",
    "gobuster", "nikto", "sqlmap", "dalfox", "wpscan", "katana", "hydra", "john", "hashcat",
    "msfconsole", "nxc", "netexec", "crackmapexec", "evil-winrm", "impacket-secretsdump",
    "secretsdump.py", "smbclient", "socat", "proxychains4", "proxychains", "chisel", "sshpass",
    "linpeas", "pspy", "ncat", "nc", "ssh", "ssh-keyscan",
    "radare2", "r2", "rabin2", "readelf", "strings", "xxd", "binwalk", "msfvenom",
    "qemu-mipsel", "qemu-mipsel-static", "sh", "bash",
}

SHELL_HINT_COMMAND = re.compile(r"\(command:\s*([^)]+)\)")


def shell_hint_binary(key: str, description: str) -> str:
    match = SHELL_HINT_COMMAND.search(description or "")
    return (match.group(1).strip() if match else key).lower()


def heredoc_start(line: str):
    """Return an unquoted here-doc operator match in one shell line, if any."""
    quote = ""
    escaped = False
    i = 0
    while i < len(line):
        ch = line[i]
        if quote:
            if quote == '"' and escaped:
                escaped = False
            elif quote == '"' and ch == "\\":
                escaped = True
            elif ch == quote:
                quote = ""
            i += 1
            continue
        if ch in "'\"`":
            quote = ch
            i += 1
            continue
        if ch == "<" and i + 1 < len(line) and line[i + 1] == "<":
            return HEREDOC_START.search(line, i)
        i += 1
    return None


def strip_heredoc_bodies(command: str) -> str:
    """Remove here-doc bodies while retaining the command that launched them."""
    out = []
    pending_marker = ""
    for line in command.splitlines():
        if pending_marker:
            if line.strip() == pending_marker:
                pending_marker = ""
            continue
        match = heredoc_start(line)
        if match:
            pending_marker = match.group(1)
            out.append(line[: match.start()])
            continue
        out.append(line)
    return "\n".join(out)


def shell_script_heredoc_bodies(command: str) -> list[str]:
    """Extract here-doc bodies that are shell scripts rather than evidence payloads.

    Workers commonly write a temporary `*.sh` helper and execute it in the same
    Bash call. Python/JSON/text here-docs remain evidence and are not parsed as
    shell commands. This is a heuristic for telemetry only.
    """
    bodies = []
    out_pending = ""
    launcher = ""
    body = []
    for line in command.splitlines():
        if out_pending:
            if line.strip() == out_pending:
                lower = launcher.lower()
                marker = out_pending.upper()
                if marker in {"SH", "BASH", "SCRIPT"} or ".sh" in lower or re.search(r"\b(?:ba)?sh\s*(?:$|\s)", lower):
                    bodies.append("\n".join(body))
                out_pending = ""
                launcher = ""
                body = []
            else:
                body.append(line)
            continue
        match = heredoc_start(line)
        if match:
            out_pending = match.group(1)
            launcher = line[: match.start()]
            body = []
    return bodies

def shell_tokens(segment) -> list[str]:
    if not isinstance(segment, str):
        return list(segment)
    lexer = shlex.shlex(segment, posix=True)
    lexer.whitespace_split = True
    lexer.commenters = ""
    try:
        return list(lexer)
    except ValueError:
        return segment.split()


def command_executables(segment, tracked: set[str] | None = None) -> list[str]:
    """Return bounded executable names in one simple command segment.

    Wrappers are included only when they are themselves tracked (for example
    proxychains4), while parsing continues to the wrapped purpose-built command.
    """
    tracked = TRACKED_BINARIES if tracked is None else tracked
    tokens = shell_tokens(segment)
    out = []
    i = 0
    while i < len(tokens):
        token = tokens[i]
        if token.startswith("#!") or not token or ASSIGNMENT.match(token):
            i += 1
            continue
        base = token.rsplit("/", 1)[-1].lower()
        if base == "ssh":
            if base in tracked:
                out.append(base)
            i += 1
            value_options = WRAPPER_OPTION_VALUES["ssh"]
            while i < len(tokens):
                candidate = tokens[i]
                if candidate == "--":
                    i += 1
                    break
                if candidate in value_options:
                    i += 2
                    continue
                if candidate.startswith("-"):
                    i += 1
                    continue
                i += 1  # destination
                break
            if i < len(tokens):
                remote = " ".join(tokens[i:])
                out.extend(command_binaries(remote, tracked).elements())
            break
        if base in WRAPPER_COMMANDS:
            if base in tracked:
                out.append(base)
            wrapper = base
            i += 1
            value_options = WRAPPER_OPTION_VALUES.get(wrapper, set())
            # Skip wrapper options, option values, assignments, and timeout
            # durations until the first plausible command word. This is
            # intentionally approximate; classification is telemetry only.
            while i < len(tokens):
                candidate = tokens[i]
                if ASSIGNMENT.match(candidate) or candidate == "--":
                    i += 1
                    continue
                if candidate in value_options:
                    i += 2
                    continue
                if candidate.startswith("-"):
                    i += 1
                    continue
                if wrapper == "timeout" and re.fullmatch(r"[0-9]+(?:\.[0-9]+)?[smhd]?", candidate):
                    i += 1
                    continue
                break
            continue
        if base in SHELL_BUILTINS:
            break
        out.append(base)
        break
    return out


def primary_executable(segment) -> str:
    exes = command_executables(segment)
    return exes[-1] if exes else ""


def newline_separators_outside_quotes(command: str) -> str:
    """Turn shell-command newlines into semicolons without splitting quoted text."""
    out = []
    quote = ""
    escaped = False
    for ch in command:
        if quote:
            if quote == '"' and escaped:
                escaped = False
                out.append(ch)
            elif quote == '"' and ch == "\\":
                escaped = True
                out.append(ch)
            elif ch == quote:
                quote = ""
                out.append(ch)
            elif ch == "\n":
                out.append(" ")
            else:
                out.append(ch)
            continue
        if ch in "'\"`":
            quote = ch
            out.append(ch)
        elif ch == "\n":
            out.append(";")
        else:
            out.append(ch)
    return "".join(out)


def split_shell_commands(command: str) -> list[list[str]]:
    """Split a shell-ish command into command token lists at unquoted separators."""
    lexer = shlex.shlex(newline_separators_outside_quotes(command), posix=True, punctuation_chars=";&|<>()")
    lexer.whitespace_split = True
    lexer.commenters = ""
    try:
        stream = list(lexer)
    except ValueError:
        stream = newline_separators_outside_quotes(command).split()

    commands = []
    current = []
    redirection = False
    for token in stream:
        if redirection:
            redirection = False
            continue
        if token in {"<", ">", "<<", ">>", "<>", "2>", "2>>", "1>", "1>>"} or re.fullmatch(r"\d?[<>]+", token):
            redirection = True
            continue
        if set(token) <= {";", "&", "|"}:
            if current:
                commands.append(current)
                current = []
            continue
        if token in {"(", ")"}:
            continue
        current.append(token)
    if current:
        commands.append(current)
    return commands


def command_binaries(command: str, tracked: set[str] | None = None, depth: int = 0) -> Counter:
    tracked = TRACKED_BINARIES if tracked is None else tracked
    counts = Counter()
    shell_bodies = shell_script_heredoc_bodies(command or "") if depth < 3 else []
    command = strip_heredoc_bodies(command or "")
    for tokens in split_shell_commands(command):
        for exe in command_executables(tokens, tracked):
            if exe in tracked:
                counts[exe.lower()] += 1
    for body in shell_bodies:
        counts.update(command_binaries(body, tracked, depth + 1))
    return counts

def parse_tool_input(summary: str, detail: str) -> dict:
    for text, prefix in ((detail, ""), (summary, ""), (summary, "Bash"), (summary, "shell_open"), (summary, "shell_send"), (summary, "Monitor"), (summary, "ExecuteExtraTool"), (summary, "SearchExtraTools")):
        text = (text or "").strip()
        if not text:
            continue
        if prefix and text.startswith(prefix):
            text = text[len(prefix):].strip()
        try:
            value = json.loads(text)
        except Exception:
            continue
        if isinstance(value, dict):
            return value
    return {}


def counter(rows) -> dict:
    return {str(key): int(count) for key, count in rows}


def coverage(available, used) -> dict:
    available_set = set(available)
    used_set = set(used)
    return {
        "available": sorted(available_set),
        "used": sorted(used_set),
        "unused": sorted(available_set - used_set),
    }


def iso(value):
    return value.isoformat() if hasattr(value, "isoformat") else value


def default_dsns() -> list[str]:
    dsns = [os.environ[key] for key in ("LATTICEOPS_PG_DSN", "SCOPEWEAVER_PG_DSN", "ARTEX_PG_DSN") if os.environ.get(key)]
    for name in ("latticeops", "scopeweaver", "artex"):
        dsns.append(f"postgres://{name}@/{name}?host=/run/postgresql&sslmode=disable")
        dsns.append(f"postgres://{name}@127.0.0.1:5432/{name}?sslmode=disable")
    return dsns


def safe_dsn(dsn: str) -> str:
    return re.sub(r"://([^:@/]+):[^@/]+@", r"://\1:***@", dsn or "")


def connect_db(psycopg2, dsn: str | None):
    candidates = [dsn] if dsn else default_dsns()
    errors = []
    for candidate in candidates:
        try:
            return psycopg2.connect(candidate)
        except Exception as exc:
            errors.append(f"{safe_dsn(candidate)}: {exc}")
    joined = "\n".join(errors)
    raise SystemExit(f"could not connect to PostgreSQL; tried:\n{joined}")


def terminal_state(detail: str) -> str:
    match = re.search(r"Terminal state[^`]*`([^`]+)`", detail or "")
    return match.group(1) if match else "unknown"


def resolve_task_id(conn, ref: str) -> int:
    ref = str(ref).strip()
    if ref.isdigit():
        return int(ref)
    with conn.cursor() as cur:
        if ref.lower() == "latest":
            cur.execute("SELECT id FROM tasks WHERE deleted_at IS NULL ORDER BY created_at DESC,id DESC LIMIT 1")
        else:
            cur.execute("SELECT id FROM tasks WHERE deleted_at IS NULL AND lower(name)=lower(%s) ORDER BY created_at DESC,id DESC LIMIT 1", (ref,))
        row = cur.fetchone()
    if not row:
        raise SystemExit(f"task {ref!r} not found")
    return int(row[0])


BASE_RUNTIME_TOOLS = {
    "Bash", "Read", "Write", "Edit", "LS", "Sleep", "TodoWrite", "WebFetch",
    "TaskOutput", "TaskStop", "TaskList", "Monitor",
}
INTERACTIVE_SHELL_TOOLS = {"shell_open", "shell_send", "shell_read", "shell_close", "shell_list"}

# Shell hints are inventory grouped by executor role. This is not a judgment that
# every tool in a relevant group should run; it makes unrelated unused inventory
# (for example LAN/AD tools during a single-web-app task) distinguishable from
# potentially relevant gaps.
SHELL_HINT_GROUPS = {
    "web_application": {
        "subfinder", "amass", "httpx", "dnsx", "whatweb", "wafw00f", "ffuf", "feroxbuster",
        "gobuster", "nuclei", "nikto", "sqlmap", "dalfox", "wpscan", "katana", "gau",
        "waybackurls", "dirsearch", "sslscan", "tlsx",
    },
    "network_recon": {
        "nmap", "masscan", "rustscan", "naabu", "arp_scan", "fping", "netdiscover", "hping3",
        "tcpdump", "tshark", "dumpcap", "snmpwalk", "onesixtyone", "ftp_client",
    },
    "lan_ad_windows": {
        "netexec", "evil_winrm", "impacket", "smbclient", "smbmap", "rpcclient", "ldapsearch",
        "enum4linux_ng", "nbtscan", "avahi_browse", "bloodhound_python",
    },
    "credential_access": {"hydra", "medusa", "john", "hashcat", "sshpass", "ssh_client"},
    "exploitation_postex": {"msfconsole", "msfvenom", "searchsploit", "linpeas", "pspy"},
    "pivot_shell": {"netcat", "socat", "proxychains4", "chisel"},
    "traffic_interception": {"mitmproxy", "bettercap", "responder"},
    "binary_analysis": {"radare2", "binwalk"},
}


def shell_hint_group(key: str) -> str:
    for group, keys in SHELL_HINT_GROUPS.items():
        if key in keys:
            return group
    return "other"


def grouped_shell_hint_coverage(shell_hints, used_hints) -> dict:
    grouped = {}
    for key in shell_hints:
        grouped.setdefault(shell_hint_group(key), {"available": set(), "used": set()})["available"].add(key)
    for key in used_hints:
        grouped.setdefault(shell_hint_group(key), {"available": set(), "used": set()})["used"].add(key)
    return {
        group: coverage(values["available"], values["used"])
        for group, values in sorted(grouped.items())
    }


def collect(conn, task_id: int) -> dict:
    with conn.cursor() as cur:
        cur.execute("SELECT exploration_id,name,status,created_at,completed_at FROM tasks WHERE id=%s", (task_id,))
        row = cur.fetchone()
        if not row:
            raise SystemExit(f"task {task_id} not found")
        exploration_id = int(row[0])
        task = {
            "id": task_id,
            "name": row[1],
            "status": row[2],
            "created_at": iso(row[3]),
            "completed_at": iso(row[4]),
        }

        cur.execute(
            "SELECT kind,state,count(*) FROM exploration_nodes WHERE exploration_id=%s GROUP BY kind,state ORDER BY kind,state",
            (exploration_id,),
        )
        node_counts = {}
        for kind, state, count in cur.fetchall():
            node_counts.setdefault(str(kind), {})[str(state)] = int(count)

        cur.execute("SELECT skill, CASE WHEN args_len > 0 THEN 'explicit' ELSE 'injected' END, count(*) FROM skill_usage WHERE task_id=%s AND found AND agent_key='worker' GROUP BY skill, CASE WHEN args_len > 0 THEN 'explicit' ELSE 'injected' END ORDER BY skill", (task_id,))
        skill_modes = {}
        for skill, mode, count in cur.fetchall():
            skill_modes.setdefault(str(skill), {})[str(mode)] = int(count)
        skills = {skill: sum(modes.values()) for skill, modes in skill_modes.items()}
        cur.execute(
            "SELECT sv.skill_name FROM agent_skill_visibility sv JOIN agents a ON a.id=sv.agent_id WHERE a.key='worker' AND a.enabled AND sv.enabled ORDER BY sv.skill_name"
        )
        worker_visible_skills = [str(row[0]) for row in cur.fetchall()]
        used_skills = set(skill_modes)

        cur.execute("SELECT tool_key, count(*) FROM tool_usage WHERE task_id=%s GROUP BY tool_key ORDER BY count(*) DESC, tool_key", (task_id,))
        catalog_tools = counter(cur.fetchall())
        cur.execute("SELECT tool_key, count(*) FROM tool_usage WHERE task_id=%s AND agent_key='worker' GROUP BY tool_key ORDER BY count(*) DESC, tool_key", (task_id,))
        worker_catalog_tools = counter(cur.fetchall())
        cur.execute(
            "SELECT tool, count(*) FROM activity WHERE exploration_id=%s AND kind='tool_use' GROUP BY tool ORDER BY count(*) DESC, tool",
            (exploration_id,),
        )
        activity_tools = counter(cur.fetchall())
        cur.execute(
            "SELECT tool, count(*) FROM activity WHERE exploration_id=%s AND kind='tool_result' AND is_error AND tool IS NOT NULL GROUP BY tool ORDER BY count(*) DESC, tool",
            (exploration_id,),
        )
        tool_errors = counter(cur.fetchall())
        cur.execute(
            "SELECT tool, count(*) FROM activity WHERE exploration_id=%s AND kind='tool_result' AND is_error AND tool IS NOT NULL AND worker LIKE 'work#%%' GROUP BY tool ORDER BY count(*) DESC, tool",
            (exploration_id,),
        )
        worker_tool_errors = counter(cur.fetchall())
        cur.execute(
            "SELECT kind,COALESCE(tool,''),count(*) FROM activity WHERE exploration_id=%s AND is_error GROUP BY kind,COALESCE(tool,'') ORDER BY count(*) DESC,kind,COALESCE(tool,'')",
            (exploration_id,),
        )
        activity_errors = Counter()
        for kind, tool, count in cur.fetchall():
            activity_errors[f"{kind}:{tool or 'none'}"] += int(count)
        cur.execute(
            "SELECT COALESCE(detail,''),COALESCE(summary,'') FROM activity WHERE exploration_id=%s AND is_error AND kind='result' AND worker LIKE 'work#%%'",
            (exploration_id,),
        )
        terminal_errors = Counter()
        for detail, summary in cur.fetchall():
            terminal_errors[terminal_state(str(detail or summary))] += 1
        cur.execute(
            """
SELECT COALESCE(r.detail,'') FROM activity a
JOIN activity r ON r.exploration_id=a.exploration_id AND r.tool_use_id=a.tool_use_id AND r.kind='tool_result'
WHERE a.exploration_id=%s AND a.kind='tool_use' AND a.tool='search_host_tools'
""",
            (exploration_id,),
        )
        host_search_results = Counter()
        for (detail,) in cur.fetchall():
            try:
                total = json.loads(detail or "{}").get("total_matches", 0)
            except Exception:
                total = 0
            host_search_results["empty" if int(total or 0) == 0 else "matched"] += 1

        cur.execute("SELECT web_search,interactive_shell FROM agents WHERE key='worker' AND enabled")
        agent_row = cur.fetchone()
        worker_web_search = bool(agent_row[0]) if agent_row else False
        worker_interactive_shell = bool(agent_row[1]) if agent_row else False
        cur.execute(
            """
SELECT count(*) FROM mcp_servers s
JOIN agent_visibility av ON av.resource_kind='mcp' AND av.resource_id=s.id
JOIN agents a ON a.id=av.agent_id AND a.key='worker' AND a.enabled
WHERE s.enabled AND av.enabled
""",
        )
        worker_has_mcp_visibility = int(cur.fetchone()[0] or 0) > 0

        cur.execute("SELECT value FROM settings WHERE key='traffic_capture'")
        setting_row = cur.fetchone()
        traffic_capture_on = bool(setting_row and str(setting_row[0]).lower() in {"true", "1", "yes", "on"})

        cur.execute(
            "SELECT key,system,deferred FROM tools WHERE enabled AND kind <> 'shell' AND agents ? 'worker' ORDER BY key",
        )
        registry_rows = cur.fetchall()
        registry_callable = {str(row[0]) for row in registry_rows if not bool(row[2])}
        deferred_custom = {str(row[0]) for row in registry_rows if bool(row[2]) and not bool(row[1])}
        if not traffic_capture_on:
            registry_callable = {key for key in registry_callable if not key.startswith("traffic_")}
            deferred_custom = {key for key in deferred_custom if not key.startswith("traffic_")}
        worker_has_deferred_custom = bool(deferred_custom)
        runtime_available = set(BASE_RUNTIME_TOOLS)
        if worker_visible_skills:
            runtime_available.add("Skill")
        if worker_interactive_shell:
            runtime_available.update(INTERACTIVE_SHELL_TOOLS)
        if worker_web_search:
            runtime_available.add("web_search")

        cur.execute(
            "SELECT key,COALESCE(description,'') FROM tools WHERE kind='shell' AND enabled AND agents ? 'worker' ORDER BY key",
        )
        shell_hints = {key: shell_hint_binary(key, desc) for key, desc in cur.fetchall()}
        tracked = set(TRACKED_BINARIES) | set(shell_hints.values())
        cur.execute(
            "SELECT tool,COALESCE(summary,''),COALESCE(detail,''),COALESCE(worker,'') FROM activity WHERE exploration_id=%s AND kind='tool_use'",
            (exploration_id,),
        )
        binaries = Counter()
        blackarch_intel = Counter()
        browser_mcp = Counter()
        mcp_tools = Counter()
        extra_tools = Counter()
        interactive_shell = Counter()
        search_host_kinds = Counter()
        traffic_tools = Counter()
        worker_activity_tools = Counter()
        worker_mcp_tools = Counter()
        worker_extra_tools = Counter()
        for tool, summary, detail, worker in cur.fetchall():
            tool = str(tool or "")
            is_worker = str(worker).startswith("work#")
            if is_worker:
                worker_activity_tools[tool] += 1
            payload = parse_tool_input(summary, detail)
            if tool in {"Bash", "shell_open", "Monitor"}:
                command = payload.get("command")
                if isinstance(command, str) and is_worker:
                    binaries.update(command_binaries(command, tracked))
            elif tool == "shell_send" and is_worker:
                for field in ("text", "paste"):
                    value = payload.get(field)
                    if isinstance(value, str):
                        binaries.update(command_binaries(value, tracked))
            elif tool == "search_host_tools":
                kind = payload.get("kind") or "tools"
                search_host_kinds[str(kind)] += 1
            elif tool == "ExecuteExtraTool":
                tool_name = payload.get("tool_name") or payload.get("name")
                if isinstance(tool_name, str) and tool_name:
                    extra_tools[tool_name] += 1
                    if is_worker:
                        worker_extra_tools[tool_name] += 1
                    if tool_name.startswith("mcp__"):
                        mcp_tools[tool_name] += 1
                        if is_worker:
                            worker_mcp_tools[tool_name] += 1
                    if tool_name.startswith("mcp__blackarch-intel__"):
                        blackarch_intel[tool_name] += 1
                    if tool_name.startswith("mcp__browser__"):
                        browser_mcp[tool_name] += 1
            elif tool.startswith("traffic_"):
                traffic_tools[tool] += 1
            elif tool.startswith("shell_"):
                interactive_shell[tool] += 1
        worker_used_tools = set(worker_activity_tools) | set(worker_catalog_tools)
        used_hints = {key for key, binary in shell_hints.items() if binaries.get(binary, 0) or binaries.get(key, 0)}

        cur.execute(
            """
SELECT s.name, NULLIF(av.mcp_tool_name,'') IS NOT NULL, COALESCE(NULLIF(av.mcp_tool_name,''), c.tool_name), c.tool_name IS NOT NULL
FROM mcp_servers s
JOIN agent_visibility av ON av.resource_kind='mcp' AND av.resource_id=s.id
JOIN agents a ON a.id=av.agent_id AND a.key='worker' AND a.enabled
LEFT JOIN mcp_tools_cache c ON c.server_id=s.id AND (av.mcp_tool_name='' OR c.tool_name=av.mcp_tool_name)
WHERE s.enabled AND av.enabled
ORDER BY s.name,c.tool_name
""",
        )
        mcp_available = {}
        mcp_unknown = []
        mcp_has_rows = {}
        for server, specific, tool_name, cache_hit in cur.fetchall():
            server = str(server)
            mcp_available.setdefault(server, set())
            if cache_hit:
                mcp_has_rows[server] = True
            if tool_name:
                mcp_available[server].add(str(tool_name))
        for server in mcp_available:
            if not mcp_has_rows.get(server):
                mcp_unknown.append(server)
        mcp_coverage = {}
        for server, available in sorted(mcp_available.items()):
            used = {name for name in available if worker_mcp_tools.get(name, 0)}
            mcp_coverage[server] = {
                **coverage(available, used),
                "cache_status": "unknown" if server in mcp_unknown else "available",
            }
        worker_has_mcp = any(mcp_available.values())
        if worker_has_mcp or worker_has_deferred_custom:
            runtime_available.update({"SearchExtraTools", "ExecuteExtraTool"})
        callable_available = registry_callable | runtime_available
        callable_used = {name for name in worker_used_tools if name in callable_available}

    return {
        "task_id": task_id,
        "exploration_id": exploration_id,
        "task": task,
        "node_state_counts": node_counts,
        "availability_note": "available/visible coverage reflects the current database registry, runtime flags, and MCP cache, not necessarily the historical registry at task start",
        "runtime_availability_inputs": {
            "worker_interactive_shell": worker_interactive_shell,
            "worker_web_search": worker_web_search,
            "worker_has_mcp_visibility": worker_has_mcp_visibility,
            "worker_has_mcp": worker_has_mcp,
            "worker_has_deferred_custom": worker_has_deferred_custom,
            "traffic_capture": traffic_capture_on,
            "background_tasks": "assumed_enabled",
        },
        "skill_invocations": skills,
        "skill_usage": {
            **coverage(worker_visible_skills, used_skills),
            "by_mode": skill_modes,
        },
        "catalog_tool_usage": catalog_tools,
        "activity_tool_usage": activity_tools,
        "worker_activity_tool_usage": dict(worker_activity_tools),
        "worker_catalog_tool_usage": worker_catalog_tools,
        "worker_deferred_tool_calls": dict(worker_extra_tools),
        "tool_error_counts": tool_errors,
        "worker_tool_error_counts": worker_tool_errors,
        "activity_error_counts": dict(activity_errors),
        "worker_terminal_error_counts": dict(terminal_errors),
        "search_host_tools_result_counts": dict(host_search_results),
        "blackarch_intel_calls": dict(blackarch_intel),
        "browser_mcp_calls": dict(browser_mcp),
        "mcp_tool_calls": dict(mcp_tools),
        "mcp_tool_coverage": mcp_coverage,
        "deferred_tool_calls": dict(extra_tools),
        "traffic_tool_usage": dict(traffic_tools),
        "interactive_shell_tool_usage": dict(interactive_shell),
        "search_host_tools_kinds": dict(search_host_kinds),
        "callable_tool_coverage": {**coverage(callable_available, callable_used), "scope": "worker"},
        "deferred_custom_tool_coverage": coverage(deferred_custom, set(worker_extra_tools) & deferred_custom),
        "shell_hint_usage": coverage(shell_hints, used_hints),
        "shell_hint_group_usage": grouped_shell_hint_coverage(shell_hints, used_hints),
        "worker_command_executable_usage": dict(binaries),
        "search_host_tools_calls": worker_catalog_tools.get("search_host_tools", worker_activity_tools.get("search_host_tools", 0)),
    }


def print_counts(title: str, values: dict) -> None:
    print(f"{title}:")
    if not values:
        print("  (none)")
        return
    for name, count in sorted(values.items(), key=lambda item: (-item[1], item[0])):
        print(f"  {name}: {count}")


def print_coverage(title: str, values: dict) -> None:
    print(f"{title}:")
    print(f"  available: {len(values['available'])}")
    print(f"  used: {len(values['used'])} ({', '.join(values['used']) or 'none'})")
    print(f"  unused: {len(values['unused'])} ({', '.join(values['unused']) or 'none'})")


def print_text(report: dict) -> None:
    task = report["task"]
    print(f"task {report['task_id']} {task['name']!r} (exploration {report['exploration_id']}, status {task['status']})")
    print(f"  created: {task['created_at']}  completed: {task['completed_at']}")
    print("node state counts:")
    for kind, states in sorted(report["node_state_counts"].items()):
        rendered = ", ".join(f"{state}={count}" for state, count in sorted(states.items()))
        print(f"  {kind}: {rendered}")

    print_coverage("skill coverage", report["skill_usage"])
    for skill, modes in sorted(report["skill_usage"]["by_mode"].items()):
        rendered = ", ".join(f"{mode}={count}" for mode, count in sorted(modes.items()))
        print(f"  skill {skill}: {rendered}")

    print_coverage("worker callable tool coverage", report["callable_tool_coverage"])
    if report["deferred_custom_tool_coverage"]["available"]:
        print_coverage("worker deferred custom tool coverage", report["deferred_custom_tool_coverage"])
    print_coverage("shell hint coverage", report["shell_hint_usage"])
    print("shell hint groups:")
    for group, values in sorted(report["shell_hint_group_usage"].items()):
        print(f"  {group}: used {len(values['used'])}/{len(values['available'])}")

    print("MCP tool coverage:")
    for server, values in sorted(report["mcp_tool_coverage"].items()):
        print(f"  {server} ({values['cache_status']}): available={len(values['available'])} used={len(values['used'])} unused={len(values['unused'])}")
        if values["used"]:
            print(f"    used: {', '.join(values['used'])}")

    for key, title in (
        ("catalog_tool_usage", "catalog tool usage"),
        ("activity_tool_usage", "activity tool usage"),
        ("worker_catalog_tool_usage", "worker catalog tool usage"),
        ("worker_activity_tool_usage", "worker activity tool usage"),
        ("worker_deferred_tool_calls", "worker deferred tool calls"),
        ("tool_error_counts", "tool errors"),
        ("worker_tool_error_counts", "worker tool errors"),
        ("activity_error_counts", "activity errors"),
        ("worker_terminal_error_counts", "worker terminal errors"),
        ("search_host_tools_result_counts", "search_host_tools results"),
        ("search_host_tools_kinds", "search_host_tools kinds"),
        ("blackarch_intel_calls", "blackarch-intel calls"),
        ("browser_mcp_calls", "browser MCP calls"),
        ("mcp_tool_calls", "MCP calls"),
        ("traffic_tool_usage", "traffic tools"),
        ("interactive_shell_tool_usage", "interactive shell tools"),
        ("worker_command_executable_usage", "worker command executable usage"),
    ):
        print_counts(title, report[key])
    print(f"search_host_tools calls: {report['search_host_tools_calls']}")
    print(f"note: {report['availability_note']}")


def main() -> int:
    parser = argparse.ArgumentParser(description="Summarize task skill/tool/host-binary utilization without command contents.")
    parser.add_argument("task", help="numeric task ID, exact task name, or 'latest'")
    parser.add_argument("--dsn", help="PostgreSQL DSN (default: env, then local latticeops/scopeweaver/artex candidates)")
    parser.add_argument("--json", action="store_true")
    args = parser.parse_args()
    try:
        import psycopg2
    except ImportError:
        print("psycopg2 is required for database access", file=sys.stderr)
        return 2
    conn = connect_db(psycopg2, args.dsn)
    try:
        report = collect(conn, resolve_task_id(conn, args.task))
    finally:
        conn.close()
    if args.json:
        print(json.dumps(report, indent=2, sort_keys=True))
    else:
        print_text(report)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
