#!/usr/bin/env python3
import json
import os
import re
import subprocess
import sys
from pathlib import Path

SERVER_INFO = {"name": "blackarch-intel", "version": "1.0.0"}
PROTOCOL_VERSION = "2024-11-05"
DEFAULT_INTEL_ROOT = "/opt/exploit-intel"
DEFAULT_NUCLEI_ROOT = "/usr/share/nuclei-templates"
DEFAULT_SECLISTS_ROOT = "/usr/share/seclists"
SYSTEM_WORDLIST_ROOTS = "/usr/share/dirb/wordlists,/usr/share/wordlists,/usr/share/nmap/nselib/data"
DEFAULT_WORDLIST_ROOTS = DEFAULT_SECLISTS_ROOT + "," + SYSTEM_WORDLIST_ROOTS
SEVERITIES = {"info", "low", "medium", "high", "critical"}
WORDLIST_CATEGORIES = {
    "web": ("web-content", "dirb", "discovery/web", "web discovery"),
    "dns": ("dns", "subdomain"),
    "passwords": ("password", "rockyou"),
    "usernames": ("username", "user.txt", "names.txt"),
    "fuzzing": ("fuzzing", "fuzz"),
    "payloads": ("payload",),
    "webshells": ("web-shell", "webshell"),
    "misc": (),
}
BINARY_EXTENSIONS = {
    ".7z", ".bin", ".bmp", ".dll", ".exe", ".gif", ".gz", ".ico", ".jpeg", ".jpg",
    ".pdf", ".png", ".so", ".tar", ".tgz", ".xz", ".zip", ".zst",
}
SEVERITY_RANK = {"critical": 0, "high": 1, "medium": 2, "low": 3, "info": 4, "": 5, "unknown": 5}


class ToolError(Exception):
    pass


def clamp_int(value, default, minimum, maximum):
    if value is None:
        return default
    try:
        value = int(value)
    except (TypeError, ValueError):
        raise ToolError("limit must be an integer")
    return max(minimum, min(maximum, value))


def clean_string(value):
    if value is None:
        return ""
    if not isinstance(value, str):
        raise ToolError("string arguments must be strings")
    return value.strip()


def run_json(argv, timeout, env=None):
    try:
        proc = subprocess.run(argv, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=timeout, check=False, env=env)
    except FileNotFoundError:
        raise ToolError(f"required executable not found: {argv[0]}")
    except subprocess.TimeoutExpired:
        raise ToolError(f"command timed out after {timeout}s: {argv[0]}")
    if proc.returncode != 0:
        err = proc.stderr.decode("utf-8", "replace").strip()
        raise ToolError(err or f"{argv[0]} exited with status {proc.returncode}")
    try:
        return json.loads(proc.stdout.decode("utf-8", "replace"))
    except Exception as exc:
        raise ToolError(f"{argv[0]} did not return valid JSON: {exc}")


def normalize_exploit(item, kind):
    return {
        "id": str(item.get("EDB-ID") or item.get("ID") or ""),
        "title": str(item.get("Title") or ""),
        "date": str(item.get("Date_Published") or item.get("Date") or ""),
        "type": str(item.get("Type") or kind),
        "platform": str(item.get("Platform") or ""),
        "codes": str(item.get("Codes") or ""),
        "path": str(item.get("Path") or ""),
    }


def intel_root():
    return Path(os.environ.get("EXPLOIT_INTEL_ROOT", DEFAULT_INTEL_ROOT))


def upstream_dir(name):
    path = intel_root() / name
    return path if path.is_dir() else None


def searchsploit_environment():
    env = os.environ.copy()
    home = intel_root() / "searchsploit-home"
    if (home / ".searchsploit_rc").is_file():
        env["HOME"] = str(home)
    return env


def nuclei_templates_root():
    explicit = os.environ.get("NUCLEI_TEMPLATES_DIR", "").strip()
    if explicit:
        return Path(explicit), "environment"
    upstream = upstream_dir("nuclei-templates")
    if upstream is not None:
        return upstream, "upstream"
    return Path(DEFAULT_NUCLEI_ROOT), "system"


def split_root_list(raw):
    return [Path(x.strip()) for x in raw.split(",") if x.strip()]


def wordlist_root_info():
    explicit = os.environ.get("WORDLIST_ROOTS", "").strip()
    if explicit:
        return split_root_list(explicit), "environment"
    seclists = upstream_dir("seclists")
    seclists_source = "upstream" if seclists is not None else "system"
    if seclists is None:
        seclists = Path(DEFAULT_SECLISTS_ROOT)
    roots = [seclists] + split_root_list(SYSTEM_WORDLIST_ROOTS)
    deduped = []
    seen = set()
    for root in roots:
        key = str(root)
        if key not in seen:
            seen.add(key)
            deduped.append(root)
    return deduped, seclists_source


def blackarch_searchsploit(args):
    if not isinstance(args, dict):
        raise ToolError("arguments must be an object")
    query = clean_string(args.get("query"))
    cve = clean_string(args.get("cve"))
    exclude = clean_string(args.get("exclude"))
    limit = clamp_int(args.get("limit"), 15, 1, 40)
    if not query and not cve:
        raise ToolError("query or cve is required")
    argv = [os.environ.get("SEARCHSPLOIT_BIN", "searchsploit"), "-j"]
    if cve:
        cve_norm = cve.upper().removeprefix("CVE-")
        if not re.fullmatch(r"\d{4}-\d{4,7}", cve_norm):
            raise ToolError("cve must look like 2021-44228")
        argv.extend(["--cve", cve_norm])
    if exclude:
        argv.append("--exclude=" + exclude)
    if query:
        terms = query.split()
        if any(term.startswith("-") for term in terms):
            raise ToolError("query terms must not start with '-'")
        argv.extend(terms)
    data = run_json(argv, 15, env=searchsploit_environment())
    rows = []
    for key, kind in (("RESULTS_EXPLOIT", "exploit"), ("RESULTS_SHELLCODE", "shellcode"), ("RESULTS_PAPER", "paper"), ("RESULTS_PAPERS", "paper")):
        values = data.get(key) or []
        if isinstance(values, list):
            rows.extend(normalize_exploit(item, kind) for item in values if isinstance(item, dict))
    rows = [row for row in rows if row["path"].startswith("/")]
    return {"total": len(rows), "returned": min(limit, len(rows)), "results": rows[:limit]}


def parse_template_header(path):
    values = {"id": "", "name": "", "severity": "", "tags": ""}
    try:
        with open(path, "rb") as f:
            data = f.read(4096).decode("utf-8", "replace")
    except OSError:
        return None
    for line in data.splitlines()[:40]:
        if line.startswith("id:") and not values["id"]:
            values["id"] = line.split(":", 1)[1].strip().strip("'\"")
        elif line.startswith("  name:") and not values["name"]:
            values["name"] = line.split(":", 1)[1].strip().strip("'\"")
        elif line.startswith("  severity:") and not values["severity"]:
            values["severity"] = line.split(":", 1)[1].strip().strip("'\"").lower()
        elif line.startswith("  tags:") and not values["tags"]:
            values["tags"] = line.split(":", 1)[1].strip().strip("'\"")
    if not values["id"]:
        values["id"] = Path(path).stem
    return values


def valid_category(category):
    return bool(re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]*", category or "")) and ".." not in category


def blackarch_nuclei_templates(args):
    if not isinstance(args, dict):
        raise ToolError("arguments must be an object")
    query = clean_string(args.get("query")).lower()
    category = clean_string(args.get("category"))
    severity = clean_string(args.get("severity")).lower()
    limit = clamp_int(args.get("limit"), 20, 1, 50)
    if category and not valid_category(category):
        raise ToolError("category must be a safe template directory name")
    if severity and severity not in SEVERITIES:
        raise ToolError("severity must be one of info, low, medium, high, critical")
    root, _source = nuclei_templates_root()
    scan_root = root / category if category else root
    if not scan_root.is_dir():
        return {"root": str(root), "total_matches": 0, "returned": 0, "templates": []}
    matches = []
    for base, dirs, files in os.walk(scan_root):
        dirs[:] = [d for d in dirs if d not in {".git", ".github"} and not d.startswith(".")]
        for filename in files:
            if not filename.endswith((".yaml", ".yml")):
                continue
            path = Path(base) / filename
            parsed = parse_template_header(path)
            if not parsed:
                continue
            if severity and parsed["severity"] != severity:
                continue
            haystack = " ".join((parsed["id"], parsed["name"], parsed["tags"], filename)).lower()
            if query and query not in haystack:
                continue
            try:
                rel = path.relative_to(root)
            except ValueError:
                rel = path
            cat = rel.parts[0] if len(rel.parts) > 1 else ""
            matches.append({
                "id": parsed["id"],
                "name": parsed["name"],
                "severity": parsed["severity"] or "unknown",
                "tags": parsed["tags"],
                "category": cat,
                "path": str(path),
            })
    matches.sort(key=lambda x: (SEVERITY_RANK.get(x["severity"], 5), x["id"], x["path"]))
    return {"root": str(root), "total_matches": len(matches), "returned": min(limit, len(matches)), "templates": matches[:limit]}


def wordlist_roots():
    roots, _source = wordlist_root_info()
    return roots


def wordlist_category(path, name):
    low = str(path).lower().replace(os.sep, "/")
    for category, hints in WORDLIST_CATEGORIES.items():
        if category == "misc":
            continue
        if any(hint in low or hint in name.lower() for hint in hints):
            return category
    return "misc"


def blackarch_wordlists(args):
    if not isinstance(args, dict):
        raise ToolError("arguments must be an object")
    query = clean_string(args.get("query")).lower()
    category = clean_string(args.get("category")).lower()
    limit = clamp_int(args.get("limit"), 20, 1, 50)
    if category and category not in WORDLIST_CATEGORIES:
        raise ToolError("category must be one of " + ", ".join(sorted(WORDLIST_CATEGORIES)))
    matches = []
    seen = set()
    for root in wordlist_roots():
        if not root.is_dir():
            continue
        for base, dirs, files in os.walk(root):
            dirs[:] = [d for d in dirs if d != ".git" and not d.startswith(".")]
            for filename in files:
                if filename.startswith(".") or Path(filename).suffix.lower() in BINARY_EXTENSIONS:
                    continue
                path = Path(base) / filename
                if path in seen:
                    continue
                seen.add(path)
                rel_low = str(path).lower()
                if query and query not in filename.lower() and query not in rel_low:
                    continue
                cat = wordlist_category(path, filename)
                if category and cat != category:
                    continue
                try:
                    size = path.stat().st_size
                except OSError:
                    continue
                matches.append({"name": filename, "path": str(path), "size_bytes": size, "_category": cat})
    def rank(item):
        preferred = 0 if item["name"].lower() in {"common.txt", "raft-small-words.txt", "raft-medium-words.txt", "passwords.txt", "usernames.txt"} else 1
        return (preferred, item["size_bytes"], item["path"])
    matches.sort(key=rank)
    rows = [{"name": x["name"], "path": x["path"], "size_bytes": x["size_bytes"]} for x in matches]
    return {"total_matches": len(rows), "returned": min(limit, len(rows)), "wordlists": rows[:limit]}


def blackarch_net_interfaces(args):
    if not isinstance(args, dict):
        raise ToolError("arguments must be an object")
    include_neighbors = args.get("include_neighbors", True)
    if not isinstance(include_neighbors, bool):
        raise ToolError("include_neighbors must be a boolean")
    ip_bin = os.environ.get("IP_BIN", "ip")
    addr_data = run_json([ip_bin, "-j", "-4", "addr", "show"], 10)
    route_data = run_json([ip_bin, "-j", "-4", "route", "show"], 10)
    interfaces = []
    for iface in addr_data if isinstance(addr_data, list) else []:
        ipv4 = []
        for addr in iface.get("addr_info") or []:
            if addr.get("family") != "inet":
                continue
            ipv4.append({
                "local": addr.get("local", ""),
                "prefixlen": addr.get("prefixlen"),
                "broadcast": addr.get("broadcast", ""),
            })
        interfaces.append({"ifname": iface.get("ifname", ""), "operstate": iface.get("operstate", ""), "ipv4": ipv4})
    routes = []
    for route in route_data if isinstance(route_data, list) else []:
        routes.append({"dst": route.get("dst", "default"), "gateway": route.get("gateway", ""), "dev": route.get("dev", ""), "prefsrc": route.get("prefsrc", "")})
    neighbors = []
    if include_neighbors:
        neigh_data = run_json([ip_bin, "-j", "neigh", "show"], 10)
        for neigh in neigh_data if isinstance(neigh_data, list) else []:
            state = neigh.get("state", [])
            if isinstance(state, list):
                state = ",".join(str(x) for x in state)
            neighbors.append({"dst": neigh.get("dst", ""), "dev": neigh.get("dev", ""), "lladdr": neigh.get("lladdr", ""), "state": str(state)})
    return {"interfaces": interfaces, "routes": routes, "neighbors": neighbors}


def blackarch_intel_status(args):
    if not isinstance(args, dict):
        raise ToolError("arguments must be an object")
    root = intel_root()
    nuclei_root, nuclei_source = nuclei_templates_root()
    wordlists, seclists_source = wordlist_root_info()
    manifest_path = root / "manifest.json"
    manifest = None
    manifest_error = ""
    if manifest_path.is_file():
        try:
            manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
        except Exception as exc:
            manifest_error = str(exc)
    rc = root / "searchsploit-home" / ".searchsploit_rc"
    return {
        "intel_root": str(root),
        "intel_root_present": root.is_dir(),
        "intel_root_source": "environment" if os.environ.get("EXPLOIT_INTEL_ROOT") else "default",
        "searchsploit_rc": str(rc),
        "searchsploit_rc_present": rc.is_file(),
        "searchsploit_home_active": rc.is_file(),
        "nuclei_templates_root": str(nuclei_root),
        "nuclei_templates_source": nuclei_source,
        "wordlist_roots": [str(x) for x in wordlists],
        "seclists_source": seclists_source,
        "manifest_path": str(manifest_path),
        "manifest_present": manifest_path.is_file(),
        "manifest_error": manifest_error,
        "manifest": manifest,
    }


ALLOWED_ARGS = {
    "blackarch_searchsploit": {"query", "cve", "exclude", "limit"},
    "blackarch_nuclei_templates": {"query", "category", "severity", "limit"},
    "blackarch_wordlists": {"query", "category", "limit"},
    "blackarch_net_interfaces": {"include_neighbors"},
    "blackarch_intel_status": set(),
}

TOOL_HANDLERS = {
    "blackarch_searchsploit": blackarch_searchsploit,
    "blackarch_nuclei_templates": blackarch_nuclei_templates,
    "blackarch_wordlists": blackarch_wordlists,
    "blackarch_net_interfaces": blackarch_net_interfaces,
    "blackarch_intel_status": blackarch_intel_status,
}

TOOL_DEFS = [
    {
        "name": "blackarch_searchsploit",
        "description": "Read-only local Exploit-DB/searchsploit lookup for exploits and shellcode by query or CVE.\nUsage:\n1) Call to find local exploit/PoC paths before inspecting or adapting an exploit.\n2) Example: {\"cve\":\"2021-44228\",\"limit\":10}",
        "inputSchema": {
            "type": "object",
            "properties": {
                "query": {"type": "string", "description": "Search terms; required when cve is omitted"},
                "cve": {"type": "string", "description": "CVE identifier such as 2021-44228"},
                "exclude": {"type": "string", "description": "Optional searchsploit exclusion expression"},
                "limit": {"type": "integer", "default": 15, "minimum": 1, "maximum": 40},
            },
            "additionalProperties": False,
        },
    },
    {
        "name": "blackarch_nuclei_templates",
        "description": "Search local nuclei template metadata by query, category, and severity without executing templates.\nUsage:\n1) Call to locate matching template paths before running nuclei via Bash.\n2) Example: {\"query\":\"nginx\",\"severity\":\"high\",\"limit\":20}",
        "inputSchema": {
            "type": "object",
            "properties": {
                "query": {"type": "string"},
                "category": {"type": "string", "description": "Safe top-level template directory such as cves, exposed-panels, exposures, misconfiguration, network, iot, default-logins, dns, fuzzing, headless, miscellaneous, or file"},
                "severity": {"type": "string", "enum": ["info", "low", "medium", "high", "critical"]},
                "limit": {"type": "integer", "default": 20, "minimum": 1, "maximum": 50},
            },
            "additionalProperties": False,
        },
    },
    {
        "name": "blackarch_wordlists",
        "description": "Search installed local wordlist trees by category, name, or path without reading file contents.\nUsage:\n1) Call to discover exact local wordlist paths for ffuf/gobuster/hydra.\n2) Example: {\"query\":\"common\",\"category\":\"web\",\"limit\":20}",
        "inputSchema": {
            "type": "object",
            "properties": {
                "query": {"type": "string"},
                "category": {"type": "string", "enum": ["web", "dns", "passwords", "usernames", "fuzzing", "payloads", "webshells", "misc"]},
                "limit": {"type": "integer", "default": 20, "minimum": 1, "maximum": 50},
            },
            "additionalProperties": False,
        },
    },
    {
        "name": "blackarch_net_interfaces",
        "description": "Read-only local IPv4 interface, route, and neighbor discovery using ip -j.\nUsage:\n1) Call to inspect local VPN/tunnel interfaces and routes before active scanning.\n2) Example: {\"include_neighbors\":false}",
        "inputSchema": {
            "type": "object",
            "properties": {"include_neighbors": {"type": "boolean", "default": True}},
            "additionalProperties": False,
        },
    },
    {
        "name": "blackarch_intel_status",
        "description": "Report active exploit-intelligence mirror roots, upstream/commit freshness metadata, and pacman fallback state without scanning content.\nUsage:\n1) Call to verify local mirror/wordlist/template availability and versions.\n2) Example: {}",
        "inputSchema": {"type": "object", "properties": {}, "additionalProperties": False},
    },
]


def result(obj):
    return {"content": [{"type": "text", "text": json.dumps(obj, separators=(",", ":"))}], "isError": False}


def error_result(message):
    return {"content": [{"type": "text", "text": str(message)}], "isError": True}


def handle(msg):
    method = msg.get("method")
    if method == "initialize":
        return {"protocolVersion": PROTOCOL_VERSION, "capabilities": {"tools": {}}, "serverInfo": SERVER_INFO}
    if method == "ping":
        return {}
    if method == "tools/list":
        return {"tools": TOOL_DEFS}
    if method == "tools/call":
        params = msg.get("params") or {}
        name = params.get("name")
        handler = TOOL_HANDLERS.get(name)
        if not handler:
            return error_result(f"unknown tool: {name}")
        try:
            arguments = params.get("arguments") or {}
            if not isinstance(arguments, dict):
                raise ToolError("arguments must be an object")
            extra = sorted(set(arguments) - ALLOWED_ARGS.get(name, set()))
            if extra:
                raise ToolError("unknown argument(s): " + ", ".join(extra))
            return result(handler(arguments))
        except Exception as exc:
            return error_result(exc)
    raise KeyError(method)


def send(obj):
    sys.stdout.write(json.dumps(obj, separators=(",", ":")) + "\n")
    sys.stdout.flush()


def main():
    for raw in sys.stdin:
        raw = raw.strip()
        if not raw:
            continue
        try:
            msg = json.loads(raw)
        except json.JSONDecodeError:
            send({"jsonrpc": "2.0", "id": None, "error": {"code": -32700, "message": "parse error"}})
            continue
        method = msg.get("method")
        mid = msg.get("id")
        if method == "notifications/initialized" and mid is None:
            continue
        if mid is None:
            continue
        try:
            res = handle(msg)
        except KeyError:
            send({"jsonrpc": "2.0", "id": mid, "error": {"code": -32601, "message": f"method not found: {method}"}})
        except Exception as exc:
            send({"jsonrpc": "2.0", "id": mid, "error": {"code": -32603, "message": str(exc)}})
        else:
            send({"jsonrpc": "2.0", "id": mid, "result": res})
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except BrokenPipeError:
        raise SystemExit(0)
