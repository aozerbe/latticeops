package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/skill"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/internal/dbtest"
	"github.com/aozerbe/latticeops/locale"
	"github.com/aozerbe/latticeops/traffic"
)

// hasSkillTool reports whether the packed tool set contains the Skill meta-tool.
func hasSkillTool(tools []actool.CoreTool) bool {
	for _, t := range tools {
		if t.Name() == "Skill" {
			return true
		}
	}
	return false
}

func TestAssembleDirectMCPNotSuppressedBySkillGating(t *testing.T) {
	cases := []struct {
		directVisible bool
		skillGated    bool
		want          bool
	}{
		{directVisible: true, skillGated: false, want: true},
		{directVisible: true, skillGated: true, want: true},
		{directVisible: false, skillGated: true, want: false},
		{directVisible: false, skillGated: false, want: false},
	}
	for _, tc := range cases {
		if got := mcpGlobalVisible(tc.directVisible, tc.skillGated); got != tc.want {
			t.Fatalf("mcpGlobalVisible(%v, %v)=%v, want %v", tc.directVisible, tc.skillGated, got, tc.want)
		}
	}
}

// TestAssembleVisibleSkill verifies a filesystem skill made visible to an agent is
// packed into that agent's tool set (as the single Skill meta-tool) via the wired
// ToolAugment hook. Skills live on disk under skillDir; visibility is a per-agent
// (agent × skill_name) row keyed by the skill's directory name.
func TestAssembleVisibleSkill(t *testing.T) {
	dsn := dbtest.DSN(t)
	pg, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer pg.Close()

	// Filesystem skill fixture: <skillDir>/t-assemble/SKILL.md. The directory name
	// (t-assemble) is the visibility key matched against AgentSkillNames.
	skillDir := t.TempDir()
	const skillName = "t-assemble"
	if err := os.MkdirAll(filepath.Join(skillDir, skillName), 0o755); err != nil {
		t.Fatal(err)
	}
	md := "---\nname: t-assemble\ndescription: do the thing\n---\ndo the thing"
	if err := os.WriteFile(filepath.Join(skillDir, skillName, "SKILL.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}

	wireAgentAugment(pg, skillDir, nil, nil)
	t.Cleanup(func() { agent.ToolAugment = nil })

	ag, _ := pg.GetAgentByKey("planner")
	if ag == nil {
		t.Fatal("planner agent missing")
	}

	// Isolate this test from whatever skill visibility the planner already has in the
	// shared DB: clear it now, restore it on cleanup.
	orig, _ := pg.AgentSkillNames(ag.ID)
	if err := pg.SetAgentSkillVisibility(ag.ID, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.SetAgentSkillVisibility(ag.ID, orig) })

	// before: skill not visible → no Skill meta-tool
	extra, _, cleanup := agent.ToolAugment(context.Background(), "planner")
	cleanup()
	if hasSkillTool(extra) {
		t.Fatalf("expected no Skill meta-tool before the skill is made visible")
	}

	// make the skill visible to planner
	if err := pg.ToggleSkillVisibility(ag.ID, skillName, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.ToggleSkillVisibility(ag.ID, skillName, false) })

	// after: the Skill meta-tool is packed in
	extra, _, cleanup = agent.ToolAugment(context.Background(), "planner")
	defer cleanup()
	if !hasSkillTool(extra) {
		t.Fatalf("expected the Skill meta-tool after making the skill visible")
	}

	// AugmentTools appends extra to base without filtering base
	combined, _, c2 := agent.AugmentTools(context.Background(), "planner", nil)
	defer c2()
	if !hasSkillTool(combined) {
		t.Fatalf("AugmentTools should surface the Skill meta-tool")
	}
}

// TestToolkitInjections covers the preload selection: only pentest executors,
// only when the host toolkit applies, and only for a visible toolkit skill.
// The gated `mcps:` servers of an injected skill are promoted to global.
func TestToolkitInjections(t *testing.T) {
	reg := skill.NewRegistry(
		skill.Skill{
			Name:         "blackarch-toolkit",
			Instructions: "guidance uses ${SKILL_DIR}/ref",
			MCPs:         []string{"blackarch-intel"},
			Dir:          "/skills/blackarch-toolkit",
		},
		skill.Skill{Name: "api-recon", Instructions: "other", Dir: "/skills/api-recon"},
	)

	injected, promote := toolkitInjections(reg, "worker", true)
	if len(injected) != 1 || injected[0].Name != "blackarch-toolkit" {
		t.Fatalf("expected one blackarch-toolkit injection, got %+v", injected)
	}
	if !strings.Contains(injected[0].Body, "/skills/blackarch-toolkit/ref") {
		t.Fatalf("${SKILL_DIR} was not resolved: %q", injected[0].Body)
	}
	if !promote["blackarch-intel"] {
		t.Fatalf("blackarch-intel must be promoted for an injected skill")
	}
	for _, key := range []string{"pentest", "retester"} {
		if inj, _ := toolkitInjections(reg, key, true); len(inj) != 1 {
			t.Fatalf("%s must also be injected", key)
		}
	}
	// Non-executor agents get nothing even when the toolkit applies.
	for _, key := range []string{"planner", "mainagent", "auto"} {
		if inj, pro := toolkitInjections(reg, key, true); len(inj) != 0 || len(pro) != 0 {
			t.Fatalf("%s must not be injected", key)
		}
	}
	// Toolkit absent on the host → nothing.
	if inj, pro := toolkitInjections(reg, "worker", false); len(inj) != 0 || len(pro) != 0 {
		t.Fatal("non-toolkit host must not inject")
	}
	// Skill not visible (no registry) → nothing.
	if inj, _ := toolkitInjections(nil, "worker", true); len(inj) != 0 {
		t.Fatal("missing skill must not inject")
	}
	// Visible skills without the toolkit name are not injected.
	other := skill.NewRegistry(skill.Skill{Name: "api-recon", Dir: "/skills/api-recon"})
	if inj, _ := toolkitInjections(other, "worker", true); len(inj) != 0 {
		t.Fatal("non-toolkit skills must not be injected")
	}
}

// TestNewUnlockSkillUnlocksGatedMCPs proves the skill→unlock path: invoking a
// skill adds the deferred tool names of its `mcps:` servers to the session
// UnlockSet, while skills without mcps and unknown names unlock nothing.
func TestNewUnlockSkillUnlocksGatedMCPs(t *testing.T) {
	reg := skill.NewRegistry(
		skill.Skill{Name: "lan-recon", MCPs: []string{"blackarch-intel"}},
		skill.Skill{Name: "api-recon"},
	)
	serverTools := map[string][]string{
		"blackarch-intel": {"mcp__blackarch-intel__a", "mcp__blackarch-intel__b"},
	}
	unlock := actool.NewUnlockSet()
	newUnlockSkill(reg, serverTools, unlock)("lan-recon")
	if !unlock.Has("mcp__blackarch-intel__a") || !unlock.Has("mcp__blackarch-intel__b") {
		t.Fatalf("loading lan-recon must unlock blackarch-intel tools: %v", unlock.List())
	}
	unlock2 := actool.NewUnlockSet()
	fn := newUnlockSkill(reg, serverTools, unlock2)
	fn("api-recon")
	fn("does-not-exist")
	if len(unlock2.List()) != 0 {
		t.Fatalf("no mcps / unknown skill must unlock nothing, got %v", unlock2.List())
	}
	// nil registry → no-op, no panic.
	newUnlockSkill(nil, serverTools, unlock2)("lan-recon")
	if len(unlock2.List()) != 0 {
		t.Fatal("nil registry must unlock nothing")
	}
}

func TestSanitizedMCPServerNamesCollisionFree(t *testing.T) {
	servers := []*db.MCPServer{
		{ID: 1, Name: "my.srv", Enabled: true},
		{ID: 2, Name: "my_srv", Enabled: true},
		{ID: 3, Name: "   ", Enabled: true},
	}
	names := sanitizeMCPServerNames(servers)
	seen := make(map[string]bool)
	for _, m := range servers {
		got := names[m.ID]
		if got == "" {
			t.Fatalf("empty sanitized name for id=%d", m.ID)
		}
		if seen[got] {
			t.Fatalf("collision on sanitized name %q: %v", got, names)
		}
		seen[got] = true
	}
}

func TestCustomEditSafeRefreshToolDefaults(t *testing.T) {
	dsn := dbtest.DSN(t)
	database, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer database.Close()

	allSeeds := agent.BuiltinToolSeeds()
	var target agent.ToolSeed
	for _, s := range allSeeds {
		if s.Key == "graph_overview" {
			target = s
			break
		}
	}
	if target.Key == "" {
		t.Fatal("graph_overview missing from BuiltinToolSeeds")
	}

	if origRow, _ := database.GetTool(target.Key); origRow != nil {
		origAgents, _ := json.Marshal(origRow.Agents)
		t.Cleanup(func() {
			_ = database.UpdateTool(origRow.Key, origRow.Description, origRow.Schema, origAgents, origRow.Enabled)
		})
	}
	if err := database.SeedTool(target.Key, "old desc", json.RawMessage(`{"type":"object"}`), json.RawMessage(`["mainagent"]`)); err != nil {
		t.Fatalf("SeedTool: %v", err)
	}
	// Put custom description + stock schema on graph_overview.
	if err := database.UpdateTool(target.Key, "operator customized description", json.RawMessage(`{"type":"object"}`), json.RawMessage(`["mainagent"]`), true); err != nil {
		t.Fatalf("UpdateTool: %v", err)
	}

	if err := database.RefreshToolDefaults(target.Key, target.Desc, mustMarshalJSON(t, target.Schema)); err != nil {
		t.Fatalf("RefreshToolDefaults: %v", err)
	}

	row, err := database.GetTool(target.Key)
	if err != nil || row == nil {
		t.Fatalf("GetTool: err=%v row=%v", err, row)
	}
	if row.Description != "operator customized description" {
		t.Fatalf("custom operator description was overwritten: %q", row.Description)
	}
	if string(row.Schema) == `{}` || len(row.Schema) == 0 {
		t.Fatalf("empty/prior schema should have been refreshed, got %s", row.Schema)
	}

	// Empty / prior-stock description SHOULD be updated when not custom-edited.
	if err := database.UpdateTool(target.Key, "", json.RawMessage(`{"type":"object"}`), json.RawMessage(`["mainagent"]`), true); err != nil {
		t.Fatalf("UpdateTool empty: %v", err)
	}
	if err := database.RefreshToolDefaults(target.Key, target.Desc, mustMarshalJSON(t, target.Schema)); err != nil {
		t.Fatalf("RefreshToolDefaults empty: %v", err)
	}
	row, err = database.GetTool(target.Key)
	if err != nil || row.Description != target.Desc {
		t.Fatalf("empty description should be refreshed to stock default, got %q (%v)", row.Description, err)
	}
}

func TestMCPPoolDiagnosticsAndUpdateMCPPartial(t *testing.T) {
	srv := newMCPDiagTestServer(t)
	defer srv.Close()

	s := newMgmtFixture(t)
	defer s.CloseMCPPool()

	// Create HTTP MCP server via toolCreateMCP.
	createRes, err := s.toolCreateMCP(locale.En).Call(context.Background(), mustMarshalJSON(t, map[string]any{
		"name":      "diag_http",
		"transport": "http",
		"url":       srv.URL,
	}), nil)
	if err != nil || createRes.IsError {
		t.Fatalf("toolCreateMCP: err=%v res=%+v", err, createRes)
	}
	var created struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal([]byte(createRes.Flatten()), &created); err != nil || created.ID == 0 {
		t.Fatalf("unexpected create_mcp response: %s (%v)", createRes.Flatten(), err)
	}

	// Partial update changing only env must preserve url and transport.
	if upRes, err := s.toolUpdateMCP(locale.En).Call(context.Background(), mustMarshalJSON(t, map[string]any{
		"id":  created.ID,
		"env": map[string]string{"X_TEST": "1"},
	}), nil); err != nil || upRes.IsError {
		t.Fatalf("toolUpdateMCP partial: err=%v res=%+v", err, upRes)
	}
	all, err := s.m.pg.ListMCP()
	if err != nil {
		t.Fatalf("ListMCP: %v", err)
	}
	var got *db.MCPServer
	for _, m := range all {
		if m.ID == created.ID {
			got = m
			break
		}
	}
	if got == nil {
		t.Fatalf("created MCP server %d not found in ListMCP", created.ID)
	}
	if got.URL != srv.URL || got.Transport != "http" {
		t.Fatalf("partial update clobbered url/transport: %+v", got)
	}

	// Stateless HTTP pool reuses the same cached entry across tasks and supports Invalidate + CloseAll.
	p := s.mcpPool()
	scopeA := mcpScopeKey(got, "worker", agent.RunInfo{TaskID: 1})
	scopeB := mcpScopeKey(got, "worker", agent.RunInfo{TaskID: 2})
	if scopeA != "global" || scopeB != "global" {
		t.Fatalf("expected global scope for http transport, got %q / %q", scopeA, scopeB)
	}
	_, toolsA, err := p.acquire(context.Background(), got, scopeA)
	if err != nil || len(toolsA) == 0 {
		t.Fatalf("acquire(scopeA): %v %+v", err, toolsA)
	}
	_, toolsB, err := p.acquire(context.Background(), got, scopeB)
	if err != nil || len(toolsB) == 0 {
		t.Fatalf("acquire(scopeB): %v %+v", err, toolsB)
	}
	p.mu.Lock()
	pooledCount := len(p.entries)
	p.mu.Unlock()
	if pooledCount != 1 {
		t.Fatalf("expected 1 pooled stateless HTTP client reused across tasks, got %d", pooledCount)
	}

	// Diagnostic info must be populated.
	diag, ok := p.GetDiag(created.ID)
	if !ok || diag.LastCheckedAt == nil || diag.Healthy == nil || !*diag.Healthy {
		t.Fatalf("expected healthy recorded diagnostic, got ok=%v diag=%+v", ok, diag)
	}

	p.Invalidate(created.ID)
	p.mu.Lock()
	afterInv := len(p.entries)
	p.mu.Unlock()
	if afterInv != 0 {
		t.Fatalf("Invalidate did not drop pooled client: %d", afterInv)
	}
	p.CloseAll()
}

func TestOrchestrationAndMasterToolTutorialsAndRefresh(t *testing.T) {
	s := newMgmtFixture(t)
	defer s.CloseMCPPool()

	var tools []actool.CoreTool
	tools = append(tools, s.orchestrationTools(locale.En)...)
	tools = append(tools, s.platformTools(locale.En)...)
	tools = append(tools, s.hostDiscoveryTools(locale.En)...)
	tools = append(tools, s.findingRetestTools(locale.En)...)
	tools = append(tools, traffic.SeedToolMetas()...)
	tools = append(tools, s.masterTools(t.Context())...)

	byName := make(map[string]actool.CoreTool, len(tools))
	for _, tl := range tools {
		byName[tl.Name()] = tl
		if tl.Name() == "bind_finding_traffic" {
			continue
		}
		desc := tl.Description()
		idx := strings.Index(desc, "Usage:")
		if idx < 0 {
			t.Errorf("tool %q missing Usage: block", tl.Name())
			continue
		}
		usageLines := strings.Split(strings.TrimSpace(desc[idx:]), "\n")
		if len(usageLines) > 4 {
			t.Errorf("tool %q Usage: block has %d lines (max 4): %q", tl.Name(), len(usageLines), desc[idx:])
		}
	}

	assertEnum := func(toolName, prop string, want ...string) {
		t.Helper()
		tl := byName[toolName]
		if tl == nil {
			t.Fatalf("missing tool %s", toolName)
		}
		props, _ := tl.InputSchema()["properties"].(map[string]any)
		p, _ := props[prop].(map[string]any)
		rawEnum := p["enum"]
		if rawEnum == nil {
			t.Fatalf("%s.%s missing enum", toolName, prop)
		}
		b, _ := json.Marshal(rawEnum)
		for _, w := range want {
			if !strings.Contains(string(b), `"`+w+`"`) {
				t.Fatalf("%s.%s enum %s missing %q", toolName, prop, string(b), w)
			}
		}
	}
	assertEnum("manage_chat_queue", "action", "list", "enqueue", "reorder", "cancel", "flush", "pause", "resume")
	assertEnum("manage_chat_queue", "mode", "queue", "send", "steer")
	assertEnum("manage_agent", "action", "list", "get", "update_config", "update_prompt", "reset_prompt", "update_visibility", "update_triggers")
	assertEnum("manage_agent", "trigger_run_mode", "serial", "parallel")
	assertEnum("manage_agent", "trigger_merge_mode", "by_task", "all", "none")
	assertEnum("manage_settings", "action", "get", "update", "list_profiles", "activate_profile", "pool_status", "pool_reset", "list_intercept_rules", "toggle_intercept_rule")

	// Verify refreshBuiltinToolSchemas updates untouched stock rows while preserving custom edits.
	origTraffic, _ := s.m.pg.GetTool("traffic_search")
	origListTasks, _ := s.m.pg.GetTool("list_tasks")
	origFlagVal, _, _ := s.m.pg.GetSetting("tool_schema_refresh_v8_tutorials_and_fixes")
	t.Cleanup(func() {
		if origTraffic != nil {
			b, _ := json.Marshal(origTraffic.Agents)
			_ = s.m.pg.UpdateTool(origTraffic.Key, origTraffic.Description, origTraffic.Schema, b, origTraffic.Enabled)
		}
		if origListTasks != nil {
			b, _ := json.Marshal(origListTasks.Agents)
			_ = s.m.pg.UpdateTool(origListTasks.Key, origListTasks.Description, origListTasks.Schema, b, origListTasks.Enabled)
		}
		if origFlagVal != "" {
			_ = s.m.pg.SetSetting("tool_schema_refresh_v8_tutorials_and_fixes", origFlagVal)
		} else {
			_, _ = s.m.pg.Exec(`DELETE FROM settings WHERE key = 'tool_schema_refresh_v8_tutorials_and_fixes'`)
		}
	})

	_, _ = s.m.pg.Exec(`DELETE FROM settings WHERE key = 'tool_schema_refresh_v8_tutorials_and_fixes'`)
	const legacyTrafficDesc = "Query recorded proxy traffic for targets (host required; optionally filter by URL substring or body keyword)."
	if err := s.m.pg.UpdateTool("traffic_search", legacyTrafficDesc, json.RawMessage(`{"type":"object"}`), json.RawMessage(`["worker"]`), true); err != nil {
		t.Fatalf("UpdateTool traffic_search: %v", err)
	}
	if err := s.m.pg.UpdateTool("list_tasks", "operator custom list_tasks", json.RawMessage(`{"type":"object","custom":true}`), json.RawMessage(`["auto"]`), true); err != nil {
		t.Fatalf("UpdateTool list_tasks: %v", err)
	}

	s.refreshBuiltinToolSchemas()

	flagVal, _, _ := s.m.pg.GetSetting("tool_schema_refresh_v8_tutorials_and_fixes")
	if flagVal != "true" {
		t.Fatalf("expected v8 migration flag set to true, got %q", flagVal)
	}
	tsRow, err := s.m.pg.GetTool("traffic_search")
	if err != nil || tsRow == nil || !strings.Contains(tsRow.Description, "Usage:") {
		t.Fatalf("expected untouched stock traffic_search to receive Usage tutorial, got row=%+v err=%v", tsRow, err)
	}
	ltRow, err := s.m.pg.GetTool("list_tasks")
	if err != nil || ltRow == nil || ltRow.Description != "operator custom list_tasks" || !strings.Contains(string(ltRow.Schema), `"custom"`) {
		t.Fatalf("custom list_tasks edit was clobbered by refreshBuiltinToolSchemas: row=%+v err=%v", ltRow, err)
	}
}

func TestMCPPoolTaskAndIntentIsolation(t *testing.T) {
	stdioSrv := &db.MCPServer{ID: 7, Name: "blackarch", Transport: "stdio"}
	if k := mcpScopeKey(stdioSrv, "worker", agent.RunInfo{TaskID: 1, IntentID: 9}); k != "task:1:intent:9" {
		t.Fatalf("expected intent scope key, got %q", k)
	}
	if k := mcpScopeKey(stdioSrv, "planner", agent.RunInfo{TaskID: 1}); k != "task:1:agent:planner" {
		t.Fatalf("expected task+agent scope key, got %q", k)
	}
	if k := mcpScopeKey(stdioSrv, "chat", agent.RunInfo{SessionID: "sess-1"}); k != "session:sess-1" {
		t.Fatalf("expected session scope key, got %q", k)
	}
	if k := mcpScopeKey(stdioSrv, "worker", agent.RunInfo{}); k != "" {
		t.Fatalf("expected empty fallback scope key for ephemeral run, got %q", k)
	}
}

func mustMarshalJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newMCPDiagTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`))
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"ping","description":"pong"}]}}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
}
