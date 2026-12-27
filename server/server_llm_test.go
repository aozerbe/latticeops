package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/aozerbe/latticeops/chatstate"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/sidequestion"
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
	if prof.ID > 0 {
		t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, prof.ID) })
	}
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

func TestPGListModelsRichOpenRouterMetadata(t *testing.T) {
	mockOR := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"data": [
				{
					"id": "anthropic/claude-sonnet-4.5",
					"name": "Anthropic: Claude Sonnet 4.5",
					"context_length": 200000,
					"pricing": {"prompt": "0.000003", "completion": "0.000015"},
					"supported_parameters": ["tools", "tool_choice", "reasoning"],
					"architecture": {"input_modalities": ["text", "image"]}
				},
				{
					"id": "meta-llama/llama-3.3-70b-instruct:free",
					"name": "Meta: Llama 3.3 70B (free)",
					"context_length": 131072,
					"pricing": {"prompt": "0", "completion": "0"},
					"supported_parameters": ["tools"]
				}
			]
		}`))
	}))
	defer mockOR.Close()

	s := &Server{}
	raw, _ := json.Marshal(map[string]any{
		"provider": "openrouter",
		"base_url": mockOR.URL + "/api/v1",
		"api_key":  "",
	})
	rr := httptest.NewRecorder()
	s.pgListModels(rr, httptest.NewRequest(http.MethodPost, "/api/llm/models", bytes.NewReader(raw)))
	if rr.Code != http.StatusOK {
		t.Fatalf("pgListModels status=%d body=%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		OK           bool     `json:"ok"`
		Models       []string `json:"models"`
		ModelDetails []struct {
			Model         string            `json:"model"`
			DisplayName   string            `json:"display_name"`
			ContextLength int               `json:"context_length"`
			IsFree        bool              `json:"is_free"`
			Capabilities  []string          `json:"capabilities"`
			Pricing       map[string]string `json:"pricing"`
		} `json:"model_details"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode pgListModels: %v", err)
	}
	if !resp.OK || len(resp.Models) != 2 || len(resp.ModelDetails) != 2 {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if resp.ModelDetails[0].ContextLength != 200000 || resp.ModelDetails[0].DisplayName != "Anthropic: Claude Sonnet 4.5" {
		t.Fatalf("unexpected first model detail: %+v", resp.ModelDetails[0])
	}
	if !resp.ModelDetails[1].IsFree {
		t.Fatalf("expected second model to be marked is_free=true: %+v", resp.ModelDetails[1])
	}
}

func TestOpenRouterKeyInfoAndEndpointsCheapestSort(t *testing.T) {
	mockOR := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/key":
			if r.Header.Get("Authorization") != "Bearer sk-or-test" {
				http.Error(w, `{"error":"invalid key"}`, http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"data":{"label":"my-key","usage":1.5,"limit":20,"limit_remaining":18.5,"is_free_tier":false}}`))
		case "/api/v1/models/qwen/qwen3-coder/endpoints":
			_, _ = w.Write([]byte(`{
				"data": {
					"id": "qwen/qwen3-coder",
					"endpoints": [
						{"provider_name":"DeepInfra","pricing":{"prompt":"0.00000040","completion":"0.00000120"},"supported_parameters":["tools"]},
						{"provider_name":"Prime Intellect","pricing":{"prompt":"0.00000015","completion":"0.00000045"},"supported_parameters":["tools"]},
						{"provider_name":"Relace","pricing":{"prompt":"0.00000020","completion":"0.00000060"},"supported_parameters":["tools"]}
					]
				}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockOR.Close()

	s := &Server{}

	// 1. Key info returns verified credits.
	keyRaw, _ := json.Marshal(map[string]any{"base_url": mockOR.URL + "/api/v1", "api_key": "sk-or-test"})
	keyRR := httptest.NewRecorder()
	s.pgOpenRouterKeyInfo(keyRR, httptest.NewRequest(http.MethodPost, "/api/llm/openrouter/key-info", bytes.NewReader(keyRaw)))
	var keyResp struct {
		OK             bool     `json:"ok"`
		Label          string   `json:"label"`
		LimitRemaining *float64 `json:"limit_remaining"`
	}
	if err := json.Unmarshal(keyRR.Body.Bytes(), &keyResp); err != nil {
		t.Fatalf("decode key-info: %v", err)
	}
	if !keyResp.OK || keyResp.Label != "my-key" || keyResp.LimitRemaining == nil || *keyResp.LimitRemaining != 18.5 {
		t.Fatalf("unexpected key-info: %+v", keyResp)
	}

	// 2. Endpoints are sorted cheapest first (Prime Intellect -> Relace -> DeepInfra).
	epRaw, _ := json.Marshal(map[string]any{"model": "qwen/qwen3-coder:floor", "base_url": mockOR.URL + "/api/v1"})
	epRR := httptest.NewRecorder()
	s.pgOpenRouterEndpoints(epRR, httptest.NewRequest(http.MethodPost, "/api/llm/openrouter/endpoints", bytes.NewReader(epRaw)))
	var epResp struct {
		OK        bool `json:"ok"`
		Endpoints []struct {
			ProviderName  string `json:"provider_name"`
			SupportsTools bool   `json:"supports_tools"`
		} `json:"endpoints"`
	}
	if err := json.Unmarshal(epRR.Body.Bytes(), &epResp); err != nil {
		t.Fatalf("decode endpoints: %v", err)
	}
	if !epResp.OK || len(epResp.Endpoints) != 3 {
		t.Fatalf("unexpected endpoints: %+v", epResp)
	}
	if epResp.Endpoints[0].ProviderName != "Prime Intellect" || epResp.Endpoints[1].ProviderName != "Relace" || epResp.Endpoints[2].ProviderName != "DeepInfra" {
		t.Fatalf("expected cheapest-first order [Prime Intellect, Relace, DeepInfra], got %+v", epResp.Endpoints)
	}
}

func TestOpenRouterEnrichedKeyInfoEndpointsAndModels(t *testing.T) {
	mockOR := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/key":
			_, _ = w.Write([]byte(`{"data":{"label":"or-prod","usage":2.25,"usage_daily":0.5,"usage_weekly":1.2,"usage_monthly":2.25,"byok_usage":0.1,"limit":50,"limit_remaining":47.75,"limit_reset":"daily","is_free_tier":false,"is_provisioning_key":false,"rate_limit":{"requests":120,"interval":"10s"}}}`))
		case "/api/v1/credits":
			_, _ = w.Write([]byte(`{"data":{"total_credits":100.0,"total_usage":22.5}}`))
		case "/api/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"deepseek/deepseek-chat","name":"DeepSeek Chat","context_length":163840,"pricing":{"prompt":"0.0000003","completion":"0.0000009","request":"0","image":"0"},"supported_parameters":["tools","reasoning","max_tokens"],"architecture":{"modality":"text->text","input_modalities":["text"],"output_modalities":["text"]},"top_provider":{"context_length":163840,"max_completion_tokens":8192,"is_moderated":false},"per_request_limits":{"prompt_tokens":163840}}]}`))
		case "/api/v1/models/deepseek/deepseek-chat/endpoints":
			_, _ = w.Write([]byte(`{"data":{"id":"deepseek/deepseek-chat","endpoints":[{"name":"DeepSeek via Relace","provider_name":"Relace","tag":"relace","status":0,"context_length":163840,"max_completion_tokens":8192,"quantization":"fp8","pricing":{"prompt":"0.0000003","completion":"0.0000009","request":"0","image":"0"},"supported_parameters":["tools","reasoning"],"uptime_last_30m":99.8,"latency_last_30m":{"p50":240,"p95":510},"throughput_last_30m":{"p50":85.4},"can_abort":true,"zdr":true,"data_retention":"zero"}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockOR.Close()

	s := &Server{}

	// 1. Key info merges /key + /credits.
	keyRaw, _ := json.Marshal(map[string]any{"base_url": mockOR.URL + "/api/v1", "api_key": "sk-or-test"})
	keyRR := httptest.NewRecorder()
	s.pgOpenRouterKeyInfo(keyRR, httptest.NewRequest(http.MethodPost, "/api/llm/openrouter/key-info", bytes.NewReader(keyRaw)))
	var keyResp map[string]any
	if err := json.Unmarshal(keyRR.Body.Bytes(), &keyResp); err != nil {
		t.Fatal(err)
	}
	if keyResp["ok"] != true || keyResp["usage_daily"] != 0.5 || keyResp["usage_weekly"] != 1.2 || keyResp["usage_monthly"] != 2.25 || keyResp["limit_reset"] != "daily" {
		t.Fatalf("unexpected enriched key-info: %+v", keyResp)
	}
	credits, _ := keyResp["credits"].(map[string]any)
	if credits == nil || credits["total_credits"] != 100.0 || credits["remaining_credits"] != 77.5 {
		t.Fatalf("unexpected credits in key-info: %+v", credits)
	}
	rl, _ := keyResp["rate_limit"].(map[string]any)
	if rl == nil || rl["requests"] != float64(120) || rl["interval"] != "10s" {
		t.Fatalf("unexpected rate_limit: %+v", rl)
	}

	// 2. Models include supported_parameters, architecture, top_provider, per_request_limits, pricing.
	mRaw, _ := json.Marshal(map[string]any{"provider": "openrouter", "base_url": mockOR.URL + "/api/v1"})
	mRR := httptest.NewRecorder()
	s.pgListModels(mRR, httptest.NewRequest(http.MethodPost, "/api/llm/models", bytes.NewReader(mRaw)))
	var mResp map[string]any
	if err := json.Unmarshal(mRR.Body.Bytes(), &mResp); err != nil {
		t.Fatal(err)
	}
	details, _ := mResp["model_details"].([]any)
	if len(details) != 1 {
		t.Fatalf("expected 1 model detail, got %+v", mResp)
	}
	md, _ := details[0].(map[string]any)
	if md["top_provider"] == nil || md["architecture"] == nil || md["per_request_limits"] == nil || md["supported_parameters"] == nil {
		t.Fatalf("missing rich model_details fields: %+v", md)
	}

	// 3. Endpoints include latency/throughput/zdr/can_abort/supported_parameters/quantization.
	epRaw, _ := json.Marshal(map[string]any{"model": "deepseek/deepseek-chat", "base_url": mockOR.URL + "/api/v1"})
	epRR := httptest.NewRecorder()
	s.pgOpenRouterEndpoints(epRR, httptest.NewRequest(http.MethodPost, "/api/llm/openrouter/endpoints", bytes.NewReader(epRaw)))
	var epResp map[string]any
	if err := json.Unmarshal(epRR.Body.Bytes(), &epResp); err != nil {
		t.Fatal(err)
	}
	eps, _ := epResp["endpoints"].([]any)
	if len(eps) != 1 {
		t.Fatalf("expected 1 endpoint, got %+v", epResp)
	}
	ep0, _ := eps[0].(map[string]any)
	if ep0["quantization"] != "fp8" || ep0["zdr"] != true || ep0["can_abort"] != true || ep0["data_retention"] != "zero" || ep0["latency_last_30m"] == nil || ep0["throughput_last_30m"] == nil || ep0["supported_parameters"] == nil {
		t.Fatalf("missing enriched endpoint fields: %+v", ep0)
	}
}

func TestTestLLMOpenRouterParityAndStoredProfileFallback(t *testing.T) {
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
	mockLLM := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		lastBody = body
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl_1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
	}))
	defer mockLLM.Close()

	original := http.DefaultTransport
	tr := original.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, mockLLM.Listener.Addr().String())
	}
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	http.DefaultTransport = tr
	t.Cleanup(func() { http.DefaultTransport = original; tr.CloseIdleConnections() })

	maxTok := 1024
	excl := true
	zdr := true
	profID, err := m.pg.SaveProfile(&db.LLMProfile{
		Name:               "testllm-or-stored",
		Format:             "openai",
		Model:              "deepseek/deepseek-chat",
		BaseURL:            "https://openrouter.ai/api/v1",
		APIKey:             "sk-or-stored",
		Streaming:          false,
		ProviderModels:     []string{"qwen/qwen3-coder"},
		Transforms:         []string{"middle-out"},
		ReasoningMaxTokens: &maxTok,
		ReasoningExclude:   &excl,
		ProviderRouting:    &db.ProviderRouting{Only: []string{"Relace"}, ZDR: &zdr},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, profID) })

	// Stored-profile fallback when profile_id is passed and optional OpenRouter fields are omitted.
	raw, _ := json.Marshal(map[string]any{
		"profile_id": profID,
		"provider":   "openai",
		"model":      "deepseek/deepseek-chat",
		"base_url":   "https://openrouter.ai/api/v1",
		"streaming":  false,
	})
	rr := httptest.NewRecorder()
	s.testLLM(rr, httptest.NewRequest(http.MethodPost, "/api/llm/test", bytes.NewReader(raw)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp["ok"] != true {
		t.Fatalf("expected ok=true, got %+v", resp)
	}
	if models, _ := lastBody["models"].([]any); len(models) != 1 || models[0] != "qwen/qwen3-coder" {
		t.Fatalf("expected fallback models in testLLM body, got %v", lastBody["models"])
	}
	if transforms, _ := lastBody["transforms"].([]any); len(transforms) != 1 || transforms[0] != "middle-out" {
		t.Fatalf("expected fallback transforms in testLLM body, got %v", lastBody["transforms"])
	}
	if prov, _ := lastBody["provider"].(map[string]any); prov == nil || prov["zdr"] != true {
		t.Fatalf("expected fallback provider routing in testLLM body, got %v", lastBody["provider"])
	}
}

func TestOpenRouterOverridesCacheResolutionAndUnbindAgents(t *testing.T) {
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

	origActive, _ := m.pg.ActiveProfile()
	origPlanner, _ := m.pg.GetAgentByKey("planner")
	origWorker, _ := m.pg.GetAgentByKey("worker")
	t.Cleanup(func() {
		if origPlanner != nil {
			_ = m.pg.SetAgentLLMProfile("planner", origPlanner.LLMProfileID)
			_ = m.pg.SetAgentOpenRouterOverride("planner", origPlanner.OpenRouterOverride)
		} else {
			_ = m.pg.SetAgentLLMProfile("planner", nil)
			_ = m.pg.SetAgentOpenRouterOverride("planner", nil)
		}
		if origWorker != nil {
			_ = m.pg.SetAgentLLMProfile("worker", origWorker.LLMProfileID)
			_ = m.pg.SetAgentOpenRouterOverride("worker", origWorker.OpenRouterOverride)
		} else {
			_ = m.pg.SetAgentLLMProfile("worker", nil)
			_ = m.pg.SetAgentOpenRouterOverride("worker", nil)
		}
		if origActive != nil {
			_ = m.pg.SetActiveProfile(origActive.ID)
		}
	})

	// 1. Create two profiles: legacy profile (pinned to planner/worker) + new OpenRouter profile.
	legacyID, err := m.pg.SaveProfile(&db.LLMProfile{
		Name: "legacy-pin", Format: "openai", BaseURL: "http://127.0.0.1:49991/v1", Model: "legacy-model", APIKey: "k1", Streaming: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, legacyID) })
	if err := m.pg.SetAgentLLMProfile("planner", &legacyID); err != nil {
		t.Fatal(err)
	}
	if err := m.pg.SetAgentLLMProfile("worker", &legacyID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = m.pg.SetAgentLLMProfile("planner", nil)
		_ = m.pg.SetAgentLLMProfile("worker", nil)
	})

	orID, err := m.pg.SaveProfile(&db.LLMProfile{
		Name: "or-global", Format: "openai", BaseURL: "https://openrouter.ai/api/v1", Model: "deepseek/deepseek-chat", APIKey: "sk-or-test", Streaming: true,
		RatePerSecond: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, orID) })

	// 2. Activate OpenRouter profile with unbind_agent_keys=["planner"], then unbind_agents=true.
	actRaw1, _ := json.Marshal(map[string]any{"id": orID, "unbind_agent_keys": []string{"planner"}})
	actRR1 := httptest.NewRecorder()
	s.pgActivateProfile(actRR1, httptest.NewRequest(http.MethodPost, "/api/llm/profiles/active", bytes.NewReader(actRaw1)))
	if actRR1.Code != http.StatusOK {
		t.Fatalf("activate1 status=%d body=%s", actRR1.Code, actRR1.Body.String())
	}
	if pl, _ := m.pg.GetAgentByKey("planner"); pl == nil || pl.LLMProfileID != nil {
		t.Fatalf("expected planner unbound, got %+v", pl)
	}
	if wk, _ := m.pg.GetAgentByKey("worker"); wk == nil || wk.LLMProfileID == nil || *wk.LLMProfileID != legacyID {
		t.Fatalf("expected worker still pinned to legacy, got %+v", wk)
	}

	actRaw2, _ := json.Marshal(map[string]any{"id": orID, "unbind_agents": true})
	actRR2 := httptest.NewRecorder()
	s.pgActivateProfile(actRR2, httptest.NewRequest(http.MethodPost, "/api/llm/profiles/active", bytes.NewReader(actRaw2)))
	if actRR2.Code != http.StatusOK {
		t.Fatalf("activate2 status=%d body=%s", actRR2.Code, actRR2.Body.String())
	}
	if wk, _ := m.pg.GetAgentByKey("worker"); wk == nil || wk.LLMProfileID != nil {
		t.Fatalf("expected worker unbound by unbind_agents=true, got %+v", wk)
	}

	// 3. Set agent openrouter_override on worker via PUT /api/agents/{key}/config.
	ovBody, _ := json.Marshal(map[string]any{
		"openrouter_override": map[string]any{
			"model":            "qwen/qwen3-coder",
			"provider_routing": map[string]any{"only": []string{"Relace"}},
		},
	})
	reqCfg := httptest.NewRequest(http.MethodPut, "/api/agents/worker/config", bytes.NewReader(ovBody))
	reqCfg.SetPathValue("key", "worker")
	rrCfg := httptest.NewRecorder()
	s.pgSaveAgentConfig(rrCfg, reqCfg)
	if rrCfg.Code != http.StatusOK {
		t.Fatalf("pgSaveAgentConfig status=%d body=%s", rrCfg.Code, rrCfg.Body.String())
	}

	// Verify GET /api/agents/{key} returns effective_llm with agent_override.
	reqGet := httptest.NewRequest(http.MethodGet, "/api/agents/worker", nil)
	reqGet.SetPathValue("key", "worker")
	rrGet := httptest.NewRecorder()
	s.pgGetAgent(rrGet, reqGet)
	var getAgentResp struct {
		Agent AgentDTO `json:"agent"`
	}
	if err := json.Unmarshal(rrGet.Body.Bytes(), &getAgentResp); err != nil {
		t.Fatal(err)
	}
	if getAgentResp.Agent.EffectiveLLM == nil || getAgentResp.Agent.EffectiveLLM.EffectiveModel != "qwen/qwen3-coder" || getAgentResp.Agent.EffectiveLLM.OverrideSource != "agent_override" {
		t.Fatalf("unexpected worker EffectiveLLM: %+v", getAgentResp.Agent.EffectiveLLM)
	}

	// 4. Create task & set task-level openrouter_override via PUT /api/tasks/{id}/llm.
	task, err := m.CreateTask("override task", "test task override", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	tidNum, _ := strconv.ParseInt(task.ID, 10, 64)
	t.Cleanup(func() { _ = m.pg.DeleteTask(tidNum) })

	taskOvBody, _ := json.Marshal(map[string]any{
		"openrouter_override": map[string]any{
			"model":      "anthropic/claude-sonnet-4.5",
			"transforms": []string{"middle-out"},
		},
	})
	reqTaskLLM := httptest.NewRequest(http.MethodPut, "/api/tasks/"+task.ID+"/llm", bytes.NewReader(taskOvBody))
	reqTaskLLM.SetPathValue("id", task.ID)
	rrTaskLLM := httptest.NewRecorder()
	s.updateTaskLLMProfiles(rrTaskLLM, reqTaskLLM)
	if rrTaskLLM.Code != http.StatusOK {
		t.Fatalf("updateTaskLLMProfiles status=%d body=%s", rrTaskLLM.Code, rrTaskLLM.Body.String())
	}

	// Task resolution reflects task_override precedence over agent_override.
	reqRes := httptest.NewRequest(http.MethodGet, "/api/tasks/"+task.ID+"/llm/resolution", nil)
	reqRes.SetPathValue("id", task.ID)
	rrRes := httptest.NewRecorder()
	s.taskLLMResolutionHandler(rrRes, reqRes)
	if rrRes.Code != http.StatusOK {
		t.Fatalf("taskLLMResolutionHandler status=%d body=%s", rrRes.Code, rrRes.Body.String())
	}
	var resMap map[string]taskLLMResolution
	if err := json.Unmarshal(rrRes.Body.Bytes(), &resMap); err != nil {
		t.Fatal(err)
	}
	if resMap["worker"].EffectiveModel != "anthropic/claude-sonnet-4.5" || resMap["worker"].OverrideSource != "task_override" {
		t.Fatalf("expected task_override on worker resolution, got %+v", resMap["worker"])
	}

	// taskLLMRuntime.current() resolves the overridden model & caches by (profileID, overrideHash).
	rt := &taskLLMRuntime{s: s, taskID: task.ID, agentKey: "worker"}
	sel, err := rt.current()
	if err != nil {
		t.Fatalf("rt.current() err=%v", err)
	}
	if sel.cfg.Model != "anthropic/claude-sonnet-4.5" || len(sel.cfg.Transforms) != 1 || sel.cfg.Transforms[0] != "middle-out" {
		t.Fatalf("unexpected taskLLMRuntime selection cfg: %+v", sel.cfg)
	}

	// 5. Override-aware providerForProfileWithOverride shares profileID rate gate & caches distinctly.
	baseProv, _, ok := s.providerForProfile(orID)
	if !ok || baseProv == nil {
		t.Fatal("base providerForProfile failed")
	}
	ov1 := &db.OpenRouterOverride{Model: "qwen/qwen3-coder"}
	ov2 := &db.OpenRouterOverride{Model: "anthropic/claude-sonnet-4.5"}
	p1, cfg1, ok1 := s.providerForProfileWithOverride(orID, ov1)
	p2, cfg2, ok2 := s.providerForProfileWithOverride(orID, ov2)
	if !ok1 || !ok2 || p1 == p2 || cfg1.Model == cfg2.Model {
		t.Fatalf("expected distinct cached providers per overrideHash, ok=(%v,%v)", ok1, ok2)
	}
	p1Again, _, _ := s.providerForProfileWithOverride(orID, ov1)
	if p1 != p1Again {
		t.Fatal("expected providerForProfileWithOverride cache hit for identical override")
	}

	// 6. Task-scoped conversation inherits task override when conv.llm_profile_id == nil,
	//    and sideProviderForParent resolves overridden snapshot without false identity errors.
	conv, err := m.pg.CreateConversationWithContext("mainagent", "task scoped", nil, &tidNum, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.pg.DeleteConversation(conv.ID) })
	ca := s.resolveChatAgent(conv)
	if ca == nil {
		t.Fatal("expected resolved ChatAgent for task-scoped conversation")
	}
	_, convCfg, _ := s.providerForProfileWithOverride(orID, ov2)
	snapModel := sideModel(convCfg, orID, "or-global")
	sp, err := s.sideProviderForParent(sidequestion.Parent{ConversationID: conv.ID}, snapModel)
	if err != nil || sp == nil {
		t.Fatalf("expected sideProviderForParent to resolve overridden conversation model, got err=%v", err)
	}
	if !strings.Contains(convCfg.Model, "claude-sonnet-4.5") {
		t.Fatalf("unexpected convCfg model: %s", convCfg.Model)
	}
}

func TestConversationContextSkipsTaskChainAndKeepsTaskOverride(t *testing.T) {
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

	origActive, _ := m.pg.ActiveProfile()
	origMain, _ := m.pg.GetAgentByKey("mainagent")
	t.Cleanup(func() {
		if origMain != nil {
			_ = m.pg.SetAgentLLMProfile("mainagent", origMain.LLMProfileID)
			_ = m.pg.SetAgentOpenRouterOverride("mainagent", origMain.OpenRouterOverride)
		} else {
			_ = m.pg.SetAgentLLMProfile("mainagent", nil)
			_ = m.pg.SetAgentOpenRouterOverride("mainagent", nil)
		}
		if origActive != nil {
			_ = m.pg.SetActiveProfile(origActive.ID)
		}
	})
	_ = m.pg.SetAgentLLMProfile("mainagent", nil)
	_ = m.pg.SetAgentOpenRouterOverride("mainagent", nil)

	globalID, err := m.pg.SaveProfile(&db.LLMProfile{
		Name: "global-ctx-prof", Format: "openai", BaseURL: "https://openrouter.ai/api/v1", Model: "deepseek/deepseek-chat", APIKey: "k-global", Streaming: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, globalID) })
	actGlobalBody, _ := json.Marshal(map[string]any{"id": globalID})
	actGlobalRR := httptest.NewRecorder()
	s.pgActivateProfile(actGlobalRR, httptest.NewRequest(http.MethodPost, "/api/llm/profiles/active", bytes.NewReader(actGlobalBody)))
	if actGlobalRR.Code != http.StatusOK {
		t.Fatalf("pgActivateProfile(globalID) status=%d body=%s", actGlobalRR.Code, actGlobalRR.Body.String())
	}

	chainID, err := m.pg.SaveProfile(&db.LLMProfile{
		Name: "chain-ctx-prof", Format: "openai", BaseURL: "https://openrouter.ai/api/v1", Model: "google/gemini-2.5-pro", APIKey: "k-chain", Streaming: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, chainID) })

	task, err := m.CreateTaskWithOptions("ctx task chain", "task with chain and override", db.TaskCreateOptions{
		LLMProfileIDs: []int64{chainID},
	})
	if err != nil {
		t.Fatal(err)
	}
	tidNum, _ := strconv.ParseInt(task.ID, 10, 64)
	t.Cleanup(func() { _ = m.pg.DeleteTask(tidNum) })
	if err := m.pg.SetTaskOpenRouterOverride(tidNum, &db.OpenRouterOverride{Model: "anthropic/claude-sonnet-4.5"}); err != nil {
		t.Fatal(err)
	}

	conv, err := m.pg.CreateConversationWithContext("mainagent", "task scoped ctx", nil, &tidNum, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.pg.DeleteConversation(conv.ID) })

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/conversations/"+strconv.FormatInt(conv.ID, 10)+"/context", nil)
	s.chatContextHTTP(rec, req, chatstate.SessionRef{ConversationID: conv.ID})
	if rec.Code != http.StatusOK {
		t.Fatalf("chatContextHTTP status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got chatContextResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.EffectiveLLM == nil {
		t.Fatalf("expected non-nil EffectiveLLM in response: %s", rec.Body.String())
	}
	if got.EffectiveLLM.EffectiveProfileID == nil || *got.EffectiveLLM.EffectiveProfileID != globalID {
		t.Fatalf("expected conversation context to use global profile %d (not task_chain %d), got %+v", globalID, chainID, got.EffectiveLLM)
	}
	if got.ProfileID != globalID {
		t.Fatalf("expected ContextView ProfileID=%d to match EffectiveProfileID, got %d", globalID, got.ProfileID)
	}
	if got.EffectiveLLM.EffectiveModel != "anthropic/claude-sonnet-4.5" || got.EffectiveLLM.OverrideSource != "task_override" {
		t.Fatalf("expected task_override model on EffectiveLLM, got %+v", got.EffectiveLLM)
	}
	if got.Model != "anthropic/claude-sonnet-4.5" {
		t.Fatalf("expected ContextView Model to match EffectiveModel, got %q", got.Model)
	}

	// Task-run session (ref.TaskID > 0) still inherits task_chain.
	_, taskBudgetID, taskEffLLM, ok := s.chatContextBudgetWithLLM(chatstate.SessionRef{TaskID: tidNum})
	if !ok || taskBudgetID != chainID || taskEffLLM == nil || taskEffLLM.EffectiveProfileID == nil || *taskEffLLM.EffectiveProfileID != chainID {
		t.Fatalf("expected task session to retain task_chain %d, got id=%d eff=%+v ok=%v", chainID, taskBudgetID, taskEffLLM, ok)
	}
}

func TestChatCompactHTTPUsesOpenRouterOverride(t *testing.T) {
	t.Setenv("LATTICEOPS_LOCAL_LLM_ONLY", "false")
	f := newHistoryFixture(t)
	for i := 0; i < 4; i++ {
		f.turn(t, fmt.Sprintf("turn-%d ", i)+strings.Repeat("detail ", 500))
	}
	runs, err := f.s.m.pg.ChatHistoryRuns(t.Context(), f.ref)
	if err != nil || len(runs) == 0 {
		t.Fatalf("ChatHistoryRuns err=%v len=%d", err, len(runs))
	}
	last, _ := f.s.m.pg.ChatContext(t.Context(), f.ref)
	last.Source = "request"
	last.Request = llm.CompletionRequest{System: []string{"system"}, MaxTokens: 100}
	last.Sequence = 1
	last.HistoryRevision = runs[len(runs)-1].HistoryRevision
	last.ProfileIdentity = "fixture"
	last.Window = 64000
	last.OutputReserve = 4096
	last.Compactor = "native"
	if err := f.s.m.pg.SaveChatContext(t.Context(), f.ref, runs[len(runs)-1].ID, last); err != nil {
		t.Fatal(err)
	}

	origActive, _ := f.s.m.pg.ActiveProfile()
	origAuto, _ := f.s.m.pg.GetAgentByKey("auto")
	t.Cleanup(func() {
		if origAuto != nil {
			_ = f.s.m.pg.SetAgentLLMProfile("auto", origAuto.LLMProfileID)
			_ = f.s.m.pg.SetAgentOpenRouterOverride("auto", origAuto.OpenRouterOverride)
		} else {
			_ = f.s.m.pg.SetAgentLLMProfile("auto", nil)
			_ = f.s.m.pg.SetAgentOpenRouterOverride("auto", nil)
		}
		if origActive != nil {
			_ = f.s.m.pg.SetActiveProfile(origActive.ID)
		}
	})

	var (
		mu            sync.Mutex
		compactModels []string
	)
	mockOR := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if m, _ := body["model"].(string); m != "" {
			mu.Lock()
			compactModels = append(compactModels, m)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"cmp1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"Compacted summary."},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
	}))
	defer mockOR.Close()

	original := http.DefaultTransport
	tr := original.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, mockOR.Listener.Addr().String())
	}
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	http.DefaultTransport = tr
	t.Cleanup(func() { http.DefaultTransport = original; tr.CloseIdleConnections() })

	// 1. Profile-backed conversation (id > 0) with agent openrouter_override.
	profID, err := f.s.m.pg.SaveProfile(&db.LLMProfile{
		Name: "compact-or-base", Format: "openai", BaseURL: "https://openrouter.ai/api/v1", Model: "deepseek/deepseek-chat", APIKey: "sk-compact", Streaming: false, ContextWindowK: 64, MaxTokens: 4096,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = f.s.m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, profID) })
	actProfBody, _ := json.Marshal(map[string]any{"id": profID})
	actProfRR := httptest.NewRecorder()
	f.s.pgActivateProfile(actProfRR, httptest.NewRequest(http.MethodPost, "/api/llm/profiles/active", bytes.NewReader(actProfBody)))
	if actProfRR.Code != http.StatusOK {
		t.Fatalf("pgActivateProfile status=%d body=%s", actProfRR.Code, actProfRR.Body.String())
	}
	if err := f.s.m.pg.SetAgentOpenRouterOverride("auto", &db.OpenRouterOverride{Model: "anthropic/claude-sonnet-4.5"}); err != nil {
		t.Fatal(err)
	}
	f.s.invalidateProfileAgents()

	state1, err := f.s.m.pg.ChatControlState(t.Context(), f.ref)
	if err != nil {
		t.Fatal(err)
	}
	body1, _ := json.Marshal(map[string]any{
		"client_request_id": "compact-profile-1",
		"expected_revision": strconv.FormatInt(state1.Revision, 10),
		"keep_recent":       1,
	})
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodPost, "/api/conversations/compact", bytes.NewReader(body1))
	f.s.chatCompactHTTP(rec1, req1, f.ref)
	if rec1.Code != http.StatusOK {
		t.Fatalf("chatCompactHTTP (profile) status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	mu.Lock()
	gotModels := append([]string(nil), compactModels...)
	mu.Unlock()
	if len(gotModels) != 1 || gotModels[0] != "anthropic/claude-sonnet-4.5" {
		t.Fatalf("expected profile compaction to use overridden model anthropic/claude-sonnet-4.5, got %v", gotModels)
	}

	// 2. Global env fallback (id == 0) with agent openrouter_override.
	_, _ = f.s.m.pg.Exec(`UPDATE llm_profiles SET is_active=false`)
	f.s.invalidateProfileAgents()
	f.s.cfgMu.Lock()
	f.s.llmOn = true
	f.s.llmProf = "env-or-base"
	f.s.llmCfg.Format = llm.FormatOpenAI
	f.s.llmCfg.BaseURL = "https://openrouter.ai/api/v1"
	f.s.llmCfg.Model = "deepseek/deepseek-chat"
	f.s.llmCfg.APIKey = "sk-env"
	f.s.llmCfg.Stream = false
	f.s.llmCfg.ContextWindowK = 64
	f.s.llmCfg.MaxTokens = 4096
	f.s.cfgMu.Unlock()
	if err := f.s.m.pg.SetAgentOpenRouterOverride("auto", &db.OpenRouterOverride{Model: "qwen/qwen3-coder"}); err != nil {
		t.Fatal(err)
	}

	state2, err := f.s.m.pg.ChatControlState(t.Context(), f.ref)
	if err != nil {
		t.Fatal(err)
	}
	body2, _ := json.Marshal(map[string]any{
		"client_request_id": "compact-env-2",
		"expected_revision": strconv.FormatInt(state2.Revision, 10),
		"keep_recent":       1,
	})
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/api/conversations/compact", bytes.NewReader(body2))
	f.s.chatCompactHTTP(rec2, req2, f.ref)
	if rec2.Code != http.StatusOK {
		t.Fatalf("chatCompactHTTP (global env) status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	mu.Lock()
	gotModels = append([]string(nil), compactModels...)
	mu.Unlock()
	if len(gotModels) != 2 || gotModels[1] != "qwen/qwen3-coder" {
		t.Fatalf("expected global env compaction to use overridden model qwen/qwen3-coder, got %v", gotModels)
	}
}
