package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/aozerbe/latticeops/locale"
	"log"
	"runtime/debug"

	"github.com/Autumn-27/norma/harness"
	actool "github.com/Autumn-27/norma/tool"
)

// DeferredInfo carries the deferred-tools wiring an agent needs to build its
// Options: the MCP tool names whose schemas are withheld, the subset listed in the
// global system-prompt block (non-skill-gated), and the shared session unlock set.
// UnlockSkill unlocks a named skill's MCPs — hosts call it to rebuild the unlock set
// from history on a resumed session (design doc C2).
type DeferredInfo struct {
	FindingGuidance string            // derived from the final permitted tools, including DB overrides
	MCPBlock        string            // compact <mcp-code-mode> prompt block for visible MCP servers
	Deferred        []string          // non-MCP deferred tool names (schema withheld)
	GlobalNames     []string          // non-MCP deferred names to list in the system-prompt block
	Unlock          *actool.UnlockSet // shared call-gate; nil when no MCP or deferred tools
	UnlockSkill     func(skillName string)
	// InjectSkills are visible skills whose instruction bodies get injected into
	// the agent's system prompt as code-owned guidance (e.g. the host toolkit on
	// Arch/BlackArch hosts). Their `mcps:`-gated servers are promoted to global
	// availability without requiring a Skill() load.
	InjectSkills []InjectedSkill
}

type toolHooksKey struct{}

// WithToolHooks attaches a HookRunner (e.g. Guard.Hooks()) to ctx so composite
// tools assembled by ToolAugment (such as mcp_exec) can enforce PreToolUse and
// PostToolUse hooks on inner canonical MCP tool calls.
func WithToolHooks(ctx context.Context, hooks harness.HookRunner) context.Context {
	if ctx == nil || hooks == nil {
		return ctx
	}
	return context.WithValue(ctx, toolHooksKey{}, hooks)
}

// ToolHooksFrom returns the HookRunner attached via WithToolHooks, if any.
func ToolHooksFrom(ctx context.Context) harness.HookRunner {
	if ctx == nil {
		return nil
	}
	h, _ := ctx.Value(toolHooksKey{}).(harness.HookRunner)
	return h
}

// InjectedSkill is one skill preloaded into the system prompt. Name is the
// skill's directory base — the same key agent_skill_visibility and the usage
// ledger use; Body is the resolved instruction text (${SKILL_DIR} applied).
type InjectedSkill struct {
	Name string
	Body string
}

// ToolAugment, if set, returns the EXTRA tools an agent should see beyond its
// built-in base set — the agent's visible skills (packed into one Skill meta-tool)
// and visible MCP servers (expanded to mcp__server__tool). It also returns the
// DeferredInfo describing how those MCP tools are deferred/gated. The server wires
// it to the PG agent_visibility table. cleanup releases any spawned MCP clients.
//
// When nil, agents run with only their built-in tools — behavior is unchanged
// until a user assigns a skill/MCP to the agent in the UI.
var ToolAugment func(ctx context.Context, agentKey string) (extra []actool.CoreTool, def DeferredInfo, cleanup func())

// WrapTool, if set, wraps every session tool (including SDK-injected tools such
// as WebFetch and web_search) right before the session registry is built.
var WrapTool func(actool.CoreTool) actool.CoreTool

// AugmentTools returns base plus the agent's visible skill/MCP tools, the
// DeferredInfo, and a cleanup func the caller must defer (closes MCP clients).
// Built-in base tools remain in code and are not filtered for visibility.
func AugmentTools(ctx context.Context, agentKey string, base []actool.CoreTool) ([]actool.CoreTool, DeferredInfo, func()) {
	var (
		def     DeferredInfo
		cleanup = func() {}
		out     = base
	)
	if ToolAugment != nil {
		var extra []actool.CoreTool
		var cl func()
		extra, def, cl = ToolAugment(ctx, agentKey)
		if cl != nil {
			cleanup = cl
		}
		if len(extra) > 0 {
			out = append(append([]actool.CoreTool{}, base...), extra...)
		}
	}
	// DB tools table has the final say on the built-in tools: drop the ones this
	// agent isn't bound to (or that are disabled) and swap in overridden
	// descriptions/schemas + default injection. MCP/skill/host tools have no row
	// and pass through untouched, so deferred/unlock wiring stays consistent.
	if ToolResolve != nil {
		out = ToolResolve(ctx, agentKey, out)
	}
	out = localizeBuiltinTools(out, locale.FromContext(ctx))
	out, def.FindingGuidance = findingWorkflowTools(agentKey, out, locale.FromContext(ctx))
	for i, t := range out {
		out[i] = guardPanic(t)
	}
	return out, def, cleanup
}

// GuardPanic wraps a CoreTool so any panic inside Call becomes a clean tool error.
func GuardPanic(t actool.CoreTool) actool.CoreTool { return guardPanic(t) }

// guardPanic turns a panicking tool handler into an ordinary tool error. The
// harness runs each tool on its own goroutine, so a panic inside a handler can't
// be recovered by the caller that started the run — it takes the whole process
// down, and on restart the agent replays the same call and crashes again. Applied
// last, so it covers every tool the agent can reach: domain, SDK, MCP and skill.
func guardPanic(t actool.CoreTool) actool.CoreTool { return &guardedTool{CoreTool: t} }

type guardedTool struct{ actool.CoreTool }

func (g *guardedTool) Call(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (res actool.Result, err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[tools] %s panic: %v\n%s", g.Name(), r, debug.Stack())
			res, err = actool.Errorf(fmt.Sprintf(locale.Text(locale.FromContext(ctx), "Tool %s internal error: %v (this call failed; try different arguments or another tool)"), g.Name(), r)), nil
		}
	}()
	return g.CoreTool.Call(ctx, in, tc)
}
