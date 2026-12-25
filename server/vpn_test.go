package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/internal/dbtest"
)

func mockVPNProbes(t *testing.T, ifaces []vpnNetInterface, gate VPNEgressGateStatus, probeErr error) *int {
	t.Helper()
	origList := vpnListInterfacesFn
	origGate := vpnInspectEgressFn
	origProbe := vpnProbeConnectivityFn
	probeCalls := 0
	vpnListInterfacesFn = func() ([]vpnNetInterface, error) {
		return ifaces, nil
	}
	vpnInspectEgressFn = func(context.Context) VPNEgressGateStatus {
		return gate
	}
	vpnProbeConnectivityFn = func(context.Context, string) error {
		probeCalls++
		return probeErr
	}
	t.Cleanup(func() {
		vpnListInterfacesFn = origList
		vpnInspectEgressFn = origGate
		vpnProbeConnectivityFn = origProbe
	})
	return &probeCalls
}

func newVPNTestServer(t *testing.T) (*Server, *Manager) {
	t.Helper()
	dbtest.DSN(t)
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	s := newAdmissionTestServer(m, nil)
	s.jwtKey = []byte("vpn-test-jwt-signing-key-32bytes!")
	t.Cleanup(func() { _ = s.Close() })
	// Restore VPN settings after test so any shared/reused schema stays clean.
	t.Cleanup(func() {
		if m.pg != nil {
			_, _ = m.pg.Exec(`DELETE FROM settings WHERE key IN ($1,$2,$3,$4)`,
				settingVPNOnlyMode, settingVPNInterface, settingVPNRequireEgressGate, settingVPNExemptCIDRs)
		}
	})
	return s, m
}

func TestVPNInterfaceAutoDetectionPriority(t *testing.T) {
	// Down interface, non-tunnel eth0, loopback, and link-local-only tun9 must all be ignored.
	mockVPNProbes(t, []vpnNetInterface{
		{Name: "lo", Flags: net.FlagUp | net.FlagLoopback, Addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")}},
		{Name: "eth0", Flags: net.FlagUp, Addrs: []netip.Addr{netip.MustParseAddr("192.168.1.50")}},
		{Name: "wg0", Flags: 0, Addrs: []netip.Addr{netip.MustParseAddr("10.8.0.2")}},
		{Name: "tun9", Flags: net.FlagUp, Addrs: []netip.Addr{netip.MustParseAddr("fe80::1"), netip.MustParseAddr("169.254.1.2")}},
		{Name: "tun0", Flags: net.FlagUp, Addrs: []netip.Addr{netip.MustParseAddr("10.9.0.2")}},
		{Name: "wg0-mullvad", Flags: net.FlagUp, Addrs: []netip.Addr{netip.MustParseAddr("10.64.0.2")}},
	}, VPNEgressGateStatus{}, nil)

	st := evaluateVPNStatus(context.Background(), VPNSettings{VPNInterface: "auto"}, "")
	if !st.TunnelUp || st.ActiveInterface != "wg0-mullvad" {
		t.Fatalf("expected wg0-mullvad to win priority, got up=%v iface=%q (%+v)", st.TunnelUp, st.ActiveInterface, st)
	}

	// Without wg0-mullvad, lexicographic tie-break selects mullvad0 before tun0.
	mockVPNProbes(t, []vpnNetInterface{
		{Name: "tun0", Flags: net.FlagUp, Addrs: []netip.Addr{netip.MustParseAddr("10.9.0.2")}},
		{Name: "mullvad0", Flags: net.FlagUp, Addrs: []netip.Addr{netip.MustParseAddr("10.64.0.2")}},
	}, VPNEgressGateStatus{}, nil)

	st = evaluateVPNStatus(context.Background(), VPNSettings{VPNInterface: "auto"}, "")
	if !st.TunnelUp || st.ActiveInterface != "mullvad0" {
		t.Fatalf("expected mullvad0 lexicographically, got up=%v iface=%q", st.TunnelUp, st.ActiveInterface)
	}

	// Explicit interface misses when only another tunnel is up.
	st = evaluateVPNStatus(context.Background(), VPNSettings{VPNOnlyMode: true, VPNInterface: "wg0"}, "")
	if st.TunnelUp || st.Ready {
		t.Fatalf("expected wg0 down when only tun0/mullvad0 up, got %+v", st)
	}
	if !strings.Contains(st.Error, "VPN-only work mode is active, but VPN tunnel 'wg0' is down") {
		t.Fatalf("unexpected error text: %q", st.Error)
	}

	// Require egress gate fails closed when tunnel is up but OS gate is inactive.
	st = evaluateVPNStatus(context.Background(), VPNSettings{
		VPNOnlyMode:          true,
		VPNInterface:         "tun0",
		VPNRequireEgressGate: true,
	}, "")
	if !st.TunnelUp || st.Ready {
		t.Fatalf("expected tunnelUp=true ready=false when egress gate inactive, got %+v", st)
	}
}

func TestVPNSettingsValidationAndStatusEndpoints(t *testing.T) {
	s, _ := newVPNTestServer(t)
	probeCalls := mockVPNProbes(t, []vpnNetInterface{
		{Name: "tun0", Flags: net.FlagUp, Addrs: []netip.Addr{netip.MustParseAddr("10.8.0.5")}},
	}, VPNEgressGateStatus{EnforceMarker: true, SystemdState: "active", NftTable: "present", Active: true}, nil)

	// Default settings.
	rec := httptest.NewRecorder()
	s.getSettings(rec, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	if rec.Code != 200 {
		t.Fatalf("GET /api/settings status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["vpn_only_mode"] != false || got["vpn_interface"] != "auto" || got["vpn_require_egress_gate"] != false {
		t.Fatalf("unexpected VPN defaults: %+v", got)
	}

	// Invalid interface name returns 400.
	rec = httptest.NewRecorder()
	s.putSettings(rec, httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"vpn_interface":"wg0;bad"}`)))
	if rec.Code != 400 {
		t.Fatalf("expected 400 for invalid vpn_interface, got %d %s", rec.Code, rec.Body.String())
	}

	// Overlong interface name (>15 chars) returns 400.
	rec = httptest.NewRecorder()
	s.putSettings(rec, httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"vpn_interface":"interfacenametoolong"}`)))
	if rec.Code != 400 {
		t.Fatalf("expected 400 for >15 char vpn_interface, got %d %s", rec.Code, rec.Body.String())
	}

	// Invalid CIDR returns 400.
	rec = httptest.NewRecorder()
	s.putSettings(rec, httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"vpn_exempt_cidrs":["127.0.0.1"]}`)))
	if rec.Code != 400 {
		t.Fatalf("expected 400 for non-CIDR vpn_exempt_cidrs, got %d %s", rec.Code, rec.Body.String())
	}

	// Valid update persists.
	rec = httptest.NewRecorder()
	s.putSettings(rec, httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{
		"vpn_only_mode": true,
		"vpn_interface": "tun0",
		"vpn_require_egress_gate": true,
		"vpn_exempt_cidrs": ["127.0.0.0/8", "::1/128", "172.17.0.0/16"]
	}`)))
	if rec.Code != 200 {
		t.Fatalf("expected 200 for valid VPN settings update, got %d %s", rec.Code, rec.Body.String())
	}

	// GET /api/vpn/status reports ready=true.
	rec = httptest.NewRecorder()
	s.handleVPNStatus(rec, httptest.NewRequest(http.MethodGet, "/api/vpn/status", nil))
	if rec.Code != 200 {
		t.Fatalf("GET /api/vpn/status code=%d", rec.Code)
	}
	var st VPNStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Ready || !st.TunnelUp || st.ActiveInterface != "tun0" || !st.EgressGate.Active {
		t.Fatalf("unexpected VPNStatus: %+v", st)
	}

	// POST /api/vpn/verify without probe=true runs offline without calling probe fn.
	rec = httptest.NewRecorder()
	s.handleVPNVerify(rec, httptest.NewRequest(http.MethodPost, "/api/vpn/verify", strings.NewReader(`{}`)))
	if rec.Code != 200 || *probeCalls != 0 {
		t.Fatalf("expected offline verify (probeCalls=0), got code=%d probeCalls=%d body=%s", rec.Code, *probeCalls, rec.Body.String())
	}

	// Explicit {"probe": true} invokes probe fn once.
	rec = httptest.NewRecorder()
	s.handleVPNVerify(rec, httptest.NewRequest(http.MethodPost, "/api/vpn/verify", strings.NewReader(`{"probe":true}`)))
	if rec.Code != 200 || *probeCalls != 1 {
		t.Fatalf("expected explicit probe verify (probeCalls=1), got code=%d probeCalls=%d body=%s", rec.Code, *probeCalls, rec.Body.String())
	}
}

func TestVPNFailClosedGatesAcrossTaskScopeRetestChatAndTools(t *testing.T) {
	s, m := newVPNTestServer(t)

	// Start with VPN-only mode ON and tunnel DOWN.
	mockVPNProbes(t, nil, VPNEgressGateStatus{}, errors.New("unreachable"))
	if err := s.saveVPNSettings(boolPtr(true), strPtr("wg0-mullvad"), boolPtr(false), &[]string{"127.0.0.0/8", "::1/128", "10.99.0.0/24"}); err != nil {
		t.Fatal(err)
	}

	// 1. External createTask is blocked fail-closed.
	rec := httptest.NewRecorder()
	s.createTask(rec, httptest.NewRequest(http.MethodPost, "/api/tasks", strings.NewReader(`{
		"description": "Pentest https://target.example.com",
		"goal": "Find vulnerabilities",
		"task_kind": "pentest"
	}`)))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "VPN-only work mode is active") {
		t.Fatalf("expected 409 VPN block on external createTask, got %d %s", rec.Code, rec.Body.String())
	}

	// 2. Purely loopback createTask is allowed even when tunnel is down.
	rec = httptest.NewRecorder()
	s.createTask(rec, httptest.NewRequest(http.MethodPost, "/api/tasks", strings.NewReader(`{
		"description": "Local audit http://127.0.0.1:8080",
		"goal": "Check localhost:8080 login",
		"task_kind": "pentest"
	}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for loopback createTask, got %d %s", rec.Code, rec.Body.String())
	}
	var localDTO TaskDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &localDTO)
	t.Cleanup(func() { _, _ = m.DeleteTask(localDTO.ID, DeleteTaskOptions{}) })

	// 3. Reverse-engineering local binary task is allowed when tunnel is down.
	rec = httptest.NewRecorder()
	s.createTask(rec, httptest.NewRequest(http.MethodPost, "/api/tasks", strings.NewReader(`{
		"description": "Reverse engineer crackme.bin",
		"goal": "Analyze local ELF binary main.go",
		"task_kind": "reverse_engineering"
	}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for local RE createTask, got %d %s", rec.Code, rec.Body.String())
	}
	var reDTO TaskDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &reDTO)
	t.Cleanup(func() { _, _ = m.DeleteTask(reDTO.ID, DeleteTaskOptions{}) })

	// 4. Exempt CIDR scope is allowed; external scope is blocked on POST /api/tasks/{id}/scope.
	req := httptest.NewRequest(http.MethodPost, "/api/tasks/"+localDTO.ID+"/scope", strings.NewReader(`{"kind":"ip","value":"10.99.0.5","reason":"exempt lab"}`))
	req.SetPathValue("id", localDTO.ID)
	rec = httptest.NewRecorder()
	s.taskScopeAdd(rec, req)
	if rec.Code != 200 {
		t.Fatalf("expected 200 for exempt CIDR scope add, got %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/api/tasks/"+localDTO.ID+"/scope", strings.NewReader(`{"kind":"root_domain","value":"evil.example","reason":"external"}`))
	req.SetPathValue("id", localDTO.ID)
	rec = httptest.NewRecorder()
	s.taskScopeAdd(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "VPN-only work mode is active") {
		t.Fatalf("expected 409 for external taskScopeAdd, got %d %s", rec.Code, rec.Body.String())
	}

	// 5. admitTaskWhen blocks resuming/admitting an external task created directly.
	extTask, err := m.CreateTask("External direct", "Test https://203.0.113.5/api", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(extTask.ID, DeleteTaskOptions{}) })
	if _, err := s.admitTask(extTask, "bootstrap"); err == nil || !strings.Contains(err.Error(), "VPN-only work mode is active") {
		t.Fatalf("expected admitTask to fail closed on external task, got err=%v", err)
	}

	// 6. spawn_task blocks external target, allows loopback target.
	var spawnTool actool.CoreTool
	for _, tl := range s.orchestrationTools() {
		if tl.Name() == "spawn_task" {
			spawnTool = tl
			break
		}
	}
	res, err := spawnTool.Call(context.Background(), json.RawMessage(`{"description":"Child","goal":"Scan https://external.example"}`), nil)
	if err != nil || !res.IsError || !strings.Contains(res.Flatten(), "VPN-only work mode is active") {
		t.Fatalf("expected spawn_task to fail closed, res=%+v err=%v", res, err)
	}

	// 7. POST /api/chat blocks external target prompt when tunnel is down.
	rec = httptest.NewRecorder()
	s.chat(rec, httptest.NewRequest(http.MethodPost, "/api/chat?task="+localDTO.ID, strings.NewReader(`{"message":"Fetch https://remote.example/admin"}`)))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "VPN-only work mode is active") {
		t.Fatalf("expected 409 on external /api/chat prompt, got %d %s", rec.Code, rec.Body.String())
	}

	// 8. Finding retest blocks external finding and allows loopback finding.
	extFID, err := m.pg.AddFinding(0, 0, "sqli", "External SQLi", db.SeverityHigh, "Found on https://ext.example/login", "curl https://ext.example/login", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM findings WHERE id=$1`, extFID) })
	extF, err := m.pg.GetFinding(extFID)
	if err != nil || extF == nil {
		t.Fatalf("GetFinding: %v", err)
	}
	if err := s.checkVPNPreflightForFinding(extF); err == nil || !strings.Contains(err.Error(), "VPN-only work mode is active") {
		t.Fatalf("expected external finding retest preflight block, got %v", err)
	}

	localFID, err := m.pg.AddFinding(0, 0, "xss", "Local XSS", db.SeverityMedium, "Found on http://127.0.0.1:8080/search", "curl http://127.0.0.1:8080/search", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM findings WHERE id=$1`, localFID) })
	localF, err := m.pg.GetFinding(localFID)
	if err != nil || localF == nil {
		t.Fatalf("GetFinding local: %v", err)
	}
	if err := s.checkVPNPreflightForFinding(localF); err != nil {
		t.Fatalf("expected loopback finding retest allowed, got %v", err)
	}

	// 9. Runtime tool guards (WebFetch, web_search, add_task_scope, insert_assets).
	echoTool := func(name string) actool.CoreTool {
		return wrapVPNTool(m.pg, roTool(name, name, objSchema(nil), func(context.Context, json.RawMessage) (actool.Result, error) {
			return actool.Text("ok"), nil
		}))
	}
	if r, _ := echoTool("WebFetch").Call(context.Background(), json.RawMessage(`{"url":"https://outside.example/a"}`), nil); !r.IsError {
		t.Fatalf("expected WebFetch external blocked, got %+v", r)
	}
	if r, _ := echoTool("WebFetch").Call(context.Background(), json.RawMessage(`{"url":"http://127.0.0.1:8787/api/health"}`), nil); r.IsError {
		t.Fatalf("expected WebFetch loopback allowed, got %+v", r)
	}
	if r, _ := echoTool("web_search").Call(context.Background(), json.RawMessage(`{"query":"test"}`), nil); !r.IsError {
		t.Fatalf("expected web_search blocked when VPN down, got %+v", r)
	}
	if r, _ := echoTool("add_task_scope").Call(context.Background(), json.RawMessage(`{"kind":"root_domain","value":"outside.example","reason":"test"}`), nil); !r.IsError {
		t.Fatalf("expected add_task_scope external blocked, got %+v", r)
	}
	if r, _ := echoTool("add_task_scope").Call(context.Background(), json.RawMessage(`{"kind":"ip","value":"127.0.0.1","reason":"local"}`), nil); r.IsError {
		t.Fatalf("expected add_task_scope loopback allowed, got %+v", r)
	}
	if r, _ := echoTool("insert_assets").Call(context.Background(), json.RawMessage(`{"assets":[{"type":"ip","ip":"203.0.113.8"}]}`), nil); !r.IsError {
		t.Fatalf("expected insert_assets external blocked, got %+v", r)
	}
	if r, _ := echoTool("insert_assets").Call(context.Background(), json.RawMessage(`{"assets":[{"type":"ip","ip":"10.99.0.12"}]}`), nil); r.IsError {
		t.Fatalf("expected insert_assets exempt CIDR allowed, got %+v", r)
	}

	// 10. Live toggle of vpn_only_mode=true pauses running non-exempt tasks.
	if err := s.saveVPNSettings(boolPtr(false), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	s.putSettings(rec, httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewBufferString(`{"vpn_only_mode":true}`)))
	if rec.Code != 200 {
		t.Fatalf("toggle vpn_only_mode on: %d %s", rec.Code, rec.Body.String())
	}
	if !extTask.lifecycleSnapshot().Paused {
		t.Fatalf("expected running non-exempt task %s to be paused when vpn_only_mode toggled ON with tunnel down", extTask.ID)
	}

	// 11. Once tunnel comes UP, external task admission and manage_settings vpn_status/vpn_verify succeed!
	mockVPNProbes(t, []vpnNetInterface{
		{Name: "wg0-mullvad", Flags: net.FlagUp, Addrs: []netip.Addr{netip.MustParseAddr("10.64.0.9")}},
	}, VPNEgressGateStatus{Active: true}, nil)

	if err := s.checkVPNPreflightForTask(extTask); err != nil {
		t.Fatalf("expected external task preflight to succeed when wg0-mullvad is up, got %v", err)
	}
	ms := s.toolMasterManageSettings()
	if r, err := ms.Call(context.Background(), json.RawMessage(`{"action":"vpn_status"}`), nil); err != nil || r.IsError || !strings.Contains(r.Flatten(), `"ready":true`) {
		t.Fatalf("manage_settings vpn_status failed: res=%+v err=%v", r, err)
	}
	if r, err := ms.Call(context.Background(), json.RawMessage(`{"action":"vpn_verify"}`), nil); err != nil || r.IsError || !strings.Contains(r.Flatten(), `"probe_ran":false`) {
		t.Fatalf("manage_settings vpn_verify failed: res=%+v err=%v", r, err)
	}
}

func TestVPNPreflightBlocksTerminalTaskRevival(t *testing.T) {
	s, m := newVPNTestServer(t)
	mockVPNProbes(t, nil, VPNEgressGateStatus{}, errors.New("unreachable"))
	if err := s.saveVPNSettings(boolPtr(true), strPtr("wg0-mullvad"), boolPtr(false), &[]string{"127.0.0.0/8", "::1/128"}); err != nil {
		t.Fatal(err)
	}

	extTask, err := m.CreateTask("External terminal", "Audit https://203.0.113.42/app", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(extTask.ID, DeleteTaskOptions{}) })
	if err := m.SetTaskStatus(extTask.ID, "done"); err != nil {
		t.Fatal(err)
	}
	extTask.updateLifecycle(func(l *taskLifecycleState) {
		l.Status = "done"
		l.Paused = false
		l.Queued = false
	})

	if _, err := s.admitTask(extTask, "resume"); err == nil || !strings.Contains(err.Error(), "VPN-only work mode is active") {
		t.Fatalf("expected admitTask on done external task to fail closed with VPN error, got err=%v", err)
	}
	if got := extTask.lifecycleSnapshot().Status; got != "done" {
		t.Fatalf("expected terminal task to remain done after blocked revival, got %q", got)
	}
}

func TestVPNChatAgentBlocksWebFetchAndWebSearch(t *testing.T) {
	s, m := newVPNTestServer(t)
	oldResolve, oldWrap := agent.ToolResolve, agent.WrapTool
	t.Cleanup(func() {
		agent.ToolResolve = oldResolve
		agent.WrapTool = oldWrap
	})
	wireTools(m.pg, nil)

	mockVPNProbes(t, nil, VPNEgressGateStatus{}, errors.New("unreachable"))
	if err := s.saveVPNSettings(boolPtr(true), strPtr("wg0-mullvad"), boolPtr(false), &[]string{"127.0.0.0/8", "::1/128"}); err != nil {
		t.Fatal(err)
	}

	var localHits int
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		localHits++
		_, _ = w.Write([]byte("loopback-target-ok"))
	}))
	defer targetSrv.Close()

	var mu sync.Mutex
	turn := 0
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		turn++
		cur := turn
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		sseWrite := func(lines ...string) {
			_, _ = w.Write([]byte(strings.Join(lines, "\n") + "\n"))
		}
		switch cur {
		case 1:
			inBytes, _ := json.Marshal(map[string]any{"url": "https://outside.example/secret", "prompt": "read"})
			sseWrite(
				`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tu_wf_ext","name":"WebFetch"}}`, ``,
				fmtJSONDelta(0, string(inBytes)), ``,
				`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"}}`, ``,
				`data: {"type":"message_stop"}`, ``,
			)
		case 2:
			inBytes, _ := json.Marshal(map[string]any{"query": "outside.example"})
			sseWrite(
				`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tu_ws","name":"web_search"}}`, ``,
				fmtJSONDelta(0, string(inBytes)), ``,
				`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"}}`, ``,
				`data: {"type":"message_stop"}`, ``,
			)
		case 3:
			inBytes, _ := json.Marshal(map[string]any{"url": targetSrv.URL + "/ok", "prompt": "read"})
			sseWrite(
				`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tu_wf_local","name":"WebFetch"}}`, ``,
				fmtJSONDelta(0, string(inBytes)), ``,
				`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"}}`, ``,
				`data: {"type":"message_stop"}`, ``,
			)
		default:
			sseWrite(
				`data: {"type":"content_block_start","index":0,"content_block":{"type":"text"}}`, ``,
				`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done"}}`, ``,
				`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}`, ``,
				`data: {"type":"message_stop"}`, ``,
			)
		}
	}))
	defer llmSrv.Close()

	prov, err := llm.NewProvider(llm.Config{Format: llm.FormatAnthropic, BaseURL: llmSrv.URL, APIKey: "k", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	ca := agent.NewChatAgent(prov, "m", m.dir, nil, 64000)
	ca.SetWebSearch(agent.WebSearchOpts{Enabled: true, Backend: "ddgs"})

	var results []db.Activity
	reply, err := ca.Chat(t.Context(), "auto", "vpn-chat-e2e", "probe", 8, 0, true, func(a db.Activity) {
		if a.Kind == "tool_result" {
			results = append(results, a)
		}
	})
	if err != nil {
		t.Fatalf("Chat failed: %v", err)
	}
	if reply != "done" {
		t.Fatalf("unexpected reply %q", reply)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 tool_result activities, got %d (%+v)", len(results), results)
	}
	if !results[0].IsError || !strings.Contains(results[0].Detail, "VPN-only work mode is active") {
		t.Fatalf("expected external WebFetch to fail closed with VPN error, got %+v", results[0])
	}
	if !results[1].IsError || !strings.Contains(results[1].Detail, "VPN-only work mode is active") {
		t.Fatalf("expected web_search to fail closed with VPN error, got %+v", results[1])
	}
	if results[2].IsError || localHits != 1 {
		t.Fatalf("expected loopback WebFetch to succeed (hits=%d), got %+v", localHits, results[2])
	}
}

func fmtJSONDelta(index int, rawJSON string) string {
	b, _ := json.Marshal(map[string]any{
		"type":  "content_block_delta",
		"index": index,
		"delta": map[string]any{
			"type":         "input_json_delta",
			"partial_json": rawJSON,
		},
	})
	return "data: " + string(b)
}

func strPtr(v string) *string { return &v }
