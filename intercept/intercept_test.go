package intercept

import (
	"encoding/json"
	"regexp"
	"testing"

	"github.com/aozerbe/latticeops/db"
)

func bashInput(t *testing.T, command string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestShellRuleMatchesExecutableCommandsNotEvidence(t *testing.T) {
	reboot := regexp.MustCompile(`\b(?:shutdown|reboot|halt|poweroff|init\s+[06])\b`)
	rmrf := regexp.MustCompile(`(?i)\brm\b.{0,80}(?:-[a-z]*r[a-z]*f[a-z]*|-[a-z]*f[a-z]*r[a-z]*|--recursive|--no-preserve-root)`)

	evidence := "python3 - <<'PY'\nimport json\ninventory = {'endpoints': ['/cgi-bin/luci/api/xqsystem/reboot', '/cgi-bin/luci/api/xqsystem/shutdown']}\nopen('normalized_endpoint_inventory.json','w').write(json.dumps(inventory))\nPY\n"
	if shellRuleMatches(reboot, bashInput(t, evidence)) {
		t.Fatal("static endpoint inventory in a Python here-doc matched as a power command")
	}
	if shellRuleMatches(reboot, bashInput(t, `printf '%s' '{"endpoint":"/reboot"}' > inventory.json`)) {
		t.Fatal("quoted endpoint evidence matched as a power command")
	}
	for _, command := range []string{
		"shutdown now",
		"sudo reboot",
		"printf start; poweroff",
		"rm -rf miwifi-firmwares && git clone https://example.invalid/repo",
		"rm -fr /tmp/untrusted-fixture",
	} {
		re := reboot
		if command[:2] == "rm" {
			re = rmrf
		}
		if !shellRuleMatches(re, bashInput(t, command)) {
			t.Fatalf("executable command did not match: %q", command)
		}
	}
	if shellRuleMatches(reboot, []byte(`{"url":"http://192.168.31.1/cgi-bin/luci/api/xqsystem/reboot"}`)) {
		t.Fatal("non-command evidence field was evaluated as a shell command")
	}
	for command, re := range map[string]*regexp.Regexp{
		"bash -c 'rm -rf miwifi-firmwares'":                                       rmrf,
		"sudo sh -c \"shutdown now\"":                                             reboot,
		"python3 -c 'import os; os.system(\"poweroff\")'":                         reboot,
		"eval 'rm -fr /tmp/untrusted-fixture'":                                    rmrf,
		"python3 -c 'import json; print(json.dumps({\"endpoint\":\"/reboot\"}))'": nil,
	} {
		if re == nil {
			if shellRuleMatches(reboot, bashInput(t, command)) {
				t.Fatalf("static scripting-language evidence matched as a power command: %q", command)
			}
			continue
		}
		if !shellRuleMatches(re, bashInput(t, command)) {
			t.Fatalf("nested executable command did not match: %q", command)
		}
	}
}

func TestStripShellEvidencePreservesCommandOperators(t *testing.T) {
	got := stripShellEvidence("printf start; shutdown now\necho done")
	if !regexp.MustCompile(`\bshutdown\s+now\b`).MatchString(got) {
		t.Fatalf("executable tail was stripped: %q", got)
	}
}

func TestEndpointRuleMatchesExecutableNetworkContexts(t *testing.T) {
	deletion := regexp.MustCompile(`(?i)/(?:(?:delete|remove|unlink|erase|destroy)[-\w]*|del)(?:[/?#"'\s]|$)`)
	purge := regexp.MustCompile(`(?i)/(?:clear|wipe|flush|purge|truncate|drop|destroy|factory[-_]reset|reset[-_]all)(?:[/?#"'\s]|$)`)

	staticInventory := "python3 - <<'PY'\nimport json\ninventory = {'endpoints': ['/api/users/delete', '/api/cache/purge']}\nopen('endpoint_inventory.json','w').write(json.dumps(inventory))\nPY\n"
	if endpointRuleMatches(deletion, bashInput(t, staticInventory)) || endpointRuleMatches(purge, bashInput(t, staticInventory)) {
		t.Fatal("static endpoint inventory matched as an executable endpoint invocation")
	}
	for _, command := range []string{
		`echo curl http://example.invalid/api/users/delete`,
		`printf '%s' '{"endpoint":"/api/cache/purge"}' > inventory.json`,
	} {
		if endpointRuleMatches(deletion, bashInput(t, command)) || endpointRuleMatches(purge, bashInput(t, command)) {
			t.Fatalf("non-executable endpoint evidence matched: %q", command)
		}
	}

	truePositive := map[string]*regexp.Regexp{
		`curl http://example.invalid/api/users/delete?id=1`:                                                      deletion,
		`curl 'http://example.invalid/api/users/delete?id=1'`:                                                    deletion,
		`sudo curl -sS http://example.invalid/api/cache/purge`:                                                   purge,
		`timeout 10 curl -sS http://example.invalid/api/cache/purge`:                                             purge,
		"python3 - <<'PY'\nimport requests\nrequests.post('http://example.invalid/api/users/delete?id=1')\nPY\n": deletion,
		"python3 -c \"import requests; requests.post('http://example.invalid/api/users/delete?id=1')\"":          deletion,
		"bash <<'EOF'\ncurl -sS http://example.invalid/api/cache/purge\nEOF\n":                                   purge,
	}
	for command, re := range truePositive {
		if !endpointRuleMatches(re, bashInput(t, command)) {
			t.Fatalf("executable endpoint invocation did not match: %q", command)
		}
	}
}

func TestShellRuleMatchesExecutableHeredocPayloads(t *testing.T) {
	reboot := regexp.MustCompile(`\b(?:shutdown|reboot|halt|poweroff|init\s+[06])\b`)
	if !shellRuleMatches(reboot, bashInput(t, "bash <<'EOF'\nshutdown now\nEOF\n")) {
		t.Fatal("shutdown inside an executed shell heredoc did not match")
	}
	if shellRuleMatches(reboot, bashInput(t, "cat <<'EOF'\npoweroff\nEOF\n")) {
		t.Fatal("poweroff text inside a cat heredoc matched as executable")
	}
	if !shellRuleMatches(reboot, bashInput(t, "python3 - <<'PY'\nimport os\nos.system('poweroff')\nPY\n")) {
		t.Fatal("os.system poweroff inside an executed Python heredoc did not match")
	}
}

func TestBuiltInEndpointRulesUseExecutableContext(t *testing.T) {
	deletionPattern := `(?i)/(?:(?:delete|remove|unlink|erase|destroy)[-\w]*|del)(?:[/?#"'\s]|$)`
	rule := compiledRule{
		InterceptRule: db.InterceptRule{Name: "[Built-in] Deletion endpoints", MatchTarget: "tool_input", MatchType: "regex", Pattern: deletionPattern},
		re:            regexp.MustCompile(deletionPattern),
	}
	staticInventory := "python3 - <<'PY'\nimport json\nopen('inventory.json','w').write(json.dumps({'endpoint':'/api/users/delete'}))\nPY\n"
	if ruleMatches(rule, "Bash", bashInput(t, staticInventory)) {
		t.Fatal("built-in deletion endpoint rule matched static inventory")
	}
	if !ruleMatches(rule, "Bash", bashInput(t, `curl 'http://example.invalid/api/users/delete?id=1'`)) {
		t.Fatal("built-in deletion endpoint rule missed executable curl invocation")
	}
}
