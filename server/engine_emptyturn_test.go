package server

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/aozerbe/latticeops/agent"
)

// Detect and continue empty turns (thinking only, without text or tools); see steerHooks.Stop.

func assistantThinking(text string) llm.Message {
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
		{Type: llm.BlockThinking, Thinking: text, Signature: "sig"},
	}}
}

func TestIsThinkingOnlyTurn(t *testing.T) {
	toolUse := llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
		{Type: llm.BlockThinking, Thinking: "先扫端口"},
		{Type: llm.BlockToolUse, ID: "t1", Name: "run_nuclei"},
	}}
	cases := []struct {
		name string
		msgs []llm.Message
		want bool
	}{
		{"thinking only", []llm.Message{llm.UserText("开始"), assistantThinking("想想")}, true},
		{"thinking and tool", []llm.Message{llm.UserText("开始"), toolUse}, false},
		{"thinking and text", []llm.Message{assistantThinking("想想"), {
			Role:    llm.RoleAssistant,
			Content: []llm.ContentBlock{{Type: llm.BlockThinking, Thinking: "x"}, llm.TextBlock("结论")},
		}}, false},
		{"whitespace-only text", []llm.Message{{
			Role:    llm.RoleAssistant,
			Content: []llm.ContentBlock{{Type: llm.BlockThinking, Thinking: "x"}, llm.TextBlock("  \n ")},
		}}, true},
		{"completely empty assistant turn", []llm.Message{{Role: llm.RoleAssistant}}, true},
		// Tool results use the user role; inspect the preceding assistant instead of misclassifying the latest message.
		{"last message is a tool result", []llm.Message{toolUse, {
			Role:    llm.RoleUser,
			Content: []llm.ContentBlock{{Type: llm.BlockToolResult, ToolUseID: "t1"}},
		}}, false},
		{"no assistant message", []llm.Message{llm.UserText("开始")}, false},
		{"empty history", nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := isThinkingOnlyTurn(c.msgs); got != c.want {
				t.Fatalf("isThinkingOnlyTurn = %v, want %v", got, c.want)
			}
		})
	}
}

// fakeHooks is a programmable inner HookRunner that verifies steerHooks respects inner decisions.
type fakeHooks struct {
	prevent  bool
	blocking []string
	msg      string
}

func (f fakeHooks) PreToolUse(context.Context, string, []byte) (bool, string, []byte) {
	return false, "", nil
}
func (f fakeHooks) PostToolUse(context.Context, string, []byte, []byte, bool) {}
func (f fakeHooks) Stop(context.Context, []llm.Message) (bool, []string, string) {
	return f.prevent, f.blocking, f.msg
}

func TestSteerHooksStopNudgesEmptyTurn(t *testing.T) {
	empty := []llm.Message{assistantThinking("我应该先枚举子域名")}

	t.Run("empty turn receives continuation instruction", func(t *testing.T) {
		h := steerHooks{nudges: &atomic.Int64{}, limit: defaultEmptyTurnNudges, label: "worker-1 · #1"}
		prevent, blocking, _ := h.Stop(context.Background(), empty)
		if prevent {
			t.Fatal("Empty turn must not force a stop")
		}
		if len(blocking) != 1 || blocking[0] != emptyTurnNudge {
			t.Fatalf("blocking = %v, want [emptyTurnNudge]", blocking)
		}
	})

	t.Run("do not intervene when text or tools are present", func(t *testing.T) {
		h := steerHooks{nudges: &atomic.Int64{}, limit: defaultEmptyTurnNudges}
		normal := []llm.Message{{
			Role:    llm.RoleAssistant,
			Content: []llm.ContentBlock{llm.TextBlock("已完成扫描，未发现开放端口")},
		}}
		if _, blocking, _ := h.Stop(context.Background(), normal); blocking != nil {
			t.Fatalf("Normal completion misclassified as an empty turn: %v", blocking)
		}
		if n := h.nudges.Load(); n != 0 {
			t.Fatalf("No intervention must consume no quota, got %d", n)
		}
	})

	t.Run("allow completion after reaching the limit", func(t *testing.T) {
		const limit = 5 // The user configured five empty-response retries.
		h := steerHooks{nudges: &atomic.Int64{}, limit: limit}
		for i := 1; i <= limit; i++ {
			if _, blocking, _ := h.Stop(context.Background(), empty); len(blocking) != 1 {
				t.Fatalf("Attempt %d must remain within quota, blocking = %v", i, blocking)
			}
		}
		if _, blocking, _ := h.Stop(context.Background(), empty); blocking != nil {
			t.Fatalf("Still injecting after the limit: %v", blocking)
		}
	})

	// An empty-response retry setting of -1 disables this layer; emptyTurnNudgeLimit resolves it to zero.
	t.Run("do not intervene when disabled", func(t *testing.T) {
		h := steerHooks{nudges: &atomic.Int64{}, limit: 0}
		if _, blocking, _ := h.Stop(context.Background(), empty); blocking != nil {
			t.Fatalf("Still injecting while disabled: %v", blocking)
		}
	})

	t.Run("do not override an inner hard stop", func(t *testing.T) {
		h := steerHooks{inner: fakeHooks{prevent: true, msg: "guard 拒绝收场"}, nudges: &atomic.Int64{}, limit: defaultEmptyTurnNudges}
		prevent, blocking, msg := h.Stop(context.Background(), empty)
		if !prevent || msg != "guard 拒绝收场" || blocking != nil {
			t.Fatalf("Inner hard stop was changed: prevent=%v blocking=%v msg=%q", prevent, blocking, msg)
		}
		if n := h.nudges.Load(); n != 0 {
			t.Fatalf("Deferring to inner must consume no quota, got %d", n)
		}
	})

	t.Run("do not duplicate an inner continuation", func(t *testing.T) {
		h := steerHooks{inner: fakeHooks{blocking: []string{"guard 的续跑理由"}}, nudges: &atomic.Int64{}, limit: defaultEmptyTurnNudges}
		_, blocking, _ := h.Stop(context.Background(), empty)
		if len(blocking) != 1 || blocking[0] != "guard 的续跑理由" {
			t.Fatalf("Inner continuation message was changed: %v", blocking)
		}
	})

	t.Run("preserve behavior without a counter", func(t *testing.T) {
		h := steerHooks{limit: defaultEmptyTurnNudges} // For example, a future caller might omit nudges.
		if _, blocking, _ := h.Stop(context.Background(), empty); blocking != nil {
			t.Fatalf("Must not inject without a counter: %v", blocking)
		}
	})
}

func TestHasUnparsedToolMarkup(t *testing.T) {
	cases := []struct {
		name string
		msgs []llm.Message
		want bool
	}{
		{
			name: "plain prose",
			msgs: []llm.Message{{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("normal conclusion with a < b comparison")}}},
			want: false,
		},
		{
			name: "unparsed sw_tool block",
			msgs: []llm.Message{{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("trying:\n<sw_tool>{\"name\":\"Bash\"}</sw_tool>")}}},
			want: true,
		},
		{
			name: "whitespace uppercase tool_call",
			msgs: []llm.Message{{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("< TOOL_CALL >{\"name\":\"Bash\"}")}}},
			want: true,
		},
		{
			name: "truncated quote after sw_tool tag",
			msgs: []llm.Message{{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(`<sw_tool"`)}}},
			want: true,
		},
		{
			name: "corrupted attribute on sw_tool tag",
			msgs: []llm.Message{{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(`<sw_tool" replace_all="false">{"name":"Bash","arguments":{"command":"id"}}`)}}},
			want: true,
		},
		{
			name: "leaked control tokens",
			msgs: []llm.Message{{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("<|close|>argument<|sep|><|close|>call<|sep|>")}}},
			want: true,
		},
		{
			name: "parsed tool call already present",
			msgs: []llm.Message{{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
				llm.TextBlock("<sw_tool>ignored</sw_tool>"),
				{Type: llm.BlockToolUse, ID: "t1", Name: "Bash"},
			}}},
			want: false,
		},
		{
			name: "code snippet inside tool_call explanation when native call succeeded",
			msgs: []llm.Message{{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
				llm.TextBlock("Example:\n<tool_call>\n```go\nfmt.Println(\"ok\")\n```\n</tool_call>"),
				{Type: llm.BlockToolUse, ID: "t2", Name: "Read"},
			}}},
			want: false,
		},
		{
			name: "unparsed function_call tag",
			msgs: []llm.Message{{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(`<function_call>{"name":"Bash","arguments":{"command":"id"}}</function_call>`)}}},
			want: true,
		},
		{
			name: "fenced tool JSON block",
			msgs: []llm.Message{{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("Running:\n```json\n{\"name\":\"Bash\",\"arguments\":{\"command\":\"id\"}}\n```")}}},
			want: true,
		},
		{
			name: "deepseek fullwidth tool call control token",
			msgs: []llm.Message{{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("<｜tool▁calls▁begin｜>Bash")}}},
			want: true,
		},
		{
			name: "normal go code block and non-tool json",
			msgs: []llm.Message{{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("Config:\n```json\n{\"name\":\"demo\",\"version\":\"1.0\"}\n```\n```go\nfunc main() {}\n```")}}},
			want: false,
		},
	}
	for _, tc := range cases {
		if got := hasUnparsedToolMarkup(tc.msgs); got != tc.want {
			t.Fatalf("%s: hasUnparsedToolMarkup() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSteerHooksStopNudgesUnparsedToolMarkup(t *testing.T) {
	unparsed := []llm.Message{{
		Role:    llm.RoleAssistant,
		Content: []llm.ContentBlock{llm.TextBlock(`<sw_tool>{"name":"Bash","arguments":{"command":"broken"}}</sw_tool>`)},
	}}

	t.Run("devin bridge receives sw_tool repair guidance", func(t *testing.T) {
		h := steerHooks{
			nudges:        &atomic.Int64{},
			limit:         defaultEmptyTurnNudges,
			isDevinBridge: func() bool { return true },
		}
		prevent, blocking, _ := h.Stop(context.Background(), unparsed)
		if prevent || len(blocking) != 1 || blocking[0] != devinMalformedToolCallNudge {
			t.Fatalf("expected devinMalformedToolCallNudge, got prevent=%v blocking=%v", prevent, blocking)
		}
		if !strings.Contains(blocking[0], `<sw_tool>{"name":"<tool_name>","arguments":{}}</sw_tool>`) {
			t.Fatalf("expected <sw_tool> repair guidance, got %q", blocking[0])
		}
	})

	t.Run("native tool-calling endpoint forbids raw XML/Markdown tags", func(t *testing.T) {
		h := steerHooks{
			nudges:        &atomic.Int64{},
			limit:         defaultEmptyTurnNudges,
			isDevinBridge: func() bool { return false },
		}
		prevent, blocking, _ := h.Stop(context.Background(), unparsed)
		if prevent || len(blocking) != 1 || blocking[0] != nativeMalformedToolCallNudge {
			t.Fatalf("expected nativeMalformedToolCallNudge, got prevent=%v blocking=%v", prevent, blocking)
		}
		if !strings.Contains(blocking[0], "structured tool_calls API") || !strings.Contains(blocking[0], "Do NOT emit <tool_call>") {
			t.Fatalf("expected native tool_calls repair guidance, got %q", blocking[0])
		}
	})

	t.Run("stops nudging after continuation limit", func(t *testing.T) {
		h := steerHooks{nudges: &atomic.Int64{}, limit: defaultEmptyTurnNudges}
		h.nudges.Store(int64(defaultEmptyTurnNudges))
		_, blocking, _ := h.Stop(context.Background(), unparsed)
		if len(blocking) != 0 {
			t.Fatalf("expected no nudge after hitting continuation limit, got %v", blocking)
		}
	})
}

func TestIsDevinACPBridgeEndpoint(t *testing.T) {
	cases := []struct {
		name    string
		format  string
		baseURL string
		model   string
		prof    string
		want    bool
	}{
		{"secondary bridge 4098", "openai", "http://127.0.0.1:4098/v1", "swe-2-1-high", "Devin Secondary", true},
		{"primary bridge 4099", "openai", "http://localhost:4099/v1", "swe-2-flash-high", "Primary Failover", true},
		{"openrouter deepseek", "openai", "https://openrouter.ai/api/v1", "deepseek/deepseek-v4.1-flash-1214", "OpenRouter", false},
		{"openai official", "openai", "https://api.openai.com/v1", "gpt-5", "OpenAI", false},
		{"anthropic", "anthropic", "https://api.anthropic.com", "claude-sonnet-4-5", "Anthropic", false},
		{"ollama local", "ollama", "http://127.0.0.1:11434", "qwen3", "Ollama", false},
		{"local vllm openai", "openai", "http://127.0.0.1:8000/v1", "deepseek-r1", "Local DeepSeek", false},
	}
	for _, tc := range cases {
		if got := isDevinACPBridgeEndpoint(tc.format, tc.baseURL, tc.model, tc.prof); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestIsReadOnlyDiagnosticToolIncludesMCPSearch(t *testing.T) {
	for _, name := range []string{"mcp_search", "SearchExtraTools", "ToolSearch"} {
		if !isReadOnlyDiagnosticTool(name) {
			t.Errorf("expected %q to be read-only diagnostic tool", name)
		}
	}
	for _, name := range []string{"Bash", "mcp_exec", "Write"} {
		if isReadOnlyDiagnosticTool(name) {
			t.Errorf("expected %q NOT to be read-only diagnostic tool", name)
		}
	}
}

func TestShouldPreserveSettlementCompletion(t *testing.T) {
	wroteFacts := agent.WriteCounts{Facts: 5, Findings: 1}
	emptyWrites := agent.WriteCounts{}

	if !shouldPreserveSettlementCompletion(harness.ReasonTimeout, nil, wroteFacts, true) {
		t.Fatal("expected ReasonTimeout with recorded facts/findings and summary to preserve completion")
	}
	if !shouldPreserveSettlementCompletion(harness.ReasonMaxTurns, nil, wroteFacts, true) {
		t.Fatal("expected ReasonMaxTurns with recorded facts/findings and summary to preserve completion")
	}
	if !shouldPreserveSettlementCompletion(harness.ReasonTimeout, context.Canceled, wroteFacts, true) {
		t.Fatal("expected hard-cancelled settlement after recorded work and summary to preserve completion")
	}
	if !shouldPreserveSettlementCompletion(harness.ReasonCompleted, nil, emptyWrites, false) {
		t.Fatal("expected ReasonCompleted without error to remain done")
	}
	if shouldPreserveSettlementCompletion(harness.ReasonTimeout, nil, emptyWrites, true) {
		t.Fatal("timeout with zero recorded writes must stay exhausted")
	}
	if shouldPreserveSettlementCompletion(harness.ReasonTimeout, nil, wroteFacts, false) {
		t.Fatal("timeout without terminal summary must stay exhausted")
	}
	if shouldPreserveSettlementCompletion(harness.ReasonModelError, errors.New("boom"), wroteFacts, true) {
		t.Fatal("model_error must not be converted to preserved completion")
	}
}
