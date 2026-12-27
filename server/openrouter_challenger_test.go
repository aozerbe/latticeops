package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/sidequestion"
)

func TestConcurrentSameProfileDistinctOpenRouterOverridesNoCrossContamination(t *testing.T) {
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

	var crossContam atomic.Int32
	mockOR := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model      string `json:"model"`
			Transforms []string `json:"transforms"`
			Provider   *struct {
				Only []string `json:"only"`
			} `json:"provider"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		prompt := ""
		if len(body.Messages) > 0 {
			prompt = body.Messages[len(body.Messages)-1].Content
		}
		only := ""
		if body.Provider != nil && len(body.Provider.Only) > 0 {
			only = body.Provider.Only[0]
		}
		switch prompt {
		case "agent-a":
			if body.Model != "qwen/qwen3-coder" || only != "DeepInfra" || len(body.Transforms) != 1 || body.Transforms[0] != "middle-out" {
				crossContam.Add(1)
			}
		case "agent-b":
			if body.Model != "anthropic/claude-sonnet-4.5" || only != "Anthropic" || len(body.Transforms) != 0 {
				crossContam.Add(1)
			}
		default:
			crossContam.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"` + body.Model + `|` + only + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`))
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

	profID, err := m.pg.SaveProfile(&db.LLMProfile{
		Name:          "shared-or-profile",
		Format:        "openai",
		BaseURL:       "https://openrouter.ai/api/v1",
		Model:         "deepseek/deepseek-chat",
		APIKey:        "sk-or-shared",
		Streaming:     false,
		RatePerSecond: 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, profID) })

	// Bind both planner and worker to the exact same profileID, with distinct OpenRouter overrides.
	origPlanner, _ := m.pg.GetAgentByKey("planner")
	origWorker, _ := m.pg.GetAgentByKey("worker")
	t.Cleanup(func() {
		if origPlanner != nil {
			_ = m.pg.SetAgentLLMProfile("planner", origPlanner.LLMProfileID)
			_ = m.pg.SetAgentOpenRouterOverride("planner", origPlanner.OpenRouterOverride)
		}
		if origWorker != nil {
			_ = m.pg.SetAgentLLMProfile("worker", origWorker.LLMProfileID)
			_ = m.pg.SetAgentOpenRouterOverride("worker", origWorker.OpenRouterOverride)
		}
	})
	if err := m.pg.SetAgentLLMProfile("planner", &profID); err != nil {
		t.Fatal(err)
	}
	if err := m.pg.SetAgentLLMProfile("worker", &profID); err != nil {
		t.Fatal(err)
	}
	ovA := &db.OpenRouterOverride{
		Model:           "qwen/qwen3-coder",
		ProviderRouting: &db.ProviderRouting{Only: []string{"DeepInfra"}},
		Transforms:      []string{"middle-out"},
	}
	ovB := &db.OpenRouterOverride{
		Model:           "anthropic/claude-sonnet-4.5",
		ProviderRouting: &db.ProviderRouting{Only: []string{"Anthropic"}},
	}
	if err := m.pg.SetAgentOpenRouterOverride("planner", ovA); err != nil {
		t.Fatal(err)
	}
	if err := m.pg.SetAgentOpenRouterOverride("worker", ovB); err != nil {
		t.Fatal(err)
	}

	convA, err := m.pg.CreateConversationWithContext("planner", "conv-a", nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.pg.DeleteConversation(convA.ID) })
	convB, err := m.pg.CreateConversationWithContext("worker", "conv-b", nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.pg.DeleteConversation(convB.ID) })

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers*2)
	for i := 0; i < workers; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			prov, cfg, ok := s.agentBindingProviderWithOverride("planner", nil)
			if !ok || prov == nil || cfg.Model != "qwen/qwen3-coder" {
				errs <- errors.New("planner provider resolution mismatch")
				return
			}
			ca := s.resolveChatAgent(convA)
			if ca == nil {
				errs <- errors.New("convA ChatAgent nil")
				return
			}
			msg, _, _, cerr := prov.Complete(context.Background(), llm.CompletionRequest{
				Messages: []llm.Message{llm.UserText("agent-a")},
			})
			if cerr != nil || msg.Text() != "qwen/qwen3-coder|DeepInfra" {
				errs <- errors.New("planner Complete cross-contaminated: " + msg.Text())
				return
			}
			snap := sideModel(cfg, profID, "shared-or-profile")
			if sp, serr := s.sideProviderForParent(sidequestion.Parent{ConversationID: convA.ID}, snap); serr != nil || sp == nil {
				errs <- errors.New("convA sideProviderForParent failed")
			}
		}()
		go func() {
			defer wg.Done()
			prov, cfg, ok := s.agentBindingProviderWithOverride("worker", nil)
			if !ok || prov == nil || cfg.Model != "anthropic/claude-sonnet-4.5" {
				errs <- errors.New("worker provider resolution mismatch")
				return
			}
			ca := s.resolveChatAgent(convB)
			if ca == nil {
				errs <- errors.New("convB ChatAgent nil")
				return
			}
			msg, _, _, cerr := prov.Complete(context.Background(), llm.CompletionRequest{
				Messages: []llm.Message{llm.UserText("agent-b")},
			})
			if cerr != nil || msg.Text() != "anthropic/claude-sonnet-4.5|Anthropic" {
				errs <- errors.New("worker Complete cross-contaminated: " + msg.Text())
				return
			}
			snap := sideModel(cfg, profID, "shared-or-profile")
			if sp, serr := s.sideProviderForParent(sidequestion.Parent{ConversationID: convB.ID}, snap); serr != nil || sp == nil {
				errs <- errors.New("convB sideProviderForParent failed")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	if crossContam.Load() != 0 {
		t.Fatalf("observed %d cross-contaminated OpenRouter requests on shared profileID", crossContam.Load())
	}
}

func TestSettlementPreservationDoesNotMaskFailedOrNoWorkRunsChallenger(t *testing.T) {
	noWrites := agent.WriteCounts{}
	withWrites := agent.WriteCounts{Facts: 2, Assets: 1}

	cases := []struct {
		name       string
		reason     harness.TerminalReason
		err        error
		wrote      agent.WriteCounts
		hasSummary bool
		want       bool
	}{
		{"timeout_no_writes_with_summary", harness.ReasonTimeout, nil, noWrites, true, false},
		{"max_turns_no_writes_with_summary", harness.ReasonMaxTurns, nil, noWrites, true, false},
		{"timeout_canceled_no_writes_with_summary", harness.ReasonTimeout, context.Canceled, noWrites, true, false},
		{"timeout_with_writes_no_summary", harness.ReasonTimeout, nil, withWrites, false, false},
		{"model_error_network_with_writes_and_summary", harness.ReasonModelError, errors.New("http 502"), withWrites, true, false},
		{"aborted_streaming_with_writes_no_err", harness.ReasonAbortedStreaming, nil, withWrites, true, false},
		{"aborted_tools_with_writes_no_err", harness.ReasonAbortedTools, nil, withWrites, true, false},
		{"stop_hook_prevented_with_writes", harness.ReasonStopHookPrevented, nil, withWrites, true, false},
		{"prompt_too_long_with_writes", harness.ReasonPromptTooLong, errors.New("413"), withWrites, true, false},
		{"completed_clean_no_writes", harness.ReasonCompleted, nil, noWrites, false, true},
		{"timeout_with_writes_and_summary", harness.ReasonTimeout, nil, withWrites, true, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldPreserveSettlementCompletion(tc.reason, tc.err, tc.wrote, tc.hasSummary); got != tc.want {
				t.Fatalf("shouldPreserveSettlementCompletion(%s, %v, %+v, %v) = %v, want %v",
					tc.reason, tc.err, tc.wrote, tc.hasSummary, got, tc.want)
			}
		})
	}
}
