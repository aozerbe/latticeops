package db

import (
	"context"
	"testing"
)

func TestTaskCoverageWithSourcesIncludesFindingsAndWindowTrace(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()

	task, err := d.CreateTask("coverage-findings", "verify finding anchors and trace window", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })

	assets := d.Assets()
	epConfirmed, err := assets.UpsertEndpoint(UpsertEndpointReq{URL: "http://127.0.0.1:18991/confirmed", Method: "GET"})
	if err != nil {
		t.Fatal(err)
	}
	epPending, err := assets.UpsertEndpoint(UpsertEndpointReq{URL: "http://127.0.0.1:18991/pending", Method: "GET"})
	if err != nil {
		t.Fatal(err)
	}
	epDismissed, err := assets.UpsertEndpoint(UpsertEndpointReq{URL: "http://127.0.0.1:18991/dismissed", Method: "GET"})
	if err != nil {
		t.Fatal(err)
	}
	epFalsePos, err := assets.UpsertEndpoint(UpsertEndpointReq{URL: "http://127.0.0.1:18991/falsepos", Method: "GET"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = assets.DeleteByIDs([]int64{epConfirmed, epPending, epDismissed, epFalsePos})
	})

	if _, err := assets.AddAgentScope(task.ID, "subdomain", "127.0.0.1", "test", "agent"); err != nil {
		t.Fatal(err)
	}
	store := d.Exploration(task.ExplorationID)
	intentID, err := store.AddIntent(map[string]any{"summary": "test endpoints"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Finding node without standalone row (confirmed state) -> counts as tested.
	if _, err := store.AddNode(KindFinding, map[string]any{"summary": "confirmed node"}, 9, "confirmed", "worker", []int64{epConfirmed}); err != nil {
		t.Fatal(err)
	}
	// 2. Recorded finding with standalone status='pending' and node state='confirmed' -> counts as tested.
	if _, err := store.RecordFinding(context.Background(), RecordFindingInput{
		TaskID: task.ID, ExplorationID: task.ExplorationID, IntentID: intentID,
		VulnClass: "XSS", Severity: SeverityMedium, Summary: "pending finding", Evidence: "poc",
		Worker: "worker", AssetIDs: []int64{epPending},
	}); err != nil {
		t.Fatal(err)
	}
	// 3. Dismissed finding node -> NOT tested.
	if _, err := store.AddNode(KindFinding, map[string]any{"summary": "dismissed node"}, 9, "dismissed", "worker", []int64{epDismissed}); err != nil {
		t.Fatal(err)
	}
	// 4. Standalone finding marked false_positive -> NOT tested.
	recFP, err := store.RecordFinding(context.Background(), RecordFindingInput{
		TaskID: task.ID, ExplorationID: task.ExplorationID, IntentID: intentID,
		VulnClass: "XSS", Severity: SeverityLow, Summary: "fp finding", Evidence: "poc",
		Worker: "worker", AssetIDs: []int64{epFalsePos},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE findings SET status='false_positive' WHERE id=$1`, recFP.FindingID); err != nil {
		t.Fatal(err)
	}

	cov, err := assets.TaskCoverageWithSources(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cov.Tested != 2 {
		t.Fatalf("TaskCoverageWithSources Tested = %d, want 2 (confirmed + pending findings); cov=%+v", cov.Tested, cov)
	}
	if cov.Denominator != 4 {
		t.Fatalf("TaskCoverageWithSources Denominator = %d, want 4; cov=%+v", cov.Denominator, cov)
	}

	untested, total, err := assets.ListUntestedAssetsWithSources(task.ID, "endpoint", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(untested) != 2 {
		t.Fatalf("ListUntestedAssetsWithSources = (total=%d, len=%d), want 2", total, len(untested))
	}

	// Verify ActivityTraceWindow head/tail/offset + HasOpenOrPausedIntent + explorations.status sync.
	for i := 1; i <= 20; i++ {
		if _, err := store.AppendActivity(Activity{
			NodeID:  &intentID,
			Worker:  "work#1",
			Kind:    "tool_use",
			Tool:    "Bash",
			Summary: string(rune('a'+((i-1)%26))) + " step",
		}); err != nil {
			t.Fatal(err)
		}
	}
	tail, err := store.ActivityTraceWindow(intentID, 5, 0, true)
	if err != nil || len(tail) != 5 {
		t.Fatalf("tail trace = (%d, %v), want 5", len(tail), err)
	}
	for i := 1; i < len(tail); i++ {
		if tail[i].ID <= tail[i-1].ID {
			t.Fatalf("tail trace not chronological: %+v", tail)
		}
	}
	head, err := store.ActivityTrace(intentID, 5)
	if err != nil || len(head) != 5 {
		t.Fatalf("head trace = (%d, %v), want 5", len(head), err)
	}
	if tail[0].ID <= head[len(head)-1].ID {
		t.Fatalf("tail[0].ID=%d should be > head[4].ID=%d", tail[0].ID, head[len(head)-1].ID)
	}
	tailOffset, err := store.ActivityTraceWindow(intentID, 5, 5, true)
	if err != nil || len(tailOffset) != 5 || tailOffset[len(tailOffset)-1].ID >= tail[0].ID {
		t.Fatalf("tail offset window invalid: offset=%+v tail=%+v err=%v", tailOffset, tail, err)
	}

	// Pause-aware intent check.
	if err := store.SetIntentState(intentID, "paused"); err != nil {
		t.Fatal(err)
	}
	if active, err := store.HasActiveIntent(); err != nil || active {
		t.Fatalf("HasActiveIntent with only paused = (%v, %v), want (false, nil)", active, err)
	}
	if openOrPaused, err := store.HasOpenOrPausedIntent(); err != nil || !openOrPaused {
		t.Fatalf("HasOpenOrPausedIntent with paused = (%v, %v), want (true, nil)", openOrPaused, err)
	}

	// explorations.status sync in SetStatus / SetTerminalStatusGuarded.
	if won, err := d.SetTerminalStatusGuarded(task.ID, "done"); err != nil || !won {
		t.Fatalf("SetTerminalStatusGuarded(done) = (%v, %v), want (true, nil)", won, err)
	}
	var expStatus string
	if err := d.QueryRow(`SELECT status FROM explorations WHERE id=$1`, task.ExplorationID).Scan(&expStatus); err != nil {
		t.Fatal(err)
	}
	if expStatus != "achieved" {
		t.Fatalf("explorations.status after done = %q, want 'achieved'", expStatus)
	}
	if err := d.SetStatus(task.ID, "running"); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT status FROM explorations WHERE id=$1`, task.ExplorationID).Scan(&expStatus); err != nil {
		t.Fatal(err)
	}
	if expStatus != "open" {
		t.Fatalf("explorations.status after running = %q, want 'open'", expStatus)
	}
	if err := d.SetStatus(task.ID, "timeout"); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT status FROM explorations WHERE id=$1`, task.ExplorationID).Scan(&expStatus); err != nil {
		t.Fatal(err)
	}
	if expStatus != "failed" {
		t.Fatalf("explorations.status after timeout = %q, want 'failed'", expStatus)
	}

	// Edge cases: empty trace, limit=0, offset > total.
	emptyIntentID, err := store.AddIntent(map[string]any{"summary": "empty trace"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	emptyWin, err := store.ActivityTraceWindow(emptyIntentID, 0, 0, true)
	if err != nil || len(emptyWin) != 0 {
		t.Fatalf("empty ActivityTraceWindow = (%d, %v), want (0, nil)", len(emptyWin), err)
	}
	zeroLimitWin, err := store.ActivityTraceWindow(intentID, 0, 0, true)
	if err != nil || len(zeroLimitWin) != 20 {
		t.Fatalf("limit=0 ActivityTraceWindow = (%d, %v), want (20, nil)", len(zeroLimitWin), err)
	}
	beyondWin, err := store.ActivityTraceWindow(intentID, 5, 100, true)
	if err != nil || len(beyondWin) != 0 {
		t.Fatalf("offset>total ActivityTraceWindow = (%d, %v), want (0, nil)", len(beyondWin), err)
	}

	// All valid tasks.status values map cleanly to explorations.status CHECK ('open','achieved','failed').
	expectedExp := map[string]string{
		"created": "open",
		"running": "open",
		"paused":  "open",
		"done":    "achieved",
		"failed":  "failed",
		"timeout": "failed",
	}
	for taskStatus, wantExp := range expectedExp {
		if err := d.SetStatus(task.ID, taskStatus); err != nil {
			t.Fatalf("SetStatus(%q) failed: %v", taskStatus, err)
		}
		if err := d.QueryRow(`SELECT status FROM explorations WHERE id=$1`, task.ExplorationID).Scan(&expStatus); err != nil {
			t.Fatal(err)
		}
		if expStatus != wantExp {
			t.Fatalf("explorations.status after %q = %q, want %q", taskStatus, expStatus, wantExp)
		}
	}
}
