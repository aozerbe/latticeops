package agent

import (
	"context"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/aozerbe/latticeops/db"
)

// RunInfo identifies WHICH run a tool call belongs to. Tool assembly only receives
// (ctx, agentKey) — the task/exploration ids live in the caller's arguments, not the
// ctx — so anything wired at assembly time (currently the Skill ledger in
// server/assembly.go) has no way to attribute a call to a task. Each run attaches
// its own RunInfo before calling AugmentTools; the wiring closure reads it once and
// captures it, so per-run attribution stays correct without threading parameters
// through the tool layer. Same pattern as TaskClock (see taskclock.go).
//
// Zero value = attribution unknown; every consumer must treat it as optional.
type RunInfo struct {
	TaskID        int64                              // task registry id; 0 for non-task runs (chat sessions)
	ExplorationID int64                              // exploration id; 0 when unknown
	IntentID      int64                              // worker's intent node; 0 for planner/mainagent/chat
	SessionID     string                             // chat conversation id; empty for task runs
	ToolWrap      func(actool.CoreTool) actool.CoreTool // optional per-session tool wrapper (e.g. VPN guard)
}

func resolveToolWrap(ctx context.Context) func(actool.CoreTool) actool.CoreTool {
	if ctx != nil {
		if ri := RunInfoFrom(ctx); ri.ToolWrap != nil {
			return ri.ToolWrap
		}
	}
	return WrapTool
}

// explorationID reads a store's exploration id, tolerating a nil store (planner and
// worker runs can be driven without one in tests).
func explorationID(ts *db.ExplorationStore) int64 {
	if ts == nil {
		return 0
	}
	return ts.ID()
}

type runInfoKey struct{}

// WithRunInfo attaches run attribution to ctx.
func WithRunInfo(ctx context.Context, ri RunInfo) context.Context {
	return context.WithValue(ctx, runInfoKey{}, ri)
}

// RunInfoFrom reads the RunInfo (zero value if none attached).
func RunInfoFrom(ctx context.Context) RunInfo {
	if v, ok := ctx.Value(runInfoKey{}).(RunInfo); ok {
		return v
	}
	return RunInfo{}
}

// TaskContext carries task engagement metadata and workspace context across
// prompt builders and tool execution without breaking existing signatures.
type TaskContext struct {
	TaskKind      string
	SourceDir     string
	WorkspacePath string
}

type taskContextKey struct{}

// WithTaskContext attaches task engagement and workspace metadata to ctx.
func WithTaskContext(ctx context.Context, tc TaskContext) context.Context {
	return context.WithValue(ctx, taskContextKey{}, tc)
}

// TaskContextFrom reads the TaskContext attached to ctx (zero value if unset).
func TaskContextFrom(ctx context.Context) TaskContext {
	if ctx == nil {
		return TaskContext{}
	}
	if v, ok := ctx.Value(taskContextKey{}).(TaskContext); ok {
		return v
	}
	return TaskContext{}
}
