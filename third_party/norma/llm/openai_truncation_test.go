package llm

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// collectErr is collect's error-tolerant twin: it consumes the whole stream and
// returns the first stream error instead of failing the test, so truncation
// tests can assert on it.
func collectErr(p Provider, req CompletionRequest) (Message, error) {
	acc := NewAccumulator()
	var firstErr error
	for ev, err := range p.Stream(context.Background(), req) {
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		acc.Add(ev)
	}
	return acc.Message(), firstErr
}

// Regression: a stream that delivered partial content (thinking chunks, as in
// the devin-acp bridge's failed upstream turn) and then closes without a
// finish_reason chunk or the [DONE] sentinel must surface errStreamTruncated —
// not a clean end_turn completion with silently dropped tool calls.
func TestOpenAIStreamTruncatedAfterContentErrors(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		// Connection closes after partial reasoning: no finish chunk, no [DONE].
		w.Write([]byte(sse(`data: {"choices":[{"index":0,"delta":{"reasoning_content":"echoing foreign transcript..."}}]}`, ``)))
	}))
	defer srv.Close()
	p, _ := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m"})
	_, err := collectErr(p, CompletionRequest{Messages: []Message{UserText("go")}})
	if !errors.Is(err, errStreamTruncated) {
		t.Fatalf("err=%v, want errStreamTruncated", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d, want 1 (content was emitted — retry would duplicate it)", calls.Load())
	}
}

// A stream truncated before anything was emitted is safe to re-request: the
// consumer never saw partial content, so the retry cannot duplicate it.
func TestOpenAIStreamTruncatedBeforeContentRetries(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			return // close without writing a single byte
		}
		w.Write([]byte(sse(`data: {"choices":[{"index":0,"delta":{"content":"recovered"},"finish_reason":"stop"}]}`, ``, `data: [DONE]`, ``)))
	}))
	defer srv.Close()
	p, _ := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m"})
	msg := collect(t, p, CompletionRequest{Messages: []Message{UserText("go")}})
	if msg.Text() != "recovered" {
		t.Fatalf("text=%q", msg.Text())
	}
	if calls.Load() != 2 {
		t.Fatalf("calls=%d, want 2 (one truncated + one retry)", calls.Load())
	}
}

// Persistent pre-content truncation exhausts the bounded retries and then
// surfaces errStreamTruncated rather than looping forever.
func TestOpenAIStreamTruncatedExhausts(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1) // close empty every time
	}))
	defer srv.Close()
	p, _ := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m"})
	_, err := collectErr(p, CompletionRequest{Messages: []Message{UserText("go")}})
	if !errors.Is(err, errStreamTruncated) {
		t.Fatalf("err=%v, want errStreamTruncated", err)
	}
	if calls.Load() != int32(emptyResponseRetries+1) {
		t.Fatalf("calls=%d, want %d", calls.Load(), emptyResponseRetries+1)
	}
}

// The [DONE] sentinel alone is a valid completion marker: providers that omit
// a finish_reason chunk but close cleanly still complete normally.
func TestOpenAIStreamDoneWithoutFinishReasonCompletes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(sse(`data: {"choices":[{"index":0,"delta":{"content":"hi"}}]}`, ``, `data: [DONE]`, ``)))
	}))
	defer srv.Close()
	p, _ := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m"})
	msg := collect(t, p, CompletionRequest{Messages: []Message{UserText("go")}})
	if msg.Text() != "hi" {
		t.Fatalf("text=%q", msg.Text())
	}
}

// A connection dropped after the finish_reason chunk but before [DONE] is a
// complete turn in every way that matters — the content and stop reason all
// arrived — so it must not error.
func TestOpenAIStreamTruncatedAfterFinishReasonCompletes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(sse(`data: {"choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}]}`, ``)))
	}))
	defer srv.Close()
	p, _ := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m"})
	msg, err := collectErr(p, CompletionRequest{Messages: []Message{UserText("go")}})
	if err != nil {
		t.Fatalf("err=%v, want nil", err)
	}
	if msg.Text() != "hi" {
		t.Fatalf("text=%q", msg.Text())
	}
}

func TestOpenAIStreamMidStreamRateLimitErrorFrame(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(sse(
			`data: {"choices":[{"index":0,"delta":{"reasoning_content":"partial thinking"}}]}`, ``,
			`data: {"error":{"message":"Devin ACP bridge turn failed mid-stream (acp_rate_limit): Reached free model rate limit.","type":"rate_limit_error","code":"rate_limit_exceeded"}}`, ``,
		)))
	}))
	defer srv.Close()
	p, _ := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m"})
	_, err := collectErr(p, CompletionRequest{Messages: []Message{UserText("go")}})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if errors.Is(err, errStreamTruncated) {
		t.Fatalf("got errStreamTruncated, want structured rate limit error: %v", err)
	}
	if !strings.Contains(err.Error(), "status 429") || !strings.Contains(err.Error(), "Reached free model rate limit") {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d, want 1", calls.Load())
	}
}

func TestOpenAIStreamPreContentRateLimitErrorFrame(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(sse(
			`data: {"error":{"message":"Reached free model rate limit","type":"rate_limit_error","code":"rate_limit_exceeded"}}`, ``,
		)))
	}))
	defer srv.Close()
	p, _ := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m"})
	_, err := collectErr(p, CompletionRequest{Messages: []Message{UserText("go")}})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "status 429") {
		t.Fatalf("err=%v, want status 429", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d, want 1 (should not loop emptyRetries)", calls.Load())
	}
}

func TestOpenAIStreamMidStreamServerErrorFrame(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(sse(
			`data: {"choices":[{"index":0,"delta":{"content":"partial"}}]}`, ``,
			`data: {"error":{"message":"Devin ACP bridge turn failed mid-stream (acp_turn_error): mid-stream failure","type":"server_error","code":"bridge_error"}}`, ``,
		)))
	}))
	defer srv.Close()
	p, _ := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m"})
	_, err := collectErr(p, CompletionRequest{Messages: []Message{UserText("go")}})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if errors.Is(err, errStreamTruncated) {
		t.Fatalf("got errStreamTruncated, want bridge error: %v", err)
	}
	if !strings.Contains(err.Error(), "openai: Devin ACP bridge turn failed mid-stream") {
		t.Fatalf("unexpected error: %v", err)
	}
}
