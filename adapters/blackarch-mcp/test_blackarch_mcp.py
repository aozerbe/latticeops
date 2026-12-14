import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock
from pathlib import Path

import server as blackarch_server

SERVER = str(Path(__file__).with_name("server.py"))


class MCPProc:
    def __init__(self, env=None):
        merged = os.environ.copy()
        for key in ("SEARCHSPLOIT_BIN", "NUCLEI_TEMPLATES_DIR", "WORDLIST_ROOTS", "IP_BIN", "EXPLOIT_INTEL_ROOT"):
            merged.pop(key, None)
        merged.update(env or {})
        self.proc = subprocess.Popen(
            [sys.executable, SERVER],
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            env=merged,
        )

    def request(self, mid, method, params=None):
        self.proc.stdin.write(json.dumps({"jsonrpc": "2.0", "id": mid, "method": method, "params": params or {}}) + "\n")
        self.proc.stdin.flush()
        line = self.proc.stdout.readline()
        if not line:
            raise AssertionError("MCP server closed stdout: " + self.proc.stderr.read())
        return json.loads(line)

    def notify(self, method, params=None):
        self.proc.stdin.write(json.dumps({"jsonrpc": "2.0", "method": method, "params": params or {}}) + "\n")
        self.proc.stdin.flush()

    def call_tool(self, mid, name, arguments):
        resp = self.request(mid, "tools/call", {"name": name, "arguments": arguments})
        self.assert_result_shape(resp, mid)
        result = resp["result"]
        text = result["content"][0]["text"]
        return result, text

    @staticmethod
    def assert_result_shape(resp, mid):
        if resp.get("jsonrpc") != "2.0" or resp.get("id") != mid or "result" not in resp:
            raise AssertionError(f"bad response: {resp}")

    def close(self):
        try:
            if self.proc.stdin:
                self.proc.stdin.close()
        except Exception:
            pass
        try:
            self.proc.wait(timeout=3)
        except Exception:
            self.proc.kill()
            self.proc.wait(timeout=3)
        for pipe in (self.proc.stdout, self.proc.stderr):
            try:
                if pipe:
                    pipe.close()
            except Exception:
                pass


def write_executable(path, text):
    path.write_text(text, encoding="utf-8")
    path.chmod(path.stat().st_mode | stat.S_IXUSR)


class BlackArchMCPTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.env = {}
        self._make_fixtures()

    def tearDown(self):
        self.tmp.cleanup()

    def _make_fixtures(self):
        fake_ss = self.root / "fake-searchsploit"
        write_executable(fake_ss, '''#!/usr/bin/env python3
import json
print(json.dumps({
 "RESULTS_EXPLOIT":[{"EDB-ID":"10001","Title":"Fixture Exploit","Date_Published":"2024-01-01","Type":"remote","Platform":"linux","Codes":"CVE-2024-0001","Path":"/usr/share/exploitdb/exploits/linux/remote/10001.py"}],
 "RESULTS_SHELLCODE":[{"EDB-ID":"20001","Title":"Fixture Shellcode","Date_Published":"2024-01-02","Type":"shellcode","Platform":"linux","Codes":"","Path":"/usr/share/exploitdb/shellcodes/linux/20001.bin"}],
 "RESULTS_PAPER":[{"EDB-ID":"30001","Title":"Fixture Paper","Date_Published":"2024-01-03","Type":"paper","Platform":"multiple","Codes":"","Path":"/opt/exploit-intel/exploitdb-papers/papers/30001.pdf"}]
}))
''')
        self.env["SEARCHSPLOIT_BIN"] = str(fake_ss)

        nuclei = self.root / "nuclei"
        (nuclei / "cves" / "2024").mkdir(parents=True)
        (nuclei / "exposed-panels").mkdir(parents=True)
        (nuclei / "cves" / "2024" / "CVE-2024-0001.yaml").write_text('''id: CVE-2024-0001

info:
  name: Fixture RCE
  severity: critical
  tags: cve,rce,fixture

requests:
  - method: GET
''', encoding="utf-8")
        (nuclei / "exposed-panels" / "panel.yml").write_text('''id: fixture-panel

info:
  name: Fixture Panel
  severity: medium
  tags: panel,fixture

requests:
  - method: GET
''', encoding="utf-8")
        self.env["NUCLEI_TEMPLATES_DIR"] = str(nuclei)

        words = self.root / "wordlists"
        (words / "Discovery" / "Web-Content").mkdir(parents=True)
        (words / "Passwords").mkdir(parents=True)
        (words / "Payloads").mkdir(parents=True)
        (words / "Discovery" / "Web-Content" / "common.txt").write_text("admin\nlogin\n", encoding="utf-8")
        (words / "Passwords" / "passwords.txt").write_text("password\n", encoding="utf-8")
        (words / "Payloads" / "xss.txt").write_text("<script>\n", encoding="utf-8")
        (words / "Payloads" / "image.png").write_bytes(b"png")
        self.env["WORDLIST_ROOTS"] = str(words)

        fake_ip = self.root / "fake-ip"
        write_executable(fake_ip, '''#!/bin/sh
case "$*" in
  "-j -4 addr show") printf '%s' '[{"ifname":"eth0","operstate":"UP","addr_info":[{"family":"inet","local":"192.0.2.10","prefixlen":24,"broadcast":"192.0.2.255"},{"family":"inet6","local":"fe80::1","prefixlen":64}]}]' ;;
  "-j -4 route show") printf '%s' '[{"dst":"default","gateway":"192.0.2.1","dev":"eth0","prefsrc":"192.0.2.10"}]' ;;
  "-j neigh show") printf '%s' '[{"dst":"192.0.2.1","dev":"eth0","lladdr":"aa:bb:cc:dd:ee:ff","state":["REACHABLE"]}]' ;;
  *) exit 2 ;;
esac
''')
        self.env["IP_BIN"] = str(fake_ip)

    def open_client(self, env=None):
        return MCPProc(self.env if env is None else env)

    def test_stdio_handshake_tools_list_and_errors(self):
        client = self.open_client()
        try:
            init = client.request(1, "initialize", {"protocolVersion": "2024-11-05", "capabilities": {}, "clientInfo": {"name": "test", "version": "1"}})
            self.assertEqual(init["result"]["protocolVersion"], "2024-11-05")
            self.assertEqual(init["result"]["serverInfo"], {"name": "blackarch-intel", "version": "1.0.0"})
            client.notify("notifications/initialized", {})
            listed = client.request(2, "tools/list")
            names = [x["name"] for x in listed["result"]["tools"]]
            self.assertEqual(names, ["blackarch_searchsploit", "blackarch_nuclei_templates", "blackarch_wordlists", "blackarch_net_interfaces", "blackarch_intel_status"])
            for tool in listed["result"]["tools"]:
                self.assertEqual(tool["inputSchema"]["type"], "object")
            ping = client.request(3, "ping")
            self.assertEqual(ping["result"], {})
            unknown = client.request(4, "unknown/method")
            self.assertEqual(unknown["error"]["code"], -32601)
            result, text = client.call_tool(5, "missing_tool", {})
            self.assertTrue(result["isError"])
            self.assertIn("unknown tool", text)
        finally:
            client.close()

    def test_searchsploit_fixture_and_flag_injection(self):
        client = self.open_client()
        try:
            result, text = client.call_tool(1, "blackarch_searchsploit", {"query": "fixture", "limit": 99})
            self.assertFalse(result["isError"])
            data = json.loads(text)
            self.assertEqual(data["total"], 3)
            self.assertEqual(data["returned"], 3)
            self.assertEqual(data["results"][0]["id"], "10001")
            self.assertEqual(data["results"][2]["type"], "paper")
            self.assertTrue(data["results"][0]["path"].startswith("/usr/share/exploitdb/"))
            result, text = client.call_tool(2, "blackarch_searchsploit", {"query": "-x fixture"})
            self.assertTrue(result["isError"])
            self.assertIn("must not start with '-'", text)
            result, text = client.call_tool(3, "blackarch_searchsploit", {"cve": "bad-cve"})
            self.assertTrue(result["isError"])
            self.assertEqual(blackarch_server.clamp_int(999, 15, 1, 40), 40)
            self.assertEqual(blackarch_server.clamp_int(-5, 15, 1, 40), 1)
        finally:
            client.close()

    def test_nuclei_templates_fixture_and_traversal_rejection(self):
        client = self.open_client()
        try:
            result, text = client.call_tool(1, "blackarch_nuclei_templates", {"query": "fixture", "severity": "critical", "limit": 1})
            self.assertFalse(result["isError"])
            data = json.loads(text)
            self.assertEqual(data["total_matches"], 1)
            self.assertEqual(data["returned"], 1)
            tpl = data["templates"][0]
            self.assertEqual(tpl["id"], "CVE-2024-0001")
            self.assertEqual(tpl["severity"], "critical")
            self.assertEqual(tpl["category"], "cves")
            result, text = client.call_tool(2, "blackarch_nuclei_templates", {"category": "exposed-panels"})
            data = json.loads(text)
            self.assertEqual(data["templates"][0]["id"], "fixture-panel")
            result, text = client.call_tool(3, "blackarch_nuclei_templates", {"category": "../etc"})
            self.assertTrue(result["isError"])
            self.assertIn("category", text)
        finally:
            client.close()

    def test_wordlists_fixture_categories_and_binary_skip(self):
        client = self.open_client()
        try:
            result, text = client.call_tool(1, "blackarch_wordlists", {"category": "web", "query": "common", "limit": 10})
            self.assertFalse(result["isError"])
            data = json.loads(text)
            self.assertEqual(data["total_matches"], 1)
            self.assertEqual(data["wordlists"][0]["name"], "common.txt")
            result, text = client.call_tool(2, "blackarch_wordlists", {"category": "payloads"})
            data = json.loads(text)
            self.assertEqual([x["name"] for x in data["wordlists"]], ["xss.txt"])
            result, text = client.call_tool(3, "blackarch_wordlists", {"category": "bad"})
            self.assertTrue(result["isError"])
        finally:
            client.close()

    def test_net_interfaces_fixture(self):
        client = self.open_client()
        try:
            result, text = client.call_tool(1, "blackarch_net_interfaces", {"include_neighbors": True})
            self.assertFalse(result["isError"])
            data = json.loads(text)
            self.assertEqual(data["interfaces"][0]["ifname"], "eth0")
            self.assertEqual(data["interfaces"][0]["ipv4"], [{"local": "192.0.2.10", "prefixlen": 24, "broadcast": "192.0.2.255"}])
            self.assertEqual(data["routes"][0]["gateway"], "192.0.2.1")
            self.assertEqual(data["neighbors"][0]["state"], "REACHABLE")
            result, text = client.call_tool(2, "blackarch_net_interfaces", {"include_neighbors": False})
            self.assertEqual(json.loads(text)["neighbors"], [])
        finally:
            client.close()

    def test_upstream_mirror_preference_and_searchsploit_home(self):
        intel = self.root / "intel"
        (intel / "nuclei-templates").mkdir(parents=True)
        (intel / "seclists").mkdir(parents=True)
        (intel / "searchsploit-home").mkdir(parents=True)
        (intel / "searchsploit-home" / ".searchsploit_rc").write_text("# fixture\n", encoding="utf-8")
        with mock.patch.dict(os.environ, {"EXPLOIT_INTEL_ROOT": str(intel)}, clear=True):
            nuclei_root, nuclei_source = blackarch_server.nuclei_templates_root()
            self.assertEqual(nuclei_root, intel / "nuclei-templates")
            self.assertEqual(nuclei_source, "upstream")
            roots, seclists_source = blackarch_server.wordlist_root_info()
            self.assertEqual(roots[0], intel / "seclists")
            self.assertEqual(seclists_source, "upstream")
            self.assertEqual(blackarch_server.searchsploit_environment()["HOME"], str(intel / "searchsploit-home"))
        with mock.patch.dict(os.environ, {"EXPLOIT_INTEL_ROOT": str(intel), "NUCLEI_TEMPLATES_DIR": "/tmp/custom-nuclei", "WORDLIST_ROOTS": "/tmp/custom-words"}, clear=True):
            self.assertEqual(blackarch_server.nuclei_templates_root()[0], Path("/tmp/custom-nuclei"))
            self.assertEqual(blackarch_server.wordlist_root_info()[0], [Path("/tmp/custom-words")])

    def test_intel_status_tool(self):
        intel = self.root / "status-intel"
        (intel / "nuclei-templates").mkdir(parents=True)
        (intel / "seclists").mkdir(parents=True)
        (intel / "searchsploit-home").mkdir(parents=True)
        (intel / "searchsploit-home" / ".searchsploit_rc").write_text("# fixture\n", encoding="utf-8")
        (intel / "manifest.json").write_text(json.dumps({"ok": True, "sources": {"exploitdb": {"commit": "abc123"}}}), encoding="utf-8")
        client = self.open_client({"EXPLOIT_INTEL_ROOT": str(intel)})
        try:
            result, text = client.call_tool(1, "blackarch_intel_status", {})
            self.assertFalse(result["isError"])
            data = json.loads(text)
            self.assertEqual(data["intel_root"], str(intel))
            self.assertEqual(data["nuclei_templates_source"], "upstream")
            self.assertEqual(data["seclists_source"], "upstream")
            self.assertTrue(data["searchsploit_rc_present"])
            self.assertEqual(data["manifest"]["sources"]["exploitdb"]["commit"], "abc123")
            result, text = client.call_tool(2, "blackarch_intel_status", {"unexpected": True})
            self.assertTrue(result["isError"])
        finally:
            client.close()

    @unittest.skipUnless(
        shutil.which("searchsploit")
        and (os.path.isdir("/opt/exploit-intel/nuclei-templates") or os.path.isdir("/usr/share/nuclei-templates"))
        and (os.path.isdir("/opt/exploit-intel/seclists") or os.path.isdir("/usr/share/seclists")),
        "requires installed searchsploit, nuclei-templates, and seclists",
    )
    def test_live_blackarch_host_smoke(self):
        client = MCPProc({})
        try:
            checks = [
                ("blackarch_searchsploit", {"cve": "2021-44228", "limit": 1}, "results"),
                ("blackarch_nuclei_templates", {"query": "log4j", "limit": 1}, "templates"),
                ("blackarch_wordlists", {"query": "common", "category": "web", "limit": 1}, "wordlists"),
            ]
            for mid, (name, args, key) in enumerate(checks, 10):
                started = time.time()
                result, text = client.call_tool(mid, name, args)
                elapsed = time.time() - started
                self.assertFalse(result["isError"], text)
                data = json.loads(text)
                self.assertGreater(len(data[key]), 0, data)
                self.assertLess(elapsed, 10.0)
            result, text = client.call_tool(20, "blackarch_net_interfaces", {"include_neighbors": False})
            self.assertFalse(result["isError"], text)
            data = json.loads(text)
            self.assertGreater(len(data["interfaces"]), 0)
            self.assertTrue(any(x["ifname"] == "lo" for x in data["interfaces"]))
        finally:
            client.close()


if __name__ == "__main__":
    unittest.main()
