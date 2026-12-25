package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
)

func TestSetLLMPersistsTokenFieldStreamingAndSessionHeader(t *testing.T) {
	t.Setenv("LATTICEOPS_CONFIG", filepath.Join(t.TempDir(), "missing.json"))
	t.Setenv("LATTICEOPS_LOCAL_LLM_ONLY", "false")

	m := backportTestManager(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	s := New(ctx, m, dir, dir, dir)
	defer func() {
		drainCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = s.DrainChats(drainCtx)
	}()

	postLLM := func(payload map[string]any) map[string]any {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		rr := httptest.NewRecorder()
		s.setLLM(rr, httptest.NewRequest(http.MethodPost, "/api/llm", bytes.NewReader(raw)))
		if rr.Code != http.StatusOK {
			t.Fatalf("POST /api/llm status=%d body=%s", rr.Code, rr.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// 1. Save OpenAI config with streaming=false, max_tokens_field=max_completion_tokens,
	//    session_header_key=X-Custom-Session, max_tokens=4096.
	resp := postLLM(map[string]any{
		"provider":           "openai",
		"model":              "gpt-5.4-mini",
		"base_url":           "http://127.0.0.1:49999/v1",
		"api_key":            "fixture-key",
		"streaming":          false,
		"max_tokens":         4096,
		"max_tokens_field":   llm.MaxTokensFieldCompletion,
		"session_header_key": "X-Custom-Session",
	})
	if resp["streaming"] != false ||
		resp["max_tokens_field"] != llm.MaxTokensFieldCompletion ||
		resp["session_header_key"] != "X-Custom-Session" ||
		resp["max_tokens"] != float64(4096) {
		t.Fatalf("POST /api/llm response mismatch: %v", resp)
	}

	active, err := m.pg.ActiveProfile()
	if err != nil || active == nil {
		t.Fatalf("ActiveProfile err=%v profile=%v", err, active)
	}
	if active.Streaming != false ||
		active.MaxTokens != 4096 ||
		active.MaxTokensField != llm.MaxTokensFieldCompletion ||
		active.SessionHeaderKey != "X-Custom-Session" {
		t.Fatalf("persisted profile mismatch: %+v", active)
	}
	loaded, ok := s.loadLLMConfig()
	if !ok || loaded.Stream != false || loaded.MaxTokens != 4096 ||
		loaded.MaxTokensField != llm.MaxTokensFieldCompletion ||
		loaded.SessionHeaderKey != "X-Custom-Session" {
		t.Fatalf("loadLLMConfig mismatch: ok=%v cfg=%+v", ok, loaded)
	}

	// 2. Omitting optional fields preserves stored values.
	resp2 := postLLM(map[string]any{
		"provider": "openai",
		"model":    "gpt-5.4-mini",
		"base_url": "http://127.0.0.1:49999/v1",
	})
	if resp2["streaming"] != false ||
		resp2["max_tokens_field"] != llm.MaxTokensFieldCompletion ||
		resp2["session_header_key"] != "X-Custom-Session" {
		t.Fatalf("omitted fields were not preserved: %v", resp2)
	}

	// 3. Explicit update / clearing works, and non-OpenAI clears max_tokens_field.
	resp3 := postLLM(map[string]any{
		"provider":           "anthropic",
		"model":              "claude-haiku-5-5",
		"base_url":           "http://127.0.0.1:49999",
		"streaming":          true,
		"max_tokens":         8192,
		"max_tokens_field":   llm.MaxTokensFieldCompletion,
		"session_header_key": "",
	})
	if resp3["streaming"] != true ||
		resp3["max_tokens_field"] != "" ||
		resp3["session_header_key"] != "" ||
		resp3["max_tokens"] != float64(8192) {
		t.Fatalf("explicit update mismatch: %v", resp3)
	}
}

func TestTestLLMHonorsMaxTokensForAllProviders(t *testing.T) {
	t.Setenv("LATTICEOPS_CONFIG", filepath.Join(t.TempDir(), "missing.json"))
	t.Setenv("LATTICEOPS_LOCAL_LLM_ONLY", "false")

	m := backportTestManager(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	s := New(ctx, m, dir, dir, dir)
	defer func() {
		drainCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = s.DrainChats(drainCtx)
	}()

	var lastBody map[string]any
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		lastBody = body
		if r.URL.Path == "/v1/messages" || r.Header.Get("x-api-key") != "" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":2}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl_1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
	}))
	defer mockLLM.Close()

	runTest := func(payload map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(payload)
		rr := httptest.NewRecorder()
		s.testLLM(rr, httptest.NewRequest(http.MethodPost, "/api/llm/test", bytes.NewReader(raw)))
		if rr.Code != http.StatusOK {
			t.Fatalf("POST /api/llm/test status=%d body=%s", rr.Code, rr.Body.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp["ok"] != true {
			t.Fatalf("testLLM returned ok=false: %v", resp)
		}
	}

	streaming := false
	// 1. OpenAI respects submitted max_tokens.
	lastBody = nil
	runTest(map[string]any{
		"provider":   "openai",
		"model":      "gpt-test",
		"base_url":   mockLLM.URL + "/v1",
		"api_key":    "sk-test",
		"streaming":  streaming,
		"max_tokens": 1234,
	})
	if got := lastBody["max_tokens"]; got != float64(1234) {
		t.Fatalf("openai testLLM max_tokens=%v, want 1234 (body=%v)", got, lastBody)
	}

	// 2. Anthropic respects submitted max_tokens.
	lastBody = nil
	runTest(map[string]any{
		"provider":   "anthropic",
		"model":      "claude-test",
		"base_url":   mockLLM.URL,
		"api_key":    "sk-ant-test",
		"streaming":  streaming,
		"max_tokens": 2345,
	})
	if got := lastBody["max_tokens"]; got != float64(2345) {
		t.Fatalf("anthropic testLLM max_tokens=%v, want 2345 (body=%v)", got, lastBody)
	}

	// 3. Saved profile MaxTokens is used when profile_id is provided and max_tokens <= 0.
	profRR := httptest.NewRecorder()
	profRaw, _ := json.Marshal(map[string]any{
		"name":       "testllm-saved-max",
		"format":     "openai",
		"model":      "gpt-saved",
		"base_url":   mockLLM.URL + "/v1",
		"api_key":    "sk-saved",
		"streaming":  false,
		"max_tokens": 3456,
	})
	s.pgSaveProfile(profRR, httptest.NewRequest(http.MethodPost, "/api/llm/profiles", bytes.NewReader(profRaw)))
	if profRR.Code != http.StatusOK && profRR.Code != http.StatusCreated {
		t.Fatalf("pgSaveProfile status=%d body=%s", profRR.Code, profRR.Body.String())
	}
	var prof struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(profRR.Body.Bytes(), &prof)
	lastBody = nil
	runTest(map[string]any{
		"profile_id": prof.ID,
		"provider":   "openai",
		"model":      "gpt-saved",
		"base_url":   mockLLM.URL + "/v1",
		"streaming":  streaming,
		"max_tokens": 0,
	})
	if got := lastBody["max_tokens"]; got != float64(3456) {
		t.Fatalf("saved-profile testLLM max_tokens=%v, want 3456 (body=%v)", got, lastBody)
	}
}
