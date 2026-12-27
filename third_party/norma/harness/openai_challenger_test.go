package harness

import (
	"context"
	"encoding/json"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
)

func TestOpenRouterDeepSeekWireToHarnessTruncatedToolJSONRecovery(t *testing.T) {
	var turn atomic.Int32
	var secondReqBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := turn.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("content-type", "text/event-stream")
		if n == 1 {
			_, _ = w.Write([]byte(strings.Join([]string{
				`data: {"choices":[{"delta":{"reasoning":"check ","reasoning_details":[{"type":"reasoning.text","text":"check "}]}}]}`,
				`data: {"choices":[{"delta":{"reasoning":null,"reasoning_details":[{"type":"reasoning.text","text":"host"}]}}]}`,
				`data: {"choices":[{"delta":{"reasoning":null,"content":"Running tool"}}]}`,
				`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_bad_1","type":"function","function":{"name":"ProbeTool","arguments":"{\"target\":"}}]}}]}`,
				`data: {"choices":[{"delta":{"reasoning":null},"finish_reason":"tool_calls"}]}`,
				`data: [DONE]`,
				``,
			}, "\n\n") + "\n"))
			return
		}
		secondReqBody = body
		_, _ = w.Write([]byte(strings.Join([]string{
			`data: {"choices":[{"delta":{"reasoning":null,"content":"Recovered after invalid JSON"}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
			`data: [DONE]`,
			``,
		}, "\n\n") + "\n"))
	}))
	defer srv.Close()

	p, err := llm.NewProvider(llm.Config{
		Format:  llm.FormatOpenAI,
		BaseURL: srv.URL,
		APIKey:  "k",
		Model:   "deepseek/deepseek-v4.1-flash-1214",
	})
	if err != nil {
		t.Fatal(err)
	}

	var toolExecuted atomic.Int32
	probeTool := tool.Build(tool.Spec{
		Name:   "ProbeTool",
		Schema: map[string]any{"type": "object", "properties": map[string]any{"target": map[string]any{"type": "string"}}},
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(context.Context, json.RawMessage, *tool.ToolContext) (tool.Result, error) {
			toolExecuted.Add(1)
			return tool.Text("should-not-execute"), nil
		},
	})

	var gotThinking strings.Builder
	var gotToolErr string
	var gotFinal string
	for ev, qerr := range Query(context.Background(), QueryInput{
		Messages:       []llm.Message{llm.UserText("probe")},
		Tools:          tool.NewRegistry(probeTool),
		PermissionMode: permission.ModeBypass,
	}, QueryDeps{
		CallModel: func(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
			return p.Stream(ctx, req)
		},
	}) {
		if qerr != nil {
			t.Fatalf("Query failed: %v", qerr)
		}
		switch ev.Kind {
		case KindThinking:
			gotThinking.WriteString(ev.Text)
		case KindToolResult:
			if ev.ToolResult != nil && ev.ToolResult.IsError {
				gotToolErr = ev.ToolResult.Content[0].Text
			}
		case KindResult:
			if ev.Terminal != nil {
				gotFinal = ev.Terminal.Text
			}
		}
	}

	if toolExecuted.Load() != 0 {
		t.Fatalf("ProbeTool executed %d times despite malformed JSON arguments", toolExecuted.Load())
	}
	if gotThinking.String() != "check host" {
		t.Fatalf("thinking=%q, want %q", gotThinking.String(), "check host")
	}
	if !strings.Contains(gotToolErr, "invalid JSON arguments from model") {
		t.Fatalf("expected invalid JSON arguments diagnostic in tool_result, got %q", gotToolErr)
	}
	if gotFinal != "Recovered after invalid JSON" {
		t.Fatalf("final text=%q, want %q", gotFinal, "Recovered after invalid JSON")
	}

	// Verify replayed tool_calls arguments on turn 2 were sanitized to valid JSON "{}".
	msgs, _ := secondReqBody["messages"].([]any)
	foundReplayedToolCall := false
	for _, m := range msgs {
		mm, _ := m.(map[string]any)
		if mm["role"] == "assistant" {
			tcs, _ := mm["tool_calls"].([]any)
			for _, tc := range tcs {
				tcm, _ := tc.(map[string]any)
				fn, _ := tcm["function"].(map[string]any)
				argsStr, _ := fn["arguments"].(string)
				if !json.Valid([]byte(argsStr)) {
					t.Fatalf("replayed tool_calls function.arguments is invalid JSON: %q", argsStr)
				}
				if argsStr == "{}" {
					foundReplayedToolCall = true
				}
			}
		}
	}
	if !foundReplayedToolCall {
		t.Fatalf("expected sanitized {} replayed tool_call on turn 2, body=%+v", secondReqBody)
	}
}
