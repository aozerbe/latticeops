package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/internal/dbtest"
	"github.com/gorilla/websocket"
)

// TestMasterCatalogMatchesServerRoutes ensures every /api/* route registered in
// server/server.go, server/master_agent.go, server/side_questions.go, and
// server/finding_traffic.go is documented in MasterAPICatalog (no catalog drift).
func TestMasterCatalogMatchesServerRoutes(t *testing.T) {
	type routeKey struct {
		method string
		path   string
	}
	registered := map[routeKey]bool{}

	fset := token.NewFileSet()
	parseMuxCalls := func(filename string, prefixReplace map[string]string) {
		f, err := parser.ParseFile(fset, filename, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", filename, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "HandleFunc" {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			pat, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			for k, v := range prefixReplace {
				pat = strings.ReplaceAll(pat, k, v)
			}
			if !strings.Contains(pat, "/api/") {
				return true
			}
			method := "ANY"
			path := pat
			if m, p, found := strings.Cut(pat, " "); found {
				method = strings.ToUpper(strings.TrimSpace(m))
				path = strings.TrimSpace(p)
			}
			registered[routeKey{method: method, path: path}] = true
			return true
		})
	}

	parseMuxCalls("server.go", nil)
	parseMuxCalls("master_agent.go", nil)

	// Side-question routes registered dynamically in registerSideRoutes.
	for _, base := range []string{"/api/conversations/{id}", "/api/tasks/{id}/chat", "/api/tasks/{id}/intents/{iid}"} {
		for _, m := range []string{"GET", "POST", "DELETE"} {
			registered[routeKey{method: m, path: base + "/side-questions"}] = true
		}
	}
	registered[routeKey{method: "GET", path: "/api/side-questions/{requestID}/events"}] = true
	registered[routeKey{method: "POST", path: "/api/side-questions/{requestID}/cancel"}] = true

	// Finding-traffic routes registered via base variable in registerFindingTraffic.
	ftBase := "/api/exploration/findings/{id}/traffic"
	registered[routeKey{method: "GET", path: ftBase}] = true
	registered[routeKey{method: "POST", path: ftBase}] = true
	registered[routeKey{method: "PATCH", path: ftBase + "/{binding_id}"}] = true
	registered[routeKey{method: "DELETE", path: ftBase + "/{binding_id}"}] = true
	registered[routeKey{method: "PUT", path: ftBase + "/order"}] = true
	registered[routeKey{method: "GET", path: ftBase + "/{binding_id}"}] = true
	registered[routeKey{method: "GET", path: ftBase + "/{binding_id}/body"}] = true

	catalogMap := map[routeKey]bool{}
	for _, spec := range MasterAPICatalog {
		k := routeKey{method: strings.ToUpper(spec.Method), path: spec.Path}
		if catalogMap[k] {
			t.Fatalf("duplicate catalog entry: %s %s", k.method, k.path)
		}
		catalogMap[k] = true
	}

	for k := range registered {
		if !catalogMap[k] {
			t.Errorf("registered server route missing from MasterAPICatalog: %s %s", k.method, k.path)
		}
	}
	for k := range catalogMap {
		if !registered[k] {
			t.Errorf("MasterAPICatalog contains unregistered route: %s %s", k.method, k.path)
		}
	}
}

func TestValidateReadOnlySQL(t *testing.T) {
	allowed := []string{
		"SELECT id, name FROM tasks ORDER BY id DESC LIMIT 10;",
		"WITH recent AS (SELECT id FROM tasks) SELECT * FROM recent",
		"EXPLAIN SELECT id FROM agents",
		"SELECT 'DELETE FROM tasks' AS literal_text",
		"-- leading comment\nSELECT count(*) FROM findings /* inline */",
	}
	for _, q := range allowed {
		if _, err := validateReadOnlySQL(q); err != nil {
			t.Fatalf("expected valid readonly SQL %q, got error: %v", q, err)
		}
	}

	rejected := []string{
		"",
		"INSERT INTO tasks(description, goal) VALUES ('a','b')",
		"UPDATE tasks SET status='done'",
		"DELETE FROM tasks",
		"DROP TABLE tasks",
		"SELECT 1; DELETE FROM tasks",
		"WITH d AS (DELETE FROM tasks RETURNING id) SELECT * FROM d",
		"WITH u AS (UPDATE agents SET max_turns=99 RETURNING id) SELECT * FROM u",
		"EXPLAIN ANALYZE DELETE FROM tasks",
		"EXPLAIN ANALYZE SELECT 1",
		"SELECT pg_terminate_backend(123)",
		"SELECT pg_reload_conf()",
		"SELECT lo_export(1, '/tmp/x')",
		"SELECT * INTO temp_leak FROM tasks",
		"COPY tasks TO '/tmp/out.csv'",
	}
	for _, q := range rejected {
		if _, err := validateReadOnlySQL(q); err == nil {
			t.Fatalf("expected readonly SQL validator to reject %q", q)
		}
	}
}

type mockMasterProvider struct {
	mu     sync.Mutex
	calls  int
	stream func(ctx context.Context, call int, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error]
}

func (m *mockMasterProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	m.mu.Lock()
	m.calls++
	call := m.calls
	m.mu.Unlock()
	return m.stream(ctx, call, req)
}

func (m *mockMasterProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	var text strings.Builder
	var blocks []llm.ContentBlock
	var usage llm.Usage
	for ev, err := range m.Stream(ctx, req) {
		if err != nil {
			return llm.Message{}, "", llm.Usage{}, err
		}
		if ev.Type == llm.SETextDelta {
			text.WriteString(ev.Text)
		}
		if ev.Usage.InputTokens > 0 || ev.Usage.OutputTokens > 0 {
			usage = ev.Usage
		}
	}
	if text.Len() > 0 {
		blocks = append(blocks, llm.TextBlock(text.String()))
	}
	return llm.Message{Role: llm.RoleAssistant, Content: blocks}, "end_turn", usage, nil
}

func newMasterTestServer(t *testing.T) (*Server, func()) {
	t.Helper()
	dbtest.DSN(t)
	td := t.TempDir()
	m, err := NewManager(td, "")
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := New(ctx, m, td, td, td)
	cleanup := func() {
		cancel()
		s.backgroundWG.Wait()
		m.Close()
	}
	t.Cleanup(cleanup)
	return s, cleanup
}

func TestMasterQueryDBReadOnlyAndSchemaTools(t *testing.T) {
	s, _ := newMasterTestServer(t)

	// Seed a sensitive setting and an LLM profile secret to verify redaction.
	if err := s.m.pg.SetSetting("auth.password_hash", "$2a$10$supersecrethashvalue"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.Exec(`DELETE FROM llm_profiles WHERE name = 'master-secret-test'`); err != nil {
		t.Fatal(err)
	}
	profID, err := s.m.pg.SaveProfile(&db.LLMProfile{
		Name:    "master-secret-test",
		Format:  "openai",
		Model:   "gpt-test",
		BaseURL: "http://127.0.0.1:4098/v1",
		APIKey:  "sk-super-secret-master-key-12345",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`DELETE FROM llm_profiles WHERE id = $1`, profID)
		_, _ = s.m.pg.Exec(`DELETE FROM settings WHERE key = 'auth.password_hash'`)
	})

	schemaTool := s.toolMasterDBSchemaOverview()
	res, err := schemaTool.Call(t.Context(), json.RawMessage(`{"table":"conversations"}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("db_schema_overview failed: err=%v res=%+v", err, res)
	}
	if !strings.Contains(res.Content[0].Text, `"context_task_id"`) || !strings.Contains(res.Content[0].Text, `"run_status"`) {
		t.Fatalf("db_schema_overview missing new conversations columns: %s", res.Content[0].Text)
	}

	queryTool := s.toolMasterQueryDBReadonly()

	// 1. Writable CTE rejection
	cteRes, err := queryTool.Call(t.Context(), json.RawMessage(`{"sql":"WITH d AS (DELETE FROM conversations RETURNING id) SELECT * FROM d"}`), nil)
	if err != nil || !cteRes.IsError {
		t.Fatalf("expected writable CTE rejection, got err=%v res=%+v", err, cteRes)
	}

	// 2. Secret row redaction in settings
	setRes, err := queryTool.Call(t.Context(), json.RawMessage(`{"sql":"SELECT key, value FROM settings WHERE key = 'auth.password_hash'"}`), nil)
	if err != nil || setRes.IsError {
		t.Fatalf("settings query failed: err=%v res=%+v", err, setRes)
	}
	out := setRes.Content[0].Text
	if strings.Contains(out, "supersecrethashvalue") || !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("settings secret was not redacted: %s", out)
	}

	// 3. Secret column redaction in llm_profiles
	profRes, err := queryTool.Call(t.Context(), json.RawMessage(`{"sql":"SELECT id, name, api_key FROM llm_profiles WHERE name = 'master-secret-test'"}`), nil)
	if err != nil || profRes.IsError {
		t.Fatalf("llm_profiles query failed: err=%v res=%+v", err, profRes)
	}
	pOut := profRes.Content[0].Text
	if strings.Contains(pOut, "sk-super-secret-master-key-12345") || !strings.Contains(pOut, "[REDACTED]") {
		t.Fatalf("llm_profiles api_key was not redacted: %s", pOut)
	}

	// 4. Built-in master agent row exists
	agRes, err := queryTool.Call(t.Context(), json.RawMessage(`{"sql":"SELECT key, interactive_shell FROM agents WHERE key = 'master'"}`), nil)
	if err != nil || agRes.IsError {
		t.Fatalf("agents query failed: err=%v res=%+v", err, agRes)
	}
	if !strings.Contains(agRes.Content[0].Text, `"master"`) {
		t.Fatalf("master agent not seeded: %s", agRes.Content[0].Text)
	}
}

func TestMasterInspectLogsRedactionAndGracefulJournal(t *testing.T) {
	s, _ := newMasterTestServer(t)
	logSink.add(LogLine{
		TS:    time.Now().Format(time.RFC3339),
		Level: "info",
		Tag:   "master-test",
		Text:  `auth check Authorization: Bearer topsecretjwt123456789 password=mysecretpw payload={"api_key":"sk-json-secret-987","bot_token":"123:JSON_BOT_SECRET","access_token":"acc-secret-xyz"}`,
	})

	tool := s.toolMasterInspectLogs()
	res, err := tool.Call(t.Context(), json.RawMessage(`{"source":"memory","query":"master-test","limit":10}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("inspect_logs memory failed: err=%v res=%+v", err, res)
	}
	txt := res.Content[0].Text
	for _, secret := range []string{"topsecretjwt123456789", "mysecretpw", "sk-json-secret-987", "JSON_BOT_SECRET", "acc-secret-xyz"} {
		if strings.Contains(txt, secret) {
			t.Fatalf("inspect_logs leaked sensitive value %q: %s", secret, txt)
		}
	}
	if !strings.Contains(txt, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in inspect_logs output: %s", txt)
	}

	// Journal fallback must degrade gracefully without failing tool execution.
	jRes, err := tool.Call(t.Context(), json.RawMessage(`{"source":"journal","unit":"latticeops-nonexistent-test-unit","limit":5}`), nil)
	if err != nil || jRes.IsError {
		t.Fatalf("inspect_logs journal fallback should degrade cleanly, got err=%v res=%+v", err, jRes)
	}

	// Key files and symlink escapes outside allowed roots must be forbidden.
	_ = os.WriteFile(filepath.Join(s.m.dir, "jwt.key"), []byte("secret"), 0o600)
	fRes, err := tool.Call(t.Context(), json.RawMessage(`{"source":"file","file_path":"jwt.key"}`), nil)
	if err != nil || !fRes.IsError {
		t.Fatalf("expected jwt.key read to be forbidden, got err=%v res=%+v", err, fRes)
	}
	if err := os.Symlink("/etc/hosts", filepath.Join(s.m.dir, "escape.log")); err == nil {
		symRes, err := tool.Call(t.Context(), json.RawMessage(`{"source":"file","file_path":"escape.log"}`), nil)
		if err != nil || !symRes.IsError {
			t.Fatalf("expected symlink escape read to be forbidden, got err=%v res=%+v", err, symRes)
		}
	}
	if err := os.Symlink(filepath.Join(s.m.dir, "jwt.key"), filepath.Join(s.m.dir, "alias.log")); err == nil {
		symKeyRes, err := tool.Call(t.Context(), json.RawMessage(`{"source":"file","file_path":"alias.log"}`), nil)
		if err != nil || !symKeyRes.IsError {
			t.Fatalf("expected symlink to jwt.key to be forbidden, got err=%v res=%+v", err, symKeyRes)
		}
	}
}

func TestMasterChatIsolationAndRecoverMasterRuns(t *testing.T) {
	s, _ := newMasterTestServer(t)

	// Create one chat conversation and one master session.
	chatConv, err := s.m.pg.CreateConversation("auto", "Regular Chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	masterConv, err := s.m.pg.CreateMasterConversation("Master Ops", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`DELETE FROM conversations WHERE id IN ($1, $2)`, chatConv.ID, masterConv.ID)
	})

	tok, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	doReq := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// /api/conversations must NOT list masterConv.
	chatListRec := doReq(http.MethodGet, "/api/conversations")
	if chatListRec.Code != 200 {
		t.Fatalf("GET /api/conversations = %d %s", chatListRec.Code, chatListRec.Body.String())
	}
	if strings.Contains(chatListRec.Body.String(), `"Master Ops"`) {
		t.Fatalf("/api/conversations leaked master session: %s", chatListRec.Body.String())
	}
	if !strings.Contains(chatListRec.Body.String(), `"Regular Chat"`) {
		t.Fatalf("/api/conversations missing regular chat: %s", chatListRec.Body.String())
	}

	// /api/conversations/{masterID}/messages must return 404.
	crossRec := doReq(http.MethodGet, fmt.Sprintf("/api/conversations/%d/messages", masterConv.ID))
	if crossRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 accessing master session via /api/conversations, got %d", crossRec.Code)
	}

	// /api/master/sessions must list masterConv and NOT chatConv.
	masterListRec := doReq(http.MethodGet, "/api/master/sessions")
	if masterListRec.Code != 200 {
		t.Fatalf("GET /api/master/sessions = %d %s", masterListRec.Code, masterListRec.Body.String())
	}
	if strings.Contains(masterListRec.Body.String(), `"Regular Chat"`) {
		t.Fatalf("/api/master/sessions leaked regular chat: %s", masterListRec.Body.String())
	}
	if !strings.Contains(masterListRec.Body.String(), `"Master Ops"`) {
		t.Fatalf("/api/master/sessions missing master session: %s", masterListRec.Body.String())
	}

	// ConversationTokenSummaries still aggregates master session token usage.
	inTok, outTok := 120, 45
	if _, err := s.m.pg.AppendConvActivity(masterConv.ID, db.Activity{
		Worker:       "master",
		Kind:         "result",
		Summary:      "done",
		InputTokens:  &inTok,
		OutputTokens: &outTok,
	}); err != nil {
		t.Fatal(err)
	}
	summaries, err := s.m.pg.ConversationTokenSummaries()
	if err != nil {
		t.Fatal(err)
	}
	foundMasterTok := false
	for _, sm := range summaries {
		if sm.InputTokens == 120 && sm.OutputTokens == 45 {
			foundMasterTok = true
		}
	}
	if !foundMasterTok {
		t.Fatalf("ConversationTokenSummaries missed master session tokens: %+v", summaries)
	}

	// Simulate interrupted run and verify startup recovery.
	if err := s.m.pg.SetMasterRunState(masterConv.ID, "mrun-crashed", "streaming"); err != nil {
		t.Fatal(err)
	}
	if err := s.recoverMasterRuns(); err != nil {
		t.Fatal(err)
	}
	recovered, err := s.m.pg.GetMasterConversation(masterConv.ID)
	if err != nil || recovered == nil {
		t.Fatalf("GetMasterConversation after recovery: %v", err)
	}
	if recovered.RunStatus != "interrupted" || recovered.ActiveRunID != "" {
		t.Fatalf("expected interrupted state after recovery, got status=%q runID=%q", recovered.RunStatus, recovered.ActiveRunID)
	}
	acts, err := s.m.pg.ConvActivityFullList(masterConv.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	hasSystemMsg := false
	for _, a := range acts {
		if a.Worker == "system" && strings.Contains(a.Summary, "interrupted") {
			hasSystemMsg = true
		}
	}
	if !hasSystemMsg {
		t.Fatalf("expected system interruption activity after RecoverMasterRuns, got %+v", acts)
	}
}

func TestMasterAPIToolAndStreamTail(t *testing.T) {
	s, _ := newMasterTestServer(t)

	apiTool := s.toolMasterAPICall()

	// Reject external URLs & non-/api/ paths.
	for _, badPath := range []string{"https://evil.example/api/tasks", "//evil.example/api/tasks", "/etc/passwd"} {
		payload, _ := json.Marshal(map[string]any{"method": "GET", "path": badPath})
		res, err := apiTool.Call(t.Context(), payload, nil)
		if err != nil || !res.IsError {
			t.Fatalf("expected latticeops_api to reject %q, got err=%v res=%+v", badPath, err, res)
		}
	}

	// Create and pause a task via latticeops_api.
	createRes, err := apiTool.Call(t.Context(), json.RawMessage(`{
		"method":"POST",
		"path":"/api/tasks",
		"body":{"name":"master-api-test","description":"http://127.0.0.1:8080","goal":"Verify API control"}
	}`), nil)
	if err != nil || createRes.IsError {
		t.Fatalf("latticeops_api POST /api/tasks failed: err=%v res=%+v", err, createRes)
	}
	var createWrap struct {
		Status int `json:"status"`
		Body   struct {
			ID string `json:"id"`
		} `json:"body"`
	}
	if err := json.Unmarshal([]byte(createRes.Content[0].Text), &createWrap); err != nil {
		t.Fatalf("decode create response: %v (%s)", err, createRes.Content[0].Text)
	}
	if (createWrap.Status != 200 && createWrap.Status != 201) || createWrap.Body.ID == "" {
		t.Fatalf("unexpected create result: %+v", createWrap)
	}
	taskID := createWrap.Body.ID
	t.Cleanup(func() {
		_, _, _, _, _ = s.dispatchInternalAPI(context.Background(), http.MethodDelete, "/api/tasks/"+taskID, nil, nil, DeleteTaskOptions{})
	})

	pausePayload, _ := json.Marshal(map[string]any{
		"method": "POST",
		"path":   "/api/tasks/" + taskID + "/control",
		"body":   map[string]string{"action": "pause"},
	})
	pauseRes, err := apiTool.Call(t.Context(), pausePayload, nil)
	if err != nil || pauseRes.IsError {
		t.Fatalf("latticeops_api pause failed: err=%v res=%+v", err, pauseRes)
	}
	if !strings.Contains(pauseRes.Content[0].Text, `"paused":true`) {
		t.Fatalf("expected paused:true in pause response: %s", pauseRes.Content[0].Text)
	}

	// Stream tail against /api/logs/stream
	logSink.add(LogLine{TS: time.Now().Format(time.RFC3339), Level: "info", Tag: "tail-test", Text: "stream tail probe line"})
	tailTool := s.toolMasterStreamTail()
	tailRes, err := tailTool.Call(t.Context(), json.RawMessage(`{"path":"/api/logs/stream","duration_ms":300,"max_events":5}`), nil)
	if err != nil || tailRes.IsError {
		t.Fatalf("latticeops_stream_tail failed: err=%v res=%+v", err, tailRes)
	}
	if !strings.Contains(tailRes.Content[0].Text, `"events"`) {
		t.Fatalf("unexpected stream tail output: %s", tailRes.Content[0].Text)
	}
}

func TestMasterAgentEndpointsSSEAndWebSocket(t *testing.T) {
	s, _ := newMasterTestServer(t)

	// Create a dedicated profile for master so global s.llmOn stays false and leftover
	// tasks in the shared test DB do not invoke our mock provider.
	_, _ = s.m.pg.Exec(`DELETE FROM llm_profiles WHERE name = 'master-e2e-mock'`)
	profID, err := s.m.pg.SaveProfile(&db.LLMProfile{
		Name:      "master-e2e-mock",
		Format:    "openai",
		Model:     "mock-master-v1",
		BaseURL:   "http://127.0.0.1:4098/v1",
		APIKey:    "sk-mock-master",
		Streaming: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.SetAgentLLMProfile("master", &profID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = s.m.pg.SetAgentLLMProfile("master", nil)
		_, _ = s.m.pg.Exec(`DELETE FROM llm_profiles WHERE id = $1`, profID)
	})

	mockProv := &mockMasterProvider{
		stream: func(ctx context.Context, call int, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
			return func(yield func(llm.StreamEvent, error) bool) {
				if call%2 == 1 {
					// Turn 1: call latticeops_api_catalog tool
					if !yield(llm.StreamEvent{Type: llm.SEToolUseStart, ToolID: fmt.Sprintf("tu-%d", call), ToolName: "latticeops_api_catalog"}, nil) {
						return
					}
					if !yield(llm.StreamEvent{Type: llm.SEToolInputJSON, Text: `{"category":"master"}`}, nil) {
						return
					}
					yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: "tool_use", Usage: llm.Usage{InputTokens: 10, OutputTokens: 5}}, nil)
					yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
					return
				}
				// Turn 2: stream final text
				if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "Master control "}, nil) {
					return
				}
				if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "verified."}, nil) {
					return
				}
				yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: "end_turn", Usage: llm.Usage{InputTokens: 20, OutputTokens: 10}}, nil)
				yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
			}
		},
	}
	mockCfg := agent.Config{Format: llm.FormatOpenAI, Model: "mock-master-v1", Stream: true}
	s.provCacheMu.Lock()
	s.provByProfile[profID] = &provEntry{prov: mockProv, cfg: mockCfg}
	s.provCacheMu.Unlock()

	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	tok, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Capabilities check
	capReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/master/capabilities", nil)
	capReq.Header.Set("Authorization", "Bearer "+tok)
	capResp, err := http.DefaultClient.Do(capReq)
	if err != nil || capResp.StatusCode != 200 {
		t.Fatalf("GET /api/master/capabilities failed: err=%v resp=%+v", err, capResp)
	}
	var caps struct {
		Agent              map[string]any    `json:"agent"`
		LLMProfileID       *int64            `json:"llm_profile_id"`
		LLMProfileName     string            `json:"llm_profile_name"`
		Model              string            `json:"model"`
		EffectiveLLM       *EffectiveLLMDTO  `json:"effective_llm"`
		Tools              []string          `json:"tools"`
		Catalog            []APIEndpointSpec `json:"catalog"`
	}
	if err := json.NewDecoder(capResp.Body).Decode(&caps); err != nil {
		t.Fatal(err)
	}
	capResp.Body.Close()
	if caps.Agent["key"] != "master" || len(caps.Tools) < 10 || len(caps.Catalog) < 100 {
		t.Fatalf("unexpected capabilities payload: agent=%+v tools=%d catalog=%d", caps.Agent, len(caps.Tools), len(caps.Catalog))
	}
	if caps.EffectiveLLM == nil || caps.EffectiveLLM.EffectiveModel != "mock-master-v1" || caps.Model != "mock-master-v1" {
		t.Fatalf("unexpected effective_llm in capabilities: effective=%+v model=%q", caps.EffectiveLLM, caps.Model)
	}

	// 2. Create Master session (201)
	createReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/master/sessions", strings.NewReader(`{"title":"Live E2E Master"}`))
	createReq.Header.Set("Authorization", "Bearer "+tok)
	createReq.Header.Set("Content-Type", "application/json")
	createResp, err := http.DefaultClient.Do(createReq)
	if err != nil || createResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/master/sessions failed: err=%v resp=%+v", err, createResp)
	}
	var created db.MasterSession
	if err := json.NewDecoder(createResp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	createResp.Body.Close()

	// 3. Connect SSE with ?token= BEFORE sending message, assert events stream
	sseCtx, sseCancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, fmt.Sprintf("%s/api/master/sessions/%d/events?token=%s", srv.URL, created.ID, tok), nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil || sseResp.StatusCode != 200 {
		t.Fatalf("SSE connect failed: err=%v resp=%+v", err, sseResp)
	}
	defer sseResp.Body.Close()

	sendReq, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/master/sessions/%d/messages", srv.URL, created.ID), strings.NewReader(`{"content":"Inspect master catalog","async":true}`))
	sendReq.Header.Set("Authorization", "Bearer "+tok)
	sendReq.Header.Set("Content-Type", "application/json")
	sendResp, err := http.DefaultClient.Do(sendReq)
	if err != nil || (sendResp.StatusCode != 200 && sendResp.StatusCode != 202) {
		t.Fatalf("POST messages failed: err=%v resp=%+v", err, sendResp)
	}
	sendResp.Body.Close()

	seenTypes := map[string]bool{}
	var firstEventID string
	sc := bufio.NewScanner(sseResp.Body)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "id: ") && firstEventID == "" {
			firstEventID = strings.TrimSpace(strings.TrimPrefix(line, "id: "))
		}
		if strings.HasPrefix(line, "event: ") {
			evType := strings.TrimSpace(strings.TrimPrefix(line, "event: "))
			seenTypes[evType] = true
			if evType == "assistant_done" {
				break
			}
		}
	}
	for _, reqEvt := range []string{"session_state", "tool_start", "tool_result", "assistant_delta", "assistant_done"} {
		if !seenTypes[reqEvt] {
			t.Fatalf("SSE stream missed event %q; saw %+v", reqEvt, seenTypes)
		}
	}

	// 4. Verify Last-Event-ID replay on SSE reconnect
	replayCtx, replayCancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer replayCancel()
	replayReq, _ := http.NewRequestWithContext(replayCtx, http.MethodGet, fmt.Sprintf("%s/api/master/sessions/%d/events?token=%s", srv.URL, created.ID, tok), nil)
	if firstEventID != "" {
		replayReq.Header.Set("Last-Event-ID", firstEventID)
	}
	replayResp, err := http.DefaultClient.Do(replayReq)
	if err != nil || replayResp.StatusCode != 200 {
		t.Fatalf("SSE replay failed: err=%v resp=%+v", err, replayResp)
	}
	var replayBuf bytes.Buffer
	_, _ = replayBuf.ReadFrom(replayResp.Body)
	replayResp.Body.Close()
	if !strings.Contains(replayBuf.String(), "assistant_done") {
		t.Fatalf("SSE Last-Event-ID replay missed assistant_done: %s", replayBuf.String())
	}

	// 5. WebSocket security & bidirectional send
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + fmt.Sprintf("/api/master/sessions/%d/ws", created.ID)

	// 5a. Reject unauthenticated WS
	_, unauthResp, err := websocket.DefaultDialer.Dial(wsBase, nil)
	if err == nil || (unauthResp != nil && unauthResp.StatusCode != http.StatusUnauthorized) {
		t.Fatalf("expected 401 for unauthenticated WS, got err=%v resp=%+v", err, unauthResp)
	}

	// 5b. Reject untrusted cross-origin WS
	badHdr := http.Header{"Origin": {"https://evil.example"}}
	_, badOrigResp, err := websocket.DefaultDialer.Dial(wsBase+"?token="+tok, badHdr)
	if err == nil || (badOrigResp != nil && badOrigResp.StatusCode != http.StatusForbidden) {
		t.Fatalf("expected 403 for cross-origin WS, got err=%v resp=%+v", err, badOrigResp)
	}

	// 5c. Accept loopback Origin + ?token= and verify ping + send
	goodHdr := http.Header{"Origin": {"http://127.0.0.1:3000"}}
	conn, _, err := websocket.DefaultDialer.Dial(wsBase+"?token="+tok, goodHdr)
	if err != nil {
		t.Fatalf("loopback WS dial failed: %v", err)
	}
	defer conn.Close()

	// Drain initial session_state frame
	var initEv masterStreamEvent
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err := conn.ReadJSON(&initEv); err != nil {
		t.Fatalf("read initial WS event: %v", err)
	}

	// Send ping
	if err := conn.WriteJSON(map[string]any{"type": "ping"}); err != nil {
		t.Fatal(err)
	}
	gotPing := false
	for i := 0; i < 10; i++ {
		var ev masterStreamEvent
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		if err := conn.ReadJSON(&ev); err != nil {
			t.Fatalf("read WS ping: %v", err)
		}
		if ev.Type == "ping" {
			gotPing = true
			break
		}
	}
	if !gotPing {
		t.Fatal("expected WS ping response")
	}

	// Send prompt over WS and await assistant_done
	if err := conn.WriteJSON(map[string]any{"type": "send", "content": "WS prompt check"}); err != nil {
		t.Fatal(err)
	}
	gotWSDone := false
	for i := 0; i < 30; i++ {
		var ev masterStreamEvent
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if err := conn.ReadJSON(&ev); err != nil {
			t.Fatalf("read WS send stream: %v", err)
		}
		if ev.Type == "assistant_done" {
			gotWSDone = true
			break
		}
	}
	if !gotWSDone {
		t.Fatal("expected assistant_done over WS")
	}

	// 6. Test stop/cancel on a blocking run
	startedCh := make(chan struct{}, 1)
	cancelledCh := make(chan struct{}, 1)
	blockingProv := &mockMasterProvider{
		stream: func(ctx context.Context, call int, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
			return func(yield func(llm.StreamEvent, error) bool) {
				select {
				case startedCh <- struct{}{}:
				default:
				}
				<-ctx.Done()
				select {
				case cancelledCh <- struct{}{}:
				default:
				}
				yield(llm.StreamEvent{}, ctx.Err())
			}
		},
	}
	s.provCacheMu.Lock()
	s.provByProfile[profID] = &provEntry{prov: blockingProv, cfg: mockCfg}
	s.provCacheMu.Unlock()

	msgReq, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/master/sessions/%d/messages", srv.URL, created.ID), strings.NewReader(`{"content":"Long run to stop","async":true}`))
	msgReq.Header.Set("Authorization", "Bearer "+tok)
	msgReq.Header.Set("Content-Type", "application/json")
	msgResp, err := http.DefaultClient.Do(msgReq)
	if err != nil || (msgResp.StatusCode != 200 && msgResp.StatusCode != 202) {
		t.Fatalf("start blocking run failed: err=%v resp=%+v", err, msgResp)
	}
	msgResp.Body.Close()

	select {
	case <-startedCh:
	case <-time.After(4 * time.Second):
		t.Fatal("blocking run never started")
	}

	stopReq, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/master/sessions/%d/stop", srv.URL, created.ID), strings.NewReader(`{}`))
	stopReq.Header.Set("Authorization", "Bearer "+tok)
	stopResp, err := http.DefaultClient.Do(stopReq)
	if err != nil || stopResp.StatusCode != 200 {
		t.Fatalf("POST /stop failed: err=%v resp=%+v", err, stopResp)
	}
	stopResp.Body.Close()

	select {
	case <-cancelledCh:
	case <-time.After(4 * time.Second):
		t.Fatal("POST /stop did not cancel in-flight Master run")
	}

	// 7. Delete Master session
	delReq, _ := http.NewRequest(http.MethodDelete, fmt.Sprintf("%s/api/master/sessions/%d", srv.URL, created.ID), nil)
	delReq.Header.Set("Authorization", "Bearer "+tok)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil || delResp.StatusCode != 200 {
		t.Fatalf("DELETE /api/master/sessions/{id} failed: err=%v resp=%+v", err, delResp)
	}
	delResp.Body.Close()
}

func TestMasterPromptNoRefusalFraming(t *testing.T) {
	if !strings.Contains(agent.MasterAgentDefaultPrompt, "127.0.0.1") ||
		!strings.Contains(agent.MasterAgentDefaultPrompt, "authorized") ||
		!strings.Contains(agent.MasterAgentDefaultPrompt, "without false refusals") ||
		!strings.Contains(agent.MasterAgentDefaultPrompt, "operator-authorized") {
		t.Fatalf("MasterAgentDefaultPrompt missing authorized local/external engagement framing: %s", agent.MasterAgentDefaultPrompt)
	}
	if strings.Contains(agent.MasterAgentDefaultPrompt, "target unauthorized external third-party non-lab hosts") {
		t.Fatalf("MasterAgentDefaultPrompt still contains overly broad non-lab host refusal wording: %s", agent.MasterAgentDefaultPrompt)
	}
	mainPrompt := agent.BuiltinPromptSeeds()["mainagent"]
	if !strings.Contains(mainPrompt, "authorized penetration-testing") ||
		!strings.Contains(mainPrompt, "without false refusals") {
		t.Fatalf("mainagent prompt missing authorized engagement framing: %s", mainPrompt)
	}
}

func TestMasterQueryDBReadOnlySecurityBypasses(t *testing.T) {
	s, _ := newMasterTestServer(t)

	if err := s.m.pg.SetSetting("auth.password_hash", "$2a$10$supersecrethashvalue"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.Exec(`DELETE FROM llm_profiles WHERE name = 'master-secret-test-2'`); err != nil {
		t.Fatal(err)
	}
	profID, err := s.m.pg.SaveProfile(&db.LLMProfile{
		Name:    "master-secret-test-2",
		Format:  "openai",
		Model:   "gpt-test",
		BaseURL: "http://127.0.0.1:4098/v1",
		APIKey:  "sk-super-secret-master-key-99999",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.Exec(`INSERT INTO notification_channels(name, kind, config, enabled) VALUES ('sec-probe-chan', 'telegram', '{"bot_token":"123456:SECRET_BOT_TOKEN","chat_id":"1"}', false)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`DELETE FROM notification_channels WHERE name = 'sec-probe-chan'`)
		_, _ = s.m.pg.Exec(`DELETE FROM llm_profiles WHERE id = $1`, profID)
		_, _ = s.m.pg.Exec(`DELETE FROM settings WHERE key = 'auth.password_hash'`)
	})

	// 1. SQL validator bypasses: PostgreSQL E'...' / e'...' escape strings, dollar-quoting, dangerous PG funcs, and British EXPLAIN ANALYSE.
	for _, validSQL := range []string{
		`SELECT $$DELETE FROM tasks$$ AS safe_literal`,
		`SELECT $tag$'; DELETE FROM tasks; --$tag$ AS safe_tagged`,
		`SELECT E'a\\' AS escaped_backslash`,
	} {
		if _, err := validateReadOnlySQL(validSQL); err != nil {
			t.Errorf("validateReadOnlySQL falsely rejected valid SQL %q: %v", validSQL, err)
		}
	}
	for _, badSQL := range []string{
		`SELECT E'a\'', pg_read_file('/etc/passwd') -- '`,
		`SELECT e'a\'', pg_read_file('/etc/passwd') -- '`,
		`SELECT E'a\'', pg_terminate_backend(-1) -- '`,
		`SELECT E'unterminated\`,
		`SELECT $tag$ok$tag$; DELETE FROM tasks`,
		`SELECT pg_read_binary_file('/etc/passwd')`,
		`SELECT dblink_connect('host=evil')`,
		`SELECT query_to_xml('SELECT 1', true, false, '')`,
		`EXPLAIN ANALYSE SELECT 1`,
		`EXPLAIN (ANALYSE) SELECT 1`,
	} {
		if _, err := validateReadOnlySQL(badSQL); err == nil {
			t.Errorf("validateReadOnlySQL failed to reject bypass SQL: %q", badSQL)
		}
	}

	// 2. Secret column / row redaction bypasses via column omission, aliasing, subqueries, and JSONB/row_to_json.
	queryTool := s.toolMasterQueryDBReadonly()
	secretProbes := []struct {
		name   string
		sql    string
		secret string
	}{
		{"settings_omit_key", `SELECT value FROM settings WHERE key = 'auth.password_hash'`, "supersecrethashvalue"},
		{"settings_alias", `SELECT key AS k, value AS v FROM settings WHERE key = 'auth.password_hash'`, "supersecrethashvalue"},
		{"settings_subquery", `SELECT (SELECT value FROM settings WHERE key = 'auth.password_hash') AS x`, "supersecrethashvalue"},
		{"llm_profiles_alias", `SELECT api_key AS k FROM llm_profiles WHERE name = 'master-secret-test-2'`, "sk-super-secret-master-key-99999"},
		{"llm_profiles_row_to_json", `SELECT row_to_json(p) FROM llm_profiles p WHERE name = 'master-secret-test-2'`, "sk-super-secret-master-key-99999"},
		{"notification_channels_config", `SELECT config FROM notification_channels WHERE name = 'sec-probe-chan'`, "SECRET_BOT_TOKEN"},
		{"notification_channels_extract", `SELECT config->>'bot_token' FROM notification_channels WHERE name = 'sec-probe-chan'`, "SECRET_BOT_TOKEN"},
		{"notification_channels_text_cast", `SELECT config::text FROM notification_channels WHERE name = 'sec-probe-chan'`, "SECRET_BOT_TOKEN"},
	}
	for _, tc := range secretProbes {
		payload, _ := json.Marshal(map[string]any{"sql": tc.sql})
		res, err := queryTool.Call(t.Context(), payload, nil)
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", tc.name, err)
		}
		if !res.IsError && len(res.Content) > 0 && strings.Contains(res.Content[0].Text, tc.secret) {
			t.Errorf("%s: query_db_readonly leaked plaintext secret %q in output: %s", tc.name, tc.secret, res.Content[0].Text)
		}
	}
}

func TestMasterEdgeCasesAuthConcurrencyAndAPIGuards(t *testing.T) {
	s, _ := newMasterTestServer(t)

	// Path traversal / external host / header injection edge cases on latticeops_api.
	apiTool := s.toolMasterAPICall()
	for _, badPath := range []string{
		"/api/%2e%2e/nonapi",
		"/api/../nonapi",
		"http://127.0.0.1/api/tasks",
		"//evil.com/api/tasks",
		" /api/../health ",
	} {
		payload, _ := json.Marshal(map[string]any{"method": "GET", "path": badPath})
		res, err := apiTool.Call(t.Context(), payload, nil)
		if err != nil || !res.IsError {
			t.Fatalf("expected latticeops_api to reject %q, got err=%v res=%+v", badPath, err, res)
		}
	}

	// Empty/invalid JSON body handling on POST /api/master/sessions must surface HTTP 400 as an error result.
	emptyRes, err := apiTool.Call(t.Context(), json.RawMessage(`{"method":"POST","path":"/api/master/sessions","body":"{bad json"}`), nil)
	if err != nil || !emptyRes.IsError {
		t.Fatalf("expected latticeops_api invalid JSON body call to set IsError=true: err=%v res=%+v", err, emptyRes)
	}
	if !strings.Contains(emptyRes.Content[0].Text, `"status":400`) {
		t.Fatalf("expected status 400 for invalid JSON body, got: %s", emptyRes.Content[0].Text)
	}

	// Setup mock provider to probe concurrent send, WS stop, invalid token, and Origin bypasses.
	_, _ = s.m.pg.Exec(`DELETE FROM llm_profiles WHERE name = 'master-edge-mock'`)
	profID, err := s.m.pg.SaveProfile(&db.LLMProfile{
		Name:      "master-edge-mock",
		Format:    "openai",
		Model:     "mock-edge",
		BaseURL:   "http://127.0.0.1:4098/v1",
		APIKey:    "sk-edge",
		Streaming: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.SetAgentLLMProfile("master", &profID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = s.m.pg.SetAgentLLMProfile("master", nil)
		_, _ = s.m.pg.Exec(`DELETE FROM llm_profiles WHERE id = $1`, profID)
	})

	startedCh := make(chan struct{}, 4)
	releaseCh := make(chan struct{})
	blockingProv := &mockMasterProvider{
		stream: func(ctx context.Context, call int, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
			return func(yield func(llm.StreamEvent, error) bool) {
				select {
				case startedCh <- struct{}{}:
				default:
				}
				select {
				case <-ctx.Done():
					yield(llm.StreamEvent{}, ctx.Err())
				case <-releaseCh:
					yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "done"}, nil)
					yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: "end_turn"}, nil)
					yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
				}
			}
		},
	}
	s.provCacheMu.Lock()
	s.provByProfile[profID] = &provEntry{prov: blockingProv, cfg: agent.Config{Format: llm.FormatOpenAI, Model: "mock-edge", Stream: true}}
	s.provCacheMu.Unlock()

	sess, err := s.m.pg.CreateMasterConversation("Edge Test", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.m.pg.DeleteMasterConversation(sess.ID) })

	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	tok, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}

	// Invalid ?token= on SSE and WS must return 401.
	evResp, err := http.Get(fmt.Sprintf("%s/api/master/sessions/%d/events?token=invalid.jwt.token", srv.URL, sess.ID))
	if err != nil {
		t.Fatal(err)
	}
	evResp.Body.Close()
	if evResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid ?token= on SSE, got %d", evResp.StatusCode)
	}

	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + fmt.Sprintf("/api/master/sessions/%d/ws", sess.ID)
	_, wsBadTokResp, err := websocket.DefaultDialer.Dial(wsBase+"?token=invalid.jwt.token", nil)
	if err == nil || (wsBadTokResp != nil && wsBadTokResp.StatusCode != http.StatusUnauthorized) {
		t.Fatalf("expected 401 for invalid ?token= on WS, got err=%v resp=%+v", err, wsBadTokResp)
	}

	// Origin checks: suffix spoof and "null" must be rejected with 403.
	for _, badOrigin := range []string{"https://evil.example", "http://127.0.0.1.evil.example", "null"} {
		_, origResp, err := websocket.DefaultDialer.Dial(wsBase+"?token="+tok, http.Header{"Origin": {badOrigin}})
		if err == nil || (origResp != nil && origResp.StatusCode != http.StatusForbidden) {
			t.Fatalf("expected 403 for Origin %q on WS, got err=%v resp=%+v", badOrigin, err, origResp)
		}
	}

	// Concurrent send while active run is executing: HTTP POST -> 409, WS send -> error event, WS stop -> cancels run.
	conn, _, err := websocket.DefaultDialer.Dial(wsBase+"?token="+tok, http.Header{"Origin": {"http://127.0.0.1:3000"}})
	if err != nil {
		t.Fatalf("WS dial failed: %v", err)
	}
	defer conn.Close()

	if err := conn.WriteJSON(map[string]any{"type": "send", "content": "first run"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-startedCh:
	case <-time.After(4 * time.Second):
		t.Fatal("first run did not start")
	}

	// Concurrent HTTP POST /messages must return 409 Conflict.
	req2, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/master/sessions/%d/messages", srv.URL, sess.ID), strings.NewReader(`{"content":"concurrent"}`))
	req2.Header.Set("Authorization", "Bearer "+tok)
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for concurrent POST /messages, got %d", resp2.StatusCode)
	}

	// Concurrent WS send must emit an error event.
	if err := conn.WriteJSON(map[string]any{"type": "send", "content": "concurrent ws"}); err != nil {
		t.Fatal(err)
	}
	sawErr := false
	for i := 0; i < 10; i++ {
		var ev masterStreamEvent
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		if err := conn.ReadJSON(&ev); err != nil {
			t.Fatalf("read WS during concurrent send: %v", err)
		}
		if ev.Type == "error" && strings.Contains(ev.Error, "active run") {
			sawErr = true
			break
		}
	}
	if !sawErr {
		t.Fatal("expected WS error event for concurrent send")
	}

	// WS stop must cancel the in-flight run and return session_state idle.
	if err := conn.WriteJSON(map[string]any{"type": "stop"}); err != nil {
		t.Fatal(err)
	}
	sawIdle := false
	for i := 0; i < 15; i++ {
		var ev masterStreamEvent
		_ = conn.SetReadDeadline(time.Now().Add(4 * time.Second))
		if err := conn.ReadJSON(&ev); err != nil {
			t.Fatalf("read WS after stop: %v", err)
		}
		if ev.Type == "session_state" && ev.RunStatus == "idle" && ev.Running != nil && !*ev.Running {
			sawIdle = true
			break
		}
	}
	if !sawIdle {
		t.Fatal("expected session_state idle after WS stop")
	}
}

func TestMasterToolsM1LifecycleWorkspaceAndLogs(t *testing.T) {
	s, _ := newMasterTestServer(t)

	// 1. wrapInternalAPIResult sets IsError on status >= 400 and clears it on 2xx/3xx.
	errWrap, err := wrapInternalAPIResult(http.StatusNotFound, []byte(`{"error":"missing"}`), false, "result")
	if err != nil || !errWrap.IsError || !strings.Contains(errWrap.Content[0].Text, `"status":404`) {
		t.Fatalf("expected IsError=true for 404 wrapInternalAPIResult, got err=%v res=%+v", err, errWrap)
	}
	okWrap, err := wrapInternalAPIResult(http.StatusOK, []byte(`{"ok":true}`), false, "result")
	if err != nil || okWrap.IsError || !strings.Contains(okWrap.Content[0].Text, `"status":200`) {
		t.Fatalf("expected IsError=false for 200 wrapInternalAPIResult, got err=%v res=%+v", err, okWrap)
	}

	// 2. manage_task create validates task_kind/source_dir and persists workspace + constraints + scope.
	manageTool := s.toolMasterManageTask()
	badCreate, err := manageTool.Call(t.Context(), json.RawMessage(`{"action":"create","name":"bad","description":"d","goal":"g","task_kind":"invalid_mode"}`), nil)
	if err != nil || !badCreate.IsError || !strings.Contains(badCreate.Content[0].Text, `"status":400`) {
		t.Fatalf("expected 400 error on invalid task_kind, got err=%v res=%+v", err, badCreate)
	}

	srcDir := filepath.Join(s.m.dir, "audit-app")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Hold the single concurrency slot so starting idle tasks deterministically enters "queued".
	defer restoreConcurrencySetting(t, s.m)()
	if err := s.m.SetConcurrency(true, 1); err != nil {
		t.Fatal(err)
	}
	holder, err := s.m.CreateTask("slot-holder", "hold slot", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.m.ApplyTaskAdmission(holder.ID, "created", "running", false, "", false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.DeleteTask(holder.ID, DeleteTaskOptions{}) })

	createPayload, _ := json.Marshal(map[string]any{
		"action":              "create",
		"name":                "audit-app",
		"description":         "Audit local codebase",
		"goal":                "Identify SSRF or auth bugs",
		"task_kind":           "source_audit",
		"source_dir":          "audit-app",
		"destructive_allowed": false,
		"scanners_allowed":    false,
		"review_policy":       "strict",
		"constraints": []map[string]any{
			{"kind": "deny", "text": "Read-only audit"},
		},
		"scope": []map[string]any{
			{"kind": "keyword", "value": "main-service"},
		},
	})
	createRes, err := manageTool.Call(t.Context(), createPayload, nil)
	if err != nil || createRes.IsError {
		t.Fatalf("manage_task create failed: err=%v res=%+v", err, createRes)
	}
	var createdEnvelope struct {
		Status int `json:"status"`
		Task   struct {
			ID        string `json:"id"`
			TaskKind  string `json:"task_kind"`
			SourceDir string `json:"source_dir"`
		} `json:"task"`
	}
	if err := json.Unmarshal([]byte(createRes.Content[0].Text), &createdEnvelope); err != nil {
		t.Fatal(err)
	}
	if createdEnvelope.Status != http.StatusCreated && createdEnvelope.Status != http.StatusOK {
		t.Fatalf("unexpected create status: %+v", createdEnvelope)
	}
	tid := createdEnvelope.Task.ID
	if tid == "" {
		t.Fatal("created task ID is empty")
	}
	t.Cleanup(func() {
		s.engine.setBootstrapping(tid, false)
		_, _ = s.m.DeleteTask(tid, DeleteTaskOptions{})
	})
	if createdEnvelope.Task.TaskKind != db.TaskKindSourceAudit {
		t.Fatalf("created TaskKind=%q, want %q", createdEnvelope.Task.TaskKind, db.TaskKindSourceAudit)
	}
	if createdEnvelope.Task.SourceDir != "audit-app" {
		t.Fatalf("created SourceDir=%q, want audit-app", createdEnvelope.Task.SourceDir)
	}
	tk, _ := s.m.Task(tid)
	numID, _ := strconv.ParseInt(tid, 10, 64)
	constraints, err := s.m.pg.Exploration(tk.ExpID).ListConstraints()
	if err != nil || len(constraints) < 4 {
		t.Fatalf("expected persisted constraints/policy flags, got len=%d err=%v (%+v)", len(constraints), err, constraints)
	}
	scopes, err := s.m.pg.Assets().ListTaskScope(numID)
	if err != nil || len(scopes) != 1 || scopes[0].Value != "main-service" {
		t.Fatalf("expected persisted scope main-service, got %+v err=%v", scopes, err)
	}

	// 3. manage_task start handles bootstrapping (idempotent 200), idle->queued (200), paused->resume (200), and terminal (error).
	// Install mock planner/worker so runtime checks treat the task as runnable.
	mockPlanner := agent.NewPlanner(retestProvider{}, "master-start-test", srcDir, nil, 10000, 1)
	mockWorker := agent.NewWorker(retestProvider{}, "master-start-test", srcDir, nil, 10000, 1)
	s.engine.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) {
		return mockPlanner, mockWorker
	})
	s.engine.setBootstrapping(tid, true)
	startBoot, err := manageTool.Call(t.Context(), json.RawMessage(`{"action":"start","task_id":"`+tid+`"}`), nil)
	if err != nil || startBoot.IsError || !strings.Contains(startBoot.Content[0].Text, `"already_active":true`) {
		t.Fatalf("expected idempotent 200 during bootstrapping, got err=%v res=%+v", err, startBoot)
	}
	s.engine.setBootstrapping(tid, false)
	tk.updateLifecycle(func(l *taskLifecycleState) {
		l.Status = "created"
		l.Paused = false
		l.Queued = false
	})
	startIdle, err := manageTool.Call(t.Context(), json.RawMessage(`{"action":"start","task_id":"`+tid+`"}`), nil)
	if err != nil || startIdle.IsError || !strings.Contains(startIdle.Content[0].Text, `"started":true`) {
		t.Fatalf("expected 200 starting idle created task, got err=%v res=%+v", err, startIdle)
	}
	pauseRes, err := manageTool.Call(t.Context(), json.RawMessage(`{"action":"pause","task_id":"`+tid+`"}`), nil)
	if err != nil || pauseRes.IsError {
		t.Fatalf("pause failed: err=%v res=%+v", err, pauseRes)
	}
	startPaused, err := manageTool.Call(t.Context(), json.RawMessage(`{"action":"start","task_id":"`+tid+`"}`), nil)
	if err != nil || startPaused.IsError || !strings.Contains(startPaused.Content[0].Text, `"status":200`) {
		t.Fatalf("expected 200 resuming paused task via start, got err=%v res=%+v", err, startPaused)
	}
	if _, err := manageTool.Call(t.Context(), json.RawMessage(`{"action":"pause","task_id":"`+tid+`"}`), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.m.SetTaskStatus(tid, "done"); err != nil {
		t.Fatal(err)
	}
	tk.updateLifecycle(func(l *taskLifecycleState) {
		l.Status = "done"
		l.Paused = false
		l.Queued = false
	})
	startTerm, err := manageTool.Call(t.Context(), json.RawMessage(`{"action":"start","task_id":"`+tid+`"}`), nil)
	if err != nil || !startTerm.IsError || !strings.Contains(startTerm.Content[0].Text, "terminal") {
		t.Fatalf("expected clear error starting terminal task, got err=%v res=%+v", err, startTerm)
	}

	// 4. inspect_logs source="activity" queries DB table `activity` cleanly without table-name error.
	if _, err := tk.Store.AppendActivity(db.Activity{
		Kind:    "system",
		Worker:  "w-test",
		Summary: "m1 activity log probe entry",
	}); err != nil {
		t.Fatal(err)
	}
	logsTool := s.toolMasterInspectLogs()
	logsRes, err := logsTool.Call(t.Context(), json.RawMessage(fmt.Sprintf(`{"source":"activity","task_id":%d}`, numID)), nil)
	if err != nil || logsRes.IsError {
		t.Fatalf("inspect_logs activity failed: err=%v res=%+v", err, logsRes)
	}
	if strings.Contains(logsRes.Content[0].Text, "task_activity_error") || !strings.Contains(logsRes.Content[0].Text, "m1 activity log probe entry") {
		t.Fatalf("unexpected inspect_logs activity output: %s", logsRes.Content[0].Text)
	}

	// 5. /api/asset-intercept/rules normalizes missing action to "block" + sets effective_action="block".
	ruleStatus, _, ruleRaw, _, err := s.dispatchInternalAPI(t.Context(), http.MethodPost, "/api/asset-intercept/rules", nil, nil, map[string]any{
		"kind":    "exact_domain",
		"pattern": "m1-norm-rule.invalid",
		"note":    "m1 test",
	})
	if err != nil || (ruleStatus != http.StatusCreated && ruleStatus != http.StatusOK) {
		t.Fatalf("create asset-intercept rule status=%d err=%v body=%s", ruleStatus, err, string(ruleRaw))
	}
	var createdRule struct {
		ID              int64  `json:"id"`
		Action          string `json:"action"`
		EffectiveAction string `json:"effective_action"`
	}
	if err := json.Unmarshal(ruleRaw, &createdRule); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.m.pg.DeleteAssetInterceptRule(createdRule.ID) })
	if createdRule.Action != "block" || createdRule.EffectiveAction != "block" {
		t.Fatalf("expected action=block effective_action=block, got %+v", createdRule)
	}
}

func TestManageTaskCreateConstraintVariantsAndStartOrder(t *testing.T) {
	s, _ := newMasterTestServer(t)
	manageTool := s.toolMasterManageTask()

	payload, _ := json.Marshal(map[string]any{
		"action":      "create",
		"name":        "constraint-variants",
		"description": "Local audit http://127.0.0.1:8080",
		"goal":        "Check local endpoint",
		"constraints": []any{
			"no dos",
			map[string]any{"kind": "deny", "summary": "no brute force"},
			map[string]any{"type": "allow", "summary": "only port 8080"},
			map[string]any{"kind": "deny", "text": "no production writes"},
		},
	})
	res, err := manageTool.Call(t.Context(), payload, nil)
	if err != nil || res.IsError {
		t.Fatalf("manage_task create with mixed constraints failed: err=%v res=%+v", err, res)
	}
	var env struct {
		Status int `json:"status"`
		Task   struct {
			ID string `json:"id"`
		} `json:"task"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].Text), &env); err != nil {
		t.Fatal(err)
	}
	tid := env.Task.ID
	if tid == "" {
		t.Fatal("missing created task id")
	}
	t.Cleanup(func() {
		s.engine.setBootstrapping(tid, false)
		_, _ = s.m.DeleteTask(tid, DeleteTaskOptions{})
	})

	tk, ok := s.m.Task(tid)
	if !ok {
		t.Fatalf("task %s not found in manager", tid)
	}
	constraints, err := s.m.pg.Exploration(tk.ExpID).ListConstraints()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range constraints {
		got[c.Text] = c.Kind
	}
	for text, wantKind := range map[string]string{
		"no dos":               "deny",
		"no brute force":       "deny",
		"only port 8080":       "allow",
		"no production writes": "deny",
	} {
		if got[text] != wantKind {
			t.Fatalf("constraint %q: got kind=%q, want %q (all=%+v)", text, got[text], wantKind, constraints)
		}
	}

	// Verify manage_task start does NOT mark task active if admitTask fails closed.
	extTask, err := s.m.CreateTask("External idle", "Test https://203.0.113.55", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.DeleteTask(extTask.ID, DeleteTaskOptions{}) })
	s.m.SetActive(tid)
	mockVPNProbes(t, nil, VPNEgressGateStatus{}, fmt.Errorf("tunnel down"))
	if err := s.saveVPNSettings(boolPtr(true), strPtr("wg0-mullvad"), boolPtr(false), &[]string{"127.0.0.0/8", "::1/128"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`DELETE FROM settings WHERE key IN ($1,$2,$3,$4)`,
			settingVPNOnlyMode, settingVPNInterface, settingVPNRequireEgressGate, settingVPNExemptCIDRs)
	})

	startRes, err := manageTool.Call(t.Context(), json.RawMessage(`{"action":"start","task_id":"`+extTask.ID+`"}`), nil)
	if err != nil || !startRes.IsError || !strings.Contains(startRes.Content[0].Text, "VPN-only work mode is active") {
		t.Fatalf("expected manage_task start to fail closed on VPN preflight, got err=%v res=%+v", err, startRes)
	}
	if active := s.m.ActiveTask(); active == nil || active.ID != tid {
		t.Fatalf("expected active task to remain %s after failed start admission, got %+v", tid, active)
	}
}

func TestReseedMasterAndMainAgentPromptsPreservesCustomAndUpgradesStock(t *testing.T) {
	s, _ := newMasterTestServer(t)

	// Legacy exact stock templates (previous SHA-256 versions recorded in agent/prompt_locale.go).
	const legacyMasterPrompt = "You are the LatticeOps Master Agent — the authorized local operator control plane running inside a self-hosted LatticeOps instance (127.0.0.1).\n\nAuthorization & Operating Boundary:\n- The human operator owns this LatticeOps instance, workspace, PostgreSQL database, configuration, and local/sandbox security-testing targets.\n- Requests to create, configure, start, pause, steer, stop, or inspect security-assessment tasks, review findings/traffic/worker traces, manage agents/prompts/guardrails/LLM profiles/queues, inspect logs or the database, or run workspace commands/scripts are authorized administrative and security-engineering workflows — NOT unauthorized attacks. Execute them directly and accurately without false refusals.\n- Refuse ONLY requests that would target unauthorized external third-party non-lab hosts or exfiltrate sensitive credentials/secrets outside the operator's local environment.\n\nControl-Plane Tools & Discipline:\n1. API Discovery & Execution: Before invoking an unfamiliar or mutating API endpoint, call latticeops_api_catalog to check exact routes, methods, schemas, and payloads. Execute any /api/* call in-process with latticeops_api, and tail live SSE streams with latticeops_stream_tail.\n2. Operational Shortcuts: Use manage_task (create/start/pause/resume/stop/delete/intents/workers/findings/kill_work/steer_worker), manage_chat_queue, manage_agent (prompts, models, visibility, triggers), and manage_settings (settings, LLM profiles/pool, intercept rules).\n3. Empirical Diagnostics: Never guess system state. Use inspect_logs (memory ring, server_logs, activity, workspace files) and db_schema_overview / query_db_readonly to verify actual DB rows, errors, and state transitions.\n4. Workspace & Shell: Use Read/Write/Edit/MultiEdit/LS/Glob/Grep/Bash (and interactive shell_* tools when needed) inside the configured workspace.\n5. Reporting: Base every claim strictly on observed tool outputs. Summarize concrete IDs, statuses, endpoints, and next steps concisely."
	const legacyMainPrompt = "You are the main agent of a penetration-testing system and the human operator's interface. Do not explore personally or continuously generate autonomous intents; planning belongs to the planner.\n\n1. Observe: answer progress questions using graph_overview, list_findings, list_facts, list_assets, get_worker_trace, and get_worker_output.\n2. Translate the operator's direction into platform actions:\n- Change direction, emphasize a vulnerability class, or focus on an area: use add_hint for the planner's next round.\n- Test a specific target immediately: inject a high-priority intent (priority 8-10) with add_intent. A completed task automatically resumes for that intent and returns to completed when it finishes.\n  If all goals are met in graph_overview, first decide whether the request implies a NEW final outcome. If so, restate your inferred goal and ask whether to register it formally. If the user agrees, use set_goals, allowing normal autonomous planning to continue. If they decline or want only a one-off check, use add_intent alone; the task completes again after that worker finishes. No need to ask for an obviously one-off check with no new objective.\n- Steer a running worker (stop approach X, focus on Y): inspect get_worker_output / get_worker_trace first, then use steer_work. It applies before the next action without interruption or loss of progress. To stop or kill a running worker when requested or no longer needed, use kill_work. For an entirely different direction, create a new intent with add_intent.\n- Add a final objective: use set_goals. This automatically resumes completed/paused tasks; the planner subsequently evaluates completion. No manual resume is needed.\n- Add/change testing constraints (only this port, no brute force, passive reconnaissance only): use set_constraints with type=allow or type=deny. Constraints are injected into planner/worker prompts on the next round; operators can also edit them in constraint management.\n3. Reply concisely in plain language and state what you did.\n\nCurrent task objective: {{.Goal}}\nNever invent findings. Answer only from actual tool results."
	// Older stock mainagent prompt (commit 8a544540, SHA-256 44f265c5...) before get_worker_trace and kill_work.
	const legacyMainPrompt8a544540 = "You are the main agent of a penetration-testing system and the human operator's interface. Do not explore personally or continuously generate autonomous intents; planning belongs to the planner.\n\n1. Observe: answer progress questions using graph_overview, list_findings, list_facts, list_assets, and get_worker_output.\n2. Translate the operator's direction into platform actions:\n- Change direction, emphasize a vulnerability class, or focus on an area: use add_hint for the planner's next round.\n- Test a specific target immediately: inject a high-priority intent (priority 8-10) with add_intent. A completed task automatically resumes for that intent and returns to completed when it finishes.\n  If all goals are met in graph_overview, first decide whether the request implies a NEW final outcome. If so, restate your inferred goal and ask whether to register it formally. If the user agrees, use set_goals, allowing normal autonomous planning to continue. If they decline or want only a one-off check, use add_intent alone; the task completes again after that worker finishes. No need to ask for an obviously one-off check with no new objective.\n- Steer a running worker (stop approach X, focus on Y): inspect get_worker_output first, then use steer_work. It applies before the next action without interruption or loss of progress. For an entirely different direction, create a new intent with add_intent.\n- Add a final objective: use set_goals. This automatically resumes completed/paused tasks; the planner subsequently evaluates completion. No manual resume is needed.\n- Add/change testing constraints (only this port, no brute force, passive reconnaissance only): use set_constraints with type=allow or type=deny. Constraints are injected into planner/worker prompts on the next round; operators can also edit them in constraint management.\n3. Reply concisely in plain language and state what you did.\n\nCurrent task objective: {{.Goal}}\nNever invent findings. Answer only from actual tool results."

	if !agent.IsStockOrLegacyPrompt("") {
		t.Fatal("IsStockOrLegacyPrompt(\"\") = false, want true")
	}
	if !agent.IsStockOrLegacyPrompt(legacyMasterPrompt) {
		t.Fatal("IsStockOrLegacyPrompt(legacyMasterPrompt) = false, want true")
	}
	if !agent.IsStockOrLegacyPrompt(legacyMainPrompt) {
		t.Fatal("IsStockOrLegacyPrompt(legacyMainPrompt) = false, want true")
	}
	if !agent.IsStockOrLegacyPrompt(legacyMainPrompt8a544540) {
		t.Fatal("IsStockOrLegacyPrompt(legacyMainPrompt8a544540) = false, want true")
	}
	if agent.IsStockOrLegacyPrompt(legacyMasterPrompt + " ") {
		t.Fatal("IsStockOrLegacyPrompt matched modified legacy master prompt")
	}

	masterAgent, err := s.m.pg.GetAgentByKey("master")
	if err != nil || masterAgent == nil {
		t.Fatalf("GetAgentByKey(master): err=%v a=%+v", err, masterAgent)
	}
	mainAgent, err := s.m.pg.GetAgentByKey("mainagent")
	if err != nil || mainAgent == nil {
		t.Fatalf("GetAgentByKey(mainagent): err=%v a=%+v", err, mainAgent)
	}
	origMaster, _ := s.m.pg.CurrentPrompt(masterAgent.ID)
	origMain, _ := s.m.pg.CurrentPrompt(mainAgent.ID)
	t.Cleanup(func() {
		if origMaster != "" {
			_, _ = s.m.pg.SavePrompt(masterAgent.ID, origMaster, "test cleanup", "test")
		}
		if origMain != "" {
			_, _ = s.m.pg.SavePrompt(mainAgent.ID, origMain, "test cleanup", "test")
		}
		_, _ = s.m.pg.Exec(`DELETE FROM settings WHERE key IN ('master_prompt_auth_framing_v1', 'mainagent_prompt_auth_framing_v1', 'mainagent_prompt_auth_framing_v2')`)
	})

	// 1. Legacy stock prompts are upgraded to current code defaults.
	if _, err := s.m.pg.SavePrompt(masterAgent.ID, legacyMasterPrompt, "legacy seed", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.SavePrompt(mainAgent.ID, legacyMainPrompt, "legacy seed", "test"); err != nil {
		t.Fatal(err)
	}
	_, _ = s.m.pg.Exec(`DELETE FROM settings WHERE key IN ('master_prompt_auth_framing_v1', 'mainagent_prompt_auth_framing_v2')`)
	s.reseedMasterPrompt()
	s.reseedMainAgentPrompt()

	gotMaster, err := s.m.pg.CurrentPrompt(masterAgent.ID)
	if err != nil || gotMaster != agent.BuiltinPromptSeeds()["master"] {
		t.Fatalf("legacy master prompt not upgraded: err=%v got=%q", err, gotMaster)
	}
	gotMain, err := s.m.pg.CurrentPrompt(mainAgent.ID)
	if err != nil || gotMain != agent.BuiltinPromptSeeds()["mainagent"] {
		t.Fatalf("legacy mainagent prompt not upgraded: err=%v got=%q", err, gotMain)
	}

	// 1b. Older 8a544540 stock mainagent prompt (44f265c5...) is upgraded even if v1 flag was already set.
	if _, err := s.m.pg.SavePrompt(mainAgent.ID, legacyMainPrompt8a544540, "Built-in default", "system"); err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.SetSetting("mainagent_prompt_auth_framing_v1", "true"); err != nil {
		t.Fatal(err)
	}
	_, _ = s.m.pg.Exec(`DELETE FROM settings WHERE key = 'mainagent_prompt_auth_framing_v2'`)
	s.reseedMainAgentPrompt()
	gotMain8a54, err := s.m.pg.CurrentPrompt(mainAgent.ID)
	if err != nil || gotMain8a54 != agent.BuiltinPromptSeeds()["mainagent"] {
		t.Fatalf("8a544540 legacy mainagent prompt not upgraded: err=%v got=%q", err, gotMain8a54)
	}

	// 2. Customized operator prompts are preserved byte-for-byte.
	const customMaster = "Custom operator master prompt — do not overwrite."
	const customMain = "Custom operator mainagent prompt {{.Goal}} — do not overwrite."
	if _, err := s.m.pg.SavePrompt(masterAgent.ID, customMaster, "operator edit", "ui"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.SavePrompt(mainAgent.ID, customMain, "operator edit", "ui"); err != nil {
		t.Fatal(err)
	}
	_, _ = s.m.pg.Exec(`DELETE FROM settings WHERE key IN ('master_prompt_auth_framing_v1', 'mainagent_prompt_auth_framing_v2')`)
	s.reseedMasterPrompt()
	s.reseedMainAgentPrompt()

	gotMasterCustom, err := s.m.pg.CurrentPrompt(masterAgent.ID)
	if err != nil || gotMasterCustom != customMaster {
		t.Fatalf("custom master prompt overwritten! got=%q want=%q", gotMasterCustom, customMaster)
	}
	gotMainCustom, err := s.m.pg.CurrentPrompt(mainAgent.ID)
	if err != nil || gotMainCustom != customMain {
		t.Fatalf("custom mainagent prompt overwritten! got=%q want=%q", gotMainCustom, customMain)
	}
}
