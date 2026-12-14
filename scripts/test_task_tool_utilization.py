import os
import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from task_tool_utilization import command_binaries, coverage, default_dsns, primary_executable, safe_dsn, grouped_shell_hint_coverage, parse_tool_input, shell_hint_binary, strip_heredoc_bodies, terminal_state


class ToolUtilizationParsingTests(unittest.TestCase):
    def test_heredoc_body_is_not_counted_as_shell_commands(self):
        command = "python3 - <<'PY'\nimport json\nprint('curl nmap reboot')\nPY\nprintf done\n"
        stripped = strip_heredoc_bodies(command)
        self.assertNotIn("print('curl nmap reboot')", stripped)
        counts = command_binaries(command)
        self.assertEqual(counts["python3"], 1)
        self.assertNotIn("curl", counts)
        self.assertNotIn("nmap", counts)

    def test_wrapper_commands_resolve_real_executable(self):
        self.assertEqual(primary_executable("sudo timeout 10s nmap -sS target"), "nmap")
        self.assertEqual(primary_executable("env FOO=bar sslscan example.test"), "sslscan")
        self.assertEqual(primary_executable("cd /tmp"), "")

    def test_pipelines_count_each_executable(self):
        counts = command_binaries("cat evidence.json | jq '.endpoints' && curl -sS http://example.test")
        self.assertEqual(counts["cat"], 1)
        self.assertEqual(counts["jq"], 1)
        self.assertEqual(counts["curl"], 1)

    def test_parse_tool_input_uses_detail_without_shell_text_in_output(self):
        payload = parse_tool_input('Bash {"command":"ignored"}', '{"command":"nmap -sS target"}')
        self.assertEqual(payload["command"], "nmap -sS target")
        payload = parse_tool_input('ExecuteExtraTool {"tool_name":"mcp__blackarch-intel__blackarch_searchsploit"}', "")
        self.assertEqual(payload["tool_name"], "mcp__blackarch-intel__blackarch_searchsploit")
        payload = parse_tool_input('shell_open {"command":"msfconsole -q"}', "")
        self.assertEqual(payload["command"], "msfconsole -q")

    def test_shell_script_heredoc_tools_are_counted(self):
        command = "cat > safe_run.sh <<'SH'\n#!/bin/sh\nnuclei -validate-only\nsslscan example.test\nSH\nsh safe_run.sh\n"
        counts = command_binaries(command)
        self.assertEqual(counts["nuclei"], 1)
        self.assertEqual(counts["sslscan"], 1)
        self.assertEqual(counts["sh"], 1)

    def test_task7_host_tools_are_counted(self):
        command = "whatweb http://target && feroxbuster -u http://target -w common.txt && ffuf -u http://target/FUZZ -w words.txt && hydra -l user -P pass ssh://target && hashcat h.txt words.txt && sshpass -p x ssh user@target id"
        counts = command_binaries(command)
        for name in ("whatweb", "feroxbuster", "ffuf", "hydra", "hashcat", "sshpass"):
            self.assertEqual(counts[name], 1, name)

    def test_shell_hint_binary_alias(self):
        self.assertEqual(shell_hint_binary("netexec", "Windows toolkit (command: nxc)"), "nxc")
        self.assertEqual(shell_hint_binary("netcat", "TCP listener (command: ncat)"), "ncat")
        self.assertEqual(shell_hint_binary("ffuf", "Fast web fuzzer"), "ffuf")

    def test_proxy_wrapper_counts_wrapper_and_wrapped_tool(self):
        counts = command_binaries("proxychains4 -q nmap -sV example.test")
        self.assertEqual(counts["proxychains4"], 1)
        self.assertEqual(counts["nmap"], 1)

    def test_ssh_wrapper_counts_helper_and_client(self):
        counts = command_binaries("sshpass -p hidden ssh user@example.test id")
        self.assertEqual(counts["sshpass"], 1)
        self.assertEqual(counts["ssh"], 1)

    def test_ssh_remote_command_counts_target_tool(self):
        counts = command_binaries("ssh -p 2222 user@example.test 'linpeas -q'")
        self.assertEqual(counts["ssh"], 1)
        self.assertEqual(counts["linpeas"], 1)

    def test_shell_hint_groups_distinguish_web_from_lan_inventory(self):
        result = grouped_shell_hint_coverage({"httpx", "nmap", "netexec"}, {"httpx"})
        self.assertEqual(result["web_application"]["used"], ["httpx"])
        self.assertEqual(result["network_recon"]["unused"], ["nmap"])
        self.assertEqual(result["lan_ad_windows"]["unused"], ["netexec"])

    def test_coverage_is_dimension_only(self):
        result = coverage({"alpha", "beta", "gamma"}, {"beta"})
        self.assertEqual(result["available"], ["alpha", "beta", "gamma"])
        self.assertEqual(result["used"], ["beta"])
        self.assertEqual(result["unused"], ["alpha", "gamma"])

    def test_default_dsns_include_legacy_deployments(self):
        old = os.environ.copy()
        for key in ("LATTICEOPS_PG_DSN", "SCOPEWEAVER_PG_DSN", "ARTEX_PG_DSN"):
            os.environ.pop(key, None)
        try:
            dsns = default_dsns()
        finally:
            os.environ.clear()
            os.environ.update(old)
        joined = "\n".join(dsns)
        self.assertIn("latticeops", joined)
        self.assertIn("scopeweaver", joined)
        self.assertIn("artex", joined)

    def test_terminal_state_extracts_model_error(self):
        detail = "**Terminal state**: `model_error` - Model/API failure\n- **Underlying error**: `openai: stream ended before completion marker`"
        self.assertEqual(terminal_state(detail), "model_error")
        self.assertEqual(terminal_state(""), "unknown")

    def test_safe_dsn_masks_password(self):
        self.assertEqual(safe_dsn("postgres://user:secret@host/db"), "postgres://user:***@host/db")


if __name__ == "__main__":
    unittest.main()
