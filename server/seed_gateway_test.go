package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/internal/dbtest"
)

func TestIsLLMGatewayTarget(t *testing.T) {
	s := &Server{
		llmCfg: agent.Config{BaseURL: "http://127.0.0.1:4098/v1"},
	}

	cases := []struct {
		name string
		host string
		port int
		want bool
	}{
		{name: "exact loopback gateway port", host: "127.0.0.1", port: 4098, want: true},
		{name: "localhost alias on gateway port", host: "localhost", port: 4098, want: true},
		{name: "unspecified port blocks loopback host", host: "127.0.0.1", port: 0, want: true},
		{name: "target app on same loopback host different port allowed", host: "127.0.0.1", port: 18508, want: false},
		{name: "default http port on loopback allowed when gateway on 4098", host: "127.0.0.1", port: 80, want: false},
		{name: "different host allowed", host: "192.0.2.10", port: 4098, want: false},
	}
	for _, tc := range cases {
		if got := s.isLLMGatewayTarget(tc.host, tc.port); got != tc.want {
			t.Fatalf("%s: isLLMGatewayTarget(%q, %d) = %v, want %v", tc.name, tc.host, tc.port, got, tc.want)
		}
	}

	httpsServer := &Server{llmCfg: agent.Config{BaseURL: "https://llm.internal.test/v1"}}
	if !httpsServer.isLLMGatewayTarget("llm.internal.test", 443) {
		t.Fatal("expected default https gateway port 443 to be blocked")
	}
	if httpsServer.isLLMGatewayTarget("llm.internal.test", 8443) {
		t.Fatal("expected non-gateway port 8443 on same hostname to be allowed")
	}
}

func TestApplyTaskMetrics(t *testing.T) {
	var dto TaskDTO
	metric := db.TaskListMetrics{
		Tokens:         db.TokenUsage{InputTokens: 100, OutputTokens: 50},
		LastActivity:   1000,
		Goals:          db.GoalCounts{Total: 5, Met: 4},
		RunningIntents: 2,
		Findings:       db.FindingSeverityCounts{Critical: 1, High: 2, Medium: 3, Low: 4},
	}
	applyTaskMetrics(&dto, metric, 2000)
	if dto.LastActivity != 2000 {
		t.Fatalf("LastActivity = %d, want 2000", dto.LastActivity)
	}
	if dto.GoalsTotal != 5 || dto.GoalsMet != 4 || dto.InFlight != 2 {
		t.Fatalf("unexpected goal/inflight metrics: %+v", dto)
	}
	if dto.Findings != (FindingSeverityDTO{Critical: 1, High: 2, Medium: 3, Low: 4}) {
		t.Fatalf("unexpected findings metrics: %+v", dto.Findings)
	}
}

func TestSeedLoopbackPortAndGetTaskMetricsPG(t *testing.T) {
	dbtest.DSN(t)
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer m.Close()

	profileID, err := m.PG().SaveProfile(&db.LLMProfile{
		Name:    "test-acct1",
		Format:  "openai",
		BaseURL: "http://127.0.0.1:4099/v1",
		Model:   "test-model",
		APIKey:  "test-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.PG().DeleteProfile(profileID) })

	task, err := m.CreateTask("loopback seed + metrics", "http://127.0.0.1:18508/", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{DeleteAssets: true}) })

	s := &Server{
		m:      m,
		llmCfg: agent.Config{BaseURL: "http://127.0.0.1:4098/v1"},
	}
	taskID, err := parseTaskID(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Gateway port 4099 (from saved LLM profile) must be blocked; app port 18508 must be seeded.
	if !s.isLLMGatewayTarget("127.0.0.1", 4099) {
		t.Fatal("expected saved profile endpoint port 4099 to be treated as LLM gateway")
	}
	s.seed(task, "http://127.0.0.1:4099/")
	beforeAssets, err := m.Assets().QueryByTask(taskID, "", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(beforeAssets) != 0 {
		t.Fatalf("expected LLM gateway URL 127.0.0.1:4099 to seed 0 assets, got %+v", beforeAssets)
	}

	s.seed(task, "http://127.0.0.1:18508/")
	assets, err := m.Assets().QueryByTask(taskID, "", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	var seededApp bool
	for _, a := range assets {
		if a.IP == "127.0.0.1" {
			seededApp = true
		}
	}
	if !seededApp {
		t.Fatalf("expected loopback app 127.0.0.1:18508 to seed an asset, got %+v", assets)
	}

	if _, err := m.PG().AddFinding(taskID, 0, "Auth", "test finding", "high", "summary", "evidence", "worker-1", nil); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/tasks/"+task.ID, nil)
	req.SetPathValue("id", task.ID)
	rec := httptest.NewRecorder()
	s.getTask(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("getTask status = %d body = %s", rec.Code, rec.Body.String())
	}
	var got TaskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Findings.High != 1 {
		t.Fatalf("getTask returned findings.high=%d, want 1", got.Findings.High)
	}
}
