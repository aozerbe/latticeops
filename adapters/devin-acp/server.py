#!/usr/bin/env python3
import hashlib
import hmac
import ipaddress
import json
import re
import os
import queue
import signal
import socket
import sys
import threading
import time
import uuid
from datetime import datetime, timedelta, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from acp_session import ACPSessionPool, ModelCatalog, PoolBusyError, RATE_LIMIT_RE as _RATE_LIMIT_RE
from openai_wire import (
    SSE_DONE,
    SSEToolFilter,
    WireError,
    build_completion_json,
    build_error_json,
    estimate_tokens,
    extract_tool_calls,
    format_sse_chunk,
    parse_chat_request,
    render_transcript_turns,
)

MAX_BODY = 16 * 1024 * 1024


class Config:
    def __init__(self):
        self.bind = os.environ.get("DEVIN_BRIDGE_BIND", "127.0.0.1:4098")
        self.host, self.port = parse_bind(self.bind)
        self.token = os.environ.get("DEVIN_BRIDGE_TOKEN", "")
        if not valid_token(self.token):
            raise ValueError("DEVIN_BRIDGE_TOKEN is required and must be at least 32 non-whitespace characters")
        self.devin_cli = os.environ.get("DEVIN_CLI_PATH", "/home/boris/.local/bin/devin")
        self.max_sessions = env_int("DEVIN_BRIDGE_MAX_SESSIONS", 6, 1)
        self.idle_ttl = env_int("DEVIN_BRIDGE_IDLE_TTL", 600, 1)
        self.timeout_seconds = env_int("DEVIN_BRIDGE_TIMEOUT_SECONDS", 600, 1)
        self.prompt_tokens = env_int("DEVIN_BRIDGE_PROMPT_TOKENS", 180000, 1024)
        self.state_dir = os.environ.get("DEVIN_BRIDGE_STATE_DIR", "/tmp/devin-acp-bridge")


def env_int(name, default, minimum):
    try:
        value = int(os.environ.get(name, str(default)))
    except ValueError:
        raise ValueError(f"{name} must be an integer")
    if value < minimum:
        raise ValueError(f"{name} must be at least {minimum}")
    return value


def valid_token(token):
    return isinstance(token, str) and len(token) >= 32 and not any(c.isspace() for c in token)


def parse_bind(value):
    host, sep, port_text = value.rpartition(":")
    if not sep or not host:
        raise ValueError("DEVIN_BRIDGE_BIND must be host:port")
    host = host.strip("[]")
    try:
        port = int(port_text)
    except ValueError:
        raise ValueError("DEVIN_BRIDGE_BIND port must be an integer")
    if not (1 <= port <= 65535):
        raise ValueError("DEVIN_BRIDGE_BIND port must be between 1 and 65535")
    if host == "localhost":
        return host, port
    try:
        ip = ipaddress.ip_address(host)
    except ValueError:
        raise ValueError("DEVIN_BRIDGE_BIND host must be loopback")
    if not ip.is_loopback:
        raise ValueError("DEVIN_BRIDGE_BIND host must be loopback")
    return host, port


def openai_finish(stop_reason, has_tools):
    if has_tools:
        return "tool_calls"
    return {"end_turn": "stop", "tool_use": "tool_calls", "max_tokens": "length"}.get(stop_reason, stop_reason or "stop")


def log_tool_parse_error(tag, raw, exc):
    digest = hashlib.sha256((raw or "").encode("utf-8", "replace")).hexdigest()[:12]
    print(
        f"devin-acp-bridge: unparseable {tag} block preserved as visible content "
        f"(payload_bytes={len(raw or '')}, payload_sha256={digest}, error={type(exc).__name__})",
        file=sys.stderr,
        flush=True,
    )


def safe_detail(value, limit=240):
    text = " ".join(str(value or "").split())
    text = re.sub(r"(?i)(bearer\s+)[A-Za-z0-9._~+/=-]+", r"\1[redacted]", text)
    text = re.sub(r"(?i)((?:authorization|cookie|api[-_ ]?key|token|secret|password)\s*[:=]\s*)[^,;\s]+", r"\1[redacted]", text)
    return text[: limit - 3] + "..." if len(text) > limit else text


HIDDEN_MODELS = {"swe-2-1-medium"}


def session_fingerprint(session_key):
    return hashlib.sha256(session_key.encode("utf-8")).hexdigest()[:12]


_RESET_DURATION_RE = re.compile(
    r"(?:reset|try again|retry)\s+(?:in|after)\s+(?:about\s+)?(\d+)\s*(seconds?|secs?|s|minutes?|mins?|m|hours?|hrs?|h)\b",
    re.IGNORECASE,
)
# Absolute reset clock, e.g. "your limit will reset at 14:11 UTC" — used when the
# relative form ("in 30 minutes") is absent. Requires a reset-ish keyword nearby so
# an unrelated timestamp in the message doesn't parse.
_RESET_CLOCK_RE = re.compile(
    r"(?:reset(?:s|ting)?|try again|retry|available|resumes?)[^.\n]{0,32}?\bat\s+(\d{1,2}):(\d{2})\s*(?:utc|gmt)\b",
    re.IGNORECASE,
)

DEFAULT_RATE_LIMIT_RETRY_AFTER = 60


def parse_retry_after_seconds(exc, now=None):
    text = str(exc or "")
    rel_secs = None
    m = _RESET_DURATION_RE.search(text)
    if m:
        amount = int(m.group(1))
        if amount > 0:
            unit = m.group(2).lower()
            if unit.startswith("h"):
                rel_secs = amount * 3600
            elif unit.startswith("m"):
                rel_secs = amount * 60
            else:
                rel_secs = amount
    clock_secs = None
    clock = _RESET_CLOCK_RE.search(text)
    if clock:
        hour, minute = int(clock.group(1)), int(clock.group(2))
        if 0 <= hour <= 23 and 0 <= minute <= 59:
            now = now or datetime.now(timezone.utc)
            target = now.replace(hour=hour, minute=minute, second=0, microsecond=0)
            if target <= now:
                target += timedelta(days=1)
            clock_secs = int((target - now).total_seconds())
    # Devin formats reset clocks to the minute without seconds, so a short
    # countdown like "in 16 seconds (at 13:13 UTC)" is often ~1 minute shorter
    # than the actual wall-clock reset. Prefer the clock when it falls shortly
    # after a sub-5m relative countdown.
    if rel_secs is not None and clock_secs is not None and rel_secs < 300 and rel_secs < clock_secs <= rel_secs + 120:
        return max(1, min(clock_secs, 3600))
    if rel_secs is not None:
        return max(1, min(rel_secs, 3600))
    if clock_secs is not None:
        return max(1, min(clock_secs, 3600))
    return None


def classify_bridge_error(exc):
    text = str(exc).lower()
    if _RATE_LIMIT_RE.search(text):
        return "acp_rate_limit"
    if "timeout waiting for initialize" in text or "timeout waiting for session/new" in text:
        return "acp_handshake_timeout"
    if "timeout waiting for session/prompt" in text:
        return "acp_turn_timeout"
    if "process exited" in text or "process is not running" in text or "pipe closed" in text or "broken pipe" in text:
        return "acp_process_exit"
    if "session/new" in text or "initialize" in text:
        return "acp_handshake_error"
    if "permission" in text or "denied" in text:
        return "permission_or_refusal"
    return "acp_turn_error"


def log_bridge_error(handler, event, exc, model, session_key):
    pool = handler.server.pool
    diag = pool.diagnostics(session_key, model) if hasattr(pool, "diagnostics") else {}
    record = {
        "ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "event": event,
        "kind": classify_bridge_error(exc),
        "model": model,
        "session": session_fingerprint(session_key),
        "active_sessions": pool.active_count(),
        "error_type": type(exc).__name__,
        "error": safe_detail(exc),
    }
    tail = diag.get("stderr_tail") or []
    if tail:
        record["stderr_tail"] = [safe_detail(x, 180) for x in tail[-8:]]
    print("devin-acp-bridge: " + json.dumps(record, separators=(",", ":"), ensure_ascii=False), file=sys.stderr, flush=True)


class BridgeHTTPServer(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True

    def __init__(self, server_address, handler_class, config):
        super().__init__(server_address, handler_class)
        self.config = config
        self.pool = ACPSessionPool(config.devin_cli, config.state_dir, config.max_sessions, config.idle_ttl)
        self.catalog = ModelCatalog(config.devin_cli)


def make_server(config):
    cls = BridgeHTTPServer
    if ":" in config.host:
        class BridgeHTTPServerV6(BridgeHTTPServer):
            address_family = socket.AF_INET6
        cls = BridgeHTTPServerV6
    return cls((config.host, config.port), BridgeHandler, config)


class BridgeHandler(BaseHTTPRequestHandler):
    server_version = "DevinACPBridge/1.0"

    def log_message(self, fmt, *args):
        sys.stderr.write("%s - %s\n" % (self.address_string(), fmt % args))

    def _origin_rejected(self):
        if self.headers.get("Origin") is not None:
            self.send_error_json(403, "Origin headers are forbidden", "forbidden")
            return True
        return False

    def _authorized(self):
        expected = self.server.config.token
        auth = self.headers.get("Authorization", "")
        prefix = "Bearer "
        if not auth.startswith(prefix):
            return False
        return hmac.compare_digest(auth[len(prefix):].encode("utf-8"), expected.encode("utf-8"))

    def _require_auth(self):
        if not self._authorized():
            self.send_error_json(401, "Missing or invalid bearer token", "unauthorized")
            return False
        return True

    def send_json(self, status, obj, extra_headers=None):
        body = json.dumps(obj, separators=(",", ":"), ensure_ascii=False).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        if extra_headers:
            for k, v in extra_headers.items():
                self.send_header(k, str(v))
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def send_error_json(self, status, message, code=None, err_type="invalid_request_error", extra_headers=None):
        self.send_json(status, build_error_json(message, err_type, code), extra_headers=extra_headers)

    def do_GET(self):
        if self._origin_rejected():
            return
        path = self.path.split("?", 1)[0]
        if path == "/health":
            self.send_json(200, {"ok": True, "service": "devin-acp-bridge", "active_sessions": self.server.pool.active_count()})
            return
        if path.startswith("/v1/") and not self._require_auth():
            return
        if path == "/v1/models":
            now = int(time.time())
            models = [
                {"id": model, "object": "model", "created": now, "owned_by": "devin"}
                for model in self.server.catalog.models()
                if model not in HIDDEN_MODELS
            ]
            self.send_json(200, {"object": "list", "data": models})
            return
        self.send_error_json(404, "not found", "not_found")

    def _read_body(self):
        length_text = self.headers.get("Content-Length")
        if length_text is not None:
            try:
                length = int(length_text)
            except ValueError:
                raise WireError(400, "invalid Content-Length", "invalid_body")
            if length < 0:
                raise WireError(400, "invalid Content-Length", "invalid_body")
            if length > MAX_BODY:
                raise WireError(413, "request body exceeds 16 MiB", "payload_too_large")
            return self.rfile.read(length)
        body = self.rfile.read(MAX_BODY + 1)
        if len(body) > MAX_BODY:
            raise WireError(413, "request body exceeds 16 MiB", "payload_too_large")
        return body

    def do_POST(self):
        if self._origin_rejected():
            return
        path = self.path.split("?", 1)[0]
        if path.startswith("/v1/") and not self._require_auth():
            return
        if path != "/v1/chat/completions":
            self.send_error_json(404, "not found", "not_found")
            return
        try:
            raw = self._read_body()
            payload = json.loads(raw.decode("utf-8"))
        except WireError as exc:
            self.send_error_json(exc.status, exc.message, exc.code)
            return
        except Exception:
            self.send_error_json(400, "request body must be valid JSON", "invalid_json")
            return
        try:
            req = parse_chat_request(payload, self.server.config.prompt_tokens)
        except WireError as exc:
            self.send_error_json(exc.status, exc.message, exc.code)
            return
        if req.model in HIDDEN_MODELS:
            self.send_error_json(404, "model is not available through this bridge", "model_not_available")
            return

        session_header = self.headers.get("X-LatticeOps-Session") or self.headers.get("X-ScopeWeaver-Session")
        ephemeral = not session_header
        session_key = session_header or f"one-shot-{uuid.uuid4().hex}"
        try:
            if req.stream:
                self._handle_stream(req, session_key)
            else:
                self._handle_nonstream(req, session_key)
        except PoolBusyError as exc:
            log_bridge_error(self, "pool_busy", exc, req.model, session_key)
            try:
                self.send_error_json(503, str(exc), "server_busy", "server_error")
            except (BrokenPipeError, ConnectionError, OSError):
                pass
        except (BrokenPipeError, ConnectionError, EOFError):
            self.server.pool.cancel_key(session_key, req.model)
        except Exception as exc:
            log_bridge_error(self, "turn_failed", exc, req.model, session_key)
            try:
                kind = classify_bridge_error(exc)
                detail = safe_detail(exc)
                if kind == "acp_rate_limit":
                    retry_after = parse_retry_after_seconds(exc)
                    if retry_after is None:
                        # Unannounced rate limit: default to a short cooldown and embed a
                        # machine-parseable hint in the body, because OpenAI-compatible SDK
                        # clients surface only status+body in error text, never the header.
                        retry_after = DEFAULT_RATE_LIMIT_RETRY_AFTER
                        detail = f"{detail} (retry after {retry_after} seconds)"
                    self.send_error_json(
                        429,
                        f"Devin ACP bridge turn failed ({kind}): {detail}",
                        "rate_limit_exceeded",
                        "rate_limit_error",
                        extra_headers={"Retry-After": str(retry_after)},
                    )
                else:
                    self.send_error_json(500, f"Devin ACP bridge turn failed ({kind}): {detail}", "bridge_error", "server_error")
            except (BrokenPipeError, ConnectionError, OSError):
                pass
        finally:
            if ephemeral:
                self.server.pool.close_key(session_key, req.model)

    def _run_turn(self, req, session_key, on_text=None, on_reasoning=None):
        turns = render_transcript_turns(req.messages)
        return self.server.pool.run_turn(
            session_key,
            req.model,
            turns,
            req.tools or [],
            req.tool_choice,
            self.server.config.timeout_seconds,
            self.server.config.prompt_tokens,
            on_text,
            on_reasoning,
        )

    @staticmethod
    def _declared_tools(req):
        names = set()
        for tool in req.tools or []:
            fn = tool.get("function") if isinstance(tool, dict) and isinstance(tool.get("function"), dict) else {}
            if fn.get("name"):
                names.add(fn["name"])
        return names

    @staticmethod
    def _usage(result, content, reasoning, calls):
        prompt = max(1, result.prompt_chars // 4) if result.prompt_chars else 1
        completion_text = (content or "") + (reasoning or "") + "".join(c["function"]["arguments"] for c in calls)
        completion = estimate_tokens(completion_text)
        return prompt, completion

    def _handle_nonstream(self, req, session_key):
        result = self._run_turn(req, session_key)
        names = self._declared_tools(req)
        calls, cleaned = extract_tool_calls(result.text, names, on_parse_error=log_tool_parse_error)
        finish = openai_finish(result.stop_reason, bool(calls))
        prompt_tokens, completion_tokens = self._usage(result, cleaned, result.reasoning, calls)
        body = build_completion_json(
            f"chatcmpl-devin-{uuid.uuid4().hex[:20]}",
            req.model,
            cleaned,
            result.reasoning,
            calls,
            finish,
            prompt_tokens,
            completion_tokens,
        )
        self.send_json(200, body)

    def _handle_stream(self, req, session_key):
        completion_id = f"chatcmpl-devin-{uuid.uuid4().hex[:20]}"
        write_lock = threading.Lock()
        events = queue.Queue()
        filter_ = SSEToolFilter(self._declared_tools(req)) if req.tools else None

        def on_text(chunk):
            events.put(("text", chunk))

        def on_reasoning(chunk):
            events.put(("reasoning", chunk))

        def run():
            try:
                result = self._run_turn(req, session_key, on_text, on_reasoning)
                events.put(("done", result))
            except Exception as exc:
                events.put(("error", exc))

        worker = threading.Thread(target=run, name="openai-sse-turn", daemon=True)
        worker.start()
        headers_sent = False

        def send_headers():
            nonlocal headers_sent
            if not headers_sent:
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.send_header("Cache-Control", "no-cache")
                self.send_header("Connection", "close")
                self.end_headers()
                headers_sent = True

        def write(data):
            with write_lock:
                self.wfile.write(data)
                self.wfile.flush()

        def abort_on_disconnect():
            self.server.pool.cancel_key(session_key, req.model)

        def client_disconnected():
            conn = getattr(self, "connection", None)
            if conn is None or not hasattr(conn, "recv"):
                return False
            try:
                peek = conn.recv(1, socket.MSG_PEEK | socket.MSG_DONTWAIT)
                return peek == b""
            except BlockingIOError:
                return False
            except (ConnectionError, OSError):
                return True

        result = None
        try:
            while result is None:
                try:
                    kind, payload = events.get(timeout=0.25)
                except queue.Empty:
                    if client_disconnected():
                        abort_on_disconnect()
                        return
                    continue
                if kind == "error":
                    if not headers_sent:
                        raise payload
                    log_bridge_error(self, "stream_turn_failed_after_headers", payload, req.model, session_key)
                    # The turn died after streaming began, so a clean finish frame
                    # is impossible. Emit an in-band error object for clients that
                    # surface one, and close WITHOUT [DONE]: a stream with neither
                    # finish_reason nor the sentinel is detectably truncated, while
                    # writing [DONE] here would disguise the failure as a clean,
                    # empty completion.
                    try:
                        err_kind = classify_bridge_error(payload)
                        detail = safe_detail(payload)
                        err_type = "server_error"
                        err_code = "bridge_error"
                        if err_kind == "acp_rate_limit":
                            err_type = "rate_limit_error"
                            err_code = "rate_limit_exceeded"
                            if parse_retry_after_seconds(payload) is None:
                                detail = f"{detail} (retry after {DEFAULT_RATE_LIMIT_RETRY_AFTER} seconds)"
                        frame = json.dumps(build_error_json(
                            f"Devin ACP bridge turn failed mid-stream ({err_kind}): {detail}",
                            err_type,
                            err_code,
                        )).encode("utf-8")
                        write(b"data: " + frame + b"\n\n")
                    except (BrokenPipeError, ConnectionError, OSError):
                        abort_on_disconnect()
                    except Exception:
                        pass
                    return
                if kind == "done":
                    result = payload
                    break
                if kind == "text":
                    safe = filter_.feed(payload) if filter_ else payload
                    if safe:
                        send_headers()
                        write(format_sse_chunk(completion_id, req.model, content=safe))
                elif kind == "reasoning" and payload:
                    send_headers()
                    write(format_sse_chunk(completion_id, req.model, reasoning=payload))

            send_headers()
            tail = filter_.finish() if filter_ else ""
            if tail:
                write(format_sse_chunk(completion_id, req.model, content=tail))
            names = self._declared_tools(req)
            raw_text = filter_.raw_text if filter_ else result.text
            calls, cleaned = extract_tool_calls(raw_text, names, on_parse_error=log_tool_parse_error)
            stream_calls = []
            for index, call in enumerate(calls):
                stream_calls.append({
                    "index": index,
                    "id": call["id"],
                    "type": call["type"],
                    "function": call["function"],
                })
            if stream_calls:
                write(format_sse_chunk(completion_id, req.model, tool_calls=stream_calls))
            finish = openai_finish(result.stop_reason, bool(calls))
            prompt_tokens, completion_tokens = self._usage(result, cleaned, result.reasoning, calls)
            write(format_sse_chunk(
                completion_id,
                req.model,
                finish_reason=finish,
                prompt_tokens=prompt_tokens,
                completion_tokens=completion_tokens,
            ))
            write(SSE_DONE)
        except (BrokenPipeError, ConnectionError, EOFError, OSError):
            abort_on_disconnect()
            return


def main():
    try:
        config = Config()
    except ValueError as exc:
        print(f"devin-acp-bridge: {exc}", file=sys.stderr)
        return 2
    server = make_server(config)
    stopping = threading.Event()

    def stop(signum, frame):
        if stopping.is_set():
            return
        stopping.set()
        threading.Thread(target=server.shutdown, daemon=True).start()

    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGINT, stop)
    try:
        server.serve_forever(poll_interval=0.2)
    finally:
        server.pool.close_all()
        server.server_close()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
