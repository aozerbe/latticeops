package server

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/guard"
	"github.com/aozerbe/latticeops/intercept"
	"github.com/aozerbe/latticeops/internal/dbtest"
	"github.com/aozerbe/latticeops/locale"
)

func TestMainAgentKillWorkWiringAndExecution(t *testing.T) {
	ts := agent.NewToolSet(nil, "human")
	found := false
	for _, tl := range ts.MainAgentTools() {
		if tl.Name() == "kill_work" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("MainAgentTools() does not include kill_work")
	}

	dsn := dbtest.DSN(t)
	pg, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer pg.Close()

	m := backportTestManager(t)
	td := t.TempDir()
	s := New(context.Background(), m, td, td, td)

	// Verify seedMainAgentKillWorkBinding ensures mainagent is bound to kill_work.
	row, err := s.m.pg.GetTool("kill_work")
	if err != nil || row == nil {
		t.Fatalf("kill_work tool row missing: %v", err)
	}
	if !contains(row.Agents, "mainagent") {
		t.Fatalf("kill_work agents = %v, want mainagent included", row.Agents)
	}

	task, err := m.CreateTask("kill_work wiring", "test MainAgent kill_work", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	tid, _ := strconv.ParseInt(task.ID, 10, 64)
	t.Cleanup(func() { _ = m.pg.DeleteTask(tid) })

	// Verify server/task_llm.go wires SetKillWork on MainAgent bundle.
	bundle := s.agentsForTask(task)
	if bundle == nil || bundle.main == nil {
		t.Fatal("agentsForTask returned nil mainagent")
	}

	intentID, err := task.Store.AddIntent(map[string]any{"summary": "running worker"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	workCtx, cancel := context.WithCancelCause(context.Background())
	s.engine.registerWork(intentID, cancel)
	defer func() { _, complete := s.engine.detachWork(intentID); complete(nil) }()

	// Simulate MainAgent's ToolSet wired with s.engine.KillWork.
	mainTS := agent.NewToolSet(task.Store, "human")
	var killTool = mainTS.PlannerTools() // locate kill_work via MainAgentTools
	var kwName string
	_ = killTool
	for _, tl := range mainTS.MainAgentTools() {
		if tl.Name() == "kill_work" {
			kwName = tl.Name()
		}
	}
	if kwName != "kill_work" {
		t.Fatal("kill_work missing from MainAgentTools")
	}
	// Verify MainAgent.SetKillWork wires KillWork and cancels the target work.
	bundle.main.SetKillWork(s.engine.KillWork)
	if err := s.engine.KillWork(intentID); err != nil {
		t.Fatalf("KillWork failed: %v", err)
	}
	if workCtx.Err() == nil {
		t.Fatal("KillWork did not cancel workCtx")
	}
}

func TestReporterParallelCapMigration(t *testing.T) {
	s, pg := reporterStartupFixture(t)
	s.seedOrchestrationTools()

	a, err := pg.GetAgentByKey("reporter")
	if err != nil || a == nil {
		t.Fatalf("reporter agent missing: %+v err=%v", a, err)
	}
	if a.TriggerMaxParallel != 2 {
		t.Fatalf("fresh reporter TriggerMaxParallel = %d, want 2", a.TriggerMaxParallel)
	}

	// Simulate an existing DB seeded under v1 with TriggerMaxParallel = 5 and without v2 flag.
	if err := pg.SetAgentTriggerBehavior("reporter", "parallel", "none", 5); err != nil {
		t.Fatal(err)
	}
	if err := pg.SetSetting("reporter_parallel_cap_v2", "false"); err != nil {
		t.Fatal(err)
	}
	s.capReporterParallelism()
	a, err = pg.GetAgentByKey("reporter")
	if err != nil || a == nil {
		t.Fatal(err)
	}
	if a.TriggerMaxParallel != 2 {
		t.Fatalf("migrated reporter TriggerMaxParallel = %d, want 2", a.TriggerMaxParallel)
	}

	// Subsequent user customization must be preserved across restarts.
	if err := pg.SetAgentTriggerBehavior("reporter", "parallel", "none", 4); err != nil {
		t.Fatal(err)
	}
	s.capReporterParallelism()
	a, err = pg.GetAgentByKey("reporter")
	if err != nil || a == nil {
		t.Fatal(err)
	}
	if a.TriggerMaxParallel != 4 {
		t.Fatalf("user-customized TriggerMaxParallel overwritten: got %d, want 4", a.TriggerMaxParallel)
	}
}

func TestPerTaskDeletionAllowlistOverride(t *testing.T) {
	dsn := dbtest.DSN(t)
	pg, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer pg.Close()

	ic := intercept.New(pg)
	g := guard.NewWithInterceptor(ic)

	// Task without allowlist: [Built-in] Deletion endpoints blocks Gruyere /deletesnippet.
	taskNoAllow, err := pg.CreateTask("no-allow", "test default deletion block", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.DeleteTask(taskNoAllow.ID) })

	ctxDenied := intercept.WithTaskContext(context.Background(), strconv.FormatInt(taskNoAllow.ID, 10), "work#1", nil)
	bashGruyere, _ := json.Marshal(map[string]any{
		"command": "curl -s 'https://google-gruyere.appspot.com/601949435913458522610024741852684178428/deletesnippet?index=0'",
	})
	block, msg, _ := g.Hooks().PreToolUse(ctxDenied, "Bash", bashGruyere)
	if !block || !strings.Contains(msg, "LatticeOps platform control") {
		t.Fatalf("expected [Built-in] Deletion endpoints to block without task allowlist, got block=%v msg=%q", block, msg)
	}

	// Task with explicit fuzzy_url allowlist for /deletesnippet: allowed!
	taskAllow, err := pg.CreateTaskWithOptions("with-allow", "test deletion allowlist", db.TaskCreateOptions{
		InterceptRules: []db.TaskInterceptRuleInput{
			{Enabled: true, Action: "allow", Kind: "fuzzy_url", Pattern: "/deletesnippet", Note: "Allow Gruyere sandbox /deletesnippet"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.DeleteTask(taskAllow.ID) })

	ctxAllowed := intercept.WithTaskContext(context.Background(), strconv.FormatInt(taskAllow.ID, 10), "work#1", nil)
	block, msg, _ = g.Hooks().PreToolUse(ctxAllowed, "Bash", bashGruyere)
	if block {
		t.Fatalf("expected task allowlist to permit /deletesnippet, got block=%v msg=%q", block, msg)
	}

	// Chained command calling BOTH /deletesnippet AND /api/users/delete must still be blocked!
	bashMixed, _ := json.Marshal(map[string]any{
		"command": "curl -s 'https://google-gruyere.appspot.com/123/deletesnippet?index=0' && curl -s 'https://example.invalid/api/users/delete?id=1'",
	})
	block, _, _ = g.Hooks().PreToolUse(ctxAllowed, "Bash", bashMixed)
	if !block {
		t.Fatal("expected mixed command containing unallowed /api/users/delete to remain blocked")
	}

	// Chained command calling BOTH /deletesnippet AND /deleteaccount must still be blocked.
	bashMixedAccount, _ := json.Marshal(map[string]any{
		"command": "curl -s 'https://google-gruyere.appspot.com/123/deletesnippet?index=0' && curl -s 'https://google-gruyere.appspot.com/123/deleteaccount'",
	})
	block, _, _ = g.Hooks().PreToolUse(ctxAllowed, "Bash", bashMixedAccount)
	if !block {
		t.Fatal("expected mixed command containing unallowed /deleteaccount to remain blocked")
	}

	// Query-string / fragment / path-traversal / nested shell -c embedding /deletesnippet must NOT allow /deleteaccount.
	for _, cmd := range []string{
		"curl -s 'https://google-gruyere.appspot.com/123/deleteaccount?ref=/deletesnippet'",
		"curl -s 'https://google-gruyere.appspot.com/123/deleteaccount#/deletesnippet'",
		"curl -s 'https://google-gruyere.appspot.com/123/deletesnippet/../../deleteaccount'",
		"curl -s 'https://google-gruyere.appspot.com/123/deletesnippet/%2e%2e/deleteaccount'",
		"bash -c 'curl -s https://google-gruyere.appspot.com/123/deleteaccount'",
		"sh -c \"bash -c 'curl -s https://google-gruyere.appspot.com/123/deleteaccount'\"",
		"eval 'curl -s https://google-gruyere.appspot.com/123/deleteaccount'",
	} {
		payload, _ := json.Marshal(map[string]any{"command": cmd})
		block, _, _ = g.Hooks().PreToolUse(ctxAllowed, "Bash", payload)
		if !block {
			t.Errorf("expected [Built-in] Deletion endpoints to block evasion command %q", cmd)
		}
	}

	// Broad domain allowlist alone must NOT bypass [Built-in] Deletion endpoints.
	taskDomainOnly, err := pg.CreateTaskWithOptions("domain-only", "domain allowlist must not bypass deletion", db.TaskCreateOptions{
		InterceptRules: []db.TaskInterceptRuleInput{
			{Enabled: true, Action: "allow", Kind: "fuzzy_domain", Pattern: "google-gruyere.appspot.com", Note: "Domain scope"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.DeleteTask(taskDomainOnly.ID) })
	ctxDomainOnly := intercept.WithTaskContext(context.Background(), strconv.FormatInt(taskDomainOnly.ID, 10), "work#1", nil)
	block, _, _ = g.Hooks().PreToolUse(ctxDomainOnly, "Bash", bashGruyere)
	if !block {
		t.Fatal("domain-level allowlist must not bypass [Built-in] Deletion endpoints")
	}
}

func TestGetWorkerTraceTailAndOffsetAndPauseCompletion(t *testing.T) {
	m := backportTestManager(t)
	task, err := m.CreateTask("trace-and-pause", "verify trace tail and pause completion", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	tid, _ := strconv.ParseInt(task.ID, 10, 64)
	t.Cleanup(func() { _ = m.pg.DeleteTask(tid) })

	intentID, err := task.Store.AddIntent(map[string]any{"summary": "long worker"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 20; i++ {
		if _, err := task.Store.AppendActivity(db.Activity{
			NodeID:  &intentID,
			Worker:  "work#1",
			Kind:    "tool_use",
			Tool:    "Bash",
			Summary: fmt.Sprintf("step-%02d", i),
		}); err != nil {
			t.Fatal(err)
		}
	}

	ts := agent.NewToolSet(task.Store, "human")
	res, err := ts.GetWorkerTraceTool().Call(context.Background(), []byte(fmt.Sprintf(`{"intent_id":%d,"limit":5}`, intentID)), nil)
	if err != nil || res.IsError {
		t.Fatalf("get_worker_trace default tail failed: res=%+v err=%v", res, err)
	}
	var out struct {
		Order string           `json:"order"`
		Steps []map[string]any `json:"steps"`
	}
	if err := json.Unmarshal([]byte(res.Flatten()), &out); err != nil {
		t.Fatal(err)
	}
	if out.Order != "tail" || len(out.Steps) != 5 {
		t.Fatalf("unexpected default trace output: %+v", out)
	}
	if out.Steps[0]["summary"] != "step-16" || out.Steps[4]["summary"] != "step-20" {
		t.Fatalf("default tail did not return newest 5 in chronological order: %+v", out.Steps)
	}

	// Head mode check.
	resHead, err := ts.GetWorkerTraceTool().Call(context.Background(), []byte(fmt.Sprintf(`{"intent_id":%d,"limit":3,"order":"head"}`, intentID)), nil)
	if err != nil || resHead.IsError {
		t.Fatalf("get_worker_trace head failed: res=%+v err=%v", resHead, err)
	}
	if err := json.Unmarshal([]byte(resHead.Flatten()), &out); err != nil {
		t.Fatal(err)
	}
	if out.Order != "head" || len(out.Steps) != 3 || out.Steps[0]["summary"] != "step-01" || out.Steps[2]["summary"] != "step-03" {
		t.Fatalf("head mode mismatch: %+v", out)
	}

	// Pause-aware goalless check: paused intent must keep HasOpenOrPausedIntent true.
	if err := task.Store.SetIntentState(intentID, "paused"); err != nil {
		t.Fatal(err)
	}
	if open, _ := task.Store.HasOpenGoal(); open {
		t.Fatal("expected no open goals")
	}
	if active, _ := task.Store.HasOpenOrPausedIntent(); !active {
		t.Fatal("paused intent must keep HasOpenOrPausedIntent true")
	}
	if err := task.Store.SetIntentState(intentID, "done"); err != nil {
		t.Fatal(err)
	}
	if active, _ := task.Store.HasOpenOrPausedIntent(); active {
		t.Fatal("done intent should yield HasOpenOrPausedIntent=false")
	}
}

type fakePlannerKillProvider struct {
	intentID int64
	step     int
}

func (p *fakePlannerKillProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(func(llm.StreamEvent, error) bool) {}
}

func (p *fakePlannerKillProvider) Complete(_ context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.step++
	if p.step == 1 {
		return llm.Message{
			Role: llm.RoleAssistant,
			Content: []llm.ContentBlock{{
				Type:  llm.BlockToolUse,
				ID:    "kill-1",
				Name:  "kill_work",
				Input: json.RawMessage(fmt.Sprintf(`{"intent_id":%d}`, p.intentID)),
			}},
		}, "tool_use", llm.Usage{}, nil
	}
	return llm.Message{
		Role:    llm.RoleAssistant,
		Content: []llm.ContentBlock{llm.TextBlock("Steered active worker to wrap up.")},
	}, "end_turn", llm.Usage{}, nil
}

func TestPlannerKillWorkSoftensPrematureKillWhenActive(t *testing.T) {
	m := backportTestManager(t)
	e := NewEngine(m)
	task, err := m.CreateTask("soft-kill", "test premature planner kill softening", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	tid, _ := strconv.ParseInt(task.ID, 10, 64)
	t.Cleanup(func() { _ = m.pg.DeleteTask(tid) })

	intentID, err := task.Store.AddIntent(map[string]any{"summary": "active verification"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Store.AppendActivity(db.Activity{
		NodeID:  &intentID,
		Worker:  "work#3",
		Kind:    "tool_use",
		Tool:    "Bash",
		Summary: "verifying XSS payload",
	}); err != nil {
		t.Fatal(err)
	}

	workCtx, workCancel := context.WithCancelCause(context.Background())
	e.registerWork(intentID, workCancel)
	defer func() { _, complete := e.detachWork(intentID); complete(nil) }()

	workDir := t.TempDir()
	prov := &fakePlannerKillProvider{intentID: intentID}
	pl := agent.NewPlanner(prov, "fake-planner", workDir, transcript.NewStore(filepath.Join(workDir, "tx")), 0, 4)
	pl.SetKillWork(e.KillWork)
	pl.SetSteerWork(e.SteerWork)
	pl.SetNonStreaming(func() bool { return true })

	_, _, err = pl.Plan(locale.WithLang(context.Background(), locale.En), tid, m.assets, task.Store, "verify XSS", nil, func(db.Activity) {})
	if err != nil {
		t.Fatalf("pl.Plan failed: %v", err)
	}
	if workCtx.Err() != nil {
		t.Fatalf("premature planner kill should soften to steer instead of cancelling workCtx immediately: %v", context.Cause(workCtx))
	}
	item, ok := e.peekSteer(intentID)
	if !ok || item.Source != "planner" || !strings.Contains(strings.ToLower(item.Message), "wrap-up") {
		t.Fatalf("expected planner wrap-up steer queued, got ok=%v src=%q msg=%q", ok, item.Source, item.Message)
	}

	// Simulate an already-corrected worker, then invoke planner kill_work again -> must kill workCtx.
	if _, err := task.Store.AppendActivity(db.Activity{
		NodeID:  &intentID,
		Worker:  "work#3",
		Kind:    "system",
		Summary: "Applied planner correction: wrap up",
	}); err != nil {
		t.Fatal(err)
	}
	prov2 := &fakePlannerKillProvider{intentID: intentID}
	pl2 := agent.NewPlanner(prov2, "fake-planner", workDir, transcript.NewStore(filepath.Join(workDir, "tx2")), 0, 4)
	pl2.SetKillWork(e.KillWork)
	pl2.SetSteerWork(e.SteerWork)
	pl2.SetNonStreaming(func() bool { return true })
	_, _, err = pl2.Plan(locale.WithLang(context.Background(), locale.En), tid, m.assets, task.Store, "verify XSS", nil, func(db.Activity) {})
	if err != nil {
		t.Fatalf("pl2.Plan failed: %v", err)
	}
	if cause := context.Cause(workCtx); cause != agent.AbortKilledByPlanner {
		t.Fatalf("expected AbortKilledByPlanner after prior planner correction, got %v", cause)
	}
}
