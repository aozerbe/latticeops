import json
import os
import queue
import re
import shutil
import signal
import subprocess
import threading
import time
import uuid
from collections import deque
from dataclasses import dataclass

from openai_wire import default_state_dir, format_delta_prompt, format_initial_prompt, tools_hash, turn_hash

FALLBACK_MODELS = [
    "swe-2-1-high",
    "swe-2-1-medium",
    "swe-2-1-low",
    "swe-2-1-max",
    "swe-2-flash-high",
    "swe-2-flash-medium",
    "swe-2-flash-max",
]
CONFIG_DENY_READS = ["agents_standard", "cursor", "windsurf", "claude", "copilot", "codex", "kiro", "opencode", "zed", "cloud"]
DENY_PERMISSIONS = ["read", "edit", "grep", "glob", "exec", "Read(/**)", "Write(/**)", "Fetch(http://*/*)", "Fetch(https://*/*)", "mcp__*"]


def isolated_config_home(state_dir: str) -> str:
    return os.path.join(os.path.abspath(state_dir), "xdg-config")


def child_env(model_uid: str, config_home: str | None = None) -> dict:
    keys = [
        "HOME", "PATH", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "TERM",
        "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR",
        "DBUS_SESSION_BUS_ADDRESS", "SSL_CERT_FILE", "HTTP_PROXY", "HTTPS_PROXY",
        "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy",
    ]
    env = {key: os.environ[key] for key in keys if key in os.environ}
    allowed = os.environ.get("DEVIN_BRIDGE_CHILD_ENV_ALLOW", "")
    for key in [x.strip() for x in allowed.split(",") if x.strip()]:
        if key != "DEVIN_BRIDGE_TOKEN" and key in os.environ:
            env[key] = os.environ[key]
    if config_home:
        env["XDG_CONFIG_HOME"] = config_home
    env["DEVIN_MODEL"] = model_uid
    return env


class ACPError(Exception):
    pass


RATE_LIMIT_RE = re.compile(
    r"rate[\s_-]*limit|too many requests|quota[\s_-]*exceeded|quota.*exhausted|limit will reset|reached .*limit"
    r"|usage[\s_-]*limit|(?:hourly|daily|weekly|monthly)[\s_-]*limit|429",
    re.IGNORECASE,
)


class PoolBusyError(Exception):
    def __init__(self, message="all Devin ACP sessions are busy"):
        super().__init__(message)
        self.status = 503


@dataclass
class TurnResult:
    text: str
    reasoning: str
    stop_reason: str
    prompt_chars: int
    reused_session: bool


def prepare_runtime(state_dir: str) -> tuple[str, str]:
    root = os.path.abspath(state_dir)
    os.makedirs(root, mode=0o700, exist_ok=True)
    os.chmod(root, 0o700)
    config = {
        "read_config_from": {name: False for name in CONFIG_DENY_READS},
        "subagents_enabled": False,
        "auto_update": False,
        "notify": "never",
        "permission_mode": "normal",
        "permissions": {"allow": [], "ask": [], "deny": list(DENY_PERMISSIONS)},
    }
    path = os.path.join(root, "config.json")
    tmp = path + "." + uuid.uuid4().hex + ".tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        json.dump(config, f, separators=(",", ":"))
    os.chmod(tmp, 0o600)
    os.replace(tmp, path)
    os.chmod(path, 0o600)
    scratch = os.path.join(root, "scratch")
    os.makedirs(scratch, mode=0o700, exist_ok=True)
    os.chmod(scratch, 0o700)
    # Devin v3000.3+ reads MCP servers from XDG_CONFIG_HOME/devin/mcp_config.json
    # even when --config points elsewhere. Isolate that directory and leave an
    # explicit empty catalog so upstream memory/filesystem servers cannot start
    # inside bridge sessions. The root-adjacent file also covers older layouts.
    empty_mcp = json.dumps({"mcpServers": {}}, separators=(",", ":"))
    xdg_devin = os.path.join(isolated_config_home(root), "devin")
    os.makedirs(xdg_devin, mode=0o700, exist_ok=True)
    os.chmod(os.path.dirname(xdg_devin), 0o700)
    os.chmod(xdg_devin, 0o700)
    for mcp_path in (os.path.join(root, "mcp_config.json"), os.path.join(xdg_devin, "mcp_config.json")):
        tmp_mcp = mcp_path + "." + uuid.uuid4().hex + ".tmp"
        with open(tmp_mcp, "w", encoding="utf-8") as f:
            f.write(empty_mcp)
        os.chmod(tmp_mcp, 0o600)
        os.replace(tmp_mcp, mcp_path)
        os.chmod(mcp_path, 0o600)
    # Account selection metadata is configuration, while credentials live in
    # XDG_DATA_HOME. Preserve that metadata without importing the user's MCP
    # catalog or tool-specific configuration into the isolated home.
    source_config_home = os.environ.get("XDG_CONFIG_HOME") or os.path.join(os.path.expanduser("~"), ".config")
    accounts_src = os.path.join(source_config_home, "devin", "windsurf-accounts.toml")
    try:
        with open(accounts_src, "rb") as f:
            accounts = f.read()
    except OSError:
        accounts = None
    if accounts is not None:
        accounts_dst = os.path.join(xdg_devin, "windsurf-accounts.toml")
        tmp_accounts = accounts_dst + "." + uuid.uuid4().hex + ".tmp"
        with open(tmp_accounts, "wb") as f:
            f.write(accounts)
        os.chmod(tmp_accounts, 0o600)
        os.replace(tmp_accounts, accounts_dst)
        os.chmod(accounts_dst, 0o600)
    return path, scratch


class ACPSession:
    def __init__(self, devin_bin: str, model_uid: str, state_dir: str | None = None):
        self.devin_bin = devin_bin
        self.model_uid = model_uid
        self.state_dir = state_dir or default_state_dir()
        self.proc = None
        self.session_id = None
        self.scratch_cwd = None
        self._next_id = 1
        self._send_lock = threading.Lock()
        self._close_lock = threading.Lock()
        self._pending = {}
        self._pending_lock = threading.Lock()
        self._stderr_tail = deque(maxlen=40)
        self._text_parts = []
        self._reasoning_parts = []
        self._on_text = None
        self._on_reasoning = None
        self._emitted = threading.Event()
        self._closed = threading.Event()
        self._generation = 0
        self._tools_hash = None
        self._sent_hashes = []
        self._turn_permission_denials = 0
        self._last_turn_permission_denied = False
        self._cancel_sent = False

    def start(self):
        config_path, scratch_root = prepare_runtime(self.state_dir)
        scratch = os.path.join(scratch_root, uuid.uuid4().hex)
        os.makedirs(scratch, mode=0o700)
        os.chmod(scratch, 0o700)
        self.scratch_cwd = scratch
        env = child_env(self.model_uid, isolated_config_home(self.state_dir))
        argv = [
            self.devin_bin,
            "--config", config_path,
            "--respect-workspace-trust", "false",
            "--permission-mode", "normal",
            "acp",
            "--process-model", "in-process",
            "--model", self.model_uid,
        ]
        self.proc = subprocess.Popen(
            argv,
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            encoding="utf-8",
            errors="replace",
            bufsize=1,
            env=env,
        )
        self._closed.clear()
        self._generation += 1
        generation = self._generation
        threading.Thread(target=self._stdout_reader, args=(self.proc, generation), name="acp-stdout", daemon=True).start()
        threading.Thread(target=self._stderr_reader, args=(self.proc,), name="acp-stderr", daemon=True).start()
        self._request("initialize", {
            "protocolVersion": 1,
            "clientCapabilities": {},
            "clientInfo": {"name": "latticeops-devin-acp", "version": "1.0.0"},
        }, timeout=15)
        result = self._request("session/new", {"cwd": self.scratch_cwd, "mcpServers": []}, timeout=20)
        self.session_id = result.get("sessionId") or result.get("session_id") or result.get("id")
        if not self.session_id:
            raise ACPError("session/new did not return a session id")
        self._select_model(result)
        return self

    def _select_model(self, result):
        options = result.get("configOptions") or result.get("config_options") or []
        for opt in options:
            if not isinstance(opt, dict):
                continue
            category = str(opt.get("category") or opt.get("id") or "").lower()
            if category != "model":
                continue
            values = opt.get("options") or opt.get("values") or opt.get("enabled") or []
            enabled = []

            def add_value(item):
                if isinstance(item, str):
                    enabled.append(item)
                elif isinstance(item, dict):
                    value = item.get("value") or item.get("id") or item.get("model") or item.get("modelUid") or item.get("modelId")
                    if value:
                        enabled.append(str(value))
                    for child in item.get("options") or []:
                        add_value(child)

            for item in values:
                add_value(item)
            if not enabled or self.model_uid in enabled:
                oid = opt.get("id") or opt.get("configId") or "model"
                try:
                    self._request("session/set_config_option", {"sessionId": self.session_id, "configId": oid, "value": self.model_uid}, timeout=10)
                except ACPError:
                    pass
                return
        models = result.get("models")
        available = []
        if isinstance(models, dict):
            for item in models.get("availableModels") or models.get("available_models") or []:
                if isinstance(item, str):
                    available.append(item)
                elif isinstance(item, dict):
                    available.append(str(item.get("id") or item.get("model") or item.get("modelUid") or item.get("modelId") or ""))
        if self.model_uid in available:
            try:
                self._request("session/set_model", {"sessionId": self.session_id, "modelId": self.model_uid}, timeout=10)
            except ACPError:
                pass

    def _stdout_reader(self, proc, generation):
        try:
            for line in proc.stdout:
                line = line.strip()
                if not line:
                    continue
                try:
                    msg = json.loads(line)
                except json.JSONDecodeError:
                    continue
                self._handle_message(msg)
        except Exception:
            pass
        if generation == self._generation:
            self._fail_pending(ACPError("Devin ACP process exited"))

    def _stderr_reader(self, proc):
        try:
            for line in proc.stderr:
                self._stderr_tail.append(line.rstrip("\n"))
        except Exception:
            pass

    def _fail_pending(self, exc):
        with self._pending_lock:
            pending = list(self._pending.values())
            self._pending.clear()
        for q in pending:
            q.put({"error": {"message": str(exc)}})

    def _handle_message(self, msg):
        if "method" in msg and "id" in msg:
            self._handle_server_request(msg)
            return
        if "id" in msg:
            with self._pending_lock:
                q = self._pending.pop(msg.get("id"), None)
            if q:
                q.put(msg)
            return
        if msg.get("method") == "session/update":
            self._handle_update(msg.get("params") or {})

    def _handle_server_request(self, msg):
        mid = msg.get("id")
        method = msg.get("method")
        if method == "session/request_permission":
            self._turn_permission_denials += 1
            response = {"jsonrpc": "2.0", "id": mid, "result": {"outcome": {"outcome": "cancelled"}}}
        else:
            if isinstance(method, str) and (method.startswith("fs/") or method.startswith("terminal/")):
                self._turn_permission_denials += 1
            response = {"jsonrpc": "2.0", "id": mid, "error": {"code": -32601, "message": "Denied by LatticeOps Devin ACP bridge"}}
        try:
            self._send(response)
        except ACPError:
            return
        if (
            self._turn_permission_denials >= 3
            and not self._cancel_sent
            and self.session_id
            and not any("<sw_tool" in p.lower() or "<tool_call" in p.lower() for p in self._text_parts)
        ):
            self._cancel_sent = True
            try:
                self._send({"jsonrpc": "2.0", "method": "session/cancel", "params": {"sessionId": self.session_id}})
            except ACPError:
                pass

    def _chunk_text(self, value):
        if isinstance(value, str):
            return value
        if isinstance(value, dict):
            if isinstance(value.get("text"), str):
                return value["text"]
            if isinstance(value.get("content"), str):
                return value["content"]
        return ""

    def _handle_update(self, params):
        update = params.get("update") if isinstance(params.get("update"), dict) else params
        kind = update.get("sessionUpdate") or update.get("type") or update.get("kind")
        text = self._chunk_text(update.get("content")) or self._chunk_text(update.get("chunk")) or self._chunk_text(update.get("text"))
        if not text:
            return
        if kind == "agent_message_chunk":
            self._text_parts.append(text)
            self._emitted.set()
            if self._on_text:
                self._on_text(text)
        elif kind == "agent_thought_chunk":
            self._reasoning_parts.append(text)
            self._emitted.set()
            if self._on_reasoning:
                self._on_reasoning(text)

    def _send(self, obj):
        data = json.dumps(obj, separators=(",", ":")) + "\n"
        with self._send_lock:
            proc = self.proc
            stdin = proc.stdin if proc else None
            if not proc or not stdin or getattr(stdin, "closed", False):
                raise ACPError("Devin ACP process is not running")
            try:
                stdin.write(data)
                stdin.flush()
            except (BrokenPipeError, OSError, EOFError, ValueError) as exc:
                raise ACPError(f"Devin ACP process pipe closed: {exc}") from exc

    def _request(self, method, params, timeout):
        mid = self._next_id
        self._next_id += 1
        q = queue.Queue(maxsize=1)
        with self._pending_lock:
            self._pending[mid] = q
        try:
            self._send({"jsonrpc": "2.0", "id": mid, "method": method, "params": params})
            msg = q.get(timeout=timeout)
        except queue.Empty:
            with self._pending_lock:
                self._pending.pop(mid, None)
            tail = " | ".join(self._stderr_tail)
            raise ACPError(f"timeout waiting for {method}" + (f": {tail}" if tail else ""))
        except Exception:
            with self._pending_lock:
                self._pending.pop(mid, None)
            raise
        if "error" in msg:
            err = msg["error"] if isinstance(msg["error"], dict) else {}
            raise ACPError(err.get("message") or f"{method} failed")
        return msg.get("result") or {}

    def alive(self):
        return bool(self.proc and self.proc.poll() is None)

    def _prompt(self, prompt, timeout_seconds, on_text, on_reasoning):
        self._text_parts = []
        self._reasoning_parts = []
        self._turn_permission_denials = 0
        self._cancel_sent = False
        self._emitted.clear()
        self._on_text = on_text
        self._on_reasoning = on_reasoning
        try:
            result = self._request("session/prompt", {
                "sessionId": self.session_id,
                "prompt": [{"type": "text", "text": prompt}],
            }, timeout=timeout_seconds)
        finally:
            self._on_text = None
            self._on_reasoning = None
        return result, "".join(self._text_parts), "".join(self._reasoning_parts)

    def _has_sw_tool_markup(self, text: str) -> bool:
        lower = (text or "").lower()
        return "<sw_tool" in lower or "<tool_call" in lower

    def run_turn(self, turns, tools, tool_choice, timeout_seconds, prompt_token_budget, on_text=None, on_reasoning=None) -> TurnResult:
        incoming_hashes = [turn_hash(t) for t in turns]
        incoming_tools_hash = tools_hash(tools or [], tool_choice)
        reusable = (
            self.alive()
            and self.session_id
            and self._tools_hash == incoming_tools_hash
            and len(self._sent_hashes) <= len(incoming_hashes)
            and self._sent_hashes == incoming_hashes[:len(self._sent_hashes)]
        )
        fresh_started = self.alive() and self.session_id and self._tools_hash is None and not self._sent_hashes
        if reusable:
            delta = turns[len(self._sent_hashes):]
            if not delta:
                raise ACPError("no new transcript turns for incremental ACP prompt")
            prompt = format_delta_prompt(delta, has_tools=bool(tools), native_tool_rejected=self._last_turn_permission_denied)
            try:
                result, text, reasoning = self._prompt(prompt, timeout_seconds, on_text, on_reasoning)
                reused = True
            except Exception as exc:
                if self._emitted.is_set() or RATE_LIMIT_RE.search(str(exc)):
                    raise
                self.close()
                self.start()
                prompt = format_initial_prompt(turns, tools or [], tool_choice, prompt_token_budget)
                result, text, reasoning = self._prompt(prompt, timeout_seconds, on_text, on_reasoning)
                reused = False
        else:
            if not fresh_started:
                self.close()
                self.start()
            prompt = format_initial_prompt(turns, tools or [], tool_choice, prompt_token_budget)
            result, text, reasoning = self._prompt(prompt, timeout_seconds, on_text, on_reasoning)
            reused = False

        had_denial = self._turn_permission_denials > 0
        self._last_turn_permission_denied = had_denial
        if (
            tools
            and had_denial
            and not self._has_sw_tool_markup(text)
            and self.alive()
            and self.session_id
            and (self._cancel_sent or self._turn_permission_denials >= 2 or not text.strip())
        ):
            corrective = format_delta_prompt(
                [
                    "System: [Bridge notice] Native Devin tools are disabled and your permission request was cancelled. "
                    'Do NOT call native tools. Emit a plain-text <sw_tool>{"name":"<tool_name>","arguments":{}}</sw_tool> block for the required declared host tool now, or answer directly without tools if none is needed.'
                ],
                has_tools=True,
                native_tool_rejected=True,
            )
            c_result, c_text, c_reasoning = self._prompt(corrective, timeout_seconds, on_text, on_reasoning)
            result = c_result or result
            if c_text:
                text = (text + "\n" + c_text).strip() if text.strip() else c_text
            if c_reasoning:
                reasoning = (reasoning + "\n" + c_reasoning).strip() if reasoning else c_reasoning
            self._last_turn_permission_denied = self._turn_permission_denials > 0

        self._sent_hashes = incoming_hashes
        self._tools_hash = incoming_tools_hash
        stop = result.get("stopReason") or result.get("stop_reason") or "end_turn"
        return TurnResult(text, reasoning, stop, len(prompt), reused)

    def close(self):
        with self._close_lock:
            self._generation += 1
            proc = self.proc
            self.proc = None
            self.session_id = None
            self._sent_hashes = []
            self._tools_hash = None
            scratch = self.scratch_cwd
            self.scratch_cwd = None
        if not proc:
            if scratch:
                shutil.rmtree(scratch, ignore_errors=True)
            self._fail_pending(ACPError("Devin ACP session closed"))
            self._closed.set()
            return
        with self._send_lock:
            try:
                if proc.stdin:
                    proc.stdin.close()
            except Exception:
                pass
        if proc.poll() is None:
            try:
                proc.send_signal(signal.SIGTERM)
                proc.wait(timeout=2)
            except Exception:
                try:
                    proc.kill()
                except Exception:
                    pass
                try:
                    proc.wait(timeout=1)
                except Exception:
                    pass
        for pipe in (proc.stdout, proc.stderr):
            try:
                if pipe:
                    pipe.close()
            except Exception:
                pass
        self._fail_pending(ACPError("Devin ACP session closed"))
        if scratch:
            shutil.rmtree(scratch, ignore_errors=True)
        self._closed.set()


class _Entry:
    def __init__(self):
        self.lock = threading.Lock()
        self.session = None
        self.last_used = time.time()
        self.created = time.time()
        self.last_diagnostics = {}


class ACPSessionPool:
    def __init__(self, devin_bin, state_dir=None, max_sessions=6, idle_ttl=600):
        self.devin_bin = devin_bin
        self.state_dir = state_dir or default_state_dir()
        self.max_sessions = int(max_sessions)
        self.idle_ttl = int(idle_ttl)
        self._entries = {}
        self._lock = threading.Lock()
        self._stop = threading.Event()
        self._reaper = threading.Thread(target=self._reap_loop, name="acp-session-reaper", daemon=True)
        self._reaper.start()

    def _evict_idle_locked(self):
        candidates = []
        for key, entry in self._entries.items():
            if not entry.lock.locked():
                candidates.append((entry.last_used, key, entry))
        if not candidates:
            return False
        _, key, entry = sorted(candidates, key=lambda x: x[0])[0]
        del self._entries[key]
        if entry.session:
            entry.session.close()
        return True

    def _entry_for(self, key):
        with self._lock:
            entry = self._entries.get(key)
            if entry:
                return entry
            if len(self._entries) >= self.max_sessions and not self._evict_idle_locked():
                raise PoolBusyError()
            entry = _Entry()
            self._entries[key] = entry
            return entry

    def run_turn(self, session_key, model_uid, turns, tools, tool_choice, timeout_seconds, prompt_token_budget, on_text=None, on_reasoning=None):
        key = (session_key, model_uid)
        entry = self._entry_for(key)
        with entry.lock:
            try:
                if entry.session is not None and not entry.session.alive():
                    session = entry.session
                    session.close()
                    entry.last_diagnostics = {
                        "alive": False,
                        "stderr_tail": list(session._stderr_tail),
                    }
                    entry.session = None
                if entry.session is None:
                    session = ACPSession(self.devin_bin, model_uid, self.state_dir)
                    try:
                        session.start()
                    except Exception:
                        session.close()
                        raise
                    entry.session = session
                result = entry.session.run_turn(turns, tools, tool_choice, timeout_seconds, prompt_token_budget, on_text, on_reasoning)
                entry.last_used = time.time()
                return result
            except Exception:
                if entry.session:
                    session = entry.session
                    session.close()
                    entry.last_diagnostics = {
                        "alive": False,
                        "stderr_tail": list(session._stderr_tail),
                    }
                    entry.session = None
                entry.last_used = time.time()
                raise


    def diagnostics(self, session_key, model_uid):
        key = (session_key, model_uid)
        with self._lock:
            entry = self._entries.get(key)
        if not entry:
            return {}
        if not entry.session:
            return dict(entry.last_diagnostics)
        session = entry.session
        return {
            "alive": session.alive(),
            "stderr_tail": list(session._stderr_tail),
        }

    def close_key(self, session_key, model_uid):
        key = (session_key, model_uid)
        with self._lock:
            entry = self._entries.pop(key, None)
        if entry:
            with entry.lock:
                if entry.session:
                    entry.session.close()

    def cancel_key(self, session_key, model_uid):
        key = (session_key, model_uid)
        with self._lock:
            entry = self._entries.pop(key, None)
        if entry and entry.session:
            entry.session.close()

    def active_count(self):
        with self._lock:
            return sum(1 for e in self._entries.values() if e.session is not None and e.session.alive())

    def _reap_loop(self):
        while not self._stop.wait(min(30, max(1, self.idle_ttl // 4))):
            cutoff = time.time() - self.idle_ttl
            doomed = []
            with self._lock:
                for key, entry in list(self._entries.items()):
                    if entry.last_used < cutoff and not entry.lock.locked():
                        doomed.append((key, entry))
                        del self._entries[key]
            for _, entry in doomed:
                if entry.session:
                    entry.session.close()

    def close_all(self):
        self._stop.set()
        with self._lock:
            entries = list(self._entries.values())
            self._entries.clear()
        for entry in entries:
            if entry.session:
                entry.session.close()


class ModelCatalog:
    def __init__(self, devin_bin, ttl=300):
        self.devin_bin = devin_bin
        self.ttl = ttl
        self._models = None
        self._loaded = 0
        self._lock = threading.Lock()

    @staticmethod
    def _extract(value, found):
        if isinstance(value, dict):
            uid = value.get("model_uid") or value.get("modelUid") or value.get("uid")
            if isinstance(uid, str) and uid:
                found.append(uid)
            for child in value.values():
                ModelCatalog._extract(child, found)
        elif isinstance(value, list):
            for child in value:
                ModelCatalog._extract(child, found)

    @staticmethod
    def _ordered(models):
        uniq = list(dict.fromkeys(models))
        priority = lambda m: (0 if m.startswith("swe-2-1") or m.startswith("swe-2-flash") else 1, m)
        return sorted(uniq, key=priority)

    def models(self):
        with self._lock:
            if self._models is not None and time.time() - self._loaded < self.ttl:
                return list(self._models)
            try:
                proc = subprocess.run(
                    [self.devin_bin, "models", "list", "--format", "json"],
                    text=True,
                    stdout=subprocess.PIPE,
                    stderr=subprocess.PIPE,
                    timeout=15,
                    check=False,
                )
                data = json.loads(proc.stdout) if proc.returncode == 0 and proc.stdout.strip() else []
                found = []
                self._extract(data, found)
                models = self._ordered(found) or list(FALLBACK_MODELS)
            except Exception:
                models = list(FALLBACK_MODELS)
            self._models = models
            self._loaded = time.time()
            return list(models)
