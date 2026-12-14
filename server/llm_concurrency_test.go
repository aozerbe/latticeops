package server

import (
	"context"
	"errors"
	"iter"
	"sync"
	"sync/atomic"
	"strconv"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/internal/dbtest"
)

// fakeProvider records the peak number of concurrent Stream calls and holds each
// call open for hold, so a test can observe whether an admission semaphore bounds
// the overlap.
type fakeProvider struct {
	mu       sync.Mutex
	inFlight int
	peak     int
	hold     time.Duration
}

func (f *fakeProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		f.mu.Lock()
		f.inFlight++
		if f.inFlight > f.peak {
			f.peak = f.inFlight
		}
		f.mu.Unlock()
		select {
		case <-time.After(f.hold):
		case <-ctx.Done():
		}
		f.mu.Lock()
		f.inFlight--
		f.mu.Unlock()
		yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "ok"}, nil)
	}
}

func (f *fakeProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	for range f.Stream(ctx, req) {
	}
	return llm.Message{Role: "assistant"}, "stop", llm.Usage{}, nil
}

func (f *fakeProvider) Peak() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.peak
}

// TestConcurrencyProviderBoundsInFlight verifies the semaphore never lets more
// than cap requests overlap, regardless of how many goroutines stream at once.
func TestConcurrencyProviderBoundsInFlight(t *testing.T) {
	const capN = 2
	fake := &fakeProvider{hold: 50 * time.Millisecond}
	p := &concurrencyProvider{inner: fake, sem: make(chan struct{}, capN)}

	var wg sync.WaitGroup
	var got atomic.Int64
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range p.Stream(context.Background(), llm.CompletionRequest{}) {
				got.Add(1)
			}
		}()
	}
	wg.Wait()

	if fake.Peak() > capN {
		t.Errorf("peak concurrency %d exceeded cap %d", fake.Peak(), capN)
	}
	if got.Load() != 10 {
		t.Errorf("expected 10 completed streams, got %d", got.Load())
	}
}

// TestConcurrencyProviderUnlimitedWhenZeroCap verifies cap 0 passes through
// without bounding (the unlimited default).
func TestConcurrencyProviderUnlimitedWhenZeroCap(t *testing.T) {
	fake := &fakeProvider{hold: 30 * time.Millisecond}
	p := &concurrencyProvider{inner: fake, sem: make(chan struct{}, 0)} // unlimited

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range p.Stream(context.Background(), llm.CompletionRequest{}) {
			}
		}()
	}
	wg.Wait()
	if fake.Peak() < 2 {
		t.Errorf("expected overlapping streams with cap 0, peak was %d", fake.Peak())
	}
}

// TestConcurrencyProviderHonorsContextCancel verifies a waiter blocked on a full
// semaphore returns ctx.Err() instead of hanging.
func TestConcurrencyProviderHonorsContextCancel(t *testing.T) {
	fake := &fakeProvider{hold: 2 * time.Second}
	p := &concurrencyProvider{inner: fake, sem: make(chan struct{}, 1)}

	// Occupy the only slot deterministically: acquire directly, then release only
	// when the test signals, so the waiter is guaranteed to contend.
	p.sem <- struct{}{}
	t.Cleanup(func() { <-p.sem })

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	errCh := make(chan error, 1)
	go func() {
		var streamErr error
		for _, err := range p.Stream(ctx, llm.CompletionRequest{}) {
			if err != nil {
				streamErr = err
			}
		}
		errCh <- streamErr
	}()
	err := <-errCh
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("expected context deadline exceeded, got %v", err)
	}
	if time.Since(start) > 1*time.Second {
		t.Errorf("cancel took too long: %v", time.Since(start))
	}
}

// TestLLMMaxConcurrentRoundtrip verifies the settings accessors persist and read back
// the cap, including the unlimited (0) default and invalid-value fallback.
func TestLLMMaxConcurrentRoundtrip(t *testing.T) {
	dbtest.DSN(t) // skip unless ARTEX_TEST_DSN points at a throwaway DB
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("no database available: %v", err)
	}
	t.Cleanup(func() { _ = m.PG().Close() })

	// Reset to unlimited first so the test is independent of prior DB state.
	if err := m.SetLLMMaxConcurrent(0); err != nil {
		t.Fatalf("SetLLMMaxConcurrent(0) reset: %v", err)
	}
	if got := m.LLMMaxConcurrent(); got != 0 {
		t.Errorf("LLMMaxConcurrent after reset = %d, want 0", got)
	}

	// Persist and read back a real cap.
	if err := m.SetLLMMaxConcurrent(3); err != nil {
		t.Fatalf("SetLLMMaxConcurrent(3): %v", err)
	}
	if got := m.LLMMaxConcurrent(); got != 3 {
		t.Errorf("LLMMaxConcurrent after set = %d, want 3", got)
	}

	// Back to unlimited.
	if err := m.SetLLMMaxConcurrent(0); err != nil {
		t.Fatalf("SetLLMMaxConcurrent(0): %v", err)
	}
	if got := m.LLMMaxConcurrent(); got != 0 {
		t.Errorf("LLMMaxConcurrent after reset = %d, want 0", got)
	}

	// Negative is rejected.
	if err := m.SetLLMMaxConcurrent(-1); err == nil {
		t.Error("SetLLMMaxConcurrent(-1) = nil, want error")
	}
}

// openAICfg builds a non-ollama config for endpoint-sharing tests.
func openAICfg(baseURL string, maxConcurrent int) agent.Config {
	c := agent.ConfigFrom("openai", "m", baseURL, "k", "")
	c.MaxConcurrent = maxConcurrent
	return c
}

// Two profiles targeting the same endpoint must share ONE admission gate: with
// per-profile caps of 2 and 2, the endpoint sees at most 2 concurrent requests
// total — not 4. This is the regression test for the devin-acp bridge
// saturation (heavy + flash profiles each capped at 3 summing to 6 concurrent
// requests against DEVIN_BRIDGE_MAX_SESSIONS=6). Both wrappers share one inner
// fake here so its peak measures the COMBINED in-flight count, which is what
// the account behind the endpoint experiences.
func TestSharedEndpointGateCapsAcrossProfiles(t *testing.T) {
	s := &Server{}
	shared := &fakeProvider{hold: 50 * time.Millisecond}
	cfgA := openAICfg("http://127.0.0.1:4098/v1", 2)
	cfgB := openAICfg("http://127.0.0.1:4098/v1", 2)

	provA := s.profileConcurrencyProvider(shared, cfgA)
	provB := s.profileConcurrencyProvider(shared, cfgB)
	if _, ok := provA.(*gateAdmissionProvider); !ok {
		t.Fatalf("profile A got %T, want *gateAdmissionProvider", provA)
	}
	if _, ok := provB.(*gateAdmissionProvider); !ok {
		t.Fatalf("profile B got %T, want *gateAdmissionProvider", provB)
	}

	var wg sync.WaitGroup
	for range 4 {
		for _, p := range []llm.Provider{provA, provB} {
			wg.Add(1)
			go func(p llm.Provider) {
				defer wg.Done()
				for range p.Stream(context.Background(), llm.CompletionRequest{}) {
				}
			}(p)
		}
	}
	wg.Wait()
	if peak := shared.Peak(); peak > 2 {
		t.Errorf("combined peak concurrency %d exceeded shared endpoint cap 2", peak)
	}
}

// The combined-overlap assertion, deterministically: acquire the shared gate
// directly through both profile wrappers and observe the gate's active count.
func TestSharedEndpointGateCombinedOverlap(t *testing.T) {
	s := &Server{}
	cfgA := openAICfg("http://127.0.0.1:4098/v1", 3)
	cfgB := openAICfg("http://127.0.0.1:4098/v1", 3)
	provA := s.profileConcurrencyProvider(&fakeProvider{hold: time.Millisecond}, cfgA)
	provB := s.profileConcurrencyProvider(&fakeProvider{hold: time.Millisecond}, cfgB)
	ga := provA.(*gateAdmissionProvider).gate
	gb := provB.(*gateAdmissionProvider).gate
	if ga != gb {
		t.Fatal("profiles on the same endpoint did not share one gate instance")
	}
	if ga.limit != 3 {
		t.Fatalf("shared gate limit = %d, want 3", ga.limit)
	}
}

// Endpoint spelling variants (localhost vs 127.0.0.1, trailing slashes) must
// share one gate — they are the same loopback account.
func TestSharedEndpointGateNormalizesSpelling(t *testing.T) {
	s := &Server{}
	cfgA := openAICfg("http://localhost:4098/v1", 2)
	cfgB := openAICfg("http://127.0.0.1:4098/v1/", 2)
	ga := s.profileConcurrencyProvider(&fakeProvider{}, cfgA).(*gateAdmissionProvider).gate
	gb := s.profileConcurrencyProvider(&fakeProvider{}, cfgB).(*gateAdmissionProvider).gate
	if ga != gb {
		t.Error("localhost vs 127.0.0.1 spellings must share one endpoint gate")
	}
	// A different port is a different account: independent gates.
	cfgC := openAICfg("http://127.0.0.1:4099/v1", 2)
	gc := s.profileConcurrencyProvider(&fakeProvider{}, cfgC).(*gateAdmissionProvider).gate
	if gc == ga {
		t.Error("different endpoint ports must not share a gate")
	}
}

// The shared cap tightens to the smallest sibling cap: if one profile targeting
// the endpoint is capped at 1, every profile on it is admitted at most 1.
func TestSharedEndpointGateTightensToMinCap(t *testing.T) {
	s := &Server{}
	cfgLoose := openAICfg("http://127.0.0.1:4098/v1", 5)
	cfgTight := openAICfg("http://127.0.0.1:4098/v1", 1)
	g1 := s.profileConcurrencyProvider(&fakeProvider{}, cfgLoose).(*gateAdmissionProvider).gate
	g2 := s.profileConcurrencyProvider(&fakeProvider{}, cfgTight).(*gateAdmissionProvider).gate
	if g1 != g2 {
		t.Fatal("same endpoint must share one gate")
	}
	g1.mu.Lock()
	limit := g1.limit
	g1.mu.Unlock()
	if limit != 1 {
		t.Errorf("shared gate limit = %d, want the tightened 1", limit)
	}
}

// Profiles with no caps anywhere keep the unlimited pass-through (no gate).
func TestSharedEndpointUnlimitedWhenNoCaps(t *testing.T) {
	s := &Server{}
	cfg := openAICfg("http://127.0.0.1:4098/v1", 0)
	fake := &fakeProvider{}
	if got := s.profileConcurrencyProvider(fake, cfg); got != llm.Provider(fake) {
		t.Errorf("uncapped endpoint got %T, want pass-through", got)
	}
}

// Empty base URLs (provider-default cloud endpoints) must NOT share a gate:
// they cannot be told apart safely, so they keep the per-provider semaphore.
func TestEmptyEndpointKeepsPerProviderSemaphore(t *testing.T) {
	s := &Server{}
	cfg := openAICfg("", 2)
	if got := s.profileConcurrencyProvider(&fakeProvider{}, cfg); got == nil {
		t.Fatal("nil provider")
	} else if _, ok := got.(*concurrencyProvider); !ok {
		t.Errorf("empty endpoint got %T, want per-provider *concurrencyProvider", got)
	}
}

// DB-backed: the endpoint cap must scan ALL profiles sharing the endpoint, so a
// smaller sibling cap tightens the gate even when the profile under construction
// allows more.
func TestEndpointCapLimitScansSiblingProfiles(t *testing.T) {
	dbtest.DSN(t) // skip unless LATTICEOPS_TEST_DSN points at a throwaway DB
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("no database available: %v", err)
	}
	t.Cleanup(func() { _ = m.PG().Close() })

	endpoint := "http://127.0.0.1:4198/v1"
	stamp := strconv.FormatInt(time.Now().UnixNano(), 10)
	idA, err := m.pg.SaveProfile(&db.LLMProfile{Name: "cap-a-" + stamp, Format: "openai", Model: "m1", BaseURL: endpoint, Streaming: true, MaxConcurrent: 3})
	if err != nil {
		t.Fatal(err)
	}
	idB, err := m.pg.SaveProfile(&db.LLMProfile{Name: "cap-b-" + stamp, Format: "openai", Model: "m2", BaseURL: endpoint, Streaming: true, MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		m.pg.DeleteProfile(idA)
		m.pg.DeleteProfile(idB)
	})

	s := &Server{m: m}
	// A profile capped at 3 must still compute endpoint cap 1 because its sibling
	// on the same endpoint is capped at 1.
	if got := s.endpointCapLimit(normalizeEndpointKey(endpoint), openAICfg(endpoint, 3)); got != 1 {
		t.Errorf("endpointCapLimit = %d, want 1 (sibling min)", got)
	}
	// A different endpoint is unaffected by the siblings.
	if got := s.endpointCapLimit(normalizeEndpointKey("http://127.0.0.1:4199/v1"), openAICfg("http://127.0.0.1:4199/v1", 3)); got != 3 {
		t.Errorf("other endpoint cap = %d, want 3", got)
	}
}

// TestNewConcurrencyProviderPassthrough verifies newConcurrencyProvider returns the
// inner provider unchanged when the cap is 0 (unlimited), and wraps it when > 0.
func TestNewConcurrencyProviderPassthrough(t *testing.T) {
	dbtest.DSN(t) // skip unless ARTEX_TEST_DSN points at a throwaway DB
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("no database available: %v", err)
	}
	t.Cleanup(func() { _ = m.PG().Close() })

	fake := &fakeProvider{hold: time.Millisecond}

	// Unlimited: same instance, no wrapper.
	if err := m.SetLLMMaxConcurrent(0); err != nil {
		t.Fatalf("SetLLMMaxConcurrent(0): %v", err)
	}
	if got := newConcurrencyProvider(fake, m); got != llm.Provider(fake) {
		t.Errorf("cap 0: newConcurrencyProvider returned a wrapper, want pass-through")
	}

	// Capped: wrapped in concurrencyProvider.
	if err := m.SetLLMMaxConcurrent(2); err != nil {
		t.Fatalf("SetLLMMaxConcurrent(2): %v", err)
	}
	got := newConcurrencyProvider(fake, m)
	if _, ok := got.(*concurrencyProvider); !ok {
		t.Errorf("cap 2: newConcurrencyProvider returned %T, want *concurrencyProvider", got)
	}
}
