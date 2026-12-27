package agent

import (
	"context"
	"encoding/json"
	"iter"
	"testing"
	"time"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/guard"
	"github.com/aozerbe/latticeops/internal/dbtest"
)

type stubHookTestProvider struct{}

func (stubHookTestProvider) Complete(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("ok")}}, "end_turn", llm.Usage{}, nil
}

func (stubHookTestProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	panic("test uses Complete")
}

func TestMasterAgentSetGuardPropagatesToolHooks(t *testing.T) {
	origAugment := ToolAugment
	t.Cleanup(func() { ToolAugment = origAugment })

	var gotKey string
	var gotHooks harness.HookRunner
	ToolAugment = func(ctx context.Context, agentKey string) ([]actool.CoreTool, DeferredInfo, func()) {
		gotKey = agentKey
		gotHooks = ToolHooksFrom(ctx)
		return nil, DeferredInfo{}, func() {}
	}

	t.Run("without_guard", func(t *testing.T) {
		gotKey = ""
		gotHooks = nil
		ma := NewMasterAgent(stubHookTestProvider{}, "fixture-model", t.TempDir(), nil, 32768)
		ma.SetNonStreaming(func() bool { return true })
		if _, err := ma.Run(t.Context(), "s-no-guard", nil, nil, "hello", 1, time.Second*5, false, MasterStreamCallbacks{}); err != nil {
			t.Fatalf("MasterAgent.Run: %v", err)
		}
		if gotKey != "master" {
			t.Fatalf("agentKey = %q, want master", gotKey)
		}
		if gotHooks != nil {
			t.Fatalf("expected nil ToolHooks when SetGuard was not called, got %v", gotHooks)
		}
	})

	t.Run("with_guard", func(t *testing.T) {
		gotKey = ""
		gotHooks = nil
		g := guard.New()
		ma := NewMasterAgent(stubHookTestProvider{}, "fixture-model", t.TempDir(), nil, 32768)
		ma.SetNonStreaming(func() bool { return true })
		ma.SetGuard(g)
		if _, err := ma.Run(t.Context(), "s-with-guard", nil, nil, "hello", 1, time.Second*5, false, MasterStreamCallbacks{}); err != nil {
			t.Fatalf("MasterAgent.Run: %v", err)
		}
		if gotKey != "master" {
			t.Fatalf("agentKey = %q, want master", gotKey)
		}
		if gotHooks == nil {
			t.Fatal("expected non-nil ToolHooks after MasterAgent.SetGuard")
		}
		block, _, _ := gotHooks.PreToolUse(t.Context(), "Bash", json.RawMessage(`{"command":"echo probe"}`))
		if block {
			t.Fatal("unexpected block from default guard")
		}
		if audit := g.Audit(); len(audit) != 1 || audit[0].Tool != "Bash" || audit[0].Command != "echo probe" {
			t.Fatalf("expected PreToolUse to record on guard.Audit, got %+v", audit)
		}
	})
}

func TestMainAgentAndPlannerSetGuardPropagatesToolHooks(t *testing.T) {
	pg, err := db.Open(dbtest.DSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()

	expID, err := pg.CreateExploration("guard hook propagation fixture", "no external calls")
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	ts := pg.Exploration(expID)

	origAugment := ToolAugment
	t.Cleanup(func() { ToolAugment = origAugment })

	var gotKey string
	var gotHooks harness.HookRunner
	ToolAugment = func(ctx context.Context, agentKey string) ([]actool.CoreTool, DeferredInfo, func()) {
		gotKey = agentKey
		gotHooks = ToolHooksFrom(ctx)
		return nil, DeferredInfo{}, func() {}
	}

	t.Run("mainagent_without_and_with_guard", func(t *testing.T) {
		gotHooks = nil
		ma := NewMainAgent(stubHookTestProvider{}, "fixture-model", t.TempDir(), nil, 32768, 1)
		ma.SetNonStreaming(func() bool { return true })
		if _, err := ma.Chat(t.Context(), expID, 0, nil, ts, "fixture goal", "hello", nil, nil, nil, nil, nil); err != nil {
			t.Fatalf("MainAgent.Chat (no guard): %v", err)
		}
		if gotKey != "mainagent" || gotHooks != nil {
			t.Fatalf("expected agentKey=mainagent and nil hooks without guard, got key=%q hooks=%v", gotKey, gotHooks)
		}

		g := guard.New()
		ma.SetGuard(g)
		if _, err := ma.Chat(t.Context(), expID, 0, nil, ts, "fixture goal", "hello", nil, nil, nil, nil, nil); err != nil {
			t.Fatalf("MainAgent.Chat (with guard): %v", err)
		}
		if gotKey != "mainagent" || gotHooks == nil {
			t.Fatalf("expected agentKey=mainagent and non-nil hooks with guard, got key=%q hooks=%v", gotKey, gotHooks)
		}
		_, _, _ = gotHooks.PreToolUse(t.Context(), "Bash", json.RawMessage(`{"command":"echo main"}`))
		if audit := g.Audit(); len(audit) != 1 || audit[0].Command != "echo main" {
			t.Fatalf("expected MainAgent PreToolUse to hit guard.Audit, got %+v", audit)
		}
	})

	t.Run("planner_without_and_with_guard", func(t *testing.T) {
		gotHooks = nil
		pl := NewPlanner(stubHookTestProvider{}, "fixture-model", t.TempDir(), nil, 32768, 1)
		pl.SetNonStreaming(func() bool { return true })
		if _, _, err := pl.Plan(t.Context(), expID, nil, ts, "fixture goal", nil, nil); err != nil {
			t.Fatalf("Planner.Plan (no guard): %v", err)
		}
		if gotKey != "planner" || gotHooks != nil {
			t.Fatalf("expected agentKey=planner and nil hooks without guard, got key=%q hooks=%v", gotKey, gotHooks)
		}

		g := guard.New()
		pl.SetGuard(g)
		if _, _, err := pl.Plan(t.Context(), expID, nil, ts, "fixture goal", nil, nil); err != nil {
			t.Fatalf("Planner.Plan (with guard): %v", err)
		}
		if gotKey != "planner" || gotHooks == nil {
			t.Fatalf("expected agentKey=planner and non-nil hooks with guard, got key=%q hooks=%v", gotKey, gotHooks)
		}
		_, _, _ = gotHooks.PreToolUse(t.Context(), "Bash", json.RawMessage(`{"command":"echo plan"}`))
		if audit := g.Audit(); len(audit) != 1 || audit[0].Command != "echo plan" {
			t.Fatalf("expected Planner PreToolUse to hit guard.Audit, got %+v", audit)
		}
	})
}
