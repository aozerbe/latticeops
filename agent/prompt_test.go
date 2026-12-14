package agent

import (
	"strings"
	"testing"

	"github.com/aozerbe/latticeops/locale"
)

func TestRenderSystemOverrideAndFallback(t *testing.T) {
	t.Cleanup(func() { PromptOverride = nil })

	// no override → built-in default
	PromptOverride = nil
	if got := renderSystem("planner", "DEFAULT", PlannerVars{Goal: "g"}); got != "DEFAULT" {
		t.Fatalf("no override should give default, got %q", got)
	}

	// override → rendered with vars
	PromptOverride = func(k string) (string, bool) {
		if k == "planner" {
			return "目标:{{.Goal}} 范围:{{.Scope}}", true
		}
		return "", false
	}
	if got := renderSystem("planner", "DEFAULT", PlannerVars{Goal: "拿下X", Scope: "*.x.com"}); got != "目标:拿下X 范围:*.x.com" {
		t.Fatalf("override render: %q", got)
	}

	// override referencing a non-catalog var → execution error → fallback to default
	PromptOverride = func(k string) (string, bool) { return "{{.NotInCatalog}}", true }
	if got := renderSystem("planner", "DEFAULT", PlannerVars{Goal: "x"}); got != "DEFAULT" {
		t.Fatalf("bad var should fall back to default, got %q", got)
	}

	// full plannerSystem path: DB body [A] is honored, then the code-owned tail
	// [C] (Intermediate artifact rules) is ALWAYS appended — editing the body can't drop it.
	PromptOverride = func(k string) (string, bool) { return "PLANNER {{.Goal}}", true }
	got := plannerSystem("拿下X", "/data", "/data")
	if !strings.HasPrefix(got, "PLANNER 拿下X") {
		t.Fatalf("plannerSystem body not honored: %q", got)
	}
	if !strings.Contains(got, "Intermediate artifact rules") || !strings.Contains(got, "/data") {
		t.Fatalf("plannerSystem missing code-owned artifact tail: %q", got)
	}

	// worker dual-text via {{if .ProxyAddr}} in a user template, plus the code tail:
	// [B] trafficTool present only when RECORDING (caCert set — the MITM is on, so
	// the traffic_* tools exist), [C] artifact spec always present. The trafficTool
	// block is gated on the CA (arg 2), NOT on ProxyAddr — a global egress proxy
	// with capture off routes traffic but records nothing.
	PromptOverride = func(k string) (string, bool) {
		return "{{if .ProxyAddr}}走代理 {{.ProxyAddr}}{{else}}手动{{end}}", true
	}
	recording := workerSystem("127.0.0.1:8080", "/ca.pem", "/data", "/data", nil)
	if !strings.HasPrefix(recording, "走代理 127.0.0.1:8080") {
		t.Fatalf("worker proxy branch body: %q", recording)
	}
	if !strings.Contains(recording, "traffic_search") {
		t.Fatalf("worker while recording should inject trafficTool: %q", recording)
	}
	if strings.Contains(recording, "traffic_refs") {
		t.Fatalf("worker bypassed shared optional evidence policy: %q", recording)
	}
	if !strings.Contains(recording, "Intermediate artifact rules") {
		t.Fatalf("worker missing artifact tail: %q", recording)
	}
	// Egress proxy set but capture OFF (no CA): the ProxyAddr template branch still
	// renders, but the trafficTool block must NOT — those tools are not registered.
	egressOnly := workerSystem("127.0.0.1:8080", "", "/data", "/data", nil)
	if !strings.HasPrefix(egressOnly, "走代理 127.0.0.1:8080") {
		t.Fatalf("worker egress-only branch body: %q", egressOnly)
	}
	if strings.Contains(egressOnly, "traffic_search") {
		t.Fatalf("worker without recording must NOT inject trafficTool: %q", egressOnly)
	}
	noProxy := workerSystem("", "", "/data", "/data", nil)
	if !strings.HasPrefix(noProxy, "手动") {
		t.Fatalf("worker no-proxy branch body: %q", noProxy)
	}
	if strings.Contains(noProxy, "traffic_search") {
		t.Fatalf("worker without proxy must NOT inject trafficTool: %q", noProxy)
	}
}

// TestWorkerSystemToolkitInjection verifies the preloaded host-toolkit guidance
// (DeferredInfo.InjectSkills → workerSystem) lands as a code-owned prompt
// section carrying the skill body, so the toolkit discipline no longer depends
// on the model choosing to invoke the Skill meta-tool.
func TestWorkerSystemToolkitInjection(t *testing.T) {
	prev := PromptOverride
	t.Cleanup(func() { PromptOverride = prev })
	PromptOverride = nil

	injected := []InjectedSkill{{Name: "blackarch-toolkit", Body: "TOOLKIT-BODY-MARKER"}}
	got := workerSystem("127.0.0.1:8788", "/ca.pem", "/data", "/run", injected, locale.En)
	if !strings.Contains(got, "Host toolkit guidance (blackarch-toolkit)") || !strings.Contains(got, "TOOLKIT-BODY-MARKER") {
		t.Fatalf("worker prompt missing injected toolkit guidance: %q", got)
	}
	// Egress proxy without a recording CA: proxy env documented, CA vars omitted.
	egress := workerSystem("127.0.0.1:8788", "", "/data", "/data", nil, locale.En)
	if !strings.Contains(egress, "HTTP_PROXY") || strings.Contains(egress, "SSL_CERT_FILE") {
		t.Fatalf("egress-only proxy env spec wrong: %q", egress)
	}
	// No injection, no proxy → neither new section appears. The discipline text
	// may *mention* a guidance section, so match the injected header's paren form.
	plain := workerSystem("", "", "/data", "/data", nil, locale.En)
	if strings.Contains(plain, "Host toolkit guidance (") || strings.Contains(plain, "TOOLKIT-BODY-MARKER") || strings.Contains(plain, "Proxy environment") {
		t.Fatalf("unexpected sections without injection/proxy: %q", plain)
	}
}

// TestProxyEnvSpecDocumentsExportedVars pins the pre-exported proxy/CA env
// guidance so workers stop re-exporting proxies or passing -k/-x by hand.
func TestProxyEnvSpecDocumentsExportedVars(t *testing.T) {
	full := proxyEnvSpec("http://127.0.0.1:8788", "/ca.pem", locale.En)
	for _, want := range []string{"HTTP_PROXY", "ALL_PROXY", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "nuclei -proxy", "ftp://", "--noproxy '*'"} {
		if !strings.Contains(full, want) {
			t.Fatalf("proxy env spec missing %q: %q", want, full)
		}
	}
	if s := proxyEnvSpec("http://127.0.0.1:8788", "", locale.En); strings.Contains(s, "SSL_CERT_FILE") {
		t.Fatalf("egress-only spec must not claim CA trust: %q", s)
	}
	if s := proxyEnvSpec("", "/ca.pem", locale.En); s != "" {
		t.Fatalf("no proxy → no spec, got %q", s)
	}
}
