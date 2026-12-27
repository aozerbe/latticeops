package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenAIBuildBodyProviderRouting(t *testing.T) {
	allowFalse := false
	reqParamsTrue := true
	zdrTrue := true
	negPrice := -0.01
	promptMax := 0.000002
	completionMax := 0.00001
	p := &openaiProvider{
		cfg: Config{
			Format:  FormatOpenAI,
			BaseURL: "https://openrouter.ai/api/v1",
			Model:   "qwen/qwen3-coder",
			ProviderRouting: &ProviderRouting{
				Order:             []string{"DeepInfra", "Together", "deepinfra"},
				Only:              []string{"Relace", "Prime Intellect", "relace"},
				Ignore:            []string{"BadProv", "badprov", " "},
				Sort:              "LATENCY",
				Partition:         "MODEL",
				AllowFallbacks:    &allowFalse,
				RequireParameters: &reqParamsTrue,
				DataCollection:    "DENY",
				ZDR:               &zdrTrue,
				Quantizations:     []string{"FP8", "bf16", "fp8"},
				MaxPrice: &ProviderMaxPrice{
					Prompt:     &promptMax,
					Completion: &completionMax,
					Request:    &negPrice,
				},
			},
			ProviderModels: []string{"deepseek/deepseek-chat", "qwen/qwen3-coder", "deepseek/deepseek-chat"},
			Transforms:     []string{"middle-out", "MIDDLE-OUT"},
		},
	}
	raw, err := p.buildBody(CompletionRequest{
		Messages: []Message{{Role: RoleUser, Content: []ContentBlock{TextBlock("hi")}}},
	}, false)
	if err != nil {
		t.Fatalf("buildBody: %v", err)
	}
	var decoded struct {
		Provider   *ProviderRouting `json:"provider"`
		Models     []string         `json:"models"`
		Transforms []string         `json:"transforms"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.Provider == nil {
		t.Fatalf("expected provider routing in request body, got %s", string(raw))
	}
	if decoded.Provider.Sort != "latency" || decoded.Provider.Partition != "model" || decoded.Provider.DataCollection != "deny" {
		t.Fatalf("unexpected routing enums: %+v", decoded.Provider)
	}
	if len(decoded.Provider.Only) != 2 || len(decoded.Provider.Ignore) != 1 || decoded.Provider.Ignore[0] != "BadProv" {
		t.Fatalf("unexpected only/ignore: %+v", decoded.Provider)
	}
	if decoded.Provider.RequireParameters == nil || !*decoded.Provider.RequireParameters {
		t.Fatalf("expected require_parameters=true, got %+v", decoded.Provider.RequireParameters)
	}
	if decoded.Provider.ZDR == nil || !*decoded.Provider.ZDR {
		t.Fatalf("expected zdr=true, got %+v", decoded.Provider.ZDR)
	}
	if len(decoded.Provider.Quantizations) != 2 || decoded.Provider.Quantizations[0] != "fp8" || decoded.Provider.Quantizations[1] != "bf16" {
		t.Fatalf("unexpected quantizations: %+v", decoded.Provider.Quantizations)
	}
	if decoded.Provider.MaxPrice == nil || decoded.Provider.MaxPrice.Prompt == nil || *decoded.Provider.MaxPrice.Prompt != promptMax || decoded.Provider.MaxPrice.Request != nil {
		t.Fatalf("unexpected max_price (negative should clamp to nil): %+v", decoded.Provider.MaxPrice)
	}
	if len(decoded.Models) != 2 || decoded.Models[0] != "deepseek/deepseek-chat" {
		t.Fatalf("unexpected models fallback list: %+v", decoded.Models)
	}
	if len(decoded.Transforms) != 1 || decoded.Transforms[0] != "middle-out" {
		t.Fatalf("unexpected transforms: %+v", decoded.Transforms)
	}

	// Invalid enums + all-negative max_price normalize to nil.
	badRouting := (&ProviderRouting{
		Sort:           "bogus",
		Partition:      "bogus",
		DataCollection: "bogus",
		MaxPrice:       &ProviderMaxPrice{Prompt: &negPrice},
	}).Normalize()
	if badRouting != nil {
		t.Fatalf("expected invalid/empty routing to normalize to nil, got %+v", badRouting)
	}

	// Empty / nil provider routing must be omitted completely.
	pEmpty := &openaiProvider{cfg: Config{Format: FormatOpenAI, BaseURL: "https://api.openai.com/v1", Model: "gpt-4o"}}
	rawEmpty, err := pEmpty.buildBody(CompletionRequest{
		Messages: []Message{{Role: RoleUser, Content: []ContentBlock{TextBlock("hi")}}},
	}, false)
	if err != nil {
		t.Fatalf("buildBody empty: %v", err)
	}
	var m map[string]any
	_ = json.Unmarshal(rawEmpty, &m)
	for _, k := range []string{"provider", "models", "transforms", "reasoning"} {
		if _, exists := m[k]; exists {
			t.Fatalf("expected no %q key when unset, got %s", k, string(rawEmpty))
		}
	}
}

func TestOpenAINonOpenRouterStripsOpenRouterFields(t *testing.T) {
	maxTok := 1024
	excl := true
	zdr := true
	nonOpenRouterURLs := []string{
		"https://api.openai.com/v1",
		"http://127.0.0.1:4098/v1",
		"http://localhost:11434/v1",
		"https://openrouter.example.com/v1",
	}
	for _, baseURL := range nonOpenRouterURLs {
		t.Run(baseURL, func(t *testing.T) {
			p := &openaiProvider{
				cfg: Config{
					Format:             FormatOpenAI,
					BaseURL:            baseURL,
					Model:              "gpt-4o",
					ReasoningEffort:    "medium",
					ReasoningMaxTokens: &maxTok,
					ReasoningExclude:   &excl,
					ProviderRouting: &ProviderRouting{
						Order: []string{"venice"},
						Only:  []string{"Relace"},
						ZDR:   &zdr,
					},
					ProviderModels: []string{"deepseek/deepseek-chat"},
					Transforms:     []string{"middle-out"},
				},
			}
			raw, err := p.buildBody(CompletionRequest{
				Messages: []Message{{Role: RoleUser, Content: []ContentBlock{TextBlock("hi")}}},
			}, false)
			if err != nil {
				t.Fatalf("buildBody: %v", err)
			}
			var decoded map[string]any
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			for _, k := range []string{"provider", "models", "transforms", "reasoning"} {
				if _, exists := decoded[k]; exists {
					t.Fatalf("non-OpenRouter endpoint %s must not receive %q field, got %s", baseURL, k, string(raw))
				}
			}
			if decoded["reasoning_effort"] != "medium" {
				t.Fatalf("expected reasoning_effort=medium on non-OpenRouter endpoint %s, got %v", baseURL, decoded["reasoning_effort"])
			}
		})
	}

	// OpenRouter subdomains (e.g. api.openrouter.ai) still receive OpenRouter routing fields.
	pSub := &openaiProvider{
		cfg: Config{
			Format:          FormatOpenAI,
			BaseURL:         "https://api.openrouter.ai/api/v1",
			Model:           "deepseek/deepseek-chat",
			ProviderRouting: &ProviderRouting{Order: []string{"venice"}, ZDR: &zdr},
			ProviderModels:  []string{"qwen/qwen3-coder"},
			Transforms:      []string{"middle-out"},
		},
	}
	rawSub, err := pSub.buildBody(CompletionRequest{
		Messages: []Message{{Role: RoleUser, Content: []ContentBlock{TextBlock("hi")}}},
	}, false)
	if err != nil {
		t.Fatalf("buildBody subdomain: %v", err)
	}
	var decodedSub map[string]any
	if err := json.Unmarshal(rawSub, &decodedSub); err != nil {
		t.Fatalf("unmarshal subdomain: %v", err)
	}
	for _, k := range []string{"provider", "models", "transforms"} {
		if _, exists := decodedSub[k]; !exists {
			t.Fatalf("OpenRouter endpoint must receive %q field, got %s", k, string(rawSub))
		}
	}
}

func TestOpenAIBuildBodyOpenRouterReasoning(t *testing.T) {
	maxTok := 2048
	exclFalse := false
	p := &openaiProvider{
		cfg: Config{
			Format:             FormatOpenAI,
			BaseURL:            "https://openrouter.ai/api/v1",
			Model:              "deepseek/deepseek-r1",
			ReasoningEffort:    "high",
			ReasoningMaxTokens: &maxTok,
			ThinkingType:       "disabled", // overridden by explicit ReasoningExclude=false
			ReasoningExclude:   &exclFalse,
		},
	}
	raw, err := p.buildBody(CompletionRequest{
		Messages: []Message{{Role: RoleUser, Content: []ContentBlock{TextBlock("hi")}}},
	}, true)
	if err != nil {
		t.Fatalf("buildBody: %v", err)
	}
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	if _, hasTopEffort := body["reasoning_effort"]; hasTopEffort {
		t.Fatalf("expected OpenRouter request to use reasoning.effort rather than top-level reasoning_effort: %s", string(raw))
	}
	if _, hasThinking := body["thinking"]; hasThinking {
		t.Fatalf("expected no thinking object on OpenRouter: %s", string(raw))
	}
	rObj, ok := body["reasoning"].(map[string]any)
	if !ok {
		t.Fatalf("expected reasoning object, got %s", string(raw))
	}
	if rObj["effort"] != "high" || rObj["max_tokens"] != float64(2048) || rObj["exclude"] != false {
		t.Fatalf("unexpected reasoning object: %+v", rObj)
	}

	// ThinkingType="disabled" with nil ReasoningExclude automatically sets exclude: true.
	pDisabled := &openaiProvider{
		cfg: Config{
			Format:       FormatOpenAI,
			BaseURL:      "https://openrouter.ai/api/v1",
			Model:        "deepseek/deepseek-v4.1-flash-1214",
			ThinkingType: "disabled",
		},
	}
	rawDis, err := pDisabled.buildBody(CompletionRequest{
		Messages: []Message{{Role: RoleUser, Content: []ContentBlock{TextBlock("hi")}}},
	}, true)
	if err != nil {
		t.Fatalf("buildBody disabled: %v", err)
	}
	var bodyDis struct {
		Reasoning *oaOpenRouterReasoning `json:"reasoning"`
	}
	_ = json.Unmarshal(rawDis, &bodyDis)
	if bodyDis.Reasoning == nil || bodyDis.Reasoning.Exclude == nil || !*bodyDis.Reasoning.Exclude {
		t.Fatalf("expected exclude=true when ThinkingType=disabled, got %+v", bodyDis.Reasoning)
	}
}

func TestOpenAIReasoningDetailsStreamAndComplete(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["stream"] == true {
			w.Write([]byte(sse(
				// Delta 1: only reasoning_details (text)
				`data: {"choices":[{"delta":{"reasoning_details":[{"type":"reasoning.text","text":"step1 "}]}}]}`, ``,
				// Delta 2: both reasoning and reasoning_details (must not double count)
				`data: {"choices":[{"delta":{"reasoning":"step2","reasoning_details":[{"type":"reasoning.text","text":"step2"}]}}]}`, ``,
				// Delta 3: reasoning_details (summary) + content
				`data: {"choices":[{"delta":{"reasoning_details":[{"type":"reasoning.summary","summary":" done"}],"content":"OK"},"finish_reason":"stop"}]}`, ``,
				`data: [DONE]`, ``,
			)))
			return
		}
		w.Header().Set("content-type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"content":"OK","reasoning_details":[{"type":"reasoning.text","text":"nonstream-thought"}]},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	p, err := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "deepseek/deepseek-v4.1-flash-1214"})
	if err != nil {
		t.Fatal(err)
	}
	msg := collect(t, p, CompletionRequest{Messages: []Message{UserText("ping")}})
	var thinking strings.Builder
	for _, b := range msg.Content {
		if b.Type == BlockThinking {
			thinking.WriteString(b.Thinking)
		}
	}
	if thinking.String() != "step1 step2 done" {
		t.Fatalf("stream reasoning=%q, want %q", thinking.String(), "step1 step2 done")
	}
	if msg.Text() != "OK" {
		t.Fatalf("stream text=%q, want OK", msg.Text())
	}

	cmsg, _, _, err := p.Complete(context.Background(), CompletionRequest{Messages: []Message{UserText("ping")}})
	if err != nil {
		t.Fatalf("Complete err=%v", err)
	}
	var cThink string
	for _, b := range cmsg.Content {
		if b.Type == BlockThinking {
			cThink += b.Thinking
		}
	}
	if cThink != "nonstream-thought" || cmsg.Text() != "OK" {
		t.Fatalf("complete thinking=%q text=%q", cThink, cmsg.Text())
	}
}

func TestOpenRouterErrorMetadataParsing(t *testing.T) {
	t.Run("HTTP 404 no endpoints found", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("content-type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error":{"message":"No endpoints found for model","code":404,"metadata":{"model_slug":"deepseek/test","reasons":["ZDR required","Ignored by user"]}}}`))
		}))
		defer srv.Close()
		p, _ := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "deepseek/test", MaxRetries: -1})
		_, err := collectErr(p, CompletionRequest{Messages: []Message{UserText("go")}})
		if err == nil {
			t.Fatal("expected error")
		}
		s := err.Error()
		if !strings.Contains(s, "status 404") || !strings.Contains(s, "No upstream providers match routing filters") || !strings.Contains(s, "ZDR required") {
			t.Fatalf("unexpected formatted error: %s", s)
		}
	})

	t.Run("SSE provider metadata error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("content-type", "application/json")
			w.Write([]byte(`{"error":{"message":"Provider returned error","code":429,"metadata":{"provider_name":"Relace","raw":"Rate limit exceeded upstream"}}}`))
		}))
		defer srv.Close()
		p, _ := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "deepseek/test", MaxRetries: -1})
		_, err := collectErr(p, CompletionRequest{Messages: []Message{UserText("go")}})
		if err == nil {
			t.Fatal("expected error")
		}
		s := err.Error()
		if !strings.Contains(s, "status 429") || !strings.Contains(s, "OpenRouter [Relace]") || !strings.Contains(s, "Rate limit exceeded upstream") {
			t.Fatalf("unexpected formatted error: %s", s)
		}
	})
}
