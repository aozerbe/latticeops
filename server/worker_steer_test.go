package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/db"
)

func TestSteerWorkFromAndIdempotency(t *testing.T) {
	e := NewEngine(nil)

	if err := e.SteerWork(1, "   "); err == nil {
		t.Fatal("expected error for empty steer message")
	}
	if err := e.SteerWorkFrom(42, "operator", "focus auth"); !errors.Is(err, errWorkControlConflict) {
		t.Fatalf("expected errWorkControlConflict when no work running, got %v", err)
	}

	_, cancel := context.WithCancelCause(context.Background())
	e.registerWork(42, cancel)

	deduped, err := e.SteerWorkWithRequest(42, "operator", "focus auth", "req-1")
	if err != nil || deduped {
		t.Fatalf("first steer = (deduped=%v, err=%v), want (false, nil)", deduped, err)
	}

	// Idempotent retry with identical (intentID, requestID, message) must not double-queue.
	deduped, err = e.SteerWorkWithRequest(42, "operator", "focus auth", "req-1")
	if err != nil || !deduped {
		t.Fatalf("retry steer = (deduped=%v, err=%v), want (true, nil)", deduped, err)
	}

	// Reusing requestID with a different message must conflict.
	if _, err := e.SteerWorkWithRequest(42, "operator", "different msg", "req-1"); !errors.Is(err, errWorkControlConflict) {
		t.Fatalf("reused request_id with different msg = %v, want errWorkControlConflict", err)
	}

	// SteerWork must attribute to planner while SteerWorkFrom("operator") attributes to operator.
	if err := e.SteerWork(42, "check headers"); err != nil {
		t.Fatalf("planner SteerWork failed: %v", err)
	}

	item1, ok := e.drainSteer(42)
	if !ok || item1.Source != "operator" || item1.Message != "focus auth" {
		t.Fatalf("item1 = %+v (ok=%v), want operator 'focus auth'", item1, ok)
	}
	item2, ok := e.drainSteer(42)
	if !ok || item2.Source != "planner" || item2.Message != "check headers" {
		t.Fatalf("item2 = %+v (ok=%v), want planner 'check headers'", item2, ok)
	}
	if _, ok := e.drainSteer(42); ok {
		t.Fatal("expected steerBox to be empty after draining both items")
	}

	// Stopping worker (action != "") must reject new steers.
	e.workMu.Lock()
	e.work[42].action = "pause"
	e.workMu.Unlock()
	if _, err := e.SteerWorkWithRequest(42, "operator", "too late", "req-2"); !errors.Is(err, errWorkControlConflict) {
		t.Fatalf("steer while stopping = %v, want errWorkControlConflict", err)
	}
	e.workMu.Lock()
	e.work[42].action = ""
	e.workMu.Unlock()

	// Undelivered items and request cache entries are returned/cleared on detachWorkAndDrain.
	if _, err := e.SteerWorkWithRequest(42, "operator", "undelivered steer", "req-3"); err != nil {
		t.Fatal(err)
	}
	_, undelivered, complete := e.detachWorkAndDrain(42)
	complete(nil)
	if len(undelivered) != 1 || undelivered[0].Message != "undelivered steer" || undelivered[0].Source != "operator" {
		t.Fatalf("undelivered = %+v, want 1 operator item", undelivered)
	}
	e.steerMu.Lock()
	reqRemaining := len(e.steerReqs)
	boxRemaining := len(e.steerBox[42])
	e.steerMu.Unlock()
	if reqRemaining != 0 || boxRemaining != 0 {
		t.Fatalf("expected steerReqs=%d and steerBox=%d cleared on detach", reqRemaining, boxRemaining)
	}
}

func TestSteerWorkConcurrentRace(t *testing.T) {
	e := NewEngine(nil)
	_, cancel := context.WithCancelCause(context.Background())
	e.registerWork(99, cancel)

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			reqID := fmt.Sprintf("req-%d", idx%4)
			_, _ = e.SteerWorkWithRequest(99, "operator", "msg-"+reqID, reqID)
			_, _ = e.drainSteer(99)
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _, complete := e.detachWorkAndDrain(99)
		complete(nil)
	}()
	wg.Wait()
}

func TestSteerHooksPreToolUseAndStopDelivery(t *testing.T) {
	t.Run("PreToolUse distinguishes operator vs planner and emits confirmation without user text", func(t *testing.T) {
		e := NewEngine(nil)
		_, cancel := context.WithCancelCause(context.Background())
		e.registerWork(10, cancel)
		defer func() { _, complete := e.detachWork(10); complete(nil) }()

		var emitted []db.Activity
		h := steerHooks{
			inner: fakeHooks{},
			peek:  func() (steerItem, bool) { return e.peekSteer(10) },
			drain: func() (steerItem, bool) { return e.drainSteer(10) },
			emit:  func(a db.Activity) { emitted = append(emitted, a) },
		}

		// Operator steer allows read-only diagnostic tools to execute cleanly without blocking,
		// keeping the steer queued until a mutating tool or turn completion.
		if err := e.SteerWorkFrom(10, "operator", "SECRET_OPERATOR_TEXT"); err != nil {
			t.Fatal(err)
		}
		for _, roTool := range []string{"get_worker_trace", "traffic_get", "graph_overview", "Read", "Grep", "LS", "record_fact", "report_finding"} {
			block, msg, _ := h.PreToolUse(context.Background(), roTool, []byte(`{}`))
			if block || msg != "" {
				t.Fatalf("read-only or knowledge-write tool %s under operator steer must pass through cleanly, got block=%v msg=%q", roTool, block, msg)
			}
		}
		if len(emitted) != 0 {
			t.Fatalf("expected 0 steer activities while read-only/knowledge tools pass through, got %+v", emitted)
		}

		block, msg, _ := h.PreToolUse(context.Background(), "Bash", []byte(`{}`))
		if !block || !strings.Contains(msg, "[Live operator steer]") || !strings.Contains(msg, "SECRET_OPERATOR_TEXT") {
			t.Fatalf("unexpected operator PreToolUse on Bash: block=%v msg=%q", block, msg)
		}
		if len(emitted) != 1 || emitted[0].Kind != "system" || strings.Contains(emitted[0].Summary, "SECRET_OPERATOR_TEXT") || strings.Contains(emitted[0].Detail, "SECRET_OPERATOR_TEXT") {
			t.Fatalf("expected system confirmation without duplicating user text, got %+v", emitted)
		}

		if err := e.SteerWork(10, "PLANNER_CORRECTION"); err != nil {
			t.Fatal(err)
		}
		for _, kwTool := range []string{"record_fact", "report_finding"} {
			block, msg, _ = h.PreToolUse(context.Background(), kwTool, []byte(`{}`))
			if block || msg != "" {
				t.Fatalf("knowledge-write tool %s under planner correction must not be blocked, got block=%v msg=%q", kwTool, block, msg)
			}
		}
		block, msg, _ = h.PreToolUse(context.Background(), "Read", []byte(`{}`))
		if !block || !strings.Contains(msg, "[Live planner correction]") || !strings.Contains(msg, "PLANNER_CORRECTION") {
			t.Fatalf("unexpected planner PreToolUse: block=%v msg=%q", block, msg)
		}
		if len(emitted) != 2 || !strings.Contains(emitted[1].Summary, "planner correction") {
			t.Fatalf("expected planner confirmation activity, got %+v", emitted)
		}
	})

	t.Run("Stop delivers queued steer on text-only turn via harness.Query", func(t *testing.T) {
		e := NewEngine(nil)
		_, cancel := context.WithCancelCause(context.Background())
		e.registerWork(11, cancel)
		defer func() { _, complete := e.detachWork(11); complete(nil) }()

		if err := e.SteerWorkFrom(11, "operator", "pivot to /admin endpoint"); err != nil {
			t.Fatal(err)
		}

		var emitted []db.Activity
		h := steerHooks{
			inner:    fakeHooks{},
			drain:    func() (steerItem, bool) { return e.drainSteer(11) },
			canSteer: func() bool { return true },
			nudges:   &atomic.Int64{},
			limit:    defaultEmptyTurnNudges,
			emit:     func(a db.Activity) { emitted = append(emitted, a) },
		}

		var calls atomic.Int32
		var sawSteerInSecondTurn atomic.Bool
		in := harness.QueryInput{
			Messages:     []llm.Message{llm.UserText("initial task")},
			Tools:        tool.NewRegistry(),
			Hooks:        h,
			NonStreaming: true,
		}
		deps := harness.QueryDeps{
			CallModelSync: func(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
				n := calls.Add(1)
				if n == 1 {
					// First turn produces text-only completion (no tool call).
					return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("done initial")}}, "end_turn", llm.Usage{}, nil
				}
				raw, _ := json.Marshal(req.Messages)
				if strings.Contains(string(raw), "[Live operator steer]") && strings.Contains(string(raw), "pivot to /admin endpoint") {
					sawSteerInSecondTurn.Store(true)
				}
				return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("checked /admin")}}, "end_turn", llm.Usage{}, nil
			},
		}

		var term *harness.Terminal
		for ev, err := range harness.Query(context.Background(), in, deps) {
			if err != nil {
				t.Fatal(err)
			}
			if ev.Kind == harness.KindResult && ev.Terminal != nil {
				term = ev.Terminal
			}
		}
		if calls.Load() != 2 {
			t.Fatalf("model calls = %d, want 2 (text-only turn should have been continued by steer)", calls.Load())
		}
		if !sawSteerInSecondTurn.Load() {
			t.Fatal("second turn did not receive [Live operator steer] instruction")
		}
		if term == nil || term.Reason != harness.ReasonCompleted || term.Text != "checked /admin" {
			t.Fatalf("unexpected terminal result: %+v", term)
		}
		if len(emitted) != 1 || emitted[0].Kind != "system" {
			t.Fatalf("expected 1 confirmation activity, got %+v", emitted)
		}
	})

	t.Run("Stop respects inner prevent, cancelled ctx, and canSteer=false", func(t *testing.T) {
		e := NewEngine(nil)
		_, cancel := context.WithCancelCause(context.Background())
		e.registerWork(12, cancel)
		defer func() { _, complete := e.detachWork(12); complete(nil) }()
		if err := e.SteerWorkFrom(12, "operator", "keep me queued"); err != nil {
			t.Fatal(err)
		}

		// Inner prevent=true must not drain steerBox.
		hPrevent := steerHooks{
			inner:    fakeHooks{prevent: true, msg: "halted"},
			drain:    func() (steerItem, bool) { return e.drainSteer(12) },
			canSteer: func() bool { return true },
		}
		prevent, blocking, msg := hPrevent.Stop(context.Background(), []llm.Message{llm.UserText("x")})
		if !prevent || len(blocking) != 0 || msg != "halted" {
			t.Fatalf("expected inner prevent honored: prevent=%v blocking=%v msg=%q", prevent, blocking, msg)
		}

		// Cancelled ctx must not drain steerBox.
		cctx, ccancel := context.WithCancel(context.Background())
		ccancel()
		hNormal := steerHooks{
			inner:    fakeHooks{},
			drain:    func() (steerItem, bool) { return e.drainSteer(12) },
			canSteer: func() bool { return true },
		}
		prevent, blocking, _ = hNormal.Stop(cctx, []llm.Message{llm.UserText("x")})
		if prevent || len(blocking) != 0 {
			t.Fatalf("cancelled ctx must not inject steer: prevent=%v blocking=%v", prevent, blocking)
		}

		// canSteer=false (paused/settling/deleting/terminal) must not drain steerBox.
		hBlocked := steerHooks{
			inner:    fakeHooks{},
			drain:    func() (steerItem, bool) { return e.drainSteer(12) },
			canSteer: func() bool { return false },
		}
		prevent, blocking, _ = hBlocked.Stop(context.Background(), []llm.Message{llm.UserText("x")})
		if prevent || len(blocking) != 0 {
			t.Fatalf("canSteer=false must not inject steer: prevent=%v blocking=%v", prevent, blocking)
		}

		// Item must still be queued in steerBox until detached.
		if _, undelivered, complete := e.detachWorkAndDrain(12); len(undelivered) != 1 {
			complete(nil)
			t.Fatalf("expected 1 undelivered item preserved, got %+v", undelivered)
		} else {
			complete(nil)
		}
	})
}

func steerHTTPRequest(h http.Handler, token, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSteerWorkerHTTPAndGuards(t *testing.T) {
	m := backportTestManager(t)
	td := t.TempDir()
	s := New(context.Background(), m, td, td, td)
	h := s.Handler()
	token, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}

	task, err := m.CreateTask("Worker Steer Test", "Test live operator steering", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	taskIDInt, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.pg.DeleteTask(taskIDInt) })

	runningID, err := task.Store.AddNode(db.KindIntent, map[string]any{"summary": "Running worker"}, 1, "running", "work#1", nil)
	if err != nil {
		t.Fatal(err)
	}
	pausedID, err := task.Store.AddNode(db.KindIntent, map[string]any{"summary": "Paused worker"}, 1, "paused", "work#1", nil)
	if err != nil {
		t.Fatal(err)
	}
	doneID, err := task.Store.AddNode(db.KindIntent, map[string]any{"summary": "Done worker"}, 1, "done", "work#1", nil)
	if err != nil {
		t.Fatal(err)
	}
	goalID, err := task.Store.AddGoal(map[string]any{"text": "Goal"}, "human")
	if err != nil {
		t.Fatal(err)
	}

	steerPath := func(iid int64) string {
		return fmt.Sprintf("/api/tasks/%s/intents/%d/steer", task.ID, iid)
	}

	// Strict ordering invariant: DB state is running, but work[runningID] is not registered -> 409 and zero orphan activity.
	rec := steerHTTPRequest(h, token, http.MethodPost, steerPath(runningID), `{"message":"orphan check","request_id":"req-orphan"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("running intent with no live work = %d (%s), want 409", rec.Code, rec.Body.String())
	}
	acts, _, err := task.Store.ActivityPage(db.ActivitySessionFilter{NodeID: &runningID}, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(acts) != 0 {
		t.Fatalf("expected 0 orphan activities on 409, got %+v", acts)
	}

	// Register live work on runningID.
	_, workCancel := context.WithCancelCause(context.Background())
	s.engine.registerWork(runningID, workCancel)
	t.Cleanup(func() { _, complete := s.engine.detachWork(runningID); complete(nil) })

	// 200 OK on live running worker + visible steer activity emitted.
	rec = steerHTTPRequest(h, token, http.MethodPost, steerPath(runningID), `{"message":"focus on /login","request_id":"steer-1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("live steer = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var okBody struct {
		ID        int64  `json:"id"`
		State     string `json:"state"`
		Accepted  bool   `json:"accepted"`
		Mode      string `json:"mode"`
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &okBody); err != nil {
		t.Fatal(err)
	}
	if okBody.ID != runningID || okBody.State != "running" || !okBody.Accepted || okBody.Mode != "steer" || okBody.RequestID != "steer-1" {
		t.Fatalf("unexpected steer response: %+v", okBody)
	}

	// Idempotent retry returns 200 OK without duplicating steerBox or activity rows.
	rec = steerHTTPRequest(h, token, http.MethodPost, steerPath(runningID), `{"message":"focus on /login","request_id":"steer-1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("idempotent retry = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	acts, _, err = task.Store.ActivityPage(db.ActivitySessionFilter{NodeID: &runningID}, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(acts) != 1 || acts[0].Kind != "steer" || acts[0].Worker != "user" || acts[0].Summary != "focus on /login" {
		t.Fatalf("expected exactly 1 steer activity, got %+v", acts)
	}
	item, ok := s.engine.drainSteer(runningID)
	if !ok || item.Source != "operator" || item.Message != "focus on /login" {
		t.Fatalf("unexpected steerBox item: %+v ok=%v", item, ok)
	}
	if _, stillQueued := s.engine.drainSteer(runningID); stillQueued {
		t.Fatal("idempotent retry double-queued into steerBox")
	}

	// Reusing request_id with different message returns 409.
	rec = steerHTTPRequest(h, token, http.MethodPost, steerPath(runningID), `{"message":"different text","request_id":"steer-1"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("reused request_id different message = %d (%s), want 409", rec.Code, rec.Body.String())
	}

	// Omitted request_id generates a server request_id and returns 200 OK.
	rec = steerHTTPRequest(h, token, http.MethodPost, steerPath(runningID), `{"message":"also check /api"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("omitted request_id = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &okBody); err != nil || okBody.RequestID == "" {
		t.Fatalf("expected generated request_id, got %+v (%v)", okBody, err)
	}
	_, _ = s.engine.drainSteer(runningID)

	// Validation checks: empty, >4000 runes, invalid request_id, >64 KiB body.
	if r := steerHTTPRequest(h, token, http.MethodPost, steerPath(runningID), `{"message":"   ","request_id":"r1"}`); r.Code != http.StatusBadRequest {
		t.Fatalf("empty message = %d, want 400", r.Code)
	}
	if r := steerHTTPRequest(h, token, http.MethodPost, steerPath(runningID), fmt.Sprintf(`{"message":%q,"request_id":"r2"}`, strings.Repeat("a", 4001))); r.Code != http.StatusBadRequest {
		t.Fatalf("overlong message = %d, want 400", r.Code)
	}
	if r := steerHTTPRequest(h, token, http.MethodPost, steerPath(runningID), `{"message":"ok","request_id":"bad/id"}`); r.Code != http.StatusBadRequest {
		t.Fatalf("bad request_id = %d, want 400", r.Code)
	}
	if r := steerHTTPRequest(h, token, http.MethodPost, steerPath(runningID), fmt.Sprintf(`{"message":%q}`, strings.Repeat("x", maxWorkerMessageBytes+100))); r.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize body = %d, want 413", r.Code)
	}

	// 404 / 409 state checks.
	if r := steerHTTPRequest(h, token, http.MethodPost, "/api/tasks/999999/intents/1/steer", `{"message":"hi"}`); r.Code != http.StatusNotFound {
		t.Fatalf("missing task = %d, want 404", r.Code)
	}
	if r := steerHTTPRequest(h, token, http.MethodPost, steerPath(999999), `{"message":"hi"}`); r.Code != http.StatusNotFound {
		t.Fatalf("missing intent = %d, want 404", r.Code)
	}
	if r := steerHTTPRequest(h, token, http.MethodPost, steerPath(goalID), `{"message":"hi"}`); r.Code != http.StatusConflict {
		t.Fatalf("non-intent = %d, want 409", r.Code)
	}
	if r := steerHTTPRequest(h, token, http.MethodPost, steerPath(pausedID), `{"message":"hi"}`); r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "paused") {
		t.Fatalf("paused intent = %d (%s), want 409 mentioning paused", r.Code, r.Body.String())
	}
	if r := steerHTTPRequest(h, token, http.MethodPost, steerPath(doneID), `{"message":"hi"}`); r.Code != http.StatusConflict {
		t.Fatalf("done intent = %d (%s), want 409", r.Code, r.Body.String())
	}

	// Deleting task barrier rejects both steerWorker and sendWorkerMessage with 409.
	if !s.engine.BeginDelete(task.ID) {
		t.Fatal("BeginDelete failed")
	}
	defer s.engine.AbortDelete(task.ID, false)
	if r := steerHTTPRequest(h, token, http.MethodPost, steerPath(runningID), `{"message":"while deleting","request_id":"del-1"}`); r.Code != http.StatusConflict {
		t.Fatalf("steer while deleting = %d (%s), want 409", r.Code, r.Body.String())
	}
	msgPath := fmt.Sprintf("/api/tasks/%s/intents/%d/messages", task.ID, pausedID)
	if r := steerHTTPRequest(h, token, http.MethodPost, msgPath, `{"message":"while deleting","request_id":"del-2"}`); r.Code != http.StatusConflict {
		t.Fatalf("sendWorkerMessage while deleting = %d (%s), want 409", r.Code, r.Body.String())
	}
}

func TestRunIntentEmitsUndeliveredSteerWarningOnPause(t *testing.T) {
	m := backportTestManager(t)
	e := NewEngine(m)
	task, err := m.CreateTask("Undelivered steer test", "Verify warning on pause", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	taskIDInt, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.pg.DeleteTask(taskIDInt) })

	iid, err := task.Store.AddNode(db.KindIntent, map[string]any{"summary": "Worker task"}, 1, "running", "work#1", nil)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := task.Store.GetNode(iid)
	if err != nil || intent == nil {
		t.Fatalf("GetNode(%d) = %+v, %v", iid, intent, err)
	}

	started := make(chan struct{}, 1)
	prov := retestProvider{complete: func(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return llm.Message{}, "", llm.Usage{}, ctx.Err()
	}}
	txStore := transcript.NewStore(t.TempDir())
	w := agent.NewWorker(prov, "test-model", t.TempDir(), txStore, 10000, 4)
	w.SetNonStreaming(func() bool { return true })

	done := make(chan bool, 1)
	go func() {
		done <- e.runIntent(context.Background(), task, "work#1", w, intent, "", "")
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not start model call")
	}

	if err := e.SteerWorkFrom(iid, "operator", "never delivered steer"); err != nil {
		t.Fatalf("SteerWorkFrom failed: %v", err)
	}
	if err := e.ControlWork(context.Background(), iid, "pause"); err != nil {
		t.Fatalf("ControlWork(pause) failed: %v", err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runIntent did not exit")
	}

	acts, _, err := task.Store.ActivityPage(db.ActivitySessionFilter{NodeID: &iid}, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	foundWarning := false
	for _, a := range acts {
		if a.Kind == "system" && a.IsError && strings.Contains(a.Summary, "Queued steering was not delivered") {
			foundWarning = true
		}
	}
	if !foundWarning {
		t.Fatalf("expected undelivered steering warning activity in intent #%d transcript, got %+v", iid, acts)
	}
}
