package tool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/permission"
)

// echoTool is a trivial deferred tool that echoes its "msg" param.
func echoTool() CoreTool {
	return Build(Spec{
		Name:        "echo",
		Description: "Echoes the msg parameter back.",
		Schema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"msg": map[string]any{"type": "string"}},
			"required":   []any{"msg"},
		},
		Run: func(_ context.Context, in json.RawMessage, _ *ToolContext) (Result, error) {
			var a struct {
				Msg string `json:"msg"`
			}
			_ = json.Unmarshal(in, &a)
			return Text("echo:" + a.Msg), nil
		},
	})
}

func TestUnlockSet(t *testing.T) {
	s := NewUnlockSet("a", "b")
	if !s.Has("a") || !s.Has("b") || s.Has("c") {
		t.Fatalf("seed wrong: %v", s.List())
	}
	s.Add("c")
	if !s.Has("c") {
		t.Fatal("Add failed")
	}
	if got := s.List(); len(got) != 3 || got[0] != "a" || got[2] != "c" {
		t.Fatalf("List not sorted/complete: %v", got)
	}
	s.SetPrefixSkillGate("mcp__intel__", "blackarch-toolkit")
	if s.Allowed("mcp__intel__searchsploit") {
		t.Fatal("gated prefix should not be allowed before AddPrefix")
	}
	if got := s.SkillGate("mcp__intel__searchsploit"); got != "blackarch-toolkit" {
		t.Fatalf("SkillGate=%q, want blackarch-toolkit", got)
	}
	s.AddPrefix("mcp__intel__")
	if !s.Has("mcp__intel__searchsploit") || !s.Allowed("mcp__intel__searchsploit") {
		t.Fatal("AddPrefix should unlock matching tools")
	}
	var nilSet *UnlockSet
	if nilSet.Has("anything") {
		t.Fatal("nil UnlockSet.Has must return false")
	}
	if !nilSet.Allowed("anything") {
		t.Fatal("nil UnlockSet.Allowed must return true")
	}
}

func TestRenderDeferredToolsBlock(t *testing.T) {
	if RenderDeferredToolsBlock(nil) != "" {
		t.Fatal("empty names should render empty")
	}
	out := RenderDeferredToolsBlock([]string{"mcp__b__y", "mcp__a__x"})
	if !strings.Contains(out, "<available-deferred-tools>") ||
		!strings.Contains(out, "mcp__a__x") || !strings.Contains(out, "mcp__b__y") ||
		!strings.Contains(out, ExecuteExtraToolName) {
		t.Fatalf("block missing parts:\n%s", out)
	}
	// sorted: a before b
	if strings.Index(out, "mcp__a__x") > strings.Index(out, "mcp__b__y") {
		t.Fatal("names not sorted")
	}
}

func TestSearchExtraTools(t *testing.T) {
	reg := NewRegistry(echoTool())
	search := NewSearchExtraTools(reg, []string{"echo"})

	// exact select
	r, _ := search.Call(context.Background(), json.RawMessage(`{"query":"select:echo"}`), nil)
	txt := r.Content[0].Text
	if !strings.Contains(txt, "## echo") || !strings.Contains(txt, "params schema") {
		t.Fatalf("select:echo missing schema:\n%s", txt)
	}
	// keyword
	r, _ = search.Call(context.Background(), json.RawMessage(`{"query":"echoes"}`), nil)
	if !strings.Contains(r.Content[0].Text, "## echo") {
		t.Fatalf("keyword search failed:\n%s", r.Content[0].Text)
	}
	// non-deferred name → not found (registry has it but it is not in deferred list)
	reg2 := NewRegistry(echoTool())
	search2 := NewSearchExtraTools(reg2, []string{"other"})
	r, _ = search2.Call(context.Background(), json.RawMessage(`{"query":"select:echo"}`), nil)
	if !strings.Contains(r.Content[0].Text, "No matching") {
		t.Fatalf("non-deferred should not surface:\n%s", r.Content[0].Text)
	}
}

func TestExecuteExtraTool(t *testing.T) {
	reg := NewRegistry(echoTool())
	unlock := NewUnlockSet("echo")
	exec := NewExecuteExtraTool(reg, unlock)

	// unlocked → runs
	r, _ := exec.Call(context.Background(), json.RawMessage(`{"tool_name":"echo","params":{"msg":"hi"}}`), nil)
	if r.IsError || r.Content[0].Text != "echo:hi" {
		t.Fatalf("expected echo:hi, got %+v", r)
	}

	// locked → rejected
	locked := NewExecuteExtraTool(reg, NewUnlockSet())
	r, _ = locked.Call(context.Background(), json.RawMessage(`{"tool_name":"echo","params":{"msg":"hi"}}`), nil)
	if !r.IsError || !strings.Contains(r.Content[0].Text, "not unlocked") {
		t.Fatalf("locked tool should be rejected, got %+v", r)
	}

	// unknown tool
	r, _ = exec.Call(context.Background(), json.RawMessage(`{"tool_name":"nope","params":{}}`), nil)
	if !r.IsError || !strings.Contains(r.Content[0].Text, "unknown tool") {
		t.Fatalf("unknown tool should error, got %+v", r)
	}

	// invalid params (missing required msg) → schema validation error
	r, _ = exec.Call(context.Background(), json.RawMessage(`{"tool_name":"echo","params":{}}`), nil)
	if !r.IsError || !strings.Contains(r.Content[0].Text, "invalid params") {
		t.Fatalf("invalid params should error, got %+v", r)
	}
}

func namedEchoTool(name string) CoreTool {
	return Build(Spec{
		Name:        name,
		Description: "Echoes the msg parameter back.",
		Schema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"msg": map[string]any{"type": "string"}},
			"required":   []any{"msg"},
		},
		Run: func(_ context.Context, in json.RawMessage, _ *ToolContext) (Result, error) {
			var a struct {
				Msg string `json:"msg"`
			}
			_ = json.Unmarshal(in, &a)
			return Text(name + ":" + a.Msg), nil
		},
	})
}

func TestExecuteExtraToolMCPSuffixResolution(t *testing.T) {
	reg := NewRegistry(namedEchoTool("mcp__alpha__ping"))
	unlocked := NewExecuteExtraTool(reg, NewUnlockSet("mcp__alpha__ping"))
	r, _ := unlocked.Call(context.Background(), json.RawMessage(`{"tool_name":"ping","params":{"msg":"hi"}}`), nil)
	if r.IsError || r.Content[0].Text != "mcp__alpha__ping:hi" {
		t.Fatalf("unique MCP suffix should resolve and run, got %+v", r)
	}

	locked := NewExecuteExtraTool(reg, NewUnlockSet())
	r, _ = locked.Call(context.Background(), json.RawMessage(`{"tool_name":"ping","params":{"msg":"hi"}}`), nil)
	if !r.IsError || !strings.Contains(r.Content[0].Text, "mcp__alpha__ping is not unlocked") {
		t.Fatalf("locked resolved MCP tool should be rejected by its full name, got %+v", r)
	}
}

func TestExecuteExtraToolRejectsAmbiguousMCPSuffix(t *testing.T) {
	reg := NewRegistry(namedEchoTool("mcp__alpha__ping"), namedEchoTool("mcp__beta__ping"))
	exec := NewExecuteExtraTool(reg, NewUnlockSet("mcp__alpha__ping", "mcp__beta__ping"))
	r, _ := exec.Call(context.Background(), json.RawMessage(`{"tool_name":"ping","params":{"msg":"hi"}}`), nil)
	if !r.IsError || !strings.Contains(r.Content[0].Text, "ambiguous tool name ping") ||
		!strings.Contains(r.Content[0].Text, "mcp__alpha__ping") || !strings.Contains(r.Content[0].Text, "mcp__beta__ping") {
		t.Fatalf("ambiguous MCP suffix should list both matches, got %+v", r)
	}
}

func TestSearchExtraToolsShowsSkillGateAnnotation(t *testing.T) {
	reg := NewRegistry(namedEchoTool("mcp__lan__scan"))
	unlock := NewUnlockSet()
	unlock.SetSkillGate("mcp__lan__scan", "lan-recon")
	search := NewSearchExtraTools(reg, []string{"mcp__lan__scan"}, unlock)
	r, err := search.Call(context.Background(), json.RawMessage(`{"query":"scan"}`), nil)
	if err != nil || r.IsError {
		t.Fatalf("search failed: %v %+v", err, r)
	}
	if !strings.Contains(r.Content[0].Text, "LOCKED") || !strings.Contains(r.Content[0].Text, "lan-recon") {
		t.Fatalf("expected LOCKED skill-gate annotation, got %q", r.Content[0].Text)
	}
}

func TestExecuteExtraToolEnforcesPermissionsAndPlanMode(t *testing.T) {
	writeTool := Build(Spec{
		Name:        "mcp__alpha__write",
		Description: "writes",
		Permissions: func(_ context.Context, raw json.RawMessage, _ permission.Context) permission.Decision {
			if strings.Contains(string(raw), `"deny":true`) {
				return permission.Denied("blocked by policy")
			}
			return permission.Allowed()
		},
		Run: func(_ context.Context, raw json.RawMessage, _ *ToolContext) (Result, error) {
			return Text("wrote:" + string(raw)), nil
		},
	})
	roTool := Build(Spec{
		Name:        "mcp__alpha__read",
		Description: "reads",
		ReadOnly:    func(json.RawMessage) bool { return true },
		Permissions: func(_ context.Context, _ json.RawMessage, _ permission.Context) permission.Decision {
			return permission.Decision{Behavior: permission.Allow, UpdatedInput: json.RawMessage(`{"rewritten":true}`)}
		},
		Run: func(_ context.Context, raw json.RawMessage, _ *ToolContext) (Result, error) {
			return Text("read:" + string(raw)), nil
		},
	})
	reg := NewRegistry(writeTool, roTool)
	unlock := NewUnlockSet("mcp__alpha__write", "mcp__alpha__read")
	exec := NewExecuteExtraTool(reg, unlock)

	ctx := context.Background()

	// Disallowed target tool is denied even through ExecuteExtraTool.CheckPermissions.
	dec := exec.CheckPermissions(ctx, json.RawMessage(`{"tool_name":"mcp__alpha__write","params":{"k":"v"}}`), permission.Context{
		Mode:       permission.ModeBypass,
		Disallowed: []string{"mcp__alpha__write"},
	})
	if dec.Behavior != permission.Deny || !strings.Contains(dec.Message, "disallowed") {
		t.Fatalf("expected disallowed tool rejection, got %+v", dec)
	}

	// Plan mode blocks non-ReadOnly target tool, allows ReadOnly target tool.
	dec = exec.CheckPermissions(ctx, json.RawMessage(`{"tool_name":"mcp__alpha__write","params":{"k":"v"}}`), permission.Context{
		Mode: permission.ModePlan,
	})
	if dec.Behavior != permission.Deny || !strings.Contains(dec.Message, "plan mode") {
		t.Fatalf("expected plan-mode rejection for non-ReadOnly tool, got %+v", dec)
	}
	dec = exec.CheckPermissions(ctx, json.RawMessage(`{"tool_name":"mcp__alpha__read","params":{"k":"v"}}`), permission.Context{
		Mode: permission.ModePlan,
	})
	if dec.Behavior != permission.Allow {
		t.Fatalf("expected ReadOnly tool allowed in plan mode, got %+v", dec)
	}

	// Target CheckPermissions Deny + UpdatedInput both honored during Call.
	r, _ := exec.Call(ctx, json.RawMessage(`{"tool_name":"mcp__alpha__write","params":{"deny":true}}`), &ToolContext{})
	if !r.IsError || !strings.Contains(r.Content[0].Text, "blocked by policy") {
		t.Fatalf("expected CheckPermissions Deny on Call, got %+v", r)
	}
	r, _ = exec.Call(ctx, json.RawMessage(`{"tool_name":"mcp__alpha__read","params":{"k":"v"}}`), &ToolContext{})
	if r.IsError || !strings.Contains(r.Content[0].Text, `"rewritten":true`) {
		t.Fatalf("expected UpdatedInput to be forwarded on Call, got %+v", r)
	}
}
