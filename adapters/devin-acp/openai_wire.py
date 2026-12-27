import hashlib
import json
import os
import re
import tempfile
import time
import uuid
from dataclasses import dataclass
from typing import Any

SSE_DONE = b"data: [DONE]\n\n"


def default_state_dir(prefix: str = "devin-acp-bridge") -> str:
    override = (
        os.environ.get("DEVIN_ACP_STATE_DIR")
        or os.environ.get("DEVIN_BRIDGE_STATE_DIR")
        or ""
    ).strip()
    if override:
        return override
    uid = os.getuid() if hasattr(os, "getuid") else None
    name = f"{prefix}-{uid}" if uid is not None else prefix
    return os.path.join(tempfile.gettempdir(), name)


class WireError(Exception):
    def __init__(self, status: int, message: str, code: str | None = None):
        super().__init__(message)
        self.status = status
        self.message = message
        self.code = code


@dataclass
class ChatRequest:
    model: str
    messages: list[dict]
    stream: bool = False
    tools: list | None = None
    tool_choice: Any = None
    max_tokens: int | None = None
    max_completion_tokens: int | None = None
    stop: Any = None
    prompt_tokens: int = 180000


def parse_chat_request(payload: dict, default_prompt_tokens: int = 180000) -> ChatRequest:
    if not isinstance(payload, dict):
        raise WireError(400, "request body must be a JSON object", "invalid_body")
    model = payload.get("model")
    if not isinstance(model, str) or not model.strip():
        raise WireError(400, "model must be a non-empty string", "invalid_model")
    messages = payload.get("messages")
    if not isinstance(messages, list) or not messages or not all(isinstance(m, dict) for m in messages):
        raise WireError(400, "messages must be a non-empty list of objects", "invalid_messages")
    for i, msg in enumerate(messages):
        if not isinstance(msg.get("role"), str) or not msg["role"].strip():
            raise WireError(400, f"messages[{i}].role must be a non-empty string", "invalid_messages")
    stream = payload.get("stream", False)
    if not isinstance(stream, bool):
        raise WireError(400, "stream must be a boolean", "invalid_stream")
    tools = payload.get("tools")
    if tools is not None and not isinstance(tools, list):
        raise WireError(400, "tools must be a list when present", "invalid_tools")
    tool_choice = payload.get("tool_choice")
    max_tokens = payload.get("max_tokens")
    max_completion_tokens = payload.get("max_completion_tokens")
    for name, value in (("max_tokens", max_tokens), ("max_completion_tokens", max_completion_tokens)):
        if value is not None and (not isinstance(value, int) or isinstance(value, bool) or value < 0):
            raise WireError(400, f"{name} must be a non-negative integer", "invalid_tokens")
    stop = payload.get("stop")
    if stop is not None and not isinstance(stop, (str, list)):
        raise WireError(400, "stop must be a string or list when present", "invalid_stop")
    if isinstance(stop, list) and not all(isinstance(x, str) for x in stop):
        raise WireError(400, "stop list entries must be strings", "invalid_stop")
    return ChatRequest(model.strip(), messages, stream, tools, tool_choice, max_tokens, max_completion_tokens, stop, default_prompt_tokens)


def _content_text(content: Any) -> str:
    if content is None:
        return ""
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        parts = []
        for part in content:
            if isinstance(part, dict) and part.get("type") == "text" and isinstance(part.get("text"), str):
                parts.append(part["text"])
            elif isinstance(part, str):
                parts.append(part)
        return "".join(parts)
    return str(content)


def _arguments_object(value: Any) -> Any:
    if isinstance(value, str):
        try:
            return json.loads(value)
        except Exception:
            return value
    return value


def _sanitize_reasoning_text(text: str) -> str:
    if not text:
        return ""
    cleaned = strip_control_leaks(text)
    _, cleaned = extract_tool_calls(cleaned)
    cleaned = re.sub(r"<\s*/?\s*(?:sw_tool|tool_call)\s*>", "", cleaned, flags=re.IGNORECASE)
    return re.sub(r"\n{3,}", "\n\n", cleaned).strip()


def _sanitize_transcript_content(text: str) -> str:
    cleaned = strip_control_leaks(text)
    if not cleaned:
        return ""
    return re.sub(
        r"(<think(?:ing)?>)(.*?)(</think(?:ing)?>)",
        lambda m: f"{m.group(1)}{_sanitize_reasoning_text(m.group(2))}{m.group(3)}",
        cleaned,
        flags=re.IGNORECASE | re.DOTALL,
    )


def render_transcript_turns(messages: list[dict]) -> list[str]:
    turns = []
    for msg in messages:
        role = str(msg.get("role", "user")).strip() or "user"
        label = role[:1].upper() + role[1:]
        text = _sanitize_transcript_content(_content_text(msg.get("content")))
        if role == "assistant":
            body = text
            for call in msg.get("tool_calls") or []:
                if not isinstance(call, dict):
                    continue
                fn = call.get("function") if isinstance(call.get("function"), dict) else {}
                name = fn.get("name") or call.get("name") or ""
                args = fn.get("arguments", call.get("arguments", "{}"))
                if not isinstance(args, str):
                    args = json.dumps(args, separators=(",", ":"), ensure_ascii=False)
                encoded = json.dumps({"name": name, "arguments": _arguments_object(args)}, separators=(",", ":"), ensure_ascii=False)
                body += ("\n" if body else "") + f"<sw_tool>{encoded}</sw_tool>"
            if body:
                turns.append(f"{label}: {body}")
        elif role == "tool":
            call_id = msg.get("tool_call_id") or "unknown"
            turns.append(f"Tool[{call_id}]: {text}")
        elif text:
            turns.append(f"{label}: {text}")
    return turns


def turn_hash(turn: str) -> str:
    return hashlib.sha256(turn.encode("utf-8")).hexdigest()


def tools_hash(tools: list, tool_choice: Any) -> str:
    blob = json.dumps({"tools": tools or [], "tool_choice": tool_choice}, sort_keys=True, separators=(",", ":"), ensure_ascii=False)
    return hashlib.sha256(blob.encode("utf-8")).hexdigest()


def estimate_tokens(text: str) -> int:
    return max(1, len(text) // 4) if text else 0


def _fit_turns(turns: list[str], token_budget: int) -> list[str]:
    budget_chars = max(1, token_budget * 4)
    system_end = 0
    while system_end < len(turns) and turns[system_end].startswith("System:"):
        system_end += 1
    system = turns[:system_end]
    rest = turns[system_end:]
    kept = []
    used = sum(len(t) + 2 for t in system)
    omitted = 0
    for turn in reversed(rest):
        cost = len(turn) + 2
        if used + cost <= budget_chars or not kept:
            kept.append(turn)
            used += cost
        else:
            omitted += 1
    kept.reverse()
    if omitted:
        note = f"System: [bridge omitted {omitted} older non-system transcript turn(s) to fit the prompt budget]"
        kept.insert(0, note)
    return system + kept


def format_initial_prompt(turns: list[str], tools: list, tool_choice: Any, token_budget: int) -> str:
    tool_lines = []
    for tool in tools or []:
        if not isinstance(tool, dict):
            continue
        fn = tool.get("function") if isinstance(tool.get("function"), dict) else tool
        item = {
            "name": fn.get("name", ""),
            "description": fn.get("description", ""),
            "parameters": fn.get("parameters", {}),
        }
        tool_lines.append(json.dumps(item, separators=(",", ":"), ensure_ascii=False))
    choice_text = json.dumps(tool_choice, separators=(",", ":"), ensure_ascii=False) if isinstance(tool_choice, (dict, list)) else str(tool_choice or "auto")
    preamble = [
        "You are acting as the LLM backend for LatticeOps's Norma runtime.",
        "Never invoke Devin's native or built-in function tools, including exec, read, edit, grep, glob, bash, terminal, write, fetch, search, filesystem tools, or MCP tools; they are denied by the bridge and every session/request_permission call is immediately cancelled.",
    ]
    if tool_lines:
        preamble.extend([
            "Host tools are declared below. When a tool is needed, emit ONLY one or more plain-text blocks exactly in this form and then stop immediately (do NOT call any native Devin tool):",
            '<sw_tool>{"name":"<tool_name>","arguments":{}}</sw_tool>',
            "arguments must be a valid JSON object matching the declared schema. LatticeOps executes the tools and returns Tool: results on the next turn.",
            "Do not use any other tool syntax or native tool calls. When no tool is needed, answer normally without <sw_tool> tags.",
            "Never emit <sw_tool> or <tool_call> syntax inside thinking/reasoning blocks or explanatory prose outside actual tool invocations.",
            "Tool declarations:",
            *tool_lines,
            f"tool_choice: {choice_text}",
        ])
    else:
        preamble.append("No host tools are available; answer normally without <sw_tool> tags. Never emit <sw_tool> or <tool_call> syntax in thinking/reasoning or explanatory prose.")
    fitted = _fit_turns(list(turns), token_budget)
    return "\n".join(preamble) + "\n\nTranscript:\n" + "\n".join(fitted)


def format_delta_prompt(delta_turns: list[str], has_tools: bool = False, native_tool_rejected: bool = False) -> str:
    prompt = "New transcript turns since the previous turn:\n" + "\n".join(delta_turns)
    if has_tools:
        prompt += '\nRemember: do not call Devin\'s native tools; emit <sw_tool>{"name":"<tool_name>","arguments":{}}</sw_tool> plain-text blocks for host tools, or answer normally when no tool is needed.'
        prompt += "\nNever place <sw_tool> or <tool_call> tags inside thinking/reasoning blocks or explanatory prose outside actual tool invocations."
        if native_tool_rejected:
            prompt += '\n[Bridge notice] Your previous turn attempted a blocked native Devin tool (permission cancelled). Native tools are disabled; emit ONLY <sw_tool>{"name":"<tool_name>","arguments":{}}</sw_tool> using a declared host tool.'
        if any("[No-output reminder]" in turn for turn in delta_turns):
            prompt += "\nThe no-output reminder is a correction: do not repeat analysis; either emit one complete <sw_tool> block now or provide the final answer."
    return prompt


def _strip_fence(text: str) -> str:
    s = text.strip()
    m = re.fullmatch(r"```(?:json)?\s*(.*?)\s*```", s, re.IGNORECASE | re.DOTALL)
    return m.group(1).strip() if m else s


def _normalize_arguments(value: Any) -> str:
    if value is None:
        return "{}"
    if isinstance(value, dict):
        return json.dumps(value, separators=(",", ":"), ensure_ascii=False)
    if isinstance(value, str):
        parsed = json.loads(value)
        if not isinstance(parsed, dict):
            raise ValueError("arguments must decode to an object")
        return json.dumps(parsed, separators=(",", ":"), ensure_ascii=False)
    raise ValueError("arguments must be an object or JSON object string")


_TOOL_OPEN_RE = re.compile(r"<\s*(sw_tool|tool_call)(?:[\s\"'][^>\n]{0,160})?\s*>", re.IGNORECASE)

_CONTROL_TOKENS = (
    "close",
    "sep",
    "call",
    "return",
    "message",
    "channel",
    "start",
    "end",
    "constrain",
    "im_start",
    "im_end",
    "eot_id",
    "begin_of_text",
    "end_of_text",
    "endoftext",
)
_CONTROL_LEAK_PAIR_RE = re.compile(r"<\|close\|>[a-zA-Z0-9_.:/-]*<\|sep\|>")
_CONTROL_LEAK_TOKEN_RE = re.compile(
    r"<\|(?:" + "|".join(_CONTROL_TOKENS) + r")\|>"
)
_CONTROL_LEAK_RE = re.compile(
    _CONTROL_LEAK_PAIR_RE.pattern + "|" + _CONTROL_LEAK_TOKEN_RE.pattern
)
_STREAM_CLOSE_HOLD_RE = re.compile(
    r"<\|close\|>[a-zA-Z0-9_.:/-]*(?:<(?:\|(?:s(?:e(?:p)?)?)?)?)?$"
)
_HEX_DIGITS = frozenset("0123456789abcdefABCDEF")
_VALID_JSON_ESCAPES = frozenset('"\\/bfnrt')
_JSON_PRIMITIVE_RE = re.compile(
    r"(?:true|false|null|-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?)(?=[\s,\]}]|$)"
)


def strip_control_leaks(text: str) -> str:
    if not text:
        return ""
    return _CONTROL_LEAK_RE.sub("", text)


def _strip_stream_control_leaks(text: str) -> str:
    if not text:
        return ""
    text = _CONTROL_LEAK_PAIR_RE.sub("", text)
    hold = _STREAM_CLOSE_HOLD_RE.search(text)
    if not hold:
        return _CONTROL_LEAK_RE.sub("", text)
    return _CONTROL_LEAK_RE.sub("", text[:hold.start()]) + text[hold.start():]


def _escape_invalid_backslashes_mapped(text: str) -> tuple[str, list[int]]:
    out: list[str] = []
    offsets: list[int] = []
    in_string = False
    i = 0
    n = len(text)

    def emit(chunk: str, orig_pos: int) -> None:
        out.append(chunk)
        for _ in chunk:
            offsets.append(orig_pos)

    while i < n:
        ch = text[i]
        if not in_string:
            if ch == '"':
                in_string = True
            emit(ch, i)
            i += 1
            continue
        if ch == '"':
            in_string = False
            emit(ch, i)
            i += 1
            continue
        if ch == "\\":
            if i + 1 >= n:
                emit("\\\\", i)
                i += 1
                continue
            nxt = text[i + 1]
            if nxt in _VALID_JSON_ESCAPES:
                emit(ch, i)
                emit(nxt, i + 1)
                i += 2
                continue
            if nxt == "u":
                if i + 6 <= n and all(c in _HEX_DIGITS for c in text[i + 2:i + 6]):
                    for k in range(6):
                        emit(text[i + k], i + k)
                    i += 6
                    continue
                emit("\\\\", i)
                emit(nxt, i + 1)
                i += 2
                continue
            emit("\\\\", i)
            emit(nxt, i + 1)
            i += 2
            continue
        emit(ch, i)
        i += 1
    offsets.append(n)
    return "".join(out), offsets


def _escape_invalid_backslashes(text: str) -> str:
    repaired, _ = _escape_invalid_backslashes_mapped(text)
    return repaired


class _JsonQuoteRepairer:
    """Structural backtracking repairer for unescaped inner double quotes inside JSON strings."""

    def __init__(self, s: str, allow_eof: bool = False, require_end: bool = True):
        self.s = s
        self.n = len(s)
        self.allow_eof = allow_eof
        self.require_end = require_end
        self.fail_finish: set[tuple[int, tuple[str, ...]]] = set()

    def _valid_after_root(self, pos: int) -> bool:
        j = self._skip_ws(pos)
        if j >= self.n:
            return True
        if not self.require_end:
            if j == pos and not self.s[pos:].startswith("```"):
                return False
            return self.s[j] not in "',\"|);&"
        while j < self.n and self.s[j] == "}":
            j += 1
        j = self._skip_ws(j)
        if j + 3 <= self.n and self.s[j:j + 3] == "```":
            j = self._skip_ws(j + 3)
        return j >= self.n

    def _skip_ws(self, pos: int) -> int:
        s = self.s
        n = self.n
        while pos < n and s[pos] in " \t\r\n":
            pos += 1
        return pos

    def _scan_key(self, pos: int) -> tuple[str, int] | None:
        s = self.s
        n = self.n
        if pos >= n or s[pos] != '"':
            return None
        i = pos + 1
        buf = ['"']
        while i < n:
            ch = s[i]
            if ch == "\\":
                if i + 1 < n:
                    buf.append(s[i:i + 2])
                    i += 2
                    continue
                return None
            if ch == '"':
                j = self._skip_ws(i + 1)
                if j < n and s[j] == ":":
                    buf.append('"')
                    return "".join(buf), i + 1
                return None
            buf.append(ch)
            i += 1
        return None

    def _can_close_here(self, after_quote: int, stack: tuple[str, ...]) -> bool:
        if not stack:
            return True
        j = self._skip_ws(after_quote)
        if j >= self.n:
            return self.allow_eof and len(stack) <= 4 and all(c == "{" for c in stack)
        nxt = self.s[j]
        if stack[-1] == "{":
            return nxt in (",", "}")
        return nxt in (",", "]")

    def _repair_string_and_finish(self, open_pos: int, stack: tuple[str, ...]) -> tuple[str, int, int, int] | None:
        s = self.s
        n = self.n
        buf = ['"']
        added_escapes = 0
        i = open_pos + 1
        while i < n:
            ch = s[i]
            if ch == "\\":
                if i + 1 < n:
                    buf.append(s[i:i + 2])
                    i += 2
                    continue
                return None
            if ch == '"':
                if self._can_close_here(i + 1, stack):
                    tail = self._run(i + 1, stack, "after_value")
                    if tail is not None:
                        tail_str, end_pos, tail_esc, tail_miss = tail
                        return "".join(buf) + '"' + tail_str, end_pos, added_escapes + tail_esc, tail_miss
                buf.append('\\"')
                added_escapes += 1
                i += 1
                continue
            buf.append(ch)
            i += 1
        return None

    def _run(self, pos: int, stack: tuple[str, ...], mode: str) -> tuple[str, int, int, int] | None:
        s = self.s
        n = self.n
        out: list[str] = []
        after_key = (pos, stack) if mode == "after_value" else None
        if after_key is not None and after_key in self.fail_finish:
            return None

        while True:
            if mode == "after_value":
                if not stack:
                    if self._valid_after_root(pos):
                        return "".join(out), pos, 0, 0
                    if after_key is not None:
                        self.fail_finish.add(after_key)
                    return None
                state_key = (pos, stack)
                if state_key in self.fail_finish:
                    if after_key is not None:
                        self.fail_finish.add(after_key)
                    return None
                j = self._skip_ws(pos)
                if j > pos:
                    out.append(s[pos:j])
                if j >= n:
                    if self.allow_eof and len(stack) <= 4 and all(c == "{" for c in stack):
                        return "".join(out), j, 0, len(stack)
                    self.fail_finish.add(state_key)
                    if after_key is not None:
                        self.fail_finish.add(after_key)
                    return None
                top = stack[-1]
                ch = s[j]
                if top == "{" and ch == "}":
                    out.append("}")
                    pos = j + 1
                    stack = stack[:-1]
                    continue
                if top == "[" and ch == "]":
                    out.append("]")
                    pos = j + 1
                    stack = stack[:-1]
                    continue
                if top == "{" and ch == ",":
                    out.append(",")
                    k_pos = self._skip_ws(j + 1)
                    if k_pos > j + 1:
                        out.append(s[j + 1:k_pos])
                    parsed_key = self._scan_key(k_pos)
                    if parsed_key is None:
                        self.fail_finish.add(state_key)
                        if after_key is not None:
                            self.fail_finish.add(after_key)
                        return None
                    key_str, after_key_pos = parsed_key
                    out.append(key_str)
                    c_pos = self._skip_ws(after_key_pos)
                    if c_pos > after_key_pos:
                        out.append(s[after_key_pos:c_pos])
                    out.append(":")
                    pos = c_pos + 1
                    mode = "value"
                    continue
                if top == "[" and ch == ",":
                    out.append(",")
                    pos = j + 1
                    mode = "value"
                    continue
                self.fail_finish.add(state_key)
                if after_key is not None:
                    self.fail_finish.add(after_key)
                return None

            if mode == "obj_first":
                j = self._skip_ws(pos)
                if j > pos:
                    out.append(s[pos:j])
                if j >= n:
                    if self.allow_eof and len(stack) <= 4 and all(c == "{" for c in stack):
                        return "".join(out), j, 0, len(stack)
                    if after_key is not None:
                        self.fail_finish.add(after_key)
                    return None
                if s[j] == "}":
                    out.append("}")
                    pos = j + 1
                    stack = stack[:-1]
                    mode = "after_value"
                    continue
                parsed_key = self._scan_key(j)
                if parsed_key is None:
                    if after_key is not None:
                        self.fail_finish.add(after_key)
                    return None
                key_str, after_key_pos = parsed_key
                out.append(key_str)
                c_pos = self._skip_ws(after_key_pos)
                if c_pos > after_key_pos:
                    out.append(s[after_key_pos:c_pos])
                out.append(":")
                pos = c_pos + 1
                mode = "value"
                continue

            if mode == "arr_first":
                j = self._skip_ws(pos)
                if j > pos:
                    out.append(s[pos:j])
                if j >= n:
                    if after_key is not None:
                        self.fail_finish.add(after_key)
                    return None
                if s[j] == "]":
                    out.append("]")
                    pos = j + 1
                    stack = stack[:-1]
                    mode = "after_value"
                    continue
                pos = j
                mode = "value"
                continue

            # mode == "value"
            j = self._skip_ws(pos)
            if j > pos:
                out.append(s[pos:j])
            if j >= n:
                if after_key is not None:
                    self.fail_finish.add(after_key)
                return None
            ch = s[j]
            if ch == "{":
                if len(stack) >= 24:
                    if after_key is not None:
                        self.fail_finish.add(after_key)
                    return None
                out.append("{")
                pos = j + 1
                stack = stack + ("{",)
                mode = "obj_first"
                continue
            if ch == "[":
                if len(stack) >= 24:
                    if after_key is not None:
                        self.fail_finish.add(after_key)
                    return None
                out.append("[")
                pos = j + 1
                stack = stack + ("[",)
                mode = "arr_first"
                continue
            if ch == '"':
                tail = self._repair_string_and_finish(j, stack)
                if tail is None:
                    if after_key is not None:
                        self.fail_finish.add(after_key)
                    return None
                tail_str, end_pos, tail_esc, tail_miss = tail
                out.append(tail_str)
                return "".join(out), end_pos, tail_esc, tail_miss
            prim = _JSON_PRIMITIVE_RE.match(s, j)
            if prim:
                out.append(prim.group(0))
                pos = prim.end()
                mode = "after_value"
                continue
            if after_key is not None:
                self.fail_finish.add(after_key)
            return None

    def repair(self) -> tuple[str, int, int, int] | None:
        if self.n == 0 or self.s[0] != "{":
            return None
        return self._run(0, (), "value")


def _is_clean_tool_json(repaired_body: str, missing: int, original_fragment: str) -> bool:
    candidate = _escape_invalid_backslashes(repaired_body) + ("}" * missing)
    try:
        obj = json.loads(candidate, strict=False)
    except Exception:
        return False
    if not isinstance(obj, dict):
        return False
    name = obj.get("name")
    if not isinstance(name, str) or not name.strip():
        return False
    if any(ch in name for ch in '{}"\n\r'):
        return False
    if '"arguments"' in original_fragment and "arguments" not in obj:
        return False
    return True


def _repair_quotes_object(fragment: str, allow_eof: bool = True) -> tuple[str, int] | None:
    modes = [(False, True)]
    if allow_eof:
        modes.append((True, True))
    modes.append((False, False))
    best = None
    best_score = None
    for idx, (eof_mode, end_mode) in enumerate(modes):
        res = _JsonQuoteRepairer(fragment, allow_eof=eof_mode, require_end=end_mode).repair()
        if res is None:
            continue
        repaired_body, consumed, escapes, missing = res
        clean = _is_clean_tool_json(repaired_body, missing, fragment)
        score = (not clean, missing, escapes, idx)
        if best_score is None or score < best_score:
            best_score = score
            best = (repaired_body, consumed)
    return best


def _escape_unescaped_inner_quotes(text: str, allow_eof: bool = True) -> str:
    brace = text.find("{")
    if brace < 0:
        return text
    sub = text[brace:]
    res = _repair_quotes_object(sub, allow_eof=allow_eof)
    if res is None:
        return text
    repaired_body, consumed = res
    return text[:brace] + repaired_body + sub[consumed:]


def _tool_close_re(tag: str) -> re.Pattern:
    return re.compile(r"<\s*/\s*" + re.escape(tag) + r"\s*>", re.IGNORECASE)


def _payload_tail_end(raw: str) -> int:
    end = len(raw)
    while end > 0 and raw[end - 1].isspace():
        end -= 1
    if end >= 3 and raw[end - 3:end] == "```":
        end -= 3
        while end > 0 and raw[end - 1].isspace():
            end -= 1
    return end


def _missing_object_closures(text: str) -> str | None:
    stack = []
    in_string = False
    escaped = False
    for ch in text:
        if in_string:
            if escaped:
                escaped = False
            elif ch == "\\":
                escaped = True
            elif ch == '"':
                in_string = False
            continue
        if ch == '"':
            in_string = True
        elif ch in "{[":
            stack.append(ch)
        elif ch in "}]":
            if not stack or (ch == "}" and stack[-1] != "{") or (ch == "]" and stack[-1] != "["):
                return None
            stack.pop()
    if in_string or not stack or len(stack) > 4 or any(ch != "{" for ch in stack):
        return None
    return "}" * len(stack)


def _valid_tool_payload(payload: dict) -> dict:
    if not isinstance(payload, dict):
        raise ValueError("tool call payload must be an object")
    name = payload.get("name")
    if not isinstance(name, str) or not name.strip():
        raise ValueError("tool call name must be a non-empty string")
    args = _normalize_arguments(payload.get("arguments"))
    return {"name": name.strip(), "arguments": args}


def _decode_tool_payload(raw: str) -> tuple[dict, int]:
    start = len(raw) - len(raw.lstrip())
    fence = re.match(r"```(?:json)?[ \t]*(?:\r?\n)?", raw[start:], re.IGNORECASE)
    if fence:
        start += fence.end()
    brace = raw.find("{", start)
    if brace < 0:
        raise ValueError("tool call payload must contain a JSON object")
    decoder = json.JSONDecoder(strict=False)
    try:
        payload, end = decoder.raw_decode(raw, brace)
        return _valid_tool_payload(payload), end
    except json.JSONDecodeError as original:
        cleaned_raw = strip_control_leaks(raw)
        if cleaned_raw != raw:
            c_start = len(cleaned_raw) - len(cleaned_raw.lstrip())
            c_fence = re.match(r"```(?:json)?[ \t]*(?:\r?\n)?", cleaned_raw[c_start:], re.IGNORECASE)
            if c_fence:
                c_start += c_fence.end()
            c_brace = cleaned_raw.find("{", c_start)
            if c_brace < 0:
                raise original
        else:
            c_brace = brace

        tail_end = _payload_tail_end(cleaned_raw)
        if tail_end <= c_brace:
            raise original
        fragment = cleaned_raw[c_brace:tail_end]

        if cleaned_raw != raw:
            try:
                payload, end_off = decoder.raw_decode(fragment, 0)
                return _valid_tool_payload(payload), c_brace + end_off
            except json.JSONDecodeError:
                pass

        # Candidate repair pipeline (always keeping raw_end exact when unclosed prose trails).
        # Candidate 0: original fragment (missing closures only)
        # Candidate 1: invalid backslashes escaped
        # Candidate 2: unescaped inner quotes escaped
        # Candidate 3: unescaped inner quotes escaped, then invalid backslashes escaped
        candidates: list[tuple[str, int | None]] = [(fragment, None)]

        bs_escaped, bs_offsets = _escape_invalid_backslashes_mapped(fragment)
        if bs_escaped != fragment:
            candidates.append((bs_escaped, None))

        q_res = _repair_quotes_object(fragment, allow_eof=True)
        if q_res is not None:
            q_body, q_consumed = q_res
            candidates.append((q_body, q_consumed))
            q_bs_body = _escape_invalid_backslashes(q_body)
            if q_bs_body != q_body:
                candidates.append((q_bs_body, q_consumed))

        for cand_idx, (cand, fixed_consumed) in enumerate(candidates):
            if cand != fragment or cand_idx == 0:
                if cand_idx > 0:
                    try:
                        payload, end_off = decoder.raw_decode(cand, 0)
                        if fixed_consumed is not None:
                            end = c_brace + fixed_consumed
                        elif cand_idx == 1:
                            end = c_brace + bs_offsets[min(end_off, len(bs_offsets) - 1)]
                        else:
                            end = c_brace + end_off
                        return _valid_tool_payload(payload), end
                    except json.JSONDecodeError:
                        pass
                closers = _missing_object_closures(cand)
                if closers:
                    try:
                        payload, _ = decoder.raw_decode(cand + closers, 0)
                        return _valid_tool_payload(payload), c_brace + (fixed_consumed if fixed_consumed is not None else len(fragment))
                    except json.JSONDecodeError:
                        pass
        raise original


def _tool_payload_is_valid(raw: str, declared_tool_names: set[str] | None = None) -> bool:
    try:
        payload, _ = _decode_tool_payload(raw)
        return declared_tool_names is None or payload["name"] in declared_tool_names
    except Exception:
        return False


def _unclosed_payload_end(text: str, json_end: int, limit: int) -> int:
    end = min(json_end, limit)
    while end < limit and text[end] == "}":
        end += 1
    fence = re.match(r"[ \t]*(?:\r?\n[ \t]*)?```", text[end:limit])
    if fence:
        end += fence.end()
    while end < limit and text[end] in " \t":
        end += 1
    return end


def extract_tool_calls(text: str, declared_tool_names: set[str] | None = None, on_parse_error=None) -> tuple[list[dict], str]:
    raw_source = text or ""
    source = strip_control_leaks(raw_source)
    calls = []
    spans = []
    scan = 0
    while scan < len(source):
        opening = _TOOL_OPEN_RE.search(source, scan)
        if not opening:
            break
        tag = opening.group(1).lower()
        next_open = _TOOL_OPEN_RE.search(source, opening.end())
        close = _tool_close_re(tag).search(source, opening.end())
        closed = close is not None and (next_open is None or close.start() < next_open.start())
        if closed:
            content_end = close.start()
            scan_next = close.end()
        else:
            content_end = next_open.start() if next_open else len(source)
            scan_next = content_end
        raw = source[opening.end():content_end]
        try:
            payload, json_end = _decode_tool_payload(raw)
        except Exception as exc:
            if on_parse_error:
                on_parse_error(tag, raw, exc)
            scan = max(scan_next, opening.end())
            continue
        if declared_tool_names is not None and payload["name"] not in declared_tool_names:
            if on_parse_error:
                on_parse_error(tag, raw, ValueError("tool is not declared in the request"))
            scan = max(scan_next, opening.end())
            continue
        if closed:
            removal_end = close.end()
        else:
            removal_end = opening.end() + _unclosed_payload_end(raw, json_end, len(raw))
        spans.append((opening.start(), removal_end))
        calls.append({
            "id": f"call_devin_{uuid.uuid4().hex[:12]}",
            "type": "function",
            "function": {"name": payload["name"], "arguments": payload["arguments"]},
        })
        scan = max(removal_end, scan_next if closed else opening.end())
    if not spans:
        if source != raw_source:
            return calls, source.strip()
        return calls, source
    out = []
    pos = 0
    for start, end in spans:
        out.append(source[pos:start])
        pos = end
    out.append(source[pos:])
    cleaned = re.sub(r"\n{3,}", "\n\n", "".join(out)).strip()
    return calls, cleaned


def build_completion_json(completion_id, model, content, reasoning, tool_calls, finish_reason, prompt_tokens, completion_tokens, cached_tokens=0) -> dict:
    message = {"role": "assistant", "content": strip_control_leaks(content or "")}
    clean_reasoning = _sanitize_reasoning_text(reasoning) if reasoning else ""
    if clean_reasoning:
        message["reasoning_content"] = clean_reasoning
    if tool_calls:
        message["tool_calls"] = tool_calls
    return {
        "id": completion_id,
        "object": "chat.completion",
        "created": int(time.time()),
        "model": model,
        "choices": [{"index": 0, "message": message, "finish_reason": finish_reason}],
        "usage": {
            "prompt_tokens": int(prompt_tokens),
            "completion_tokens": int(completion_tokens),
            "total_tokens": int(prompt_tokens) + int(completion_tokens),
            "prompt_tokens_details": {"cached_tokens": int(cached_tokens)},
        },
    }


def _could_be_tool_open_prefix(text: str) -> bool:
    if not text.startswith("<"):
        return False
    if text.startswith("<|"):
        body = text[2:]
        if any((tok + "|>").startswith(body) for tok in _CONTROL_TOKENS):
            return True
        if _STREAM_CLOSE_HOLD_RE.fullmatch(text):
            return True
        return False
    fragment = text[1:].lstrip().lower()
    if not fragment:
        return True
    for tag in ("sw_tool", "tool_call"):
        if tag.startswith(fragment):
            return True
        if fragment.startswith(tag):
            rest = fragment[len(tag):]
            if not rest.strip():
                return True
            if rest[0] in (" ", "\t", "\"", "'") and ">" not in rest and "\n" not in rest and len(rest) <= 160:
                return True
    return False


class SSEToolFilter:
    def __init__(self, declared_tool_names: set[str] | None = None):
        self.raw_text = ""
        self._buf = ""
        self.declared_tool_names = declared_tool_names

    @staticmethod
    def _partial_tag_len(data: str) -> int:
        hold = _STREAM_CLOSE_HOLD_RE.search(data)
        if hold:
            return len(data) - hold.start()
        pos = data.rfind("<")
        if pos < 0:
            return 0
        suffix = data[pos:]
        return len(suffix) if _could_be_tool_open_prefix(suffix) else 0

    def feed(self, chunk: str) -> str:
        if not chunk:
            return ""
        self.raw_text += chunk
        self._buf = _strip_stream_control_leaks(self._buf + chunk)
        out = []
        while self._buf:
            opening = _TOOL_OPEN_RE.search(self._buf)
            if not opening:
                partial = self._partial_tag_len(self._buf)
                safe_len = len(self._buf) - partial
                if safe_len:
                    out.append(self._buf[:safe_len])
                    self._buf = self._buf[safe_len:]
                break
            if opening.start():
                out.append(self._buf[:opening.start()])
                self._buf = self._buf[opening.start():]
                continue
            close = _tool_close_re(opening.group(1).lower()).search(self._buf, opening.end())
            if close:
                raw = self._buf[opening.end():close.start()]
                if not _tool_payload_is_valid(raw, self.declared_tool_names):
                    out.append(strip_control_leaks(self._buf[:close.end()]))
                self._buf = self._buf[close.end():]
                continue
            break
        return "".join(out)

    def finish(self) -> str:
        self._buf = strip_control_leaks(self._buf)
        out = []
        while self._buf:
            opening = _TOOL_OPEN_RE.search(self._buf)
            if not opening:
                out.append(self._buf)
                self._buf = ""
                break
            out.append(self._buf[:opening.start()])
            next_open = _TOOL_OPEN_RE.search(self._buf, opening.end())
            end = next_open.start() if next_open else len(self._buf)
            raw = self._buf[opening.end():end]
            try:
                payload, json_end = _decode_tool_payload(raw)
                valid = self.declared_tool_names is None or payload["name"] in self.declared_tool_names
            except Exception:
                payload, json_end, valid = None, 0, False
            if not valid:
                out.append(self._buf[opening.start():end])
                self._buf = self._buf[end:]
            else:
                removal_end = _unclosed_payload_end(raw, json_end, len(raw))
                self._buf = self._buf[opening.end() + max(removal_end, 1):]
        return "".join(out)


def format_sse_chunk(completion_id, model, content=None, reasoning=None, tool_calls=None, finish_reason=None, prompt_tokens=None, completion_tokens=None, cached_tokens=0) -> bytes:
    delta = {}
    if reasoning:
        delta["reasoning_content"] = reasoning
    if content:
        delta["content"] = content
    if tool_calls:
        delta["tool_calls"] = tool_calls
    choice = {"index": 0, "delta": delta}
    if finish_reason is not None:
        choice["finish_reason"] = finish_reason
    obj = {
        "id": completion_id,
        "object": "chat.completion.chunk",
        "created": int(time.time()),
        "model": model,
        "choices": [choice],
    }
    if prompt_tokens is not None and completion_tokens is not None:
        obj["usage"] = {
            "prompt_tokens": int(prompt_tokens),
            "completion_tokens": int(completion_tokens),
            "total_tokens": int(prompt_tokens) + int(completion_tokens),
            "prompt_tokens_details": {"cached_tokens": int(cached_tokens)},
        }
    return b"data: " + json.dumps(obj, separators=(",", ":"), ensure_ascii=False).encode("utf-8") + b"\n\n"


def build_error_json(message: str, err_type: str = "invalid_request_error", code: str | None = None) -> dict:
    err = {"message": message, "type": err_type, "param": None, "code": code}
    return {"error": err}
