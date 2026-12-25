package llmpool

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
)

// fakeProv is a scripted provider: script[i] is what the i-th call yields —
// some events, then optionally an error.
type fakeProv struct {
	name   string
	calls  int
	events [][]llm.StreamEvent // events emitted before the error, per call
	errs   []error             // error to end each call with (nil = clean finish)
}

// at returns script entry n, repeating the last one once the script runs out, so
// a provider defined as "always succeeds" / "always 402" keeps behaving that way
// across repeated calls.
func at[T any](s []T, n int) (T, bool) {
	var zero T
	if len(s) == 0 {
		return zero, false
	}
	if n >= len(s) {
		n = len(s) - 1
	}
	return s[n], true
}

func (f *fakeProv) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	n := f.calls
	f.calls++
	return func(yield func(llm.StreamEvent, error) bool) {
		if evs, ok := at(f.events, n); ok {
			for _, e := range evs {
				if !yield(e, nil) {
					return
				}
			}
		}
		err, _ := at(f.errs, n)
		if err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func (f *fakeProv) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	acc := llm.NewAccumulator()
	for ev, err := range f.Stream(ctx, req) {
		if err != nil {
			return llm.Message{}, "", llm.Usage{}, err
		}
		acc.Add(ev)
	}
	return acc.Message(), acc.StopReason, acc.Usage, nil
}

// ok builds a provider that always succeeds with one text delta.
func okProv(name, text string) *fakeProv {
	return &fakeProv{name: name, events: [][]llm.StreamEvent{{{Type: llm.SETextDelta, Text: text}}}}
}

// failProv builds a provider that fails immediately (before any event) with status.
func failProv(name string, status int) *fakeProv {
	return &fakeProv{name: name, errs: []error{fmt.Errorf("anthropic: status %d: nope", status)}}
}

func member(id int64, name string, rank int, p llm.Provider) *Member {
	return &Member{ID: id, Name: name, Model: "m" + name, Rank: rank, Prov: p}
}

// drain consumes a stream, returning the concatenated text and terminal error.
func drain(seq iter.Seq2[llm.StreamEvent, error]) (string, error) {
	var sb strings.Builder
	for ev, err := range seq {
		if err != nil {
			return sb.String(), err
		}
		if ev.Type == llm.SETextDelta {
			sb.WriteString(ev.Text)
		}
	}
	return sb.String(), nil
}

func TestFailoverOnNoCredit(t *testing.T) {
	a, b := failProv("a", 402), okProv("b", "hello")
	p := New([]*Member{member(1, "a", 10, a), member(2, "b", 5, b)}, NewRegistry(nil, nil))

	got, err := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err != nil {
		t.Fatalf("expected failover to succeed, got %v", err)
	}
	if got != "hello" {
		t.Fatalf("text = %q, want %q", got, "hello")
	}
	if a.calls != 1 || b.calls != 1 {
		t.Fatalf("calls: a=%d b=%d, want 1/1", a.calls, b.calls)
	}
}

// A 402 is deterministic: one failure must open the breaker, so the NEXT request
// skips that profile entirely instead of paying for another round-trip.
func TestHardFailureTripsBreakerImmediately(t *testing.T) {
	a, b := failProv("a", 402), okProv("b", "x")
	reg := NewRegistry(nil, nil)
	p := New([]*Member{member(1, "a", 10, a), member(2, "b", 5, b)}, reg)

	_, _ = drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if !reg.IsOpen(1) {
		t.Fatal("402 should have tripped the breaker on the first failure")
	}
	_, _ = drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if a.calls != 1 {
		t.Fatalf("tripped profile was called again: calls=%d, want 1", a.calls)
	}
	if b.calls != 2 {
		t.Fatalf("fallback calls=%d, want 2", b.calls)
	}
}

// 429 is transient: the SDK already retried, but we shouldn't write a profile off
// until it fails repeatedly.
func TestSoftFailureNeedsRepeats(t *testing.T) {
	reg := NewRegistry(nil, nil)
	for i := 1; i < softTripAfter; i++ {
		if reg.Trip(1, "429", false) {
			t.Fatalf("tripped after %d transient failures, want %d", i, softTripAfter)
		}
	}
	if !reg.Trip(1, "429", false) {
		t.Fatalf("should trip on failure #%d", softTripAfter)
	}
	if !reg.IsOpen(1) {
		t.Fatal("breaker should be open")
	}
}

// A success must fully clear the counters, so an intermittent profile never
// accumulates its way to a trip.
func TestPassResetsCounters(t *testing.T) {
	reg := NewRegistry(nil, nil)
	reg.Trip(1, "429", false)
	reg.Trip(1, "429", false)
	reg.Pass(1)
	if got := reg.Get(1).Fails; got != 0 {
		t.Fatalf("fails=%d after Pass, want 0", got)
	}
	if reg.Trip(1, "429", false) {
		t.Fatal("tripped immediately after a success — counters were not reset")
	}
}

func TestBackoffLadderGrows(t *testing.T) {
	reg := NewRegistry(nil, nil)
	var prev time.Duration
	for i := range 4 {
		reg.Reset(1)
		st := State{Trips: i}
		reg.Restore(1, st)
		reg.Trip(1, "402", true)
		d := time.Until(reg.Get(1).OpenUntil)
		// Non-decreasing, with a second of slack: the ladder plateaus at its last
		// rung, and each Trip stamps its own time.Now().
		if i > 0 && d < prev-time.Second {
			t.Fatalf("trip #%d cools for %v, shorter than the previous %v", i+1, d, prev)
		}
		prev = d
	}
	if prev < 25*time.Minute {
		t.Fatalf("ladder tops out at %v, want ~30m", prev)
	}
}

// The safety rule: once output has reached the caller, a mid-stream failure must
// NOT be retried on another model — that would duplicate the assistant turn.
func TestNoFailoverAfterEmit(t *testing.T) {
	a := &fakeProv{
		name:   "a",
		events: [][]llm.StreamEvent{{{Type: llm.SETextDelta, Text: "partial"}}},
		errs:   []error{fmt.Errorf("anthropic: status 500: mid-stream drop")},
	}
	b := okProv("b", "full")
	p := New([]*Member{member(1, "a", 10, a), member(2, "b", 5, b)}, NewRegistry(nil, nil))

	got, err := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err == nil {
		t.Fatal("mid-stream error should surface, not be swallowed by a failover")
	}
	if got != "partial" {
		t.Fatalf("text = %q, want the partial output %q", got, "partial")
	}
	if b.calls != 0 {
		t.Fatalf("fell over to the backup after emitting output (calls=%d) — would duplicate the turn", b.calls)
	}
}

// Cancelling a task must not burn a backup key, and must not be diagnosed as an
// LLM fault.
func TestNoFailoverOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a := &fakeProv{name: "a", errs: []error{context.Canceled}}
	b := okProv("b", "x")
	reg := NewRegistry(nil, nil)
	p := New([]*Member{member(1, "a", 10, a), member(2, "b", 5, b)}, reg)

	_, err := drain(p.Stream(ctx, llm.CompletionRequest{}))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if b.calls != 0 {
		t.Fatalf("failed over on cancellation (backup calls=%d)", b.calls)
	}
	if reg.Get(1).Fails != 0 {
		t.Fatal("cancellation counted as a profile failure")
	}
}

func TestShouldFailoverByStatus(t *testing.T) {
	cases := []struct {
		status int
		want   bool
	}{
		{400, false}, // bad/over-long request fails identically everywhere
		{401, true}, {402, true}, {403, true}, {404, true},
		{408, true}, {429, true}, {500, true}, {503, true},
		{200, false},
	}
	for _, c := range cases {
		err := fmt.Errorf("openai: status %d: body", c.status)
		if got := shouldFailover(context.Background(), err); got != c.want {
			t.Errorf("status %d: shouldFailover=%v, want %v", c.status, got, c.want)
		}
	}
	// A transport error carries no status and must fail over.
	if !shouldFailover(context.Background(), errors.New("dial tcp: connection reset by peer")) {
		t.Error("network error should fail over")
	}
}

func TestHardVsSoftClassification(t *testing.T) {
	for _, s := range []int{401, 402, 403, 404} {
		if !isHardFailure(fmt.Errorf("status %d: x", s)) {
			t.Errorf("status %d should be a hard failure", s)
		}
	}
	for _, s := range []int{408, 429, 500, 502, 503} {
		if isHardFailure(fmt.Errorf("status %d: x", s)) {
			t.Errorf("status %d should be transient, not hard", s)
		}
	}
}

// A member whose context window can't hold the request is a guaranteed 400 —
// skip it rather than spend a round-trip proving it.
func TestSkipsMembersTooSmallForRequest(t *testing.T) {
	small, big := okProv("small", "s"), okProv("big", "b")
	ms := member(1, "small", 10, small)
	ms.WindowTokens = 1000
	mb := member(2, "big", 5, big)
	mb.WindowTokens = 1_000_000
	p := New([]*Member{ms, mb}, NewRegistry(nil, nil))

	req := llm.CompletionRequest{Messages: []llm.Message{llm.UserText(strings.Repeat("x", 100_000))}}
	got, err := drain(p.Stream(context.Background(), req))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "b" {
		t.Fatalf("text=%q, want the large-window member to serve it", got)
	}
	if small.calls != 0 {
		t.Fatalf("sent a request to a member that can't hold it (calls=%d)", small.calls)
	}
}

// Everything tripped: probing the head beats stalling the engine outright.
func TestAllTrippedStillProbesHead(t *testing.T) {
	a, b := okProv("a", "a"), okProv("b", "b")
	reg := NewRegistry(nil, nil)
	reg.Trip(1, "402", true)
	reg.Trip(2, "402", true)
	p := New([]*Member{member(1, "a", 10, a), member(2, "b", 5, b)}, reg)

	got, err := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "a" || a.calls != 1 {
		t.Fatalf("text=%q a.calls=%d — want the head probed as a last resort", got, a.calls)
	}
}

func TestExhaustedChainReportsClearly(t *testing.T) {
	a, b := failProv("a", 402), failProv("b", 402)
	p := New([]*Member{member(1, "a", 10, a), member(2, "b", 5, b)}, NewRegistry(nil, nil))

	_, err := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if !errors.Is(err, ErrExhausted) {
		t.Fatalf("err = %v, want it to wrap ErrExhausted", err)
	}
}

// Equal-rank members take turns leading, so duplicate keys share the load.
func TestEqualRankRotates(t *testing.T) {
	a, b := okProv("a", "a"), okProv("b", "b")
	head := member(1, "head", RankActive, failProv("head", 402))
	p := New([]*Member{head, member(2, "a", 5, a), member(3, "b", 5, b)}, NewRegistry(nil, nil))

	first := map[string]int{}
	for range 4 {
		txt, _ := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
		first[txt]++
	}
	if first["a"] == 0 || first["b"] == 0 {
		t.Fatalf("same-rank members did not rotate: %v", first)
	}
}

// The head keeps its own rank and never joins a rotation group.
func TestHeadAlwaysFirst(t *testing.T) {
	head := okProv("head", "H")
	p := New([]*Member{
		member(1, "head", RankActive, head),
		member(2, "a", 5, okProv("a", "a")),
		member(3, "b", 5, okProv("b", "b")),
	}, NewRegistry(nil, nil))
	for range 5 {
		if txt, _ := drain(p.Stream(context.Background(), llm.CompletionRequest{})); txt != "H" {
			t.Fatalf("head was not tried first, got %q", txt)
		}
	}
}

// A single-member chain must behave exactly like the bare provider.
func TestSingleMemberPassthrough(t *testing.T) {
	a := okProv("a", "solo")
	p := New([]*Member{member(1, "a", RankActive, a)}, NewRegistry(nil, nil))
	got, err := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err != nil || got != "solo" {
		t.Fatalf("got %q / %v, want solo / nil", got, err)
	}
}

func TestNewEmptyChainIsNil(t *testing.T) {
	if New(nil, nil) != nil {
		t.Fatal("empty chain should yield a nil pool so callers use the bare provider")
	}
}

// An expired cooling-off window must not keep a profile out of the chain.
func TestExpiredWindowIsClosed(t *testing.T) {
	reg := NewRegistry(nil, nil)
	reg.Restore(1, State{Trips: 1, OpenUntil: time.Now().Add(-time.Second)})
	if reg.IsOpen(1) {
		t.Fatal("expired window should read as closed")
	}
}

// A bare 429 with no announced reset window still trips the breaker immediately
// for the default short cooldown: with pacing limiters in place, a 429 that
// reaches the pool means the account exhausted its usage window, and the backup
// account should take over without waiting for softTripAfter consecutive failures.
func TestBare429TripsImmediatelyWithDefaultCooldown(t *testing.T) {
	a := failProv("a", 429)
	b := okProv("b", "backup")
	reg := NewRegistry(nil, nil)
	p := New([]*Member{member(1, "a", RankActive, a), member(2, "b", 25, b)}, reg)

	got, err := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err != nil || got != "backup" {
		t.Fatalf("got %q / %v, want backup / nil", got, err)
	}
	if !reg.IsOpen(1) {
		t.Fatal("bare 429 should trip the breaker on the first failure")
	}
	remaining := time.Until(reg.Get(1).OpenUntil)
	if remaining < 55*time.Second || remaining > 61*time.Second {
		t.Fatalf("cooldown remaining = %v, want ~60s default", remaining)
	}
	// The next request must skip the cooling profile entirely.
	if _, err := drain(p.Stream(context.Background(), llm.CompletionRequest{})); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if a.calls != 1 || b.calls != 2 {
		t.Fatalf("calls a=%d b=%d, want 1/2", a.calls, b.calls)
	}
}

// The absolute clock form "reset at HH:MM UTC" must parse when no relative
// window is present.
func TestRateLimitAbsoluteClockParses(t *testing.T) {
	now := time.Date(2026, 6, 2, 13, 0, 0, 0, time.UTC)
	err := errors.New(`openai: status 429: {"error":{"message":"usage limit reached; your limit will reset at 13:20 UTC"}}`)
	got := rateLimitCooldownAt(err, now)
	if got != 20*time.Minute {
		t.Fatalf("cooldown = %v, want 20m", got)
	}
	// A clock time already past today rolls over to tomorrow — but clamps to the 60m cap.
	err2 := errors.New(`openai: status 429: rate limit reached, resets at 12:00 UTC`)
	if got := rateLimitCooldownAt(err2, now); got != 60*time.Minute {
		t.Fatalf("next-day rollover cooldown = %v, want the 60m clamp", got)
	}
}

// An echoed Retry-After header in the error text parses as seconds (floored to 30s).
func TestRateLimitRetryAfterHeaderParses(t *testing.T) {
	err := errors.New(`openai: status 429: too many requests (retry-after: 45)`)
	if got := rateLimitCooldownAt(err, time.Now()); got != 45*time.Second {
		t.Fatalf("cooldown = %v, want 45s", got)
	}
	short := errors.New(`openai: status 429: too many requests (retry-after: 5)`)
	if got := rateLimitCooldownAt(short, time.Now()); got != 30*time.Second {
		t.Fatalf("short cooldown = %v, want the 30s floor", got)
	}
}

// Non-rate-limit errors must not produce a cooldown, and non-429 marker matches
// without an explicit window stay on the soft-failure path.
func TestRateLimitCooldownNegativeCases(t *testing.T) {
	if got := rateLimitCooldown(errors.New("dial tcp: connection reset")); got != 0 {
		t.Fatalf("transport error cooldown = %v, want 0", got)
	}
	quota := errors.New("openai: status 402: quota exceeded")
	if got := rateLimitCooldown(quota); got != 0 {
		t.Fatalf("quota error without window cooldown = %v, want 0 (hard failure path owns it)", got)
	}
}

// A provider rate-limit error announcing a reset window must open the breaker
// immediately for the announced cooldown and fail over to the backup account.
func TestRateLimitWithResetWindowTripsImmediatelyAndFailsOver(t *testing.T) {
	errMsg := `openai: status 429: {"error":{"message":"Devin ACP bridge turn failed (acp_rate_limit): Reached free model rate limit. Your limit will reset in 30 minutes (at 14:11 UTC).","type":"rate_limit_error","code":"rate_limit_exceeded"}}`
	a := &fakeProv{name: "a", errs: []error{errors.New(errMsg)}}
	b := okProv("b", "from-backup")
	reg := NewRegistry(nil, nil)
	p := New([]*Member{member(1, "a", RankActive, a), member(2, "b", 25, b)}, reg)

	got, err := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err != nil {
		t.Fatalf("expected failover to backup account, got %v", err)
	}
	if got != "from-backup" {
		t.Fatalf("got %q, want from-backup", got)
	}
	if !reg.IsOpen(1) {
		t.Fatal("rate-limited profile with explicit 30m reset window should trip immediately")
	}
	remaining := time.Until(reg.Get(1).OpenUntil)
	if remaining < 29*time.Minute || remaining > 31*time.Minute {
		t.Fatalf("cooldown remaining = %v, want ~30m", remaining)
	}
	// Second request must skip profile 1 completely and go straight to profile 2.
	got2, err2 := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err2 != nil || got2 != "from-backup" {
		t.Fatalf("second call got %q / %v, want from-backup / nil", got2, err2)
	}
	if a.calls != 1 || b.calls != 2 {
		t.Fatalf("calls a=%d b=%d, want 1/2", a.calls, b.calls)
	}
}

func TestMidStreamRateLimitTripsBreakerAndEndpoint(t *testing.T) {
	a := &fakeProv{
		name:   "a",
		events: [][]llm.StreamEvent{{{Type: llm.SETextDelta, Text: "partial"}}},
		errs:   []error{errors.New("openai: status 429: Reached free model rate limit")},
	}
	b := okProv("b", "backup")
	reg := NewRegistry(nil, nil)
	ma := member(1, "a", RankActive, a)
	ma.EndpointKey = "http://127.0.0.1:4098/v1"
	mb := member(2, "b", 25, b)
	mb.EndpointKey = "http://127.0.0.1:4099/v1"
	p := New([]*Member{ma, mb}, reg)

	// Mid-stream failure still surfaces without duplicating output.
	got, err := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err == nil || got != "partial" {
		t.Fatalf("got %q / %v, want partial / error", got, err)
	}
	if !reg.IsOpen(1) || !reg.IsEndpointOpen("http://127.0.0.1:4098/v1") {
		t.Fatal("mid-stream 429 should trip both profile breaker and endpoint cooldown")
	}
	// Next request must immediately skip the rate-limited account and use backup.
	got2, err2 := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err2 != nil || got2 != "backup" {
		t.Fatalf("second call got %q / %v, want backup / nil", got2, err2)
	}
	if a.calls != 1 || b.calls != 1 {
		t.Fatalf("calls a=%d b=%d, want 1/1", a.calls, b.calls)
	}
}

func TestEndpointWideCooldownSkipsSiblingModelOnSameAccount(t *testing.T) {
	high4098 := &fakeProv{name: "high-4098", errs: []error{errors.New("openai: status 429: Reached free model rate limit")}}
	flash4098 := okProv("flash-4098", "should-skip")
	flash4099 := okProv("flash-4099", "failover-flash")
	reg := NewRegistry(nil, nil)

	mHigh4098 := member(1, "high-4098", RankActive, high4098)
	mHigh4098.EndpointKey = "http://127.0.0.1:4098/v1"
	mFlash4098 := member(3, "flash-4098", 15, flash4098)
	mFlash4098.EndpointKey = "http://127.0.0.1:4098/v1"
	mFlash4099 := member(4, "flash-4099", 10, flash4099)
	mFlash4099.EndpointKey = "http://127.0.0.1:4099/v1"

	// Heavy pool trips :4098.
	heavyPool := New([]*Member{mHigh4098, mFlash4099}, reg)
	got, err := drain(heavyPool.Stream(context.Background(), llm.CompletionRequest{}))
	if err != nil || got != "failover-flash" {
		t.Fatalf("heavy failover got %q / %v", got, err)
	}

	// Flash pool whose head is also on :4098 must skip flash-4098 immediately.
	flashHead := member(3, "flash-4098", RankActive, flash4098)
	flashHead.EndpointKey = "http://127.0.0.1:4098/v1"
	flashPool := New([]*Member{flashHead, mFlash4099}, reg)
	got2, err2 := drain(flashPool.Stream(context.Background(), llm.CompletionRequest{}))
	if err2 != nil || got2 != "failover-flash" {
		t.Fatalf("flash failover got %q / %v", got2, err2)
	}
	if flash4098.calls != 0 {
		t.Fatalf("sibling model on rate-limited endpoint was called (%d times)", flash4098.calls)
	}
}

func TestStaleCompletionDoesNotClearNewerTrip(t *testing.T) {
	reg := NewRegistry(nil, nil)
	beforeTrip := time.Now().Add(-5 * time.Second)
	reg.TripWithCooldown(1, "429", false, time.Minute)
	reg.TripEndpoint("http://127.0.0.1:4098/v1", "429", time.Minute)

	// Request started before the trip completes with 200: must NOT clear breaker.
	reg.PassAt(1, beforeTrip)
	reg.PassEndpointAt("http://127.0.0.1:4098/v1", beforeTrip)
	if !reg.IsOpen(1) || !reg.IsEndpointOpen("http://127.0.0.1:4098/v1") {
		t.Fatal("stale completion cleared a newer circuit-breaker trip")
	}

	// Request started after the trip succeeds: MUST clear breaker.
	afterTrip := time.Now().Add(time.Millisecond)
	reg.PassAt(1, afterTrip)
	reg.PassEndpointAt("http://127.0.0.1:4098/v1", afterTrip)
	if reg.IsOpen(1) || reg.IsEndpointOpen("http://127.0.0.1:4098/v1") {
		t.Fatal("fresh completion failed to clear breaker")
	}
}

func TestRateLimitCooldownDevinCountdownVsClock(t *testing.T) {
	t1 := time.Date(2026, 12, 13, 13, 11, 43, 0, time.UTC)
	e1 := errors.New("openai: status 429: Your limit will reset in 16 seconds (at 13:13 UTC).")
	if got := rateLimitCooldownAt(e1, t1); got != 77*time.Second {
		t.Fatalf("cooldown = %v, want 77s", got)
	}

	t2 := time.Date(2026, 12, 13, 13, 12, 0, 0, time.UTC)
	e2 := errors.New("openai: status 429: Your limit will reset in 0 seconds (at 13:13 UTC).")
	if got := rateLimitCooldownAt(e2, t2); got != 60*time.Second {
		t.Fatalf("cooldown = %v, want 60s", got)
	}

	e3 := errors.New("openai: status 429: Your limit will reset in 30 minutes (at 14:11 UTC).")
	if got := rateLimitCooldownAt(e3, t1); got != 30*time.Minute {
		t.Fatalf("cooldown = %v, want 30m", got)
	}
}

func TestAllTrippedProbesEarliestExpiringMember(t *testing.T) {
	a, b := okProv("a", "from-a"), okProv("b", "from-b")
	reg := NewRegistry(nil, nil)
	reg.TripWithCooldown(1, "429", false, 30*time.Minute)
	reg.TripWithCooldown(2, "429", false, time.Minute)
	p := New([]*Member{member(1, "a", RankActive, a), member(2, "b", 10, b)}, reg)

	got, err := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err != nil || got != "from-b" {
		t.Fatalf("got %q / %v, want from-b / nil", got, err)
	}
	if a.calls != 0 || b.calls != 1 {
		t.Fatalf("calls a=%d b=%d, want 0/1", a.calls, b.calls)
	}
}

func TestStatusOfParsesMultipleFormats(t *testing.T) {
	cases := []struct {
		err  string
		want int
	}{
		{"openai: status 429: too many", 429},
		{"OpenCode SDK HTTP 402: quota_exhausted", 402},
		{"ollama: HTTP 404: model not found", 404},
		{"gateway HTTP status=502 bad gateway", 502},
		{"dial tcp: connection refused", 0},
	}
	for _, tc := range cases {
		if got := statusOf(errors.New(tc.err)); got != tc.want {
			t.Errorf("statusOf(%q) = %d, want %d", tc.err, got, tc.want)
		}
	}
}

func TestCompat400FailoverAcrossDifferentFormatOrModel(t *testing.T) {
	compatErr := errors.New("openai: status 400: unsupported_parameter: thinking is not supported")
	a := &fakeProv{name: "a", errs: []error{compatErr}}
	aDup := okProv("a-dup", "should-skip-same-format-model")
	b := okProv("b", "from-anthropic")

	ma := &Member{ID: 1, Name: "a", Format: "openai", Model: "gpt-4o", Rank: RankActive, Prov: a}
	maDup := &Member{ID: 2, Name: "a-dup", Format: "openai", Model: "gpt-4o", Rank: 20, Prov: aDup}
	mb := &Member{ID: 3, Name: "b", Format: "anthropic", Model: "claude-3-5", Rank: 10, Prov: b}
	reg := NewRegistry(nil, nil)
	p := New([]*Member{ma, maDup, mb}, reg)

	got, err := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err != nil || got != "from-anthropic" {
		t.Fatalf("got %q / %v, want from-anthropic / nil", got, err)
	}
	if aDup.calls != 0 {
		t.Fatalf("identical format/model duplicate was called %d times", aDup.calls)
	}
	if reg.IsOpen(1) || reg.Get(1).Fails != 0 {
		t.Fatalf("compat 400 must not trip member breaker: %+v", reg.Get(1))
	}

	// Same format/model only: must NOT fail over on 400.
	pSame := New([]*Member{
		{ID: 1, Name: "a", Format: "openai", Model: "gpt-4o", Rank: RankActive, Prov: &fakeProv{name: "a", errs: []error{compatErr}}},
		{ID: 2, Name: "a2", Format: "openai", Model: "gpt-4o", Rank: 10, Prov: okProv("a2", "no")},
	}, NewRegistry(nil, nil))
	if _, err := drain(pSame.Stream(context.Background(), llm.CompletionRequest{})); err == nil {
		t.Fatal("expected compat 400 not to fail over to identical format+model")
	}
}

type captureReqProv struct {
	lastReq llm.CompletionRequest
	reply   string
}

func (c *captureReqProv) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	c.lastReq = req
	return func(yield func(llm.StreamEvent, error) bool) {
		yield(llm.StreamEvent{}, errors.New("stream must not be called when NonStreaming=true"))
	}
}

func (c *captureReqProv) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	c.lastReq = req
	return llm.Message{
		Role:    llm.RoleAssistant,
		Content: []llm.ContentBlock{llm.TextBlock(c.reply)},
	}, "end_turn", llm.Usage{InputTokens: 3, OutputTokens: 1}, nil
}

func TestFailoverHonorsPerMemberNonStreamingAndMaxTokens(t *testing.T) {
	primary := failProv("primary", 429)
	backup := &captureReqProv{reply: "from-nonstream-backup"}
	m1 := &Member{ID: 1, Name: "primary", Format: "anthropic", Model: "m1", Rank: RankActive, MaxTokens: 16384, Prov: primary}
	m2 := &Member{ID: 2, Name: "backup", Format: "openai", Model: "m2", Rank: 10, NonStreaming: true, MaxTokens: 4096, Prov: backup}
	p := New([]*Member{m1, m2}, NewRegistry(nil, nil))

	got, err := drain(p.Stream(context.Background(), llm.CompletionRequest{MaxTokens: 16384}))
	if err != nil || got != "from-nonstream-backup" {
		t.Fatalf("got %q / %v, want from-nonstream-backup / nil", got, err)
	}
	if backup.lastReq.MaxTokens != 4096 {
		t.Fatalf("backup MaxTokens = %d, want 4096", backup.lastReq.MaxTokens)
	}
}
