package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/internal/dbtest"
)

func TestCreateGoalsNilTask(t *testing.T) {
	if got := (&Server{}).createGoals(context.Background(), nil, nil); len(got) != 0 {
		t.Fatalf("nil task produced goals: %+v", got)
	}
}

func TestBootstrappingLifecycleStatusAndSetActive(t *testing.T) {
	dbtest.DSN(t)
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer m.Close()

	defer restoreConcurrencySetting(t, m)()
	if err := m.SetConcurrency(true, 1); err != nil {
		t.Fatal(err)
	}

	s := newAdmissionTestServer(m, nil)

	holder, err := m.CreateTask("holder", "occupy slot", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	tk, err := m.CreateTask("bootstrap target", "seed goals first", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		s.engine.setBootstrapping(tk.ID, false)
		_, _ = m.DeleteTask(tk.ID, DeleteTaskOptions{})
		_, _ = m.DeleteTask(holder.ID, DeleteTaskOptions{})
	}()

	// Direct CreateTask without launchTask preserves "created".
	if got := s.resolvedTaskStatus(tk); got != "created" {
		t.Fatalf("initial resolvedTaskStatus=%q, want created", got)
	}
	if got := s.deriveTaskStatus(tk); got != "created" {
		t.Fatalf("initial deriveTaskStatus=%q, want created", got)
	}

	// During Round 0 goal bootstrap, both resolvers report "running" and GET /api/tasks/{id}
	// exposes bootstrapping=true and phase="initializing_goals".
	s.engine.setBootstrapping(tk.ID, true)
	if got := s.resolvedTaskStatus(tk); got != "running" {
		t.Fatalf("bootstrapping resolvedTaskStatus=%q, want running", got)
	}
	if got := s.deriveTaskStatus(tk); got != "running" {
		t.Fatalf("bootstrapping deriveTaskStatus=%q, want running", got)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/tasks/"+tk.ID, nil)
	req.SetPathValue("id", tk.ID)
	rec := httptest.NewRecorder()
	s.getTask(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/tasks/%s status=%d body=%s", tk.ID, rec.Code, rec.Body.String())
	}
	var dto TaskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
		t.Fatal(err)
	}
	if dto.Status != "running" || !dto.Bootstrapping || dto.Phase != "initializing_goals" {
		t.Fatalf("GET /api/tasks/%s dto=%+v, want running + bootstrapping + initializing_goals", tk.ID, dto)
	}

	// POST /api/active while bootstrapping must NOT bypass Round 0 bootstrap via engine.Run.
	activeBody := strings.NewReader(`{"id":"` + tk.ID + `"}`)
	activeReq := httptest.NewRequest(http.MethodPost, "/api/active", activeBody)
	activeRec := httptest.NewRecorder()
	s.setActive(activeRec, activeReq)
	if activeRec.Code != http.StatusOK {
		t.Fatalf("POST /api/active during bootstrap status=%d body=%s", activeRec.Code, activeRec.Body.String())
	}
	if s.engine.Started(tk.ID) {
		t.Fatal("setActive started engine prematurely while bootstrapping was active")
	}

	// Occupy the single concurrency slot, clear bootstrapping, and verify POST /api/active
	// routes the unstarted idle task through admitTask("bootstrap") cleanly.
	if err := m.ApplyTaskAdmission(holder.ID, "created", "running", false, "", false); err != nil {
		t.Fatal(err)
	}
	s.engine.setBootstrapping(tk.ID, false)
	activeRec2 := httptest.NewRecorder()
	s.setActive(activeRec2, httptest.NewRequest(http.MethodPost, "/api/active", strings.NewReader(`{"id":"`+tk.ID+`"}`)))
	if activeRec2.Code != http.StatusOK {
		t.Fatalf("POST /api/active idle status=%d body=%s", activeRec2.Code, activeRec2.Body.String())
	}
	lifecycle := tk.lifecycleSnapshot()
	if !lifecycle.Queued || lifecycle.QueueMode != "bootstrap" {
		t.Fatalf("idle setActive lifecycle=%+v, want Queued=true QueueMode=bootstrap", lifecycle)
	}
}

func TestStampFirstRunRecordsBaselineEvenWithoutTimeout(t *testing.T) {
	dbtest.DSN(t)
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer m.Close()

	tk, err := m.CreateTask("no-timeout", "verify first_run_at", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = m.DeleteTask(tk.ID, DeleteTaskOptions{}) }()

	e := NewEngine(m)
	e.stampFirstRun(tk)

	lifecycle := tk.lifecycleSnapshot()
	if lifecycle.FirstRunAt == 0 {
		t.Fatal("stampFirstRun did not set FirstRunAt when TimeoutSeconds == 0")
	}
	if lifecycle.DeadlineAt != 0 {
		t.Fatalf("DeadlineAt=%d, want 0 when TimeoutSeconds == 0", lifecycle.DeadlineAt)
	}
	numID, _ := strconv.ParseInt(tk.ID, 10, 64)
	row, err := m.pg.GetTask(numID)
	if err != nil {
		t.Fatal(err)
	}
	if row.FirstRunAt == nil || row.FirstRunAt.IsZero() {
		t.Fatalf("persisted FirstRunAt=%v, want non-zero", row.FirstRunAt)
	}
}

func TestGoalCompletionStopsRunningWorkerWithoutError(t *testing.T) {
	dbtest.DSN(t)
	td := t.TempDir()
	m, err := NewManager(td, "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer m.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := NewEngine(m)

	llmStarted := make(chan struct{})
	var signalled atomic.Bool
	worker := agent.NewWorker(retestProvider{complete: func(ctx context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		if signalled.CompareAndSwap(false, true) {
			close(llmStarted)
		}
		<-ctx.Done()
		return llm.Message{}, "", llm.Usage{}, ctx.Err()
	}}, "goal-stop-test", td, nil, 10000, 1)
	worker.SetNonStreaming(func() bool { return true })
	e.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) {
		return nil, worker
	})

	tk, err := m.CreateTask("goal-completion", "stop gracefully", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = m.DeleteTask(tk.ID, DeleteTaskOptions{}) }()
	if err := m.ApplyTaskAdmission(tk.ID, "created", "running", false, "", false); err != nil {
		t.Fatal(err)
	}

	iid, err := tk.Store.AddIntent(map[string]any{"summary": "probe endpoint"}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	okClaimed, err := tk.Store.ClaimIntent(iid, "worker-test")
	if err != nil || !okClaimed {
		t.Fatalf("ClaimIntent(%d): ok=%v err=%v", iid, okClaimed, err)
	}
	intentNode, err := tk.Store.GetNode(iid)
	if err != nil || intentNode == nil {
		t.Fatalf("GetNode(%d): node=%+v err=%v", iid, intentNode, err)
	}

	_ = e.execContextFor(ctx, tk.ID)
	done := make(chan bool, 1)
	go func() {
		done <- e.runIntent(ctx, tk, "worker-test", worker, intentNode, "", "")
	}()

	select {
	case <-llmStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not reach LLM call")
	}

	// Simulate goal-completion terminal transition followed by AbortGoalMet worker cancellation.
	if err := m.SetTaskStatus(tk.ID, "done"); err != nil {
		t.Fatal(err)
	}
	tk.updateLifecycle(func(l *taskLifecycleState) { l.Status = "done" })
	e.cancelExec(tk.ID, agent.AbortGoalMet)

	select {
	case ran := <-done:
		if !ran {
			t.Fatal("runIntent returned false, expected true")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runIntent did not exit after AbortGoalMet")
	}

	node, err := tk.Store.GetNode(iid)
	if err != nil || node == nil {
		t.Fatalf("GetNode(%d): node=%+v err=%v", iid, node, err)
	}
	if node.State != "stopped" {
		t.Fatalf("intent state=%q, want stopped", node.State)
	}

	acts, _, err := tk.Store.ActivityList(&iid, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	sawStopNotice := false
	for _, a := range acts {
		if a.Kind == "result" && a.IsError {
			t.Fatalf("unexpected error result activity on goal completion: %+v", a)
		}
		if strings.Contains(a.Summary, "stopped_on_goal_completion") {
			if a.IsError {
				t.Fatalf("stopped_on_goal_completion must have IsError=false, got %+v", a)
			}
			sawStopNotice = true
		}
	}
	if !sawStopNotice {
		t.Fatalf("expected stopped_on_goal_completion activity, got %+v", acts)
	}
}

