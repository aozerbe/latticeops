package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/guard"
	"github.com/aozerbe/latticeops/internal/dbtest"
	"github.com/aozerbe/latticeops/llmpool"
	"github.com/aozerbe/latticeops/locale"
)

type scriptedLLMProvider struct {
	events []llm.StreamEvent
	err    error
	calls  int
}

func (p *scriptedLLMProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		p.calls++
		for _, event := range p.events {
			if !yield(event, nil) {
				return
			}
		}
		if p.err != nil {
			yield(llm.StreamEvent{}, p.err)
		}
	}
}

func (p *scriptedLLMProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return accumulateStreamForTest(ctx, p.Stream, req)
}

// accumulateStreamForTest drains a mock's Stream to satisfy the non-streaming
// Complete method.
func accumulateStreamForTest(ctx context.Context, stream func(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error], req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	acc := llm.NewAccumulator()
	for ev, err := range stream(ctx, req) {
		if err != nil {
			return llm.Message{}, "", llm.Usage{}, err
		}
		acc.Add(ev)
	}
	return acc.Message(), acc.StopReason, acc.Usage, nil
}

// withZeroRetryBackoff sets the same-provider retry backoff to zero for the
// duration of a (serial) test and returns a restore func for defer.
func withZeroRetryBackoff() func() {
	prev := sameProviderRetryBackoff
	sameProviderRetryBackoff = func(int) time.Duration { return 0 }
	return func() { sameProviderRetryBackoff = prev }
}

// flakyThenOKProvider fails its first failCount stream attempts pre-commit
// (emitting only a non-committing SEMessageStart before the error, mirroring a
// gateway that returns 200 then drops), then serves okEvents.
type flakyThenOKProvider struct {
	failCount int
	failErr   error
	okEvents  []llm.StreamEvent
	calls     int
}

func (p *flakyThenOKProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		p.calls++
		if p.calls <= p.failCount {
			if !yield(llm.StreamEvent{Type: llm.SEMessageStart}, nil) {
				return
			}
			yield(llm.StreamEvent{}, p.failErr)
			return
		}
		for _, ev := range p.okEvents {
			if !yield(ev, nil) {
				return
			}
		}
	}
}

func (p *flakyThenOKProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return accumulateStreamForTest(ctx, p.Stream, req)
}

func collectTaskLLMStream(seq iter.Seq2[llm.StreamEvent, error]) ([]llm.StreamEvent, error) {
	var events []llm.StreamEvent
	var streamErr error
	for event, err := range seq {
		if err != nil {
			streamErr = err
			break
		}
		events = append(events, event)
	}
	return events, streamErr
}

func TestIsQuotaExhaustedError(t *testing.T) {
	t.Parallel()
	positive := []string{
		`openai: code=insufficient_quota status=429`,
		`provider error: quota_exceeded`,
		`grpc code=RESOURCE_EXHAUSTED`,
		`You exceeded your current quota, please check your plan and billing details.`,
		`billing_hard_limit_reached`,
		`billing_not_active`,
		`HTTP status 402 Payment Required`,
		`账户余额不足，请充值`,
		`credit balance is too low`,
	}
	for _, message := range positive {
		if !isQuotaExhaustedError(errors.New(message)) {
			t.Errorf("expected quota classification for %q", message)
		}
	}

	negative := []string{
		`HTTP status 429: rate limit exceeded`,
		`RESOURCE_EXHAUSTED: rate limit exceeded`,
		`HTTP status 429: quota exceeded for quota metric GenerateRequestsPerMinutePerProjectPerBaseModel`,
		`RESOURCE_EXHAUSTED: TPM quota exceeded`,
		`HTTP status 401: invalid api key`,
		`HTTP status 401: insufficient_quota`,
		`HTTP status 403: forbidden`,
		`HTTP status 403: billing_hard_limit_reached`,
		`HTTP status 500: internal server error`,
		`HTTP status 503: quota_exceeded`,
		`dial tcp: network is unreachable`,
		`context length exceeded`,
		`invalid request parameter`,
	}
	for _, message := range negative {
		if isQuotaExhaustedError(errors.New(message)) {
			t.Errorf("unexpected quota classification for %q", message)
		}
	}
	if isQuotaExhaustedError(nil) {
		t.Error("nil error must not be classified as quota exhaustion")
	}
}

func TestTaskDTOUsesEmptyArrays(t *testing.T) {
	t.Parallel()
	dto := taskDTO(&Task{ID: "7"}, "created")
	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"source_task_ids", "llm_profile_ids"} {
		value, ok := payload[field].([]any)
		if !ok || len(value) != 0 {
			t.Fatalf("%s must serialize as [], payload=%s", field, raw)
		}
	}
}

func TestApplyTaskArchiveBlocker(t *testing.T) {
	t.Parallel()
	dto := taskDTO(&Task{ID: "7"}, "paused")
	applyTaskArchiveBlocker(&dto, map[int64]int64{7: 11})
	if dto.ArchiveBlockedBy != "11" {
		t.Fatalf("archive blocker=%q, want 11", dto.ArchiveBlockedBy)
	}
	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"archive_blocked_by_task_id":"11"`) {
		t.Fatalf("archive blocker missing from payload: %s", raw)
	}
}

func TestTaskLLMStateSnapshotIsConcurrentAndDetached(t *testing.T) {
	t.Parallel()
	task := &Task{ID: "7"}
	var wg sync.WaitGroup
	for writer := 0; writer < 2; writer++ {
		wg.Add(1)
		go func(offset int) {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				id := int64(offset*1000 + i + 1)
				task.setLLMState(&id, &id, []int64{id, id + 1}, int64(i), "ready", "")
			}
		}(writer)
	}
	for reader := 0; reader < 4; reader++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				state := task.llmStateSnapshot()
				if len(state.ProfileIDs) > 0 {
					state.ProfileIDs[0] = -1
				}
				_ = taskDTO(task, "running")
			}
		}()
	}
	wg.Wait()
	state := task.llmStateSnapshot()
	if len(state.ProfileIDs) != 2 || state.ProfileIDs[0] <= 0 {
		t.Fatalf("snapshot mutation leaked into task state: %+v", state)
	}
}

func TestTaskLLMStateRejectsOlderRevision(t *testing.T) {
	t.Parallel()
	task := &Task{ID: "7"}
	current := int64(22)
	stale := int64(11)
	if !task.setLLMState(&current, &current, []int64{current}, 2, "ready", "") {
		t.Fatal("initial LLM state was rejected")
	}
	if task.setLLMState(&stale, &stale, []int64{stale}, 1, "ready", "stale") {
		t.Fatal("older LLM snapshot was accepted")
	}
	state := task.llmStateSnapshot()
	if state.ChainRevision != 2 || state.ActiveID == nil || *state.ActiveID != current ||
		len(state.ProfileIDs) != 1 || state.ProfileIDs[0] != current || state.FailoverReason != "" {
		t.Fatalf("older LLM snapshot overwrote current state: %+v", state)
	}
}

func TestTaskLLMStreamRetriesPreStreamQuotaOnNextProfile(t *testing.T) {
	t.Parallel()
	quota := errors.New("openai: status 402: insufficient_quota")
	first := &scriptedLLMProvider{err: quota}
	second := &scriptedLLMProvider{events: []llm.StreamEvent{{Type: llm.SETextDelta, Text: "fallback"}}}
	active := int64(11)
	transitions := 0
	hooks := taskLLMStreamHooks{
		current: func() (taskLLMSelection, error) {
			if active == 11 {
				return taskLLMSelection{profileID: 11, provider: first}, nil
			}
			return taskLLMSelection{profileID: 22, provider: second}, nil
		},
		exhaust: func(selection taskLLMSelection, _ error) (db.TaskLLMTransition, error) {
			if selection.profileID != 11 {
				t.Fatalf("unexpected exhausted profile %d", selection.profileID)
			}
			active = 22
			next := active
			return db.TaskLLMTransition{PreviousProfileID: 11, NextProfileID: &next, Advanced: true}, nil
		},
		transition: func(taskLLMSelection, db.TaskLLMTransition, error) { transitions++ },
	}

	events, err := collectTaskLLMStream(streamTaskLLM(context.Background(), "7", llm.CompletionRequest{}, hooks))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Text != "fallback" {
		t.Fatalf("unexpected fallback events: %+v", events)
	}
	if first.calls != 1 || second.calls != 1 || transitions != 1 {
		t.Fatalf("calls first=%d second=%d transitions=%d", first.calls, second.calls, transitions)
	}
}

func TestTaskLLMStreamRetriesAfterNonContentStartEvent(t *testing.T) {
	t.Parallel()
	quota := errors.New("anthropic: status 402: insufficient credit balance")
	first := &scriptedLLMProvider{
		events: []llm.StreamEvent{{Type: llm.SEMessageStart}},
		err:    quota,
	}
	second := &scriptedLLMProvider{events: []llm.StreamEvent{
		{Type: llm.SEMessageStart},
		{Type: llm.SETextDelta, Text: "fallback"},
	}}
	active := int64(11)
	hooks := taskLLMStreamHooks{
		current: func() (taskLLMSelection, error) {
			if active == 11 {
				return taskLLMSelection{profileID: 11, provider: first}, nil
			}
			return taskLLMSelection{profileID: 22, provider: second}, nil
		},
		exhaust: func(taskLLMSelection, error) (db.TaskLLMTransition, error) {
			active = 22
			next := active
			return db.TaskLLMTransition{PreviousProfileID: 11, NextProfileID: &next, Advanced: true}, nil
		},
	}

	events, err := collectTaskLLMStream(streamTaskLLM(context.Background(), "7", llm.CompletionRequest{}, hooks))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Type != llm.SEMessageStart || events[1].Text != "fallback" {
		t.Fatalf("non-content event from failed attempt leaked or fallback missing: %+v", events)
	}
	if first.calls != 1 || second.calls != 1 {
		t.Fatalf("calls first=%d second=%d", first.calls, second.calls)
	}
}

func TestTaskLLMStreamRetriesStalePreStreamFailureAgainstReplacementChain(t *testing.T) {
	t.Parallel()
	first := &scriptedLLMProvider{err: errors.New("status 402: insufficient_quota")}
	second := &scriptedLLMProvider{events: []llm.StreamEvent{{Type: llm.SETextDelta, Text: "replacement"}}}
	current := first
	hooks := taskLLMStreamHooks{
		current: func() (taskLLMSelection, error) {
			profileID := int64(11)
			if current == second {
				profileID = 22
			}
			return taskLLMSelection{profileID: profileID, provider: current}, nil
		},
		exhaust: func(taskLLMSelection, error) (db.TaskLLMTransition, error) {
			current = second
			return db.TaskLLMTransition{PreviousProfileID: 11, Stale: true}, nil
		},
	}

	events, err := collectTaskLLMStream(streamTaskLLM(context.Background(), "7", llm.CompletionRequest{}, hooks))
	if err != nil || len(events) != 1 || events[0].Text != "replacement" {
		t.Fatalf("stale call did not continue on replacement chain: events=%+v err=%v", events, err)
	}
}

func TestTaskLLMStreamDoesNotSwitchForOrdinaryErrors(t *testing.T) {
	// Not parallel: overrides the package-level backoff so the retryable cases
	// don't sleep. Serial tests never overlap the parallel batch, so this is safe.
	defer withZeroRetryBackoff()()
	tests := []string{
		"openai: status 429: rate limit exceeded",
		"openai: status 401: invalid api key",
		"openai: status 500: internal server error",
		"dial tcp: network is unreachable",
	}
	for _, message := range tests {
		t.Run(message, func(t *testing.T) {
			provider := &scriptedLLMProvider{err: errors.New(message)}
			exhausted := 0
			hooks := taskLLMStreamHooks{
				current: func() (taskLLMSelection, error) {
					return taskLLMSelection{profileID: 11, provider: provider}, nil
				},
				exhaust: func(taskLLMSelection, error) (db.TaskLLMTransition, error) {
					exhausted++
					return db.TaskLLMTransition{}, nil
				},
			}
			_, err := collectTaskLLMStream(streamTaskLLM(context.Background(), "7", llm.CompletionRequest{}, hooks))
			if err == nil || err.Error() != message {
				t.Fatalf("error=%v, want %q", err, message)
			}
			if exhausted != 0 {
				t.Fatalf("ordinary error changed failover state %d times", exhausted)
			}
		})
	}
}

func TestTaskLLMStreamAdvancesAfterMidStreamQuotaWithoutReplay(t *testing.T) {
	t.Parallel()
	quota := errors.New("anthropic: status 402: credit balance is too low")
	first := &scriptedLLMProvider{
		events: []llm.StreamEvent{{Type: llm.SETextDelta, Text: "partial"}},
		err:    quota,
	}
	second := &scriptedLLMProvider{events: []llm.StreamEvent{{Type: llm.SETextDelta, Text: "next-call"}}}
	active := int64(11)
	hooks := taskLLMStreamHooks{
		current: func() (taskLLMSelection, error) {
			if active == 11 {
				return taskLLMSelection{profileID: 11, provider: first}, nil
			}
			return taskLLMSelection{profileID: 22, provider: second}, nil
		},
		exhaust: func(taskLLMSelection, error) (db.TaskLLMTransition, error) {
			active = 22
			next := active
			return db.TaskLLMTransition{PreviousProfileID: 11, NextProfileID: &next, Advanced: true}, nil
		},
	}

	events, err := collectTaskLLMStream(streamTaskLLM(context.Background(), "7", llm.CompletionRequest{}, hooks))
	if len(events) != 1 || events[0].Text != "partial" || err == nil {
		t.Fatalf("mid-stream result events=%+v err=%v", events, err)
	}
	if first.calls != 1 || second.calls != 0 {
		t.Fatalf("mid-stream call was replayed: first=%d second=%d", first.calls, second.calls)
	}

	nextEvents, nextErr := collectTaskLLMStream(streamTaskLLM(context.Background(), "7", llm.CompletionRequest{}, hooks))
	if nextErr != nil || len(nextEvents) != 1 || nextEvents[0].Text != "next-call" || second.calls != 1 {
		t.Fatalf("next call did not use fallback: events=%+v err=%v calls=%d", nextEvents, nextErr, second.calls)
	}
}

func TestTaskLLMStreamMarkFailureAfterToolStartSkipsWorkerReplay(t *testing.T) {
	t.Parallel()
	quota := errors.New("openai: status 402: insufficient_quota")
	markFailure := errors.New("database temporarily unavailable")
	provider := &scriptedLLMProvider{
		events: []llm.StreamEvent{{Type: llm.SEToolUseStart}},
		err:    quota,
	}
	hooks := taskLLMStreamHooks{
		current: func() (taskLLMSelection, error) {
			return taskLLMSelection{profileID: 11, provider: provider}, nil
		},
		exhaust: func(taskLLMSelection, error) (db.TaskLLMTransition, error) {
			return db.TaskLLMTransition{}, markFailure
		},
	}

	events, err := collectTaskLLMStream(streamTaskLLM(context.Background(), "7", llm.CompletionRequest{}, hooks))
	if len(events) != 1 || events[0].Type != llm.SEToolUseStart || err == nil {
		t.Fatalf("committed tool stream events=%+v err=%v", events, err)
	}
	if !isTaskLLMRuntimeError(err) {
		t.Fatalf("committed mark failure must be router-classified: %T %v", err, err)
	}
	if retryableWorkerModelError(harness.ReasonModelError, err) {
		t.Fatal("worker must not replay after a committed tool stream when quota persistence fails")
	}
	if provider.calls != 1 {
		t.Fatalf("provider calls=%d, want 1", provider.calls)
	}
}

func TestTaskLLMRuntimeErrorSkipsWorkerReplay(t *testing.T) {
	partialStreamErr := &taskLLMError{
		taskID:         "7",
		chainExhausted: false,
		cause:          errors.New("insufficient_quota after partial output"),
	}
	if retryableWorkerModelError(harness.ReasonModelError, partialStreamErr) {
		t.Fatal("worker must not replay an intent after the task router handled a mid-stream quota error")
	}
	if !retryableWorkerModelError(harness.ReasonModelError, errors.New("temporary network error")) {
		t.Fatal("ordinary model errors should retain the existing worker retry behavior")
	}
}

// A transient pre-commit stream failure (200-then-drop / overloaded / 5xx) is
// retried on the SAME provider, without switching profiles, and succeeds once the
// blip clears — instead of surfacing as a model_error.
func TestTaskLLMStreamRetriesTransientPreCommitOnSameProvider(t *testing.T) {
	defer withZeroRetryBackoff()()
	provider := &flakyThenOKProvider{
		failCount: 2, // fail twice, succeed on the 3rd attempt (initial + 2 retries)
		failErr:   errors.New("anthropic: overloaded_error"),
		okEvents:  []llm.StreamEvent{{Type: llm.SEMessageStart}, {Type: llm.SETextDelta, Text: "ok"}},
	}
	exhausted := 0
	hooks := taskLLMStreamHooks{
		current: func() (taskLLMSelection, error) {
			return taskLLMSelection{profileID: 11, provider: provider}, nil
		},
		exhaust: func(taskLLMSelection, error) (db.TaskLLMTransition, error) {
			exhausted++
			return db.TaskLLMTransition{}, nil
		},
	}
	events, err := collectTaskLLMStream(streamTaskLLM(context.Background(), "7", llm.CompletionRequest{}, hooks))
	if err != nil {
		t.Fatalf("transient pre-commit failure should have been retried to success, got %v", err)
	}
	if provider.calls != 3 {
		t.Fatalf("provider calls=%d, want 3 (1 initial + 2 retries)", provider.calls)
	}
	if exhausted != 0 {
		t.Fatalf("same-provider retry must not change failover state (exhausted=%d)", exhausted)
	}
	if len(events) == 0 || events[len(events)-1].Text != "ok" {
		t.Fatalf("recovered stream missing its committed output: %+v", events)
	}
}

// Once retries are exhausted, the transient error is surfaced (becoming a
// model_error upstream) after exactly sameProviderStreamRetries+1 attempts.
func TestTaskLLMStreamSurfacesTransientAfterRetriesExhausted(t *testing.T) {
	defer withZeroRetryBackoff()()
	provider := &flakyThenOKProvider{
		failCount: 99, // never recovers
		failErr:   errors.New("dial tcp: connection reset by peer"),
	}
	hooks := taskLLMStreamHooks{
		current: func() (taskLLMSelection, error) {
			return taskLLMSelection{profileID: 11, provider: provider}, nil
		},
		exhaust: func(taskLLMSelection, error) (db.TaskLLMTransition, error) {
			return db.TaskLLMTransition{}, nil
		},
	}
	_, err := collectTaskLLMStream(streamTaskLLM(context.Background(), "7", llm.CompletionRequest{}, hooks))
	if err == nil {
		t.Fatal("persistent transient failure must still surface an error")
	}
	if provider.calls != sameProviderStreamRetries+1 {
		t.Fatalf("provider calls=%d, want %d", provider.calls, sameProviderStreamRetries+1)
	}
}

// A deterministic 4xx rejection is NOT retried on the same provider — replaying
// the identical request everywhere fails the same way.
func TestTaskLLMStreamDoesNotRetryDeterministicRejection(t *testing.T) {
	defer withZeroRetryBackoff()()
	provider := &flakyThenOKProvider{
		failCount: 99,
		failErr:   errors.New("anthropic: status 400: messages.1: invalid request"),
	}
	hooks := taskLLMStreamHooks{
		current: func() (taskLLMSelection, error) {
			return taskLLMSelection{profileID: 11, provider: provider}, nil
		},
		exhaust: func(taskLLMSelection, error) (db.TaskLLMTransition, error) {
			return db.TaskLLMTransition{}, nil
		},
	}
	_, err := collectTaskLLMStream(streamTaskLLM(context.Background(), "7", llm.CompletionRequest{}, hooks))
	if err == nil {
		t.Fatal("expected the deterministic rejection to surface")
	}
	if provider.calls != 1 {
		t.Fatalf("deterministic 4xx must not be retried: provider calls=%d, want 1", provider.calls)
	}
}

func TestTaskLLMStreamDoesNotRetryExhaustedPool(t *testing.T) {
	defer withZeroRetryBackoff()()
	if isRetryableStreamError(fmt.Errorf("%w: status 429", llmpool.ErrExhausted)) {
		t.Fatal("exhausted failover pool error must not trigger same-provider retries")
	}
}

func TestEngineReadyForTaskOverride(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	if e.Ready() {
		t.Fatal("engine without a global provider must not be globally ready")
	}
	e.SetAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) {
		return &agent.Planner{}, &agent.Worker{}
	})
	if !e.ReadyFor(&Task{ID: "7"}) {
		t.Fatal("task-specific provider chain must make that task ready")
	}
}

func TestResolvedTaskStatusKeepsExhaustedStartedTaskRunning(t *testing.T) {
	t.Parallel()
	engine := NewEngine(nil)
	engine.started.Store("7", true)
	task := &Task{ID: "7", Status: "running"}
	profileID := int64(11)
	task.setLLMState(&profileID, nil, []int64{profileID}, 1, "chain_exhausted", "quota exhausted")
	s := &Server{engine: engine}
	if got := s.resolvedTaskStatus(task); got != "running" {
		t.Fatalf("exhausted started status=%q, want running", got)
	}
	task.Paused = true
	if got := s.resolvedTaskStatus(task); got != "paused" {
		t.Fatalf("paused exhausted status=%q, want paused", got)
	}
}

// A role with no Agent binding falls through to the task chain, then to global —
// and an exhausted chain stays a hard stop instead of silently borrowing global.
func TestTaskRuntimeAvailableUnboundRoleFollowsChainThenGlobal(t *testing.T) {
	t.Parallel()
	// A nil pg means effectiveProfileForAgent finds no binding for any role, so
	// every role here resolves through the chain/global levels.
	s := &Server{m: &Manager{}}
	task := &Task{ID: "7"}

	if s.taskRuntimeAvailable(task, "worker") {
		t.Fatal("no binding, no chain and no global provider must not be runnable")
	}
	s.llmOn, s.llmProv = true, &scriptedLLMProvider{}
	if !s.taskRuntimeAvailable(task, "worker") {
		t.Fatal("global provider must serve a role with no binding and no chain")
	}
	if s.taskRuntimeAvailable(task) {
		t.Fatal("a task with no roles requested must not report as runnable")
	}

	profileID := int64(11)
	task.setLLMState(&profileID, nil, []int64{profileID}, 1, "chain_exhausted", "quota exhausted")
	if s.taskRuntimeAvailable(task, "worker") {
		t.Fatal("exhausted chain must not fall back to the global provider")
	}
}

func TestAuthoritativeTaskResolverDoesNotFallBackWhenChainUnavailable(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	e.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) {
		return &agent.Planner{}, &agent.Worker{}
	})
	if !e.ReadyFor(&Task{ID: "7"}) {
		t.Fatal("an available authoritative chain should make the task ready")
	}
	e.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) {
		return nil, nil
	})
	if e.ReadyFor(&Task{ID: "7"}) {
		t.Fatal("unavailable authoritative task chain must not fall back to global provider")
	}
}

func TestTaskLLMStreamStopsWhenChainExhausted(t *testing.T) {
	t.Parallel()
	provider := &scriptedLLMProvider{err: errors.New("billing_not_active")}
	transitions := 0
	hooks := taskLLMStreamHooks{
		current: func() (taskLLMSelection, error) {
			return taskLLMSelection{profileID: 11, provider: provider}, nil
		},
		exhaust: func(taskLLMSelection, error) (db.TaskLLMTransition, error) {
			return db.TaskLLMTransition{PreviousProfileID: 11, Advanced: true, ChainExhausted: true}, nil
		},
		transition: func(taskLLMSelection, db.TaskLLMTransition, error) { transitions++ },
	}

	_, err := collectTaskLLMStream(streamTaskLLM(context.Background(), "7", llm.CompletionRequest{}, hooks))
	if !isTaskLLMChainExhausted(err) {
		t.Fatalf("expected chain-exhausted error, got %v", err)
	}
	if provider.calls != 1 || transitions != 1 {
		t.Fatalf("calls=%d transitions=%d", provider.calls, transitions)
	}
}

func TestProfileDeleteRestoresQuotaBlockedIntentWhenFallbackAvailable(t *testing.T) {
	dbtest.DSN(t) // skip unless ARTEX_TEST_DSN points at a throwaway DB
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer m.Close()

	profileID, err := m.pg.SaveProfile(&db.LLMProfile{
		Name:   fmt.Sprintf("delete-quota-fallback-%d", time.Now().UnixNano()),
		Format: "openai",
		Model:  "test-model",
		APIKey: "test-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := m.CreateTaskWithOptions("quota fallback", "resume intent", db.TaskCreateOptions{
		LLMProfileIDs: []int64{profileID},
	})
	if err != nil {
		_ = m.pg.DeleteProfile(profileID)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.DeleteTask(task.ID, DeleteTaskOptions{})
		_ = m.pg.DeleteProfile(profileID)
	})

	intentID, err := task.Store.AddIntent(map[string]any{"action": "retry after fallback"}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	taskID, err := parseTaskID(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if transition, err := m.pg.MarkTaskLLMProfileQuotaExhausted(taskID, profileID, "insufficient_quota"); err != nil || !transition.ChainExhausted {
		t.Fatalf("exhaust task chain: transition=%+v err=%v", transition, err)
	}
	if err := task.Store.SetIntentBlockedReason(intentID, db.IntentBlockedLLMQuota); err != nil {
		t.Fatal(err)
	}
	task.Paused = true
	if err := m.SetTaskPaused(task.ID, true); err != nil {
		t.Fatal(err)
	}

	// Removing the final explicit entry restores the legacy/global fallback. The
	// post-delete sync must reopen only quota-blocked work without unpausing it.
	if err := m.pg.DeleteProfile(profileID); err != nil {
		t.Fatal(err)
	}
	s := &Server{
		m:             m,
		llmOn:         true,
		llmProv:       &scriptedLLMProvider{},
		provByProfile: map[int64]*provEntry{},
	}
	s.restoreTasksAfterProfileDelete(m.pg)

	node, err := task.Store.GetNode(intentID)
	if err != nil {
		t.Fatal(err)
	}
	if node == nil || node.State != "open" || node.BlockedReason != "" {
		t.Fatalf("quota-blocked intent was not reopened: %+v", node)
	}
	if !task.Paused {
		t.Fatal("profile deletion must not resume a paused task")
	}
	state := task.llmStateSnapshot()
	if len(state.ProfileIDs) != 0 || state.FailoverState != "default" {
		t.Fatalf("task did not return to fallback state: %+v", state)
	}
}

func TestOpenRouterOverrideURLGating(t *testing.T) {
	t.Parallel()
	ov := &db.OpenRouterOverride{
		Model:           "anthropic/claude-sonnet-4.5",
		ProviderRouting: &db.ProviderRouting{Only: []string{"Anthropic"}},
		Transforms:      []string{"middle-out"},
	}

	nonOpenRouter := []agent.Config{
		{Format: llm.FormatOpenAI, BaseURL: "https://api.openai.com/v1", Model: "gpt-4o", APIKey: "sk-test"},
		{Format: llm.FormatOpenAI, BaseURL: "http://127.0.0.1:4098/v1", Model: "swe-2-flash-high", APIKey: "sk-devin"},
		{Format: llm.FormatOpenAI, BaseURL: "http://127.0.0.1:11434/v1", Model: "qwen3:32b", APIKey: "ollama"},
		{Format: llm.FormatOpenAI, BaseURL: "", Model: "gpt-4o", APIKey: "sk-test"},
		{Format: llm.FormatAnthropic, BaseURL: "https://api.anthropic.com", Model: "claude-sonnet-4-5", APIKey: "sk-ant"},
		{Format: llm.Format("ollama"), BaseURL: "http://127.0.0.1:11434", Model: "llama3.3"},
	}
	for _, base := range nonOpenRouter {
		got, applied := applyOpenRouterOverride(base, ov)
		if applied {
			t.Fatalf("applyOpenRouterOverride must reject non-OpenRouter config (%s / %s)", base.Format, base.BaseURL)
		}
		if got.Model != base.Model || got.ProviderRouting != nil || len(got.Transforms) != 0 {
			t.Fatalf("non-OpenRouter config was mutated: got=%+v want=%+v", got, base)
		}
	}

	orBase := agent.Config{Format: llm.FormatOpenAI, BaseURL: "https://openrouter.ai/api/v1", Model: "deepseek/deepseek-chat", APIKey: "sk-or"}
	got, applied := applyOpenRouterOverride(orBase, ov)
	if !applied || got.Model != "anthropic/claude-sonnet-4.5" || got.ProviderRouting == nil || len(got.Transforms) != 1 {
		t.Fatalf("expected OpenRouter override to apply on openrouter.ai, got applied=%v cfg=%+v", applied, got)
	}

	// Verify resolveEffectiveLLMForAgentWithTaskInheritance & resolutionFromProfileWithOverrides
	// never mutate or report openrouter_override onto non-OpenRouter profiles.
	s := &Server{
		llmOn:   true,
		llmProf: "Devin ACP",
		llmCfg: agent.Config{
			Format:          llm.FormatOpenAI,
			BaseURL:         "http://127.0.0.1:4098/v1",
			Model:           "swe-2-flash-high",
			APIKey:          "sk-devin",
			ProviderRouting: &llm.ProviderRouting{Only: []string{"venice"}},
		},
	}
	ag := &db.Agent{Key: "master", OpenRouterOverride: ov}
	tk := &db.Task{ID: 99, OpenRouterOverride: ov}
	eff := s.resolveEffectiveLLMForAgentWithTaskInheritance(ag, nil, tk, true)
	if eff == nil {
		t.Fatal("expected EffectiveLLMDTO")
	}
	if eff.EffectiveModel != "swe-2-flash-high" || eff.OverrideSource != "environment" || eff.EffectiveProviderRouting != nil {
		t.Fatalf("non-OpenRouter env leaked override/routing: %+v", eff)
	}

	nonORProf := &db.LLMProfile{
		ID:              5,
		Name:            "Devin Bridge",
		Format:          "openai",
		BaseURL:         "http://127.0.0.1:4098/v1",
		Model:           "swe-2-flash-high",
		APIKey:          "sk-devin",
		ProviderRouting: &db.ProviderRouting{Only: []string{"venice"}},
	}
	res := s.resolutionFromProfileWithOverrides(nonORProf, "agent_binding", locale.ServerDefault(), ov, ov)
	if res.EffectiveModel != "swe-2-flash-high" || res.OverrideSource != "agent_binding" || res.OpenRouterOverride != nil || res.EffectiveProviderRouting != nil {
		t.Fatalf("task resolution leaked OpenRouter fields onto non-OpenRouter profile: %+v", res)
	}

	orProf := &db.LLMProfile{
		ID:      6,
		Name:    "OpenRouter · deepseek/deepseek-chat",
		Format:  "openai",
		BaseURL: "https://openrouter.ai/api/v1",
		Model:   "deepseek/deepseek-chat",
		APIKey:  "sk-or-test",
	}
	resOR := s.resolutionFromProfileWithOverrides(orProf, "global_profile", locale.ServerDefault(), ov, nil)
	if resOR.EffectiveModel != "anthropic/claude-sonnet-4.5" || resOR.OverrideSource != "agent_override" || resOR.EffectiveProviderRouting == nil {
		t.Fatalf("task resolution failed to apply override on OpenRouter profile: %+v", resOR)
	}
}

func TestOpenRouterProfileAutoNameSyncAndStartupRepair(t *testing.T) {
	t.Parallel()
	// Pure reconciliation logic tests (run even without Postgres).
	existingAuto := &db.LLMProfile{
		ID:      17,
		Name:    "OpenRouter · mistralai/mistral-5-flash",
		Format:  "openai",
		BaseURL: "https://openrouter.ai/api/v1",
		Model:   "mistralai/mistral-5-flash",
	}
	if got := reconcileUpdatedOpenRouterProfileName(existingAuto, "OpenRouter · mistralai/mistral-5-flash", "deepseek/deepseek-v4.1-flash-1214"); got != "OpenRouter · deepseek/deepseek-v4.1-flash-1214" {
		t.Fatalf("expected auto-name sync on model switch, got %q", got)
	}
	if got := reconcileUpdatedOpenRouterProfileName(existingAuto, "My Custom Router", "deepseek/deepseek-v4.1-flash-1214"); got != "My Custom Router" {
		t.Fatalf("custom incoming name must be preserved, got %q", got)
	}
	existingCustom := &db.LLMProfile{
		ID:      18,
		Name:    "OpenRouter · Production",
		Format:  "openai",
		BaseURL: "https://openrouter.ai/api/v1",
		Model:   "mistralai/mistral-5-flash",
	}
	if got := reconcileUpdatedOpenRouterProfileName(existingCustom, "OpenRouter · Production", "deepseek/deepseek-v4.1-flash-1214"); got != "OpenRouter · Production" {
		t.Fatalf("custom operator name starting with OpenRouter prefix must not be overwritten, got %q", got)
	}
	if !isStaleAutoOpenRouterProfileName("OpenRouter · mistralai/mistral-5-flash", "deepseek/deepseek-v4.1-flash-1214") {
		t.Fatal("expected stale OpenRouter model-slug name to be detected")
	}
	if isStaleAutoOpenRouterProfileName("OpenRouter · deepseek/deepseek-v4.1-flash-1214", "deepseek/deepseek-v4.1-flash-1214") {
		t.Fatal("synced OpenRouter name must not be flagged stale")
	}
	if isStaleAutoOpenRouterProfileName("OpenRouter · Production", "deepseek/deepseek-v4.1-flash-1214") {
		t.Fatal("custom OpenRouter name must not be flagged stale")
	}
}

func TestOpenRouterProfileSaveAndStartupRepairDB(t *testing.T) {
	dbtest.DSN(t)
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer m.Close()

	s := newAdmissionTestServer(m, nil)
	s.jwtKey = []byte("or-name-test-signing-key-32bytes")
	defer s.Close()

	// 1. Seed a stale OpenRouter profile matching live profile #17 + a custom-named OpenRouter profile.
	staleID, err := m.pg.SaveProfile(&db.LLMProfile{
		Name:    "OpenRouter · mistralai/mistral-5-flash",
		Format:  "openai",
		BaseURL: "https://openrouter.ai/api/v1",
		Model:   "deepseek/deepseek-v4.1-flash-1214",
		APIKey:  "sk-or-stale",
	})
	if err != nil {
		t.Fatal(err)
	}
	customID, err := m.pg.SaveProfile(&db.LLMProfile{
		Name:    "Operator Custom OR",
		Format:  "openai",
		BaseURL: "https://openrouter.ai/api/v1",
		Model:   "deepseek/deepseek-v4.1-flash-1214",
		APIKey:  "sk-or-custom",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM llm_profiles WHERE id IN ($1,$2)`, staleID, customID)
	})

	// Startup repair updates stale auto-name and leaves custom name untouched; second run is idempotent.
	s.reconcileStaleOpenRouterProfileNames()
	s.reconcileStaleOpenRouterProfileNames()
	pStale, _ := m.pg.ProfileByID(staleID)
	pCustom, _ := m.pg.ProfileByID(customID)
	if pStale == nil || pStale.Name != "OpenRouter · deepseek/deepseek-v4.1-flash-1214" {
		t.Fatalf("expected repaired OpenRouter profile name, got %+v", pStale)
	}
	if pCustom == nil || pCustom.Name != "Operator Custom OR" {
		t.Fatalf("custom profile name was altered: %+v", pCustom)
	}

	// 2. Updating via POST /api/llm/profiles with unchanged auto-name reconciles name to the new model.
	payload, _ := json.Marshal(map[string]any{
		"id":       staleID,
		"name":     pStale.Name,
		"format":   "openai",
		"base_url": "https://openrouter.ai/api/v1",
		"model":    "qwen/qwen3-coder",
	})
	rec := httptest.NewRecorder()
	s.pgSaveProfile(rec, httptest.NewRequest(http.MethodPost, "/api/llm/profiles", bytes.NewReader(payload)))
	if rec.Code != http.StatusOK {
		t.Fatalf("pgSaveProfile status=%d body=%s", rec.Code, rec.Body.String())
	}
	pUpdated, _ := m.pg.ProfileByID(staleID)
	if pUpdated == nil || pUpdated.Name != "OpenRouter · qwen/qwen3-coder" {
		t.Fatalf("pgSaveProfile did not sync auto name on model change: %+v", pUpdated)
	}
}

func TestNonRetryableLLMQuotaOrAuthClassification(t *testing.T) {
	t.Parallel()
	terminal := []error{
		errors.New("openai: status 402: This request requires more credits"),
		errors.New("openai: status 401: invalid api key"),
		errors.New("anthropic: status 403: forbidden"),
		errors.New("401 Unauthorized"),
		fmt.Errorf("%w: all members open", llmpool.ErrExhausted),
		&taskLLMError{taskID: "7", chainExhausted: true, cause: errors.New("status 402")},
	}
	for _, err := range terminal {
		if !isNonRetryableLLMQuotaOrAuthError(err) {
			t.Errorf("expected terminal quota/auth classification for %v", err)
		}
		if retryableWorkerModelError(harness.ReasonModelError, err) {
			t.Errorf("terminal quota/auth error must not be retryable: %v", err)
		}
	}

	nonTerminal := []error{
		nil,
		errors.New("HTTP status 429: rate limit exceeded"),
		errors.New("HTTP status 500: internal server error"),
		errors.New("dial tcp: connection reset by peer"),
		&taskLLMError{taskID: "7", chainExhausted: false, cause: errors.New("status 402")},
	}
	for _, err := range nonTerminal {
		if isNonRetryableLLMQuotaOrAuthError(err) {
			t.Errorf("unexpected terminal quota/auth classification for %v", err)
		}
	}
	if !retryableWorkerModelError(harness.ReasonModelError, errors.New("HTTP status 500: internal server error")) {
		t.Fatal("transient 500 must remain retryable on worker")
	}
}

func TestPauseTaskForNonRetryableLLMErrorInMemory(t *testing.T) {
	t.Parallel()
	e := NewEngine(nil)
	task := &Task{ID: "88", Status: "created"}
	ectx := e.execContextFor(context.Background(), task.ID)

	e.pauseTaskForNonRetryableLLMError(context.Background(), task, "planner", errors.New("openai: status 402: insufficient credits"))
	if !e.IsPaused(task.ID) {
		t.Fatal("expected engine to mark task paused")
	}
	if ectx.Err() == nil || !taskExecutionPaused(context.Cause(ectx)) {
		t.Fatalf("expected exec context to be cancelled with paused cause, err=%v cause=%v", ectx.Err(), context.Cause(ectx))
	}

	// Terminal or already-paused tasks must not trigger pause/cancellation.
	doneTask := &Task{ID: "89", Status: "done"}
	e.pauseTaskForNonRetryableLLMError(context.Background(), doneTask, "planner", errors.New("status 401"))
	if e.IsPaused(doneTask.ID) {
		t.Fatal("terminal task must not be marked paused")
	}
}

func TestPlannerAndWorkerAutoPauseOnGlobal402And401WithoutRetries(t *testing.T) {
	dbtest.DSN(t)
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer m.Close()

	// Disable modelErrorRetryBackoff wait in case a bug attempted to retry.
	origRetries := modelErrorRetries

	for _, tc := range []struct {
		name string
		err  error
	}{
		{"global_402_credits", errors.New("openai: status 402: This request requires more credits")},
		{"global_401_auth", errors.New("openai: status 401: invalid api key")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = origRetries
			prov := &scriptedLLMProvider{err: tc.err}
			task, err := m.CreateTaskWithOptions("auto pause "+tc.name, "verify no retry loop", db.TaskCreateOptions{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{DeleteFiles: true}) })
			if _, gerr := task.Store.AddNode(db.KindGoal, map[string]any{"text": "test auto pause"}, 0, "open", "system", nil); gerr != nil {
				t.Fatal(gerr)
			}

			e := NewEngine(m)
			e.debounce = 5 * time.Millisecond
			dir := t.TempDir()
			tx := task.Store
			_ = tx

			// 1. Planner loop hits selection.profileID == 0 raw error -> 1 call, 0 retries, task auto-paused + 1 system activity.
			pl := agent.NewPlanner(prov, "global-model", dir, nil, 64000, 1)
			wk := agent.NewWorker(prov, "global-model", dir, nil, 64000, 1)
			e.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) {
				return pl, wk
			})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e.Run(ctx, task)

			deadline := time.Now().Add(4 * time.Second)
			for time.Now().Before(deadline) {
				if e.IsPaused(task.ID) && task.lifecycleSnapshot().Paused {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			e.StopTask(task.ID)

			if prov.calls != 1 {
				t.Fatalf("expected planner to stop after 1 failed LLM call without retries, got calls=%d", prov.calls)
			}
			if !task.lifecycleSnapshot().Paused {
				t.Fatalf("expected task to be persisted paused after %s", tc.name)
			}
			if task.lifecycleSnapshot().Status != "created" {
				t.Fatalf("expected created status invariant preserved on pause, got %q", task.lifecycleSnapshot().Status)
			}
			acts, _, aerr := task.Store.ActivityList(nil, 0, 50)
			if aerr != nil {
				t.Fatal(aerr)
			}
			autoPauseCount := 0
			for _, a := range acts {
				if a.Worker == "system" && a.Kind == "system" && strings.Contains(a.Summary, "auto-paused") {
					autoPauseCount++
				}
			}
			if autoPauseCount != 1 {
				t.Fatalf("expected exactly 1 system auto-pause activity, got %d (%+v)", autoPauseCount, acts)
			}

			// 2. Worker runIntent hits selection.profileID == 0 raw error -> 1 call, 0 retries, IntentBlockedLLMQuota, task auto-paused.
			task2, err := m.CreateTaskWithOptions("worker auto pause "+tc.name, "verify worker intent block and pause", db.TaskCreateOptions{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = m.DeleteTask(task2.ID, DeleteTaskOptions{DeleteFiles: true}) })
			task2.Guard = guard.New()
			intentID, err := task2.Store.AddIntent(map[string]any{"action": "probe"}, 5, nil, "planner")
			if err != nil {
				t.Fatal(err)
			}
			ok, cerr := task2.Store.ClaimIntent(intentID, "work#1")
			if cerr != nil || !ok {
				t.Fatalf("failed to claim test intent: ok=%v err=%v", ok, cerr)
			}
			claimed, gerr := task2.Store.GetNode(intentID)
			if gerr != nil || claimed == nil {
				t.Fatalf("failed to load claimed test intent: %v", gerr)
			}
			wProv := &scriptedLLMProvider{err: tc.err}
			wEngine := NewEngine(m)
			wk2 := agent.NewWorker(wProv, "global-model", dir, nil, 64000, 1)
			wEngine.runIntent(context.Background(), task2, "work#1", wk2, claimed, "", "")

			if wProv.calls != 1 {
				t.Fatalf("expected worker to stop after 1 failed LLM call without retries, got calls=%d", wProv.calls)
			}
			node, nerr := task2.Store.GetNode(intentID)
			if nerr != nil || node == nil || node.State != "blocked" || node.BlockedReason != db.IntentBlockedLLMQuota {
				t.Fatalf("expected blocked intent with %s, got %+v err=%v", db.IntentBlockedLLMQuota, node, nerr)
			}
			if !wEngine.IsPaused(task2.ID) || !task2.lifecycleSnapshot().Paused {
				t.Fatalf("expected task2 to be auto-paused after worker %s", tc.name)
			}
			acts2, _, _ := task2.Store.ActivityList(nil, 0, 50)
			autoPause2 := 0
			for _, a := range acts2 {
				if a.Worker == "system" && a.Kind == "system" && strings.Contains(a.Summary, "auto-paused") {
					autoPause2++
				}
			}
			if autoPause2 != 1 {
				t.Fatalf("expected exactly 1 system auto-pause activity on worker task, got %d", autoPause2)
			}
		})
	}
}
