import contextlib
import io
import json
import os
import stat
import tempfile
import threading
import time
import unittest
import urllib.error
import urllib.request
from pathlib import Path

from acp_session import ACPSession, ACPSessionPool, DENY_PERMISSIONS, PoolBusyError, child_env, prepare_runtime
from openai_wire import (
    SSEToolFilter,
    _could_be_tool_open_prefix,
    extract_tool_calls,
    format_delta_prompt,
    format_initial_prompt,
    parse_chat_request,
    render_transcript_turns,
    strip_control_leaks,
)
import server as bridge_server

TOKEN = "0123456789abcdef0123456789abcdef"

FAKE_ACP = r'''#!/usr/bin/env python3
import json
import os
import sys
import time

if len(sys.argv) >= 3 and sys.argv[1] == "models":
    print(json.dumps({"families":[{"variants":[{"model_uid":"swe-2-1-high"},{"model_uid":"other-model"},{"model_uid":"swe-2-flash-high"}]}]}))
    raise SystemExit(0)

log_path = os.environ.get("FAKE_ACP_LOG", "")

def log(item):
    if log_path:
        with open(log_path, "a", encoding="utf-8") as f:
            f.write(json.dumps(item, separators=(",", ":")) + "\n")

log({"start": os.getpid(), "argv": sys.argv[1:], "xdg_config_home": os.environ.get("XDG_CONFIG_HOME", "")})

def send(obj):
    sys.stdout.write(json.dumps(obj, separators=(",", ":")) + "\n")
    sys.stdout.flush()

def update(session, kind, text):
    send({"jsonrpc":"2.0","method":"session/update","params":{"sessionId":session,"update":{"sessionUpdate":kind,"content":{"type":"text","text":text}}}})

def read_client_response():
    line = sys.stdin.readline()
    if not line:
        return None
    msg = json.loads(line)
    log({"client_response": msg})
    return msg

session = "fake-session"
for line in sys.stdin:
    try:
        msg = json.loads(line)
    except Exception:
        continue
    if "method" not in msg:
        log({"client_response": msg})
        continue
    method = msg.get("method")
    mid = msg.get("id")
    log({"method": method, "params": msg.get("params")})
    if method == "initialize":
        send({"jsonrpc":"2.0","id":mid,"result":{"protocolVersion":1}})
    elif method == "session/new":
        send({"jsonrpc":"2.0","id":mid,"result":{"sessionId":session,"configOptions":[{"id":"model","category":"model","options":[{"value":"swe-2-1-high"},{"value":"swe-2-flash-high"}]}]}})
    elif method in ("session/set_config_option", "session/set_model"):
        send({"jsonrpc":"2.0","id":mid,"result":{}})
    elif method == "session/prompt":
        params = msg.get("params") or {}
        session = params.get("sessionId") or session
        prompt = ""
        try:
            prompt = params.get("prompt", [])[0].get("text", "")
        except Exception:
            pass
        log({"prompt": prompt})
        if "RATE_LIMIT_ERROR" in prompt:
            send({"jsonrpc":"2.0","id":mid,"error":{"code":-32010,"message":"Reached free model rate limit. Upgrade to Max for higher limits, or switch to a different model. Your limit will reset in 30 minutes (at 14:11 UTC)."}})
            continue
        if "RATE_LIMIT_BARE" in prompt:
            send({"jsonrpc":"2.0","id":mid,"error":{"code":-32010,"message":"You have reached your usage limit for the current period."}})
            continue
        if "RATE_LIMIT_CLOCK" in prompt:
            send({"jsonrpc":"2.0","id":mid,"error":{"code":-32010,"message":"Usage limit reached. Your usage limit will reset at 23:59 UTC."}})
            continue
        if "DAILY_QUOTA_EXHAUSTED" in prompt:
            send({"jsonrpc":"2.0","id":mid,"error":{"code":-32010,"message":"Your daily usage quota has been exhausted. Please try again later."}})
            continue
        if "PROMPT_ERROR" in prompt:
            print("fake acp exploded", file=sys.stderr)
            send({"jsonrpc":"2.0","id":mid,"error":{"code":-32000,"message":"broken fake prompt"}})
            continue
        if "STREAM_THEN_RATE_LIMIT" in prompt:
            update(session, "agent_thought_chunk", "partial thinking")
            send({"jsonrpc":"2.0","id":mid,"error":{"code":-32010,"message":"Reached free model rate limit. Your limit will reset in 16 seconds (at 13:13 UTC)."}})
            continue
        if "BUFFERED_TAG_THEN_RATE_LIMIT" in prompt:
            update(session, "agent_message_chunk", "<sw_tool>{\"name\":\"host_tool\"")
            send({"jsonrpc":"2.0","id":mid,"error":{"code":-32010,"message":"Reached free model rate limit. Your limit will reset in 0 seconds (at 13:13 UTC)."}})
            continue
        if "STREAM_THEN_ERROR" in prompt:
            update(session, "agent_thought_chunk", "partial thinking")
            print("fake acp exploded mid-stream", file=sys.stderr)
            send({"jsonrpc":"2.0","id":mid,"error":{"code":-32000,"message":"mid-stream failure"}})
            continue
        if "NEED_PERMISSION" in prompt:
            send({"jsonrpc":"2.0","id":9001,"method":"session/request_permission","params":{"sessionId":session}})
            read_client_response()
            send({"jsonrpc":"2.0","id":9002,"method":"fs/read_text_file","params":{"path":"/secret"}})
            read_client_response()
        if "Native Devin tools are disabled and your permission request was cancelled" in prompt:
            update(session, "agent_message_chunk", "<sw_tool>{\"name\":\"host_tool\",\"arguments\":{\"cmd\":\"id\"}}</sw_tool>")
            send({"jsonrpc":"2.0","id":mid,"result":{"stopReason":"end_turn"}})
            continue
        if "LOOP_PERMISSION" in prompt:
            for rid in range(9100, 9103):
                send({"jsonrpc":"2.0","id":rid,"method":"session/request_permission","params":{"sessionId":session}})
                read_client_response()
            update(session, "agent_message_chunk", "Permission denied for native tool.")
            send({"jsonrpc":"2.0","id":mid,"result":{"stopReason":"end_turn"}})
            continue
        if "STREAM_CHUNK_THEN_SLOW" in prompt:
            update(session, "agent_message_chunk", "first chunk\n")
            time.sleep(0.5)
            update(session, "agent_message_chunk", "second chunk\n")
            send({"jsonrpc":"2.0","id":mid,"result":{"stopReason":"end_turn"}})
            continue
        if "SLOW" in prompt:
            time.sleep(1.0)
        update(session, "agent_thought_chunk", "thinking ")
        update(session, "agent_thought_chunk", "complete")
        if "CALL_TOOL" in prompt:
            update(session, "agent_message_chunk", "I will use the tool. ")
            update(session, "agent_message_chunk", "<to")
            update(session, "agent_message_chunk", "ol_call>{\"name\":\"host_tool\",\"arguments\":{\"cmd\":\"id\"}}")
            update(session, "agent_message_chunk", "</tool_call>")
        elif "CALL_SW_TOOL_SPLIT" in prompt:
            update(session, "agent_message_chunk", "I will use the sw tool. ")
            update(session, "agent_message_chunk", "< sw_t")
            update(session, "agent_message_chunk", "ool>{\"name\":\"host_tool\",\"arguments\":{\"cmd\":\"id\"}}")
        elif "BAD_TOOL" in prompt:
            update(session, "agent_message_chunk", "bad tool follows. ")
            update(session, "agent_message_chunk", "<tool_call>not json</tool_call>")
        elif "UNKNOWN_TOOL" in prompt:
            update(session, "agent_message_chunk", "unknown tool follows. ")
            update(session, "agent_message_chunk", "<sw_tool>{\"name\":\"missing_tool\",\"arguments\":{}}</sw_tool>")
        elif "SLOW" in prompt:
            update(session, "agent_message_chunk", "slow-done")
        elif "TRAILING_LT" in prompt:
            update(session, "agent_message_chunk", "trailing ")
            update(session, "agent_message_chunk", "<")
        elif "SECOND" in prompt:
            update(session, "agent_message_chunk", "second answer")
        else:
            update(session, "agent_message_chunk", "hello ")
            update(session, "agent_message_chunk", "world")
        send({"jsonrpc":"2.0","id":mid,"result":{"stopReason":"end_turn"}})
    else:
        send({"jsonrpc":"2.0","id":mid,"error":{"code":-32601,"message":"unknown fake method"}})
'''


def write_fake(tmp):
    path = Path(tmp) / "fake-devin"
    path.write_text(FAKE_ACP, encoding="utf-8")
    path.chmod(path.stat().st_mode | stat.S_IXUSR)
    return str(path)


def read_log(path):
    if not os.path.exists(path):
        return []
    with open(path, encoding="utf-8") as f:
        return [json.loads(line) for line in f if line.strip()]


def messages(*texts):
    return [{"role": role, "content": text} for role, text in texts]


def free_port():
    import socket
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


class WireTests(unittest.TestCase):
    def test_parse_and_render(self):
        req = parse_chat_request({
            "model": " swe-2-1-high ",
            "messages": [{"role": "system", "content": "sys"}, {"role": "user", "content": [{"type": "text", "text": "hi"}]}],
            "stream": False,
            "max_tokens": 100,
        })
        self.assertEqual(req.model, "swe-2-1-high")
        self.assertEqual(render_transcript_turns(req.messages), ["System: sys", "User: hi"])
        with self.assertRaises(Exception):
            parse_chat_request({"model": "", "messages": []})

    def test_tool_extraction_variants(self):
        declared = {"host_tool", "second"}
        single = 'before <tool_call>{"name":"host_tool","arguments":{"cmd":"id"}}</tool_call> after'
        calls, cleaned = extract_tool_calls(single, declared)
        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0]["type"], "function")
        self.assertEqual(calls[0]["function"]["name"], "host_tool")
        self.assertEqual(json.loads(calls[0]["function"]["arguments"]), {"cmd": "id"})
        self.assertNotIn("<tool_call>", cleaned)
        multiple = '<tool_call>{"name":"host_tool","arguments":"{\\"cmd\\":\\"id\\"}"}</tool_call>\n<tool_call>```json\n{"name":"second","arguments":{"x":1}}\n```</tool_call>'
        calls, _ = extract_tool_calls(multiple, declared)
        self.assertEqual([c["function"]["name"] for c in calls], ["host_tool", "second"])
        unknown = '<tool_call>{"name":"unknown","arguments":{}}</tool_call>'
        errors = []
        calls, cleaned = extract_tool_calls(unknown, declared, on_parse_error=lambda *item: errors.append(item))
        self.assertEqual(calls, [])
        self.assertEqual(cleaned, unknown)
        self.assertEqual(len(errors), 1)
        self.assertIn("not declared", str(errors[0][2]))
        bad = '<tool_call>not json</tool_call>'
        calls, cleaned = extract_tool_calls(bad, declared)
        self.assertEqual(calls, [])
        self.assertIn("not json", cleaned)


    def test_tool_extraction_unclosed_and_stray_brace_regressions(self):
        declared = {"host_tool", "second"}
        unclosed = 'before <tool_call>{"name":"host_tool","arguments":{"cmd":"id"}}'
        calls, cleaned = extract_tool_calls(unclosed, declared)
        self.assertEqual([c["function"]["name"] for c in calls], ["host_tool"])
        self.assertEqual(cleaned, "before")

        mixed = '<tool_call>{"name":"host_tool","arguments":{"cmd":"id"}}</tool_call>\n<tool_call>{"name":"second","arguments":{"x":1}}'
        calls, cleaned = extract_tool_calls(mixed, declared)
        self.assertEqual([c["function"]["name"] for c in calls], ["host_tool", "second"])
        self.assertNotIn("tool_call", cleaned)

        for tag in ("tool_call", "sw_tool"):
            stray = '<' + tag + '>{"name":"host_tool","arguments":{"cmd":"id"}}}</' + tag + '>'
            calls, cleaned = extract_tool_calls(stray, declared)
            self.assertEqual([c["function"]["name"] for c in calls], ["host_tool"])
            self.assertEqual(json.loads(calls[0]["function"]["arguments"]), {"cmd": "id"})
            self.assertEqual(cleaned, "")

    def test_tool_extraction_repairs_missing_outer_brace(self):
        declared = {"host_tool"}
        valid = '{"name":"host_tool","arguments":{"cmd":"id"}}'
        missing = valid[:-1]
        for text in (
            "<tool_call>" + missing + "</tool_call>",
            "<tool_call>" + missing,
            "<sw_tool>```json\n" + missing + "\n```</sw_tool>",
        ):
            errors = []
            calls, cleaned = extract_tool_calls(text, declared, on_parse_error=lambda *item: errors.append(item))
            self.assertEqual([c["function"]["name"] for c in calls], ["host_tool"])
            self.assertEqual(json.loads(calls[0]["function"]["arguments"]), {"cmd": "id"})
            self.assertEqual(cleaned, "")
            self.assertEqual(errors, [])

    def test_unparseable_tool_block_survives_and_reports_error(self):
        text = "before <tool_call>not json</tool_call> after"
        errors = []
        calls, cleaned = extract_tool_calls(text, {"host_tool"}, on_parse_error=lambda *item: errors.append(item))
        self.assertEqual(calls, [])
        self.assertEqual(cleaned, text)
        self.assertEqual(len(errors), 1)
        self.assertEqual(errors[0][0], "tool_call")
        self.assertIn("not json", errors[0][1])

    def test_sse_filter_preserves_unparseable_but_hides_repairable_tool_blocks(self):
        bad = "<tool_call>not json</tool_call>"
        filt = SSEToolFilter()
        self.assertEqual(filt.feed(bad), bad)
        self.assertEqual(filt.finish(), "")

        valid = '{"name":"host_tool","arguments":{"cmd":"id"}}'
        filt = SSEToolFilter()
        self.assertEqual(filt.feed("<tool_call>" + valid[:-1]), "")
        self.assertEqual(filt.finish(), "")

        filt = SSEToolFilter()
        self.assertEqual(filt.feed("<tool_call>not json"), "")
        self.assertEqual(filt.finish(), "<tool_call>not json")

        valid_unknown = '<sw_tool>{"name":"missing_tool","arguments":{}}</sw_tool>'
        filt = SSEToolFilter({"host_tool"})
        self.assertEqual(filt.feed(valid_unknown), valid_unknown)
        self.assertEqual(filt.finish(), "")

    def test_format_delta_prompt_tool_reminder(self):
        plain = format_delta_prompt(["User: hi"])
        self.assertNotIn("Remember:", plain)
        reminded = format_delta_prompt(["User: hi"], has_tools=True)
        self.assertIn('Remember: do not call Devin\'s native tools; emit <sw_tool>{"name":"<tool_name>","arguments":{}}</sw_tool> plain-text blocks for host tools, or answer normally when no tool is needed.', reminded)
        self.assertNotIn("no-output reminder is a correction", reminded)
        nudged = format_delta_prompt(["User: [No-output reminder] act now"], has_tools=True)
        self.assertIn("no-output reminder is a correction", nudged)
        self.assertIn("complete <sw_tool> block now or provide the final answer", nudged)
        native_rejected = format_delta_prompt(["User: retry"], has_tools=True, native_tool_rejected=True)
        self.assertIn("attempted a blocked native Devin tool", native_rejected)
        self.assertIn("<sw_tool>", native_rejected)

    def test_sse_filter_holds_whitespace_tool_tag_prefix(self):
        filt = SSEToolFilter()
        self.assertEqual(filt.feed('abc < tool_'), 'abc ')
        self.assertEqual(filt.feed('call>{"name":"x","arguments":{}}</ tool_call>after'), 'after')
        self.assertIn('< tool_call>', filt.raw_text)

    def test_initial_prompt_tools(self):
        prompt = format_initial_prompt(["System: sys", "User: hi"], [{"type": "function", "function": {"name": "host_tool", "description": "run", "parameters": {"type": "object"}}}], "auto", 180000)
        self.assertIn("acting as the LLM backend", prompt)
        self.assertIn("Never invoke Devin's native or built-in function tools", prompt)
        self.assertIn("exec, read, edit, grep, glob", prompt)
        self.assertIn('<sw_tool>{"name":"<tool_name>","arguments":{}}</sw_tool>', prompt)
        self.assertIn("plain-text blocks", prompt)
        self.assertIn('"name":"host_tool"', prompt)
        self.assertLess(prompt.index("System: sys"), prompt.index("User: hi"))

    def test_tool_extraction_repairs_unescaped_quotes_and_embedded_json(self):
        declared = {"Bash"}
        grep_call = '<sw_tool>{"name": "Bash", "arguments": {"command": "grep -RIn "ea_search_customers" /var/www/html"}}</sw_tool>'
        errors = []
        calls, cleaned = extract_tool_calls(grep_call, declared, on_parse_error=lambda *item: errors.append(item))
        self.assertEqual(errors, [])
        self.assertEqual(cleaned, "")
        self.assertEqual(len(calls), 1)
        self.assertEqual(json.loads(calls[0]["function"]["arguments"]), {
            "command": 'grep -RIn "ea_search_customers" /var/www/html',
        })

        # Embedded JSON with ":", ",", and "}" inside single-quoted curl data.
        curl_call = (
            '<sw_tool>{"name": "Bash", "arguments": {"command": '
            '"curl -s -X POST http://127.0.0.1:18508/index.php -d \'{"type":"FILE","id":1,"meta":{"ok":"yes"}}\' | head", '
            '"timeout": 30}}</sw_tool>'
        )
        calls, cleaned = extract_tool_calls(curl_call, declared, on_parse_error=lambda *item: errors.append(item))
        self.assertEqual(errors, [])
        self.assertEqual(cleaned, "")
        self.assertEqual(len(calls), 1)
        self.assertEqual(json.loads(calls[0]["function"]["arguments"]), {
            "command": 'curl -s -X POST http://127.0.0.1:18508/index.php -d \'{"type":"FILE","id":1,"meta":{"ok":"yes"}}\' | head',
            "timeout": 30,
        })

        # Unclosed block with unescaped inner quotes and trailing prose preserves prose.
        unclosed = '<sw_tool>{"name": "Bash", "arguments": {"command": "grep -RIn "ea_search" ."}} Trailing explanation'
        calls, cleaned = extract_tool_calls(unclosed, declared)
        self.assertEqual(len(calls), 1)
        self.assertEqual(json.loads(calls[0]["function"]["arguments"]), {"command": 'grep -RIn "ea_search" .'})
        self.assertEqual(cleaned, "Trailing explanation")

        # Combined unescaped quotes + missing closing outer brace.
        missing_brace = '<sw_tool>{"name": "Bash", "arguments": {"command": "echo "hi""}'
        calls, cleaned = extract_tool_calls(missing_brace, declared)
        self.assertEqual(len(calls), 1)
        self.assertEqual(json.loads(calls[0]["function"]["arguments"]), {"command": 'echo "hi"'})
        self.assertEqual(cleaned, "")

        # Unclosed block containing nested "}}" inside single-quoted curl body + trailing prose.
        unclosed_nested = (
            '<sw_tool>{"name": "Bash", "arguments": {"command": '
            '"curl -s http://127.0.0.1:18508/ -d \'{"meta":{"ok":"yes"}}\' | head"}} Trailing prose'
        )
        calls, cleaned = extract_tool_calls(unclosed_nested, declared)
        self.assertEqual(len(calls), 1)
        self.assertEqual(json.loads(calls[0]["function"]["arguments"]), {
            "command": 'curl -s http://127.0.0.1:18508/ -d \'{"meta":{"ok":"yes"}}\' | head',
        })
        self.assertEqual(cleaned, "Trailing prose")

    def test_tool_extraction_repairs_literal_newlines_and_invalid_escapes(self):
        declared = {"Bash"}
        multiline = (
            '<sw_tool>{"name": "Bash", "arguments": {"command": "python3 - <<\'EOF\'\n'
            'print("hello")\n'
            'EOF"}}</sw_tool>'
        )
        errors = []
        calls, cleaned = extract_tool_calls(multiline, declared, on_parse_error=lambda *item: errors.append(item))
        self.assertEqual(errors, [])
        self.assertEqual(cleaned, "")
        self.assertEqual(len(calls), 1)
        self.assertEqual(json.loads(calls[0]["function"]["arguments"])["command"], "python3 - <<'EOF'\nprint(\"hello\")\nEOF")

        invalid_bs = r'<sw_tool>{"name": "Bash", "arguments": {"command": "grep -E \w+\s+\{1\}\|alt /app/\user"}}</sw_tool>'
        calls, cleaned = extract_tool_calls(invalid_bs, declared, on_parse_error=lambda *item: errors.append(item))
        self.assertEqual(errors, [])
        self.assertEqual(cleaned, "")
        self.assertEqual(json.loads(calls[0]["function"]["arguments"])["command"], r"grep -E \w+\s+\{1\}\|alt /app/\user")

        # Combined inner quotes + invalid backslash + trailing prose (exact end mapping).
        combo = r'<sw_tool>{"name": "Bash", "arguments": {"command": "grep -E "a\|b" /tmp"}} keep prose'
        calls, cleaned = extract_tool_calls(combo, declared, on_parse_error=lambda *item: errors.append(item))
        self.assertEqual(errors, [])
        self.assertEqual(json.loads(calls[0]["function"]["arguments"])["command"], r'grep -E "a\|b" /tmp')
        self.assertEqual(cleaned, "keep prose")

    def test_control_leak_stripping_and_streaming_filter(self):
        leaked = "<|close|>argument<|sep|><|close|>call<|sep|>"
        self.assertEqual(strip_control_leaks(leaked), "")
        calls, cleaned = extract_tool_calls(leaked, {"Bash"})
        self.assertEqual(calls, [])
        self.assertEqual(cleaned, "")

        with_tool = '<|close|>call<|sep|><sw_tool>{"name": "Bash", "arguments": {"command": "grep "x" ."}}</sw_tool><|close|>argument<|sep|>'
        calls, cleaned = extract_tool_calls(with_tool, {"Bash"})
        self.assertEqual(len(calls), 1)
        self.assertEqual(cleaned, "")

        # _could_be_tool_open_prefix holds control leak prefixes without stalling normal math "<".
        self.assertTrue(_could_be_tool_open_prefix("<|"))
        self.assertTrue(_could_be_tool_open_prefix("<|clo"))
        self.assertTrue(_could_be_tool_open_prefix("<|close|>arg"))
        self.assertTrue(_could_be_tool_open_prefix("<|close|>argument<|se"))
        self.assertFalse(_could_be_tool_open_prefix("<|= 1"))
        self.assertFalse(_could_be_tool_open_prefix("< 5"))

        # SSEToolFilter strips control leaks split across chunks and hides repairable sw_tool blocks.
        filt = SSEToolFilter({"Bash"})
        emitted = []
        for chunk in (
            "before <|close",
            "|>argument<|se",
            "p|><|close|>call",
            "<|sep|> <sw_tool>{\"name\":\"Bash\",\"arguments\":{\"command\":\"grep \"x\" .\"}}</sw_tool>",
            " after <|close|>",
        ):
            emitted.append(filt.feed(chunk))
        emitted.append(filt.finish())
        self.assertEqual("".join(emitted), "before   after ")
        calls, cleaned = extract_tool_calls(filt.raw_text, {"Bash"})
        self.assertEqual(len(calls), 1)
        self.assertEqual(cleaned, "before   after")


    def test_child_env_excludes_bridge_token(self):
        old_token = os.environ.get("DEVIN_BRIDGE_TOKEN")
        os.environ["DEVIN_BRIDGE_TOKEN"] = TOKEN
        try:
            env = child_env("swe-2-1-high")
        finally:
            if old_token is None:
                os.environ.pop("DEVIN_BRIDGE_TOKEN", None)
            else:
                os.environ["DEVIN_BRIDGE_TOKEN"] = old_token
        self.assertNotIn("DEVIN_BRIDGE_TOKEN", env)
        self.assertEqual(env["DEVIN_MODEL"], "swe-2-1-high")
        self.assertIn("HOME", env)
        self.assertIn("PATH", env)

    def test_child_env_can_isolate_devin_mcp_config(self):
        env = child_env("swe-2-1-high", "/tmp/bridge-xdg-config")
        self.assertEqual(env["XDG_CONFIG_HOME"], "/tmp/bridge-xdg-config")
        self.assertEqual(env["DEVIN_MODEL"], "swe-2-1-high")

class ACPTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.fake = write_fake(self.tmp.name)
        self.log = os.path.join(self.tmp.name, "fake.log")
        os.environ["FAKE_ACP_LOG"] = self.log
        os.environ["DEVIN_BRIDGE_CHILD_ENV_ALLOW"] = "FAKE_ACP_LOG"
        self.state = os.path.join(self.tmp.name, "state")

    def tearDown(self):
        os.environ.pop("FAKE_ACP_LOG", None)
        os.environ.pop("DEVIN_BRIDGE_CHILD_ENV_ALLOW", None)
        self.tmp.cleanup()

    def test_handshake_and_nonstreaming_turn(self):
        session = ACPSession(self.fake, "swe-2-1-high", self.state).start()
        try:
            turns = render_transcript_turns(messages(("system", "sys"), ("user", "hello")))
            result = session.run_turn(turns, [], None, 10, 180000)
            self.assertEqual(result.text, "hello world")
            self.assertEqual(result.reasoning, "thinking complete")
            self.assertFalse(result.reused_session)
        finally:
            session.close()
        entries = read_log(self.log)
        methods = [x.get("method") for x in entries if "method" in x]
        self.assertEqual(methods[:3], ["initialize", "session/new", "session/set_config_option"])
        set_option = next(x for x in entries if x.get("method") == "session/set_config_option")
        self.assertEqual(set_option["params"]["configId"], "model")
        self.assertEqual(set_option["params"]["value"], "swe-2-1-high")
        config_path = os.path.join(self.state, "config.json")
        self.assertEqual(oct(os.stat(config_path).st_mode & 0o777), "0o600")
        with open(config_path, encoding="utf-8") as f:
            config = json.load(f)
        self.assertEqual(config["permission_mode"], "normal")
        self.assertEqual(config["permissions"], {"allow": [], "ask": [], "deny": list(DENY_PERMISSIONS)})
        self.assertTrue(all(not v for v in config["read_config_from"].values()))
        start = next(x for x in entries if "start" in x)
        argv = start["argv"]
        self.assertEqual(argv[argv.index("--permission-mode"):argv.index("--permission-mode") + 2], ["--permission-mode", "normal"])
        self.assertLess(argv.index("--permission-mode"), argv.index("acp"))
        self.assertEqual(start["xdg_config_home"], os.path.join(os.path.abspath(self.state), "xdg-config"))


    def test_prepare_runtime_permissions(self):
        source_xdg = os.path.join(self.tmp.name, "source-xdg")
        os.makedirs(os.path.join(source_xdg, "devin"), mode=0o700)
        with open(os.path.join(source_xdg, "devin", "windsurf-accounts.toml"), "w", encoding="utf-8") as f:
            f.write("active = \"primary\"\n")
        old_xdg = os.environ.get("XDG_CONFIG_HOME")
        os.environ["XDG_CONFIG_HOME"] = source_xdg
        try:
            config_path, scratch = prepare_runtime(os.path.join(self.tmp.name, "direct-state"))
        finally:
            if old_xdg is None:
                os.environ.pop("XDG_CONFIG_HOME", None)
            else:
                os.environ["XDG_CONFIG_HOME"] = old_xdg
        with open(config_path, encoding="utf-8") as f:
            config = json.load(f)
        self.assertEqual(config["permission_mode"], "normal")
        self.assertEqual(config["permissions"]["deny"], list(DENY_PERMISSIONS))
        self.assertTrue(os.path.isdir(scratch))
        state_root = os.path.join(self.tmp.name, "direct-state")
        for mcp_path in (
            os.path.join(state_root, "mcp_config.json"),
            os.path.join(state_root, "xdg-config", "devin", "mcp_config.json"),
        ):
            with open(mcp_path, encoding="utf-8") as f:
                self.assertEqual(json.load(f), {"mcpServers": {}})
            self.assertEqual(oct(os.stat(mcp_path).st_mode & 0o777), "0o600")
        accounts_path = os.path.join(state_root, "xdg-config", "devin", "windsurf-accounts.toml")
        with open(accounts_path, encoding="utf-8") as f:
            self.assertEqual(f.read(), "active = \"primary\"\n")
        self.assertEqual(oct(os.stat(accounts_path).st_mode & 0o777), "0o600")

    def test_incremental_reuse_and_divergence_respawn(self):
        session = ACPSession(self.fake, "swe-2-1-high", self.state).start()
        try:
            base = render_transcript_turns(messages(("system", "sys"), ("user", "hello")))
            first = session.run_turn(base, [], None, 10, 180000)
            extended = base + render_transcript_turns(messages(("assistant", first.text), ("user", "SECOND")))
            second = session.run_turn(extended, [], None, 10, 180000)
            self.assertTrue(second.reused_session)
            diverged = render_transcript_turns(messages(("system", "different"), ("user", "hello")))
            third = session.run_turn(diverged, [], None, 10, 180000)
            self.assertFalse(third.reused_session)
        finally:
            session.close()
        entries = read_log(self.log)
        prompts = [x["prompt"] for x in entries if "prompt" in x]
        self.assertIn("New transcript turns", prompts[1])
        self.assertIn("User: SECOND", prompts[1])
        self.assertIn("System: different", prompts[2])
        self.assertGreaterEqual(sum(1 for x in entries if x.get("method") == "session/new"), 2)


    def test_pool_first_turn_spawns_once_and_cleans_scratch(self):
        pool = ACPSessionPool(self.fake, self.state, max_sessions=1, idle_ttl=600)
        turns = render_transcript_turns(messages(("user", "hello")))
        try:
            result = pool.run_turn("spawn-once", "swe-2-1-high", turns, [], None, 10, 180000)
            self.assertEqual(result.text, "hello world")
            entries = read_log(self.log)
            self.assertEqual(sum(1 for x in entries if "start" in x), 1)
            scratch_dirs = os.listdir(os.path.join(self.state, "scratch"))
            self.assertEqual(len(scratch_dirs), 1)
        finally:
            pool.close_all()
        scratch_dirs = os.listdir(os.path.join(self.state, "scratch"))
        self.assertEqual(scratch_dirs, [])

    def test_pool_replaces_exited_session_before_next_turn(self):
        pool = ACPSessionPool(self.fake, self.state, max_sessions=1, idle_ttl=600)
        turns = render_transcript_turns(messages(("user", "hello")))
        try:
            first = pool.run_turn("replace-dead", "swe-2-1-high", turns, [], None, 10, 180000)
            self.assertEqual(first.text, "hello world")
            key = ("replace-dead", "swe-2-1-high")
            entry = pool._entries[key]
            entry.session.proc.kill()
            entry.session.proc.wait(timeout=3)
            self.assertEqual(pool.active_count(), 0)
            second = pool.run_turn("replace-dead", "swe-2-1-high", turns, [], None, 10, 180000)
            self.assertEqual(second.text, "hello world")
            self.assertEqual(pool.active_count(), 1)
            entries = read_log(self.log)
            self.assertGreaterEqual(sum(1 for x in entries if "start" in x), 2)
        finally:
            pool.close_all()

    def test_pool_busy_when_capacity_locked(self):
        pool = ACPSessionPool(self.fake, self.state, max_sessions=1, idle_ttl=600)
        errors = []
        turns = render_transcript_turns(messages(("user", "SLOW")))

        def first_turn():
            try:
                pool.run_turn("busy-1", "swe-2-1-high", turns, [], None, 10, 180000)
            except Exception as exc:
                errors.append(exc)

        thread = threading.Thread(target=first_turn, daemon=True)
        thread.start()
        deadline = time.time() + 3
        while time.time() < deadline and not any("prompt" in x for x in read_log(self.log)):
            time.sleep(0.02)
        with self.assertRaises(PoolBusyError):
            pool.run_turn("busy-2", "swe-2-1-high", turns, [], None, 1, 180000)
        thread.join(timeout=5)
        pool.close_all()
        self.assertEqual(errors, [])

    def test_permission_and_filesystem_requests_fail_closed(self):
        session = ACPSession(self.fake, "swe-2-1-high", self.state).start()
        try:
            turns = render_transcript_turns(messages(("user", "NEED_PERMISSION")))
            result = session.run_turn(turns, [], None, 10, 180000)
            self.assertEqual(result.text, "hello world")
        finally:
            session.close()
        responses = [x["client_response"] for x in read_log(self.log) if "client_response" in x]
        permission = next(x for x in responses if x.get("id") == 9001)
        fs = next(x for x in responses if x.get("id") == 9002)
        self.assertEqual(permission["result"]["outcome"]["outcome"], "cancelled")
        self.assertEqual(fs["error"]["code"], -32601)

    def test_repeated_permission_loop_triggers_cancel_and_sw_tool_recovery(self):
        from acp_session import ACPError
        session = ACPSession(self.fake, "swe-2-1-high", self.state).start()
        tools = [{"type": "function", "function": {"name": "host_tool", "description": "run", "parameters": {"type": "object"}}}]
        try:
            turns = render_transcript_turns(messages(("user", "LOOP_PERMISSION")))
            result = session.run_turn(turns, tools, "auto", 10, 180000)
            self.assertIn("<sw_tool>", result.text)
            calls, _ = extract_tool_calls(result.text, {"host_tool"})
            self.assertEqual(len(calls), 1)
            self.assertEqual(calls[0]["function"]["name"], "host_tool")
        finally:
            session.close()
        entries = read_log(self.log)
        cancel_msgs = [x for x in entries if x.get("method") == "session/cancel"]
        self.assertGreaterEqual(len(cancel_msgs), 1)

    def test_send_broken_pipe_and_oserror_raise_acp_error(self):
        from acp_session import ACPError

        class BrokenStdin:
            closed = False
            def write(self, _data):
                raise BrokenPipeError("broken pipe")
            def flush(self):
                pass
            def close(self):
                self.closed = True

        class DummyProc:
            def __init__(self):
                self.stdin = BrokenStdin()
                self.stdout = None
                self.stderr = None
            def poll(self):
                return 0

        session = ACPSession(self.fake, "swe-2-1-high", self.state)
        session.proc = DummyProc()
        with self.assertRaises(ACPError) as ctx:
            session._send({"jsonrpc": "2.0", "id": 1, "method": "ping"})
        self.assertIn("pipe closed", str(ctx.exception).lower())
        session.close()

        class EOFStdin:
            closed = False
            def write(self, _data):
                raise EOFError("eof")
            def flush(self):
                pass
            def close(self):
                self.closed = True

        session2 = ACPSession(self.fake, "swe-2-1-high", self.state)
        session2.proc = DummyProc()
        session2.proc.stdin = EOFStdin()
        with self.assertRaises(ACPError) as ctx2:
            session2._send({"jsonrpc": "2.0", "id": 2, "method": "ping"})
        self.assertIn("pipe closed", str(ctx2.exception).lower())
        session2.close()


class BridgeTestCase(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.fake = write_fake(self.tmp.name)
        self.log = os.path.join(self.tmp.name, "fake.log")
        os.environ["FAKE_ACP_LOG"] = self.log
        os.environ["DEVIN_BRIDGE_CHILD_ENV_ALLOW"] = "FAKE_ACP_LOG"
        self.port = free_port()
        self.cfg = object.__new__(bridge_server.Config)
        self.cfg.bind = f"127.0.0.1:{self.port}"
        self.cfg.host = "127.0.0.1"
        self.cfg.port = self.port
        self.cfg.token = TOKEN
        self.cfg.devin_cli = self.fake
        self.cfg.max_sessions = 6
        self.cfg.idle_ttl = 600
        self.cfg.timeout_seconds = 10
        self.cfg.prompt_tokens = 180000
        self.cfg.state_dir = os.path.join(self.tmp.name, "state")
        self.httpd = bridge_server.make_server(self.cfg)
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)
        self.thread.start()
        self.url = f"http://127.0.0.1:{self.port}"

    def tearDown(self):
        self.httpd.shutdown()
        self.httpd.server_close()
        self.httpd.pool.close_all()
        self.thread.join(timeout=5)
        os.environ.pop("FAKE_ACP_LOG", None)
        os.environ.pop("DEVIN_BRIDGE_CHILD_ENV_ALLOW", None)
        self.tmp.cleanup()

    def request(self, path, method="GET", payload=None, token=TOKEN, headers=None, raw=False):
        data = None if payload is None else json.dumps(payload).encode("utf-8")
        req = urllib.request.Request(self.url + path, data=data, method=method)
        req.add_header("Content-Type", "application/json")
        if token is not None:
            req.add_header("Authorization", "Bearer " + token)
        for k, v in (headers or {}).items():
            req.add_header(k, v)
        try:
            with urllib.request.urlopen(req, timeout=15) as resp:
                body = resp.read()
                return resp.status, body if raw else json.loads(body.decode("utf-8"))
        except urllib.error.HTTPError as exc:
            body = exc.read()
            if raw:
                return exc.code, body
            try:
                return exc.code, json.loads(body.decode("utf-8"))
            except Exception:
                return exc.code, body

    def chat_payload(self, text="hello", stream=False, tools=None):
        return {
            "model": "swe-2-1-high",
            "messages": [{"role": "user", "content": text}],
            "stream": stream,
            **({"tools": tools} if tools is not None else {}),
        }


class HTTPSecurityTests(BridgeTestCase):
    def test_loopback_and_token_validation(self):
        old = os.environ.get("DEVIN_BRIDGE_BIND")
        os.environ["DEVIN_BRIDGE_BIND"] = "0.0.0.0:4098"
        try:
            with self.assertRaises(ValueError):
                bridge_server.Config()
        finally:
            if old is None:
                os.environ.pop("DEVIN_BRIDGE_BIND", None)
            else:
                os.environ["DEVIN_BRIDGE_BIND"] = old
        self.assertEqual(bridge_server.parse_bind("[::1]:4098"), ("::1", 4098))
        self.assertEqual(bridge_server.parse_bind("localhost:4098"), ("localhost", 4098))
        self.assertFalse(bridge_server.valid_token("short"))
        self.assertFalse(bridge_server.valid_token("x" * 31))
        self.assertFalse(bridge_server.valid_token("x" * 31 + " "))
        self.assertTrue(bridge_server.valid_token(TOKEN))

    def test_http_auth_origin_health_models(self):
        status, body = self.request("/health", token=None)
        self.assertEqual(status, 200)
        self.assertTrue(body["ok"])
        status, _ = self.request("/v1/models", token=None)
        self.assertEqual(status, 401)
        status, _ = self.request("/v1/models", token="wrong" + TOKEN[5:])
        self.assertEqual(status, 401)
        status, _ = self.request("/v1/unknown", token=None)
        self.assertEqual(status, 401)
        status, body = self.request("/health", token=None, headers={"Origin": "http://evil"})
        self.assertEqual(status, 403)
        status, body = self.request("/v1/models")
        self.assertEqual(status, 200)
        self.assertEqual(body["object"], "list")
        ids = [m["id"] for m in body["data"]]
        self.assertIn("swe-2-1-high", ids)
        self.assertNotIn("swe-2-1-medium", ids)
        self.assertLess(ids.index("swe-2-1-high"), ids.index("other-model"))
        hidden = self.chat_payload("hello")
        hidden["model"] = "swe-2-1-medium"
        before = len(read_log(self.log))
        status, body = self.request("/v1/chat/completions", "POST", hidden)
        self.assertEqual(status, 404)
        self.assertEqual(body["error"]["code"], "model_not_available")
        self.assertEqual(len(read_log(self.log)), before)

    def test_body_limit(self):
        import http.client
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=15)
        conn.putrequest("POST", "/v1/chat/completions")
        conn.putheader("Authorization", "Bearer " + TOKEN)
        conn.putheader("Content-Type", "application/json")
        conn.putheader("Content-Length", str(bridge_server.MAX_BODY + 1))
        conn.endheaders()
        resp = conn.getresponse()
        self.assertEqual(resp.status, 413)
        resp.read()
        conn.close()


class BridgeCompletionTests(BridgeTestCase):
    def test_streaming_midturn_failure_emits_error_frame_without_done(self):
        # A turn that fails after streaming began must not look like a clean
        # completion: no [DONE] sentinel, no finish_reason, and an in-band
        # error frame for clients that surface one.
        status, raw = self.request(
            "/v1/chat/completions",
            "POST",
            self.chat_payload("STREAM_THEN_ERROR", stream=True),
            headers={"X-LatticeOps-Session": "chat-stream-error"},
            raw=True,
        )
        self.assertEqual(status, 200)
        text = raw.decode("utf-8")
        self.assertNotIn("data: [DONE]", text)
        frames = [json.loads(line[6:]) for line in text.splitlines() if line.startswith("data: ")]
        error_frames = [f for f in frames if "error" in f]
        self.assertTrue(error_frames, text)
        self.assertIn("mid-stream", error_frames[-1]["error"]["message"])
        finish = [f for f in frames if "choices" in f and f["choices"] and f["choices"][0].get("finish_reason")]
        self.assertEqual(finish, [], text)
        reasoning = "".join(f["choices"][0]["delta"].get("reasoning_content", "") for f in frames if "choices" in f)
        self.assertEqual(reasoning, "partial thinking")

    def test_nonstreaming_completion(self):
        status, body = self.request("/v1/chat/completions", "POST", self.chat_payload(), headers={"X-LatticeOps-Session": "chat-1"})
        self.assertEqual(status, 200)
        choice = body["choices"][0]
        self.assertEqual(choice["message"]["content"], "hello world")
        self.assertEqual(choice["message"]["reasoning_content"], "thinking complete")
        self.assertEqual(choice["finish_reason"], "stop")
        self.assertIn("cached_tokens", body["usage"]["prompt_tokens_details"])


    def test_bridge_error_logs_structured_diagnostics(self):
        payload = self.chat_payload("PROMPT_ERROR")
        buf = io.StringIO()
        with contextlib.redirect_stderr(buf):
            status, body = self.request("/v1/chat/completions", "POST", payload, headers={"X-LatticeOps-Session": "chat-error-secret"})
        self.assertEqual(status, 500)
        self.assertIn("acp_turn_error", body["error"]["message"])
        lines = [line for line in buf.getvalue().splitlines() if "devin-acp-bridge: {" in line]
        self.assertTrue(lines, buf.getvalue())
        record = json.loads(lines[-1].split("devin-acp-bridge: ", 1)[1])
        self.assertEqual(record["event"], "turn_failed")
        self.assertEqual(record["kind"], "acp_turn_error")
        self.assertEqual(record["model"], "swe-2-1-high")
        self.assertNotIn("chat-error-secret", json.dumps(record))
        self.assertEqual(record["session"], bridge_server.session_fingerprint("chat-error-secret"))
        self.assertIn("broken fake prompt", record["error"])
        self.assertTrue(any("fake acp exploded" in line for line in record.get("stderr_tail", [])))

    def test_post_error_respawn_and_live_session_count(self):
        err_payload = self.chat_payload("PROMPT_ERROR")
        status, _ = self.request("/v1/chat/completions", "POST", err_payload, headers={"X-LatticeOps-Session": "chat-respawn"})
        self.assertEqual(status, 500)
        status, health = self.request("/health", token=None)
        self.assertEqual(status, 200)
        self.assertEqual(health["active_sessions"], 0)

        status, body = self.request("/v1/chat/completions", "POST", self.chat_payload("hello"), headers={"X-LatticeOps-Session": "chat-respawn"})
        self.assertEqual(status, 200)
        self.assertEqual(body["choices"][0]["message"]["content"], "hello world")
        status, health = self.request("/health", token=None)
        self.assertEqual(status, 200)
        self.assertEqual(health["active_sessions"], 1)
        entries = read_log(self.log)
        self.assertGreaterEqual(sum(1 for x in entries if "start" in x), 2)

    def test_safe_detail_redacts_credentials(self):
        detail = bridge_server.safe_detail("Authorization: Bearer abcdef123456 cookie: session=xyz api_key=sk-test password=hunter2")
        self.assertNotIn("abcdef123456", detail)
        self.assertNotIn("session=xyz", detail)
        self.assertNotIn("sk-test", detail)
        self.assertNotIn("hunter2", detail)
        self.assertIn("[redacted]", detail)

    def test_streaming_completion_tool_filtering(self):
        tools = [{"type": "function", "function": {"name": "host_tool", "description": "run", "parameters": {"type": "object"}}}]
        status, raw = self.request(
            "/v1/chat/completions",
            "POST",
            self.chat_payload("CALL_TOOL", stream=True, tools=tools),
            headers={"X-LatticeOps-Session": "chat-stream"},
            raw=True,
        )
        self.assertEqual(status, 200)
        text = raw.decode("utf-8")
        self.assertTrue(text.endswith("data: [DONE]\n\n"))
        frames = []
        for line in text.splitlines():
            if line.startswith("data: ") and line != "data: [DONE]":
                frames.append(json.loads(line[6:]))
        reasoning = "".join(f["choices"][0]["delta"].get("reasoning_content", "") for f in frames)
        content = "".join(f["choices"][0]["delta"].get("content", "") for f in frames)
        self.assertEqual(reasoning, "thinking complete")
        self.assertEqual(content, "I will use the tool. ")
        self.assertNotIn("<tool_call", content)
        tool_deltas = [tc for f in frames for tc in f["choices"][0]["delta"].get("tool_calls", [])]
        self.assertEqual(len(tool_deltas), 1)
        self.assertEqual(tool_deltas[0]["function"]["name"], "host_tool")
        self.assertEqual(json.loads(tool_deltas[0]["function"]["arguments"]), {"cmd": "id"})
        final = frames[-1]
        self.assertEqual(final["choices"][0]["finish_reason"], "tool_calls")
        self.assertIn("usage", final)



    def test_streaming_split_unclosed_sw_tool(self):
        tools = [{"type": "function", "function": {"name": "host_tool", "description": "run", "parameters": {"type": "object"}}}]
        status, raw = self.request(
            "/v1/chat/completions",
            "POST",
            self.chat_payload("CALL_SW_TOOL_SPLIT", stream=True, tools=tools),
            headers={"X-LatticeOps-Session": "chat-stream-sw"},
            raw=True,
        )
        self.assertEqual(status, 200)
        text = raw.decode("utf-8")
        frames = []
        for line in text.splitlines():
            if line.startswith("data: ") and line != "data: [DONE]":
                frames.append(json.loads(line[6:]))
        content = "".join(f["choices"][0]["delta"].get("content", "") for f in frames)
        self.assertEqual(content, "I will use the sw tool. ")
        self.assertNotIn("sw_tool", content)
        self.assertNotIn("<", content)
        tool_deltas = [tc for f in frames for tc in f["choices"][0]["delta"].get("tool_calls", [])]
        self.assertEqual(len(tool_deltas), 1)
        self.assertEqual(tool_deltas[0]["function"]["name"], "host_tool")
        self.assertEqual(json.loads(tool_deltas[0]["function"]["arguments"]), {"cmd": "id"})
        self.assertEqual(frames[-1]["choices"][0]["finish_reason"], "tool_calls")

    def test_corrupted_sw_tool_opening_tag_attributes_are_parsed(self):
        text = '<sw_tool" replace_all="false">{"name":"Bash","arguments":{"command":"echo ok"}}</sw_tool>'
        calls, remaining = extract_tool_calls(text, {"Bash"})
        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0]["function"]["name"], "Bash")
        self.assertEqual(json.loads(calls[0]["function"]["arguments"]), {"command": "echo ok"})
        self.assertEqual(remaining.strip(), "")

        flt = SSEToolFilter({"Bash"})
        out = flt.feed('<sw_tool" replace_') + flt.feed('all="false">{"name":"Bash","arguments":{"command":"echo ok"}}</sw_tool>') + flt.finish()
        self.assertEqual(out, "")

    def test_nonstreaming_undeclared_tool_block_remains_visible(self):
        tools = [{"type": "function", "function": {"name": "host_tool", "description": "run", "parameters": {"type": "object"}}}]
        status, body = self.request(
            "/v1/chat/completions",
            "POST",
            self.chat_payload("UNKNOWN_TOOL", tools=tools),
            headers={"X-LatticeOps-Session": "chat-unknown-tool"},
        )
        self.assertEqual(status, 200)
        choice = body["choices"][0]
        self.assertIn("unknown tool follows. ", choice["message"]["content"])
        self.assertIn('missing_tool', choice["message"]["content"])
        self.assertNotIn("tool_calls", choice["message"])
        self.assertEqual(choice["finish_reason"], "stop")

    def test_streaming_unparseable_tool_block_remains_visible(self):
        tools = [{"type": "function", "function": {"name": "host_tool", "description": "run", "parameters": {"type": "object"}}}]
        status, raw = self.request(
            "/v1/chat/completions",
            "POST",
            self.chat_payload("BAD_TOOL", stream=True, tools=tools),
            headers={"X-LatticeOps-Session": "chat-stream-bad"},
            raw=True,
        )
        self.assertEqual(status, 200)
        frames = []
        for line in raw.decode("utf-8").splitlines():
            if line.startswith("data: ") and line != "data: [DONE]":
                frames.append(json.loads(line[6:]))
        content = "".join(f["choices"][0]["delta"].get("content", "") for f in frames)
        self.assertIn("bad tool follows. ", content)
        self.assertIn("<tool_call>not json</tool_call>", content)
        tool_deltas = [tc for f in frames for tc in f["choices"][0]["delta"].get("tool_calls", [])]
        self.assertEqual(tool_deltas, [])
        self.assertEqual(frames[-1]["choices"][0]["finish_reason"], "stop")

    def test_streaming_undeclared_tool_block_remains_visible(self):
        tools = [{"type": "function", "function": {"name": "host_tool", "description": "run", "parameters": {"type": "object"}}}]
        status, raw = self.request(
            "/v1/chat/completions",
            "POST",
            self.chat_payload("UNKNOWN_TOOL", stream=True, tools=tools),
            headers={"X-LatticeOps-Session": "chat-stream-unknown-tool"},
            raw=True,
        )
        self.assertEqual(status, 200)
        frames = []
        for line in raw.decode("utf-8").splitlines():
            if line.startswith("data: ") and line != "data: [DONE]":
                frames.append(json.loads(line[6:]))
        content = "".join(f["choices"][0]["delta"].get("content", "") for f in frames)
        self.assertIn("unknown tool follows. ", content)
        self.assertIn("missing_tool", content)
        tool_deltas = [tc for f in frames for tc in f["choices"][0]["delta"].get("tool_calls", [])]
        self.assertEqual(tool_deltas, [])
        self.assertEqual(frames[-1]["choices"][0]["finish_reason"], "stop")

    def test_streaming_trailing_benign_less_than(self):
        status, raw = self.request(
            "/v1/chat/completions",
            "POST",
            self.chat_payload("TRAILING_LT", stream=True),
            headers={"X-LatticeOps-Session": "chat-trailing"},
            raw=True,
        )
        self.assertEqual(status, 200)
        text = raw.decode("utf-8")
        frames = []
        for line in text.splitlines():
            if line.startswith("data: ") and line != "data: [DONE]":
                frames.append(json.loads(line[6:]))
        content = "".join(f["choices"][0]["delta"].get("content", "") for f in frames)
        self.assertEqual(content, "trailing <")
        self.assertTrue(text.endswith("data: [DONE]\n\n"))

    def test_incremental_http_reuse(self):
        headers = {"X-LatticeOps-Session": "chat-reuse"}
        first = self.chat_payload("hello")
        status, _ = self.request("/v1/chat/completions", "POST", first, headers=headers)
        self.assertEqual(status, 200)
        second_payload = {
            "model": "swe-2-1-high",
            "messages": first["messages"] + [{"role": "assistant", "content": "hello world"}, {"role": "user", "content": "SECOND"}],
            "stream": False,
        }
        status, body = self.request("/v1/chat/completions", "POST", second_payload, headers=headers)
        self.assertEqual(status, 200)
        self.assertEqual(body["choices"][0]["message"]["content"], "second answer")
        prompts = [x["prompt"] for x in read_log(self.log) if "prompt" in x]
        self.assertIn("New transcript turns", prompts[-1])

    def test_legacy_scopeweaver_session_header_reuses_session(self):
        headers = {"X-ScopeWeaver-Session": "legacy-chat-reuse"}
        first = self.chat_payload("hello")
        status, _ = self.request("/v1/chat/completions", "POST", first, headers=headers)
        self.assertEqual(status, 200)
        second_payload = {
            "model": "swe-2-1-high",
            "messages": first["messages"] + [{"role": "assistant", "content": "hello world"}, {"role": "user", "content": "SECOND"}],
            "stream": False,
        }
        status, body = self.request("/v1/chat/completions", "POST", second_payload, headers=headers)
        self.assertEqual(status, 200)
        self.assertEqual(body["choices"][0]["message"]["content"], "second answer")
        prompts = [x["prompt"] for x in read_log(self.log) if "prompt" in x]
        self.assertIn("New transcript turns", prompts[-1])

    def test_rate_limit_returns_429_with_retry_after(self):
        req = urllib.request.Request(
            self.url + "/v1/chat/completions",
            data=json.dumps(self.chat_payload("RATE_LIMIT_ERROR")).encode("utf-8"),
            method="POST",
            headers={
                "Authorization": f"Bearer {TOKEN}",
                "Content-Type": "application/json",
                "X-LatticeOps-Session": "rate-limit-test",
            },
        )
        with self.assertRaises(urllib.error.HTTPError) as ctx:
            urllib.request.urlopen(req, timeout=10)
        exc = ctx.exception
        self.assertEqual(exc.code, 429)
        self.assertEqual(exc.headers.get("Retry-After"), "1800")
        body = json.loads(exc.read().decode("utf-8"))
        self.assertEqual(body["error"]["code"], "rate_limit_exceeded")
        self.assertEqual(body["error"]["type"], "rate_limit_error")
        self.assertIn("acp_rate_limit", body["error"]["message"])

    def test_rate_limit_bare_defaults_retry_after_60_with_body_hint(self):
        req = urllib.request.Request(
            self.url + "/v1/chat/completions",
            data=json.dumps(self.chat_payload("RATE_LIMIT_BARE")).encode("utf-8"),
            method="POST",
            headers={
                "Authorization": f"Bearer {TOKEN}",
                "Content-Type": "application/json",
                "X-LatticeOps-Session": "rate-limit-bare-test",
            },
        )
        with self.assertRaises(urllib.error.HTTPError) as ctx:
            urllib.request.urlopen(req, timeout=10)
        exc = ctx.exception
        self.assertEqual(exc.code, 429)
        self.assertEqual(exc.headers.get("Retry-After"), "60")
        body = json.loads(exc.read().decode("utf-8"))
        self.assertEqual(body["error"]["code"], "rate_limit_exceeded")
        # The body must carry a machine-parseable cooldown hint because OpenAI-compatible
        # SDK clients surface only status+body in error text, never the Retry-After header.
        self.assertIn("retry after 60 seconds", body["error"]["message"])

    def test_rate_limit_absolute_clock_parses(self):
        req = urllib.request.Request(
            self.url + "/v1/chat/completions",
            data=json.dumps(self.chat_payload("RATE_LIMIT_CLOCK")).encode("utf-8"),
            method="POST",
            headers={
                "Authorization": f"Bearer {TOKEN}",
                "Content-Type": "application/json",
                "X-LatticeOps-Session": "rate-limit-clock-test",
            },
        )
        with self.assertRaises(urllib.error.HTTPError) as ctx:
            urllib.request.urlopen(req, timeout=10)
        exc = ctx.exception
        self.assertEqual(exc.code, 429)
        retry_after = int(exc.headers.get("Retry-After"))
        # Reset clock is 23:59 UTC — depending on the test run time this is anywhere
        # from a minute to nearly 24h away (clamped at 3600); it must never fall back
        # to the unannounced-window default of exactly 60 unless genuinely ~1 minute out.
        self.assertTrue(1 <= retry_after <= 3600, f"Retry-After {retry_after} out of range")

    def test_parse_retry_after_absolute_clock_unit(self):
        from server import parse_retry_after_seconds
        from datetime import datetime, timezone
        now = datetime(2026, 6, 2, 13, 0, 0, tzinfo=timezone.utc)
        secs = parse_retry_after_seconds(Exception("usage limit reached; your limit will reset at 13:20 UTC"), now=now)
        self.assertEqual(secs, 1200)
        # Already-past clock rolls to tomorrow, clamped at 3600.
        secs = parse_retry_after_seconds(Exception("usage limit reached; resets at 12:00 UTC"), now=now)
        self.assertEqual(secs, 3600)
        # Relative window still wins over the clock when both are present.
        secs = parse_retry_after_seconds(Exception("limit will reset in 30 minutes (at 14:11 UTC)"), now=now)
        self.assertEqual(secs, 1800)
        # Zero-second countdown falls back to the wall-clock reset time.
        now_clock = datetime(2026, 6, 2, 13, 12, 0, tzinfo=timezone.utc)
        secs = parse_retry_after_seconds(Exception("Your limit will reset in 0 seconds (at 13:13 UTC)."), now=now_clock)
        self.assertEqual(secs, 60)
        # Short countdown truncated to minute boundary prefers the nearby wall clock.
        now_short = datetime(2026, 6, 2, 13, 11, 43, tzinfo=timezone.utc)
        secs = parse_retry_after_seconds(Exception("Your limit will reset in 16 seconds (at 13:13 UTC)."), now=now_short)
        self.assertEqual(secs, 77)
        # Non-rate-limit text yields nothing.
        self.assertIsNone(parse_retry_after_seconds(Exception("broken fake prompt"), now=now))

    def test_warm_session_rate_limit_does_not_respawn_or_retry(self):
        headers = {"X-LatticeOps-Session": "warm-rate-limit-no-respawn"}
        first = self.chat_payload("FIRST")
        status, _ = self.request("/v1/chat/completions", "POST", first, headers=headers)
        self.assertEqual(status, 200)
        before_prompts = len([x for x in read_log(self.log) if "prompt" in x])
        second_payload = {
            "model": "swe-2-1-high",
            "messages": first["messages"] + [{"role": "assistant", "content": "hello world"}, {"role": "user", "content": "RATE_LIMIT_ERROR"}],
            "stream": False,
        }
        status, body = self.request("/v1/chat/completions", "POST", second_payload, headers=headers)
        self.assertEqual(status, 429)
        self.assertEqual(body["error"]["code"], "rate_limit_exceeded")
        after_prompts = len([x for x in read_log(self.log) if "prompt" in x])
        self.assertEqual(after_prompts - before_prompts, 1)

    def test_streaming_buffered_tool_tag_then_rate_limit_returns_429(self):
        payload = {
            "model": "swe-2-1-high",
            "messages": [{"role": "user", "content": "BUFFERED_TAG_THEN_RATE_LIMIT"}],
            "stream": True,
            "tools": [{"type": "function", "function": {"name": "host_tool", "parameters": {"type": "object"}}}],
        }
        status, raw = self.request(
            "/v1/chat/completions",
            "POST",
            payload,
            headers={"X-LatticeOps-Session": "buffered-tag-rate-limit"},
            raw=True,
        )
        self.assertEqual(status, 429)
        body = json.loads(raw.decode("utf-8"))
        self.assertEqual(body["error"]["type"], "rate_limit_error")
        self.assertEqual(body["error"]["code"], "rate_limit_exceeded")

    def test_streaming_midturn_rate_limit_emits_rate_limit_error_frame(self):
        status, raw = self.request(
            "/v1/chat/completions",
            "POST",
            self.chat_payload("STREAM_THEN_RATE_LIMIT", stream=True),
            headers={"X-LatticeOps-Session": "stream-rate-limit"},
            raw=True,
        )
        self.assertEqual(status, 200)
        text = raw.decode("utf-8")
        self.assertNotIn("data: [DONE]", text)
        frames = [json.loads(line[6:]) for line in text.splitlines() if line.startswith("data: ")]
        error_frames = [f for f in frames if "error" in f]
        self.assertTrue(error_frames, text)
        err = error_frames[-1]["error"]
        self.assertEqual(err["type"], "rate_limit_error")
        self.assertEqual(err["code"], "rate_limit_exceeded")
        self.assertIn("acp_rate_limit", err["message"])
        self.assertIn("reset in 16 seconds", err["message"])

    def test_classify_usage_limit_variants(self):
        from server import classify_bridge_error
        for text in [
            "You have reached your usage limit for the current period",
            "Hourly limit exceeded for this account",
            "daily limit reached, try again tomorrow",
            "Reached free model rate limit",
            "Your daily usage quota has been exhausted",
        ]:
            self.assertEqual(classify_bridge_error(Exception(text)), "acp_rate_limit", text)
        self.assertNotEqual(classify_bridge_error(Exception("timeout waiting for session/prompt")), "acp_rate_limit")

    def test_daily_quota_exhausted_returns_429_with_retry_after(self):
        req = urllib.request.Request(
            self.url + "/v1/chat/completions",
            data=json.dumps(self.chat_payload("DAILY_QUOTA_EXHAUSTED")).encode("utf-8"),
            method="POST",
            headers={
                "Authorization": f"Bearer {TOKEN}",
                "Content-Type": "application/json",
                "X-LatticeOps-Session": "daily-quota-exhausted-test",
            },
        )
        with self.assertRaises(urllib.error.HTTPError) as ctx:
            urllib.request.urlopen(req, timeout=10)
        exc = ctx.exception
        self.assertEqual(exc.code, 429)
        self.assertEqual(exc.headers.get("Retry-After"), "60")
        body = json.loads(exc.read().decode("utf-8"))
        self.assertEqual(body["error"]["code"], "rate_limit_exceeded")
        self.assertEqual(body["error"]["type"], "rate_limit_error")
        self.assertIn("acp_rate_limit", body["error"]["message"])

    def test_parallel_sessions(self):
        results = []
        errors = []

        def worker(n):
            try:
                status, body = self.request(
                    "/v1/chat/completions",
                    "POST",
                    self.chat_payload("SLOW"),
                    headers={"X-LatticeOps-Session": f"parallel-{n}"},
                )
                results.append((status, body["choices"][0]["message"]["content"]))
            except Exception as exc:
                errors.append(exc)

        start = time.time()
        threads = [threading.Thread(target=worker, args=(i,)) for i in range(2)]
        for t in threads:
            t.start()
        for t in threads:
            t.join(timeout=15)
        elapsed = time.time() - start
        self.assertEqual(errors, [])
        self.assertEqual(sorted(results), [(200, "slow-done"), (200, "slow-done")])
        self.assertLess(elapsed, 2.0)

    def test_streaming_client_disconnect_cleans_up_without_500(self):
        import http.client
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=15)
        body = json.dumps(self.chat_payload("STREAM_CHUNK_THEN_SLOW", stream=True)).encode("utf-8")
        conn.request(
            "POST",
            "/v1/chat/completions",
            body=body,
            headers={
                "Authorization": f"Bearer {TOKEN}",
                "Content-Type": "application/json",
                "X-LatticeOps-Session": "disconnect-cleanup",
            },
        )
        resp = conn.getresponse()
        self.assertEqual(resp.status, 200)
        # Read first SSE chunk while second chunk is pending, then close socket abruptly.
        line = resp.readline()
        self.assertTrue(line.startswith(b"data: "), line)
        resp.close()
        conn.close()
        deadline = time.time() + 5
        while time.time() < deadline:
            _, health = self.request("/health", token=None)
            if health["active_sessions"] == 0:
                break
            time.sleep(0.05)
        _, health = self.request("/health", token=None)
        self.assertEqual(health["active_sessions"], 0)

    def test_state_dir_is_uid_scoped_and_supports_override(self):
        from acp_session import ACPSession, ACPSessionPool
        from openai_wire import default_state_dir
        from server import Config

        old_acp = os.environ.pop("DEVIN_ACP_STATE_DIR", None)
        old_bridge = os.environ.pop("DEVIN_BRIDGE_STATE_DIR", None)
        old_token = os.environ.get("DEVIN_BRIDGE_TOKEN")
        try:
            os.environ["DEVIN_BRIDGE_TOKEN"] = TOKEN
            expected_suffix = f"devin-acp-bridge-{os.getuid()}"
            self.assertEqual(os.path.basename(default_state_dir()), expected_suffix)
            self.assertEqual(os.path.basename(ACPSession("devin", "swe-2-1-high").state_dir), expected_suffix)
            pool = ACPSessionPool("devin")
            try:
                self.assertEqual(os.path.basename(pool.state_dir), expected_suffix)
            finally:
                pool.close_all()
            self.assertEqual(os.path.basename(Config().state_dir), expected_suffix)

            os.environ["DEVIN_BRIDGE_STATE_DIR"] = "/tmp/custom-bridge-dir"
            self.assertEqual(default_state_dir(), "/tmp/custom-bridge-dir")
            os.environ["DEVIN_ACP_STATE_DIR"] = "/tmp/custom-acp-dir"
            self.assertEqual(default_state_dir(), "/tmp/custom-acp-dir")
            self.assertEqual(Config().state_dir, "/tmp/custom-acp-dir")
        finally:
            if old_acp is not None:
                os.environ["DEVIN_ACP_STATE_DIR"] = old_acp
            else:
                os.environ.pop("DEVIN_ACP_STATE_DIR", None)
            if old_bridge is not None:
                os.environ["DEVIN_BRIDGE_STATE_DIR"] = old_bridge
            else:
                os.environ.pop("DEVIN_BRIDGE_STATE_DIR", None)
            if old_token is not None:
                os.environ["DEVIN_BRIDGE_TOKEN"] = old_token
            else:
                os.environ.pop("DEVIN_BRIDGE_TOKEN", None)


if __name__ == "__main__":
    unittest.main()
