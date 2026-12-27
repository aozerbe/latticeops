package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDeepSeekOpenRouterCombinedStreamReasoningNullAndErrorMetadata(t *testing.T) {
	t.Run("DeepSeek SSE with reasoning, reasoning_details, reasoning:null, and truncated tool JSON", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("content-type", "text/event-stream")
			_, _ = w.Write([]byte(sse(
				`data: {"choices":[{"delta":{"reasoning":"plan ","reasoning_details":[{"type":"reasoning.text","text":"plan "}]}}]}`, ``,
				`data: {"choices":[{"delta":{"reasoning":null,"reasoning_details":[{"type":"reasoning.text","text":"step2"}]}}]}`, ``,
				`data: {"choices":[{"delta":{"reasoning":null,"content":"OK"}}]}`, ``,
				`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_ds_1","type":"function","function":{"name":"Bash","arguments":"{\"command\":\"id"}}]}}]}`, ``,
				`data: {"choices":[{"delta":{"reasoning":null,"content":null},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":12,"completion_tokens":8}}`, ``,
				`data: [DONE]`, ``,
			)))
		}))
		defer srv.Close()

		p, err := NewProvider(Config{
			Format:  FormatOpenAI,
			BaseURL: srv.URL,
			APIKey:  "k",
			Model:   "deepseek/deepseek-v4.1-flash-1214",
		})
		if err != nil {
			t.Fatal(err)
		}
		acc := NewAccumulator()
		for ev, serr := range p.Stream(context.Background(), CompletionRequest{Messages: []Message{UserText("go")}}) {
			if serr != nil {
				t.Fatalf("unexpected stream error: %v", serr)
			}
			acc.Add(ev)
		}
		if acc.StopReason != "tool_use" {
			t.Fatalf("StopReason=%q, want tool_use", acc.StopReason)
		}
		errs := acc.ToolInputErrors()
		if len(errs) != 1 || errs[0].ToolID != "call_ds_1" || errs[0].ToolName != "Bash" || errs[0].Raw != `{"command":"id` {
			t.Fatalf("expected truncated tool JSON diagnostic, got %+v", errs)
		}
		msg := acc.Message()
		var think strings.Builder
		for _, b := range msg.Content {
			if b.Type == BlockThinking {
				think.WriteString(b.Thinking)
			}
		}
		if think.String() != "plan step2" {
			t.Fatalf("thinking=%q, want %q", think.String(), "plan step2")
		}
		if msg.Text() != "OK" {
			t.Fatalf("text=%q, want OK", msg.Text())
		}
		uses := msg.ToolUses()
		if len(uses) != 1 || string(uses[0].Input) != "{}" {
			t.Fatalf("expected replay-safe fallback {} for truncated tool args, got %+v", uses)
		}
	})

	t.Run("mid-stream OpenRouter error.metadata surfaces provider_name and raw", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("content-type", "text/event-stream")
			_, _ = w.Write([]byte(sse(
				`data: {"choices":[{"delta":{"reasoning":"starting..."}}]}`, ``,
				`data: {"error":{"message":"Provider returned error","code":502,"metadata":{"provider_name":"Relace","model_slug":"deepseek/deepseek-v4.1-flash-1214","raw":"upstream connection reset"}}}`, ``,
			)))
		}))
		defer srv.Close()

		p, _ := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "deepseek/deepseek-v4.1-flash-1214", MaxRetries: -1})
		_, err := collectErr(p, CompletionRequest{Messages: []Message{UserText("go")}})
		if err == nil {
			t.Fatal("expected mid-stream OpenRouter error")
		}
		s := err.Error()
		if !strings.Contains(s, "status 502") || !strings.Contains(s, "OpenRouter [Relace]") || !strings.Contains(s, "upstream connection reset") {
			t.Fatalf("unexpected mid-stream error formatting: %s", s)
		}
	})
}
