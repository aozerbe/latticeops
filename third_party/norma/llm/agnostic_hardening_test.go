package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAnthropicDisabledThinkingStripsBlocksAndPairsTools(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &got)
		w.Write([]byte(sse(`data: {"type":"message_stop"}`, ``)))
	}))
	defer srv.Close()

	p, err := NewProvider(Config{Format: FormatAnthropic, BaseURL: srv.URL, APIKey: "k", Model: "claude-haiku-5-5", ThinkingType: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	req := CompletionRequest{
		Tools: []ToolSchema{{Name: "ping", Description: "ping", InputSchema: map[string]any{"type": "object"}}},
		Messages: []Message{
			UserText("start"),
			{Role: RoleAssistant, Content: []ContentBlock{
				{Type: BlockThinking, Thinking: "SECRET_THOUGHT", Signature: "sig"},
				{Type: BlockToolUse, ID: "orphan_use", Name: "ping"},
				{Type: BlockToolUse, ID: "paired_use", Name: "ping"},
			}},
			{Role: RoleUser, Content: []ContentBlock{
				ToolResultText("paired_use", "pong", false),
				ToolResultText("orphan_res", "stale", false),
			}},
		},
	}
	collect(t, p, req)

	raw, _ := json.Marshal(got)
	s := string(raw)
	if strings.Contains(s, "SECRET_THOUGHT") {
		t.Fatalf("disabled thinking config leaked thinking block: %s", s)
	}
	if strings.Contains(s, "orphan_use") || strings.Contains(s, "orphan_res") {
		t.Fatalf("orphaned tool blocks were not sanitized: %s", s)
	}
	if !strings.Contains(s, "paired_use") {
		t.Fatalf("paired tool block lost: %s", s)
	}
	tools, _ := got["tools"].([]any)
	schema, _ := tools[0].(map[string]any)["input_schema"].(map[string]any)
	if _, ok := schema["properties"].(map[string]any); !ok {
		t.Fatalf("empty tool schema missing properties:{}: %v", schema)
	}
}

func TestAnthropicStreamTruncatedBeforeStopErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(sse(
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text"}}`, ``,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial"}}`, ``,
		)))
	}))
	defer srv.Close()
	p, _ := NewProvider(Config{Format: FormatAnthropic, BaseURL: srv.URL, APIKey: "k", Model: "m"})
	_, err := collectErr(p, CompletionRequest{Messages: []Message{UserText("go")}})
	if !errors.Is(err, errAnthropicStreamTruncated) {
		t.Fatalf("err=%v, want errAnthropicStreamTruncated", err)
	}
}

func TestAnthropicStreamNonSSEJSONError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		w.Write([]byte(`{"type":"error","error":{"type":"overloaded_error","message":"overloaded"}}`))
	}))
	defer srv.Close()
	p, _ := NewProvider(Config{Format: FormatAnthropic, BaseURL: srv.URL, APIKey: "k", Model: "m"})
	_, err := collectErr(p, CompletionRequest{Messages: []Message{UserText("go")}})
	if err == nil || !strings.Contains(err.Error(), "overloaded") {
		t.Fatalf("err=%v, want overloaded", err)
	}
}

func TestOpenAIParallelToolCallsWithoutIndex(t *testing.T) {
	body := sse(
		`data: {"choices":[{"delta":{"tool_calls":[{"id":"c1","type":"function","function":{"name":"Read","arguments":"{\"path\":\"a\"}"}},{"id":"c2","type":"function","function":{"name":"Bash","arguments":"{\"cmd\":\"id\"}"}}]},"finish_reason":"tool_calls"}]}`,
		``,
		`data: [DONE]`,
		``,
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(body))
	}))
	defer srv.Close()

	p, _ := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m"})
	msg := collect(t, p, CompletionRequest{Messages: []Message{UserText("go")}})
	uses := msg.ToolUses()
	if len(uses) != 2 {
		t.Fatalf("tool_uses=%d (%+v), want 2", len(uses), uses)
	}
	if uses[0].ID != "c1" || uses[0].Name != "Read" || string(uses[0].Input) != `{"path":"a"}` {
		t.Fatalf("call 0 wrong: %+v", uses[0])
	}
	if uses[1].ID != "c2" || uses[1].Name != "Bash" || string(uses[1].Input) != `{"cmd":"id"}` {
		t.Fatalf("call 1 wrong: %+v", uses[1])
	}
}

func TestOpenAIContentPartsArrayInStreamAndComplete(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["stream"] == true {
			w.Write([]byte(sse(
				`data: {"choices":[{"delta":{"content":[{"type":"text","text":"Hello "},{"type":"text","text":"parts"}]},"finish_reason":"stop"}]}`, ``,
				`data: [DONE]`, ``,
			)))
			return
		}
		w.Header().Set("content-type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"content":[{"type":"text","text":"Nonstream "},{"type":"text","text":"parts"}]},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	p, _ := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m"})
	msg := collect(t, p, CompletionRequest{Messages: []Message{UserText("go")}})
	if msg.Text() != "Hello parts" {
		t.Fatalf("stream content parts=%q", msg.Text())
	}
	cmsg, _, _, err := p.Complete(context.Background(), CompletionRequest{Messages: []Message{UserText("go")}})
	if err != nil || cmsg.Text() != "Nonstream parts" {
		t.Fatalf("complete content parts=%q err=%v", cmsg.Text(), err)
	}
}

func TestOpenAIStreamNonSSEJSONErrorDoesNotRetryAsTruncated(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("content-type", "application/json")
		w.Write([]byte(`{"error":{"message":"insufficient balance","code":"insufficient_quota"}}`))
	}))
	defer srv.Close()

	p, _ := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m"})
	_, err := collectErr(p, CompletionRequest{Messages: []Message{UserText("go")}})
	if err == nil || !strings.Contains(err.Error(), "insufficient balance") || !strings.Contains(err.Error(), "insufficient_quota") {
		t.Fatalf("err=%v, want structured JSON error", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d, want 1 (must not retry non-SSE JSON error)", calls.Load())
	}
}

func TestOpenAICompatGuardsAndFallbacks(t *testing.T) {
	t.Run("strips thinking and reasoning_content when disabled or openai model", func(t *testing.T) {
		var body map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.Write([]byte(sse(`data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`, ``, `data: [DONE]`, ``)))
		}))
		defer srv.Close()

		p, _ := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "gpt-4o", ThinkingType: "disabled"})
		req := CompletionRequest{
			Tools: []ToolSchema{{Name: "ping", Description: "ping", InputSchema: map[string]any{"type": "object"}}},
			Messages: []Message{
				UserText("hi"),
				{Role: RoleAssistant, Content: []ContentBlock{{Type: BlockThinking, Thinking: "secret"}, TextBlock("answer")}},
				UserText("next"),
			},
		}
		collect(t, p, req)
		if _, hasThinking := body["thinking"]; hasThinking {
			t.Fatalf("gpt-4o must not receive thinking field: %v", body["thinking"])
		}
		raw, _ := json.Marshal(body)
		if strings.Contains(string(raw), "reasoning_content") {
			t.Fatalf("disabled/gpt-4o must not emit reasoning_content: %s", raw)
		}
		tools, _ := body["tools"].([]any)
		params, _ := tools[0].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)
		if _, ok := params["properties"].(map[string]any); !ok {
			t.Fatalf("empty tool schema missing properties:{}: %v", params)
		}
	})

	t.Run("400 stream_options and thinking fallback", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if _, ok := body["stream_options"]; ok {
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte(`{"error":{"message":"unknown field: stream_options"}}`))
				return
			}
			if _, ok := body["thinking"]; ok {
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte(`{"error":{"message":"unsupported parameter: thinking"}}`))
				return
			}
			w.Write([]byte(sse(`data: {"choices":[{"delta":{"content":"recovered"},"finish_reason":"stop"}]}`, ``, `data: [DONE]`, ``)))
		}))
		defer srv.Close()

		p, _ := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "custom-model", ThinkingType: "enabled"})
		msg := collect(t, p, CompletionRequest{Messages: []Message{UserText("go")}})
		if msg.Text() != "recovered" {
			t.Fatalf("text=%q, want recovered", msg.Text())
		}
		if calls.Load() != 3 {
			t.Fatalf("calls=%d, want 3 (2 compat fallbacks + 1 ok)", calls.Load())
		}
	})
}

func TestOpenAIResponsesHardening(t *testing.T) {
	t.Run("truncation before response.completed errors", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(sse2(event("response.output_text.delta", `{"type":"response.output_text.delta","delta":"partial"}`))))
		}))
		defer srv.Close()
		p, _ := NewProvider(Config{Format: FormatOpenAIResponses, BaseURL: srv.URL, APIKey: "k", Model: "gpt-5"})
		_, err := collectErr(p, CompletionRequest{Messages: []Message{UserText("go")}})
		if !errors.Is(err, errResponsesStreamTruncated) {
			t.Fatalf("err=%v, want errResponsesStreamTruncated", err)
		}
	})

	t.Run("sanitizes orphan function calls and normalizes tool schema", func(t *testing.T) {
		var body map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.Write([]byte(sse2(
				event("response.output_text.delta", `{"type":"response.output_text.delta","delta":"ok"}`),
				event("response.completed", `{"type":"response.completed","response":{"status":"completed"}}`),
			)))
		}))
		defer srv.Close()
		p, _ := NewProvider(Config{Format: FormatOpenAIResponses, BaseURL: srv.URL, APIKey: "k", Model: "gpt-5"})
		req := CompletionRequest{
			Tools: []ToolSchema{{Name: "ping", Description: "ping"}},
			Messages: []Message{
				UserText("go"),
				{Role: RoleAssistant, Content: []ContentBlock{
					{Type: BlockToolUse, ID: "orphan_call", Name: "ping"},
					{Type: BlockToolUse, ID: "paired_call", Name: "ping"},
				}},
				{Role: RoleUser, Content: []ContentBlock{
					ToolResultText("paired_call", "ok", false),
					ToolResultText("orphan_output", "stale", false),
				}},
			},
		}
		msg := collect(t, p, req)
		if msg.Text() != "ok" {
			t.Fatalf("text=%q", msg.Text())
		}
		raw, _ := json.Marshal(body)
		s := string(raw)
		if strings.Contains(s, "orphan_call") || strings.Contains(s, "orphan_output") {
			t.Fatalf("orphaned function_call/output leaked: %s", s)
		}
		if !strings.Contains(s, "paired_call") {
			t.Fatalf("paired function_call lost: %s", s)
		}
		tools, _ := body["tools"].([]any)
		params, _ := tools[0].(map[string]any)["parameters"].(map[string]any)
		if _, ok := params["properties"].(map[string]any); !ok {
			t.Fatalf("empty tool schema missing properties:{}: %v", params)
		}
	})

	t.Run("propagates ToolID on arg delta and extracts output_item.done args", func(t *testing.T) {
		body := sse2(
			event("response.output_item.added", `{"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"Read"}}`),
			event("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"{\"path\":\"a\"}"}`),
			event("response.output_item.done", `{"type":"response.output_item.done","item":{"id":"fc_2","type":"function_call","call_id":"call_2","name":"Bash","arguments":"{\"cmd\":\"id\"}"}}`),
			event("response.completed", `{"type":"response.completed","response":{"status":"completed"}}`),
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(body))
		}))
		defer srv.Close()
		p, _ := NewProvider(Config{Format: FormatOpenAIResponses, BaseURL: srv.URL, APIKey: "k", Model: "gpt-5"})
		var events []StreamEvent
		acc := NewAccumulator()
		for ev, err := range p.Stream(context.Background(), CompletionRequest{Messages: []Message{UserText("go")}}) {
			if err != nil {
				t.Fatal(err)
			}
			events = append(events, ev)
			acc.Add(ev)
		}
		var deltaToolID string
		for _, ev := range events {
			if ev.Type == SEToolInputJSON && ev.Text == `{"path":"a"}` {
				deltaToolID = ev.ToolID
			}
		}
		if deltaToolID != "call_1" {
			t.Fatalf("delta ToolID=%q, want call_1", deltaToolID)
		}
		msg := acc.Message()
		uses := msg.ToolUses()
		if len(uses) != 2 || uses[0].ID != "call_1" || uses[1].ID != "call_2" || string(uses[1].Input) != `{"cmd":"id"}` {
			t.Fatalf("tool uses=%+v", uses)
		}
		if acc.StopReason != "tool_use" {
			t.Fatalf("stop_reason=%q, want tool_use", acc.StopReason)
		}
	})
}
