package llmpool

import (
	"context"
	"errors"
	"github.com/aozerbe/latticeops/locale"
	"iter"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Autumn-27/norma/llm"
)

// Member is one LLM profile in the chain, already built into a provider (wrapped
// with the recorder by the caller, so a failed attempt is still recorded under
// its own profile name).
type Member struct {
	ID          int64  // llm_profiles.id
	Name        string // profile name, for logs / UI
	Model       string
	Format      string // "anthropic" | "openai"
	EndpointKey string // normalized base URL for account-wide cooldowns
	Priority    int    // the profile's configured priority (display only)
	Active      bool   // is_default (display only)
	// Rank is the ordering key the caller assigned: higher goes first, and members
	// sharing a Rank take turns leading (load-spreading across duplicate keys).
	// The caller encodes "active profile heads the chain" as a Rank above every
	// user-settable priority, so this type needs no policy of its own.
	Rank int
	// WindowTokens is the profile's context window in tokens. A member whose
	// window can't hold the request is skipped rather than made to fail on it.
	WindowTokens int
	// NonStreaming selects Provider.Complete even when the caller invoked Stream.
	NonStreaming bool
	// MaxTokens overrides/caps the per-reply output token limit for this profile.
	MaxTokens int
	Prov      llm.Provider
}

// RankActive is the Rank the caller gives the chain head (the active profile, or
// an explicitly bound one) so it always outranks any configured priority.
const RankActive = int(^uint(0)>>1) - 1

// ErrExhausted is returned when every member of the chain failed.
var ErrExhausted = locale.NewError("LLM failover: all profiles are unavailable")

// Pool is an llm.Provider that fails over across an ordered chain of members.
// It is safe for concurrent use: members are immutable after construction and
// all mutable state lives in the shared Registry.
type Pool struct {
	members []*Member // in chain order (active first, then priority DESC)
	health  *Registry
	rr      atomic.Uint64 // rotates the starting point within an equal-priority group
}

// New builds a Pool over members (already in chain order). Returns nil when the
// chain is empty. A single-member chain is still a valid Pool — it just behaves
// exactly like the bare provider.
func New(members []*Member, health *Registry) *Pool {
	if len(members) == 0 {
		return nil
	}
	if health == nil {
		health = NewRegistry(nil, nil)
	}
	return &Pool{members: members, health: health}
}

// Members returns the chain in order (read-only).
func (p *Pool) Members() []*Member { return p.members }

// Head returns the first member of the chain.
func (p *Pool) Head() *Member { return p.members[0] }

// Stream implements llm.Provider with failover.
//
// The one hard rule: a member may only be abandoned BEFORE it has yielded any
// event. Once text or a tool_use has reached the caller, re-sending the same
// request to another model would duplicate output and corrupt the conversation
// history — so a mid-stream failure is surfaced as-is and left to the agent
// harness's resume logic. Fortunately the failures this exists for (402 no
// credit, 401 bad key, 429, 5xx) all surface during request establishment,
// before the body is read, so they always land in the safe window.
func (p *Pool) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	order := p.order(req)
	return func(yield func(llm.StreamEvent, error) bool) {
		var lastErr error
		skippedCompat := map[string]bool{}
		for i, m := range order {
			if i > 0 && (p.health.IsOpen(m.ID) || p.health.IsEndpointOpen(m.EndpointKey) || skippedCompat[compatKey(m)]) {
				continue
			}
			attemptStart := time.Now()
			memberReq := applyMemberRequestOptions(req, m, i > 0)
			emitted := false
			var failed error
			compatFailed := false
			if m.NonStreaming {
				msg, sr, usage, err := m.Prov.Complete(ctx, memberReq)
				if err != nil {
					if shouldFailover(ctx, err) {
						failed = err
					} else if isCompatibility400(err) && p.hasCompatBackup(m, order[i+1:], skippedCompat) {
						failed = err
						compatFailed = true
					} else {
						yield(llm.StreamEvent{}, err)
						return
					}
				} else {
					p.health.PassAt(m.ID, attemptStart)
					p.health.PassEndpointAt(m.EndpointKey, attemptStart)
					for _, ev := range completeToStreamEvents(msg, sr, usage) {
						if !yield(ev, nil) {
							return
						}
					}
					return
				}
			} else {
				for ev, err := range m.Prov.Stream(ctx, memberReq) {
					if err != nil {
						if !emitted && shouldFailover(ctx, err) {
							failed = err
							break // safe window: nothing reached the caller yet
						}
						if !emitted && isCompatibility400(err) && p.hasCompatBackup(m, order[i+1:], skippedCompat) {
							failed = err
							compatFailed = true
							break
						}
						if emitted && shouldFailover(ctx, err) {
							p.tripMember(ctx, m, err)
						}
						emitted = true
						if !yield(ev, err) {
							return // caller stopped consuming (cancel / early exit)
						}
						return // terminal error already handed to the caller
					}
					emitted = true
					if !yield(ev, err) {
						return // caller stopped consuming (cancel / early exit)
					}
				}
			}
			if failed == nil {
				p.health.PassAt(m.ID, attemptStart) // completed cleanly
				p.health.PassEndpointAt(m.EndpointKey, attemptStart)
				return
			}
			lastErr = failed
			if compatFailed {
				skippedCompat[compatKey(m)] = true
			} else {
				p.tripMember(ctx, m, failed)
			}
			if next := p.nextEligibleFor(order[i+1:], skippedCompat); next != nil {
				log.Printf(locale.Text(locale.FromContext(ctx), "[llmpool] LLM failover: %q(%s) -> %q(%s), reason: %s"),
					m.Name, m.Model, next.Name, next.Model, trimErr(failed))
			}
		}
		if lastErr == nil {
			lastErr = ErrExhausted
		}
		log.Printf(locale.Text(locale.FromContext(ctx), "[llmpool] Failover chain exhausted (all %d profiles failed), last error: %s"), len(order), trimErr(lastErr))
		yield(llm.StreamEvent{}, locale.Errorf("%w: %v", ErrExhausted, lastErr))
	}
}

// Complete implements llm.Provider with failover for non-streaming calls. A
// non-streaming request is atomic — it never delivers partial output — so every
// failover-eligible failure lands in the safe window and the next member can be
// tried without risk of duplicated output. Mirrors Stream's health-tripping and
// chain-exhaustion behavior.
func (p *Pool) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	order := p.order(req)
	var lastErr error
	skippedCompat := map[string]bool{}
	for i, m := range order {
		if i > 0 && (p.health.IsOpen(m.ID) || p.health.IsEndpointOpen(m.EndpointKey) || skippedCompat[compatKey(m)]) {
			continue
		}
		attemptStart := time.Now()
		memberReq := applyMemberRequestOptions(req, m, i > 0)
		msg, sr, usage, err := m.Prov.Complete(ctx, memberReq)
		if err == nil {
			p.health.PassAt(m.ID, attemptStart)
			p.health.PassEndpointAt(m.EndpointKey, attemptStart)
			return msg, sr, usage, nil
		}
		compatFailed := false
		if !shouldFailover(ctx, err) {
			if isCompatibility400(err) && p.hasCompatBackup(m, order[i+1:], skippedCompat) {
				compatFailed = true
			} else {
				// Non-failover error (e.g. ctx cancel, deterministic 4xx): surface as-is
				// without tripping health, matching Stream's non-failover path.
				p.health.PassAt(m.ID, attemptStart)
				return llm.Message{}, "", llm.Usage{}, err
			}
		}
		lastErr = err
		if compatFailed {
			skippedCompat[compatKey(m)] = true
		} else {
			p.tripMember(ctx, m, err)
		}
		if next := p.nextEligibleFor(order[i+1:], skippedCompat); next != nil {
			log.Printf(locale.Text(locale.FromContext(ctx), "[llmpool] LLM failover: %q(%s) -> %q(%s), reason: %s"),
				m.Name, m.Model, next.Name, next.Model, trimErr(err))
		}
	}
	if lastErr == nil {
		lastErr = ErrExhausted
	}
	log.Printf(locale.Text(locale.FromContext(ctx), "[llmpool] Failover chain exhausted (all %d profiles failed), last error: %s"), len(order), trimErr(lastErr))
	return llm.Message{}, "", llm.Usage{}, locale.Errorf("%w: %v", ErrExhausted, lastErr)
}

func compatKey(m *Member) string {
	return m.Format + "\x00" + m.Model
}

func applyMemberRequestOptions(req llm.CompletionRequest, m *Member, isFailover bool) llm.CompletionRequest {
	if m.MaxTokens > 0 && (isFailover || req.MaxTokens == 0 || req.MaxTokens > m.MaxTokens) {
		req.MaxTokens = m.MaxTokens
	}
	return req
}

func completeToStreamEvents(msg llm.Message, stopReason string, usage llm.Usage) []llm.StreamEvent {
	evs := []llm.StreamEvent{{Type: llm.SEMessageStart}}
	for _, b := range msg.Content {
		switch b.Type {
		case llm.BlockThinking:
			if b.Thinking != "" {
				evs = append(evs, llm.StreamEvent{Type: llm.SEThinkingDelta, Text: b.Thinking})
			}
			if b.Signature != "" {
				evs = append(evs, llm.StreamEvent{Type: llm.SEThinkingSignature, Text: b.Signature})
			}
		case llm.BlockText:
			if b.Text != "" {
				evs = append(evs, llm.StreamEvent{Type: llm.SETextDelta, Text: b.Text})
			}
		case llm.BlockToolUse:
			evs = append(evs, llm.StreamEvent{Type: llm.SEToolUseStart, ToolID: b.ID, ToolName: b.Name})
			raw := strings.TrimSpace(string(b.Input))
			if raw == "" {
				raw = "{}"
			}
			evs = append(evs, llm.StreamEvent{Type: llm.SEToolInputJSON, ToolID: b.ID, Text: raw})
		}
	}
	evs = append(evs, llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: stopReason, Usage: usage})
	evs = append(evs, llm.StreamEvent{Type: llm.SEMessageStop})
	return evs
}

func (p *Pool) nextEligibleFor(candidates []*Member, skippedCompat map[string]bool) *Member {
	for _, c := range candidates {
		if !p.health.IsOpen(c.ID) && !p.health.IsEndpointOpen(c.EndpointKey) && !skippedCompat[compatKey(c)] {
			return c
		}
	}
	return nil
}

func (p *Pool) hasCompatBackup(m *Member, candidates []*Member, skippedCompat map[string]bool) bool {
	for _, c := range candidates {
		if p.health.IsOpen(c.ID) || p.health.IsEndpointOpen(c.EndpointKey) || skippedCompat[compatKey(c)] {
			continue
		}
		if c.Format != m.Format || c.Model != m.Model {
			return true
		}
	}
	return false
}

func (p *Pool) tripMember(ctx context.Context, m *Member, err error) {
	hard := isHardFailure(err)
	cd := rateLimitCooldown(err)
	msg := trimErr(err)
	if p.health.TripWithCooldown(m.ID, msg, hard, cd) {
		log.Printf(locale.Text(locale.FromContext(ctx), "[llmpool] Profile %q(%s) circuit opened: %s"), m.Name, m.Model, msg)
	}
	if cd > 0 && m.EndpointKey != "" {
		p.health.TripEndpoint(m.EndpointKey, msg, cd)
	}
}

func (p *Pool) nextEligible(candidates []*Member) *Member {
	for _, c := range candidates {
		if !p.health.IsOpen(c.ID) && !p.health.IsEndpointOpen(c.EndpointKey) {
			return c
		}
	}
	return nil
}

func (p *Pool) effectiveOpenUntil(m *Member) time.Time {
	u := p.health.Get(m.ID).OpenUntil
	if eu := p.health.EndpointState(m.EndpointKey).OpenUntil; eu.After(u) {
		u = eu
	}
	return u
}

// order picks the members to try, in order: skip those in a cooling-off window
// and those whose context window can't hold this request, then rotate within each
// equal-priority group so same-priority profiles share the load. Never returns an
// empty slice — if everything is filtered out, the fitting member with the
// earliest-expiring cooldown is probed instead of stalling the engine.
func (p *Pool) order(req llm.CompletionRequest) []*Member {
	est := estimateTokens(req)
	var open []*Member
	for _, m := range p.members {
		if p.health.IsOpen(m.ID) || p.health.IsEndpointOpen(m.EndpointKey) {
			continue
		}
		if m.WindowTokens > 0 && est > m.WindowTokens {
			continue // would 400 on length — not a useful failover target
		}
		open = append(open, m)
	}
	if len(open) == 0 {
		var best *Member
		var bestUntil time.Time
		for _, m := range p.members {
			if m.WindowTokens > 0 && est > m.WindowTokens {
				continue
			}
			u := p.effectiveOpenUntil(m)
			if best == nil || u.Before(bestUntil) {
				best = m
				bestUntil = u
			}
		}
		if best == nil {
			return p.members[:1] // last resort: probe the head rather than stall
		}
		return []*Member{best}
	}
	return rotateGroups(open, p.rr.Add(1)-1)
}

// rotateGroups rotates each run of equal-ranked members by n, so profiles sharing
// a priority take turns going first (free load-spreading across duplicate keys).
// The chain head has its own Rank and always stays at the front.
func rotateGroups(in []*Member, n uint64) []*Member {
	out := make([]*Member, 0, len(in))
	for i := 0; i < len(in); {
		j := i + 1
		for j < len(in) && in[j].Rank == in[i].Rank {
			j++
		}
		g := in[i:j]
		if len(g) > 1 {
			off := int(n % uint64(len(g)))
			for k := range g {
				out = append(out, g[(k+off)%len(g)])
			}
		} else {
			out = append(out, g...)
		}
		i = j
	}
	return out
}

// statusRe pulls the HTTP status out of provider error text across formats:
// "<prefix>: status <code>: ...", "HTTP <code>: ...", "status=<code>", etc.
var statusRe = regexp.MustCompile(`(?i)(?:status(?:\s+code)?|http(?:\s+status)?)\s*[=:]?\s*(\d{3})\b`)

// statusOf returns the HTTP status carried by err, or 0 if it isn't one.
func statusOf(err error) int {
	if err == nil {
		return 0
	}
	m := statusRe.FindStringSubmatch(err.Error())
	if m == nil {
		return 0
	}
	code, _ := strconv.Atoi(m[1])
	if code < 100 || code > 599 {
		return 0
	}
	return code
}

// isCompatibility400 reports whether err is a provider-specific HTTP 400
// parameter/dialect rejection (as opposed to an auth, context-length, or
// malformed-payload error), making failover viable when a backup uses a
// different format or model.
func isCompatibility400(err error) bool {
	if statusOf(err) != 400 {
		return false
	}
	s := strings.ToLower(err.Error())
	for _, overflow := range []string{"too long", "context length", "context_length", "maximum context"} {
		if strings.Contains(s, overflow) {
			return false
		}
	}
	for _, marker := range []string{
		"unsupported_parameter", "unsupported parameter",
		"unknown field", "unknown parameter",
		"unrecognized", "extra inputs are not permitted", "extra_forbidden",
		"additional properties", "invalid_parameter",
		"unsupported_input", "unsupported_runtime", "configuration_error",
	} {
		if strings.Contains(s, marker) {
			return true
		}
	}
	hasReject := false
	for _, r := range []string{"unsupported", "unknown", "invalid", "not allowed", "not supported", "unexpected"} {
		if strings.Contains(s, r) {
			hasReject = true
			break
		}
	}
	if !hasReject {
		return false
	}
	for _, param := range []string{
		"thinking", "reasoning_effort", "reasoning_content",
		"max_tokens", "max_completion_tokens", "max_output_tokens",
		"stream_options", "include_usage", "output_config", "cache_control",
	} {
		if strings.Contains(s, param) {
			return true
		}
	}
	return false
}

// shouldFailover reports whether err justifies trying the next profile.
//
// Never fails over on context cancellation — that's the user stopping a task or a
// task-level timeout, and burning a backup key on it would both waste credit and
// pollute the run's termination diagnosis. Never on 400 either: a malformed or
// over-long request fails identically everywhere.
func shouldFailover(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	switch code := statusOf(err); {
	case code == 0:
		return true // no status → transport-level failure (reset / DNS / timeout)
	case code == 400:
		return false // bad or over-long request: identical everywhere
	case code == 401, code == 402, code == 403, code == 404, code == 408, code == 429:
		return true
	case code >= 500:
		return true
	}
	return false
}

// isHardFailure reports whether the failure is deterministic (the profile will
// keep failing until a human fixes it) rather than transient. Hard failures open
// the breaker on the first occurrence.
func isHardFailure(err error) bool {
	switch statusOf(err) {
	case 401, 402, 403, 404:
		return true
	}
	if err != nil {
		s := strings.ToLower(err.Error())
		if strings.Contains(s, "quota_exhausted") || strings.Contains(s, "insufficient_quota") {
			return true
		}
	}
	return false
}

var (
	rateLimitMarkerRe = regexp.MustCompile(`(?i)rate[\s_-]*limit|too many requests|limit will reset|quota|usage[\s_-]*limit|(?:hourly|daily|weekly|monthly)[\s_-]*limit`)
	resetWindowRe     = regexp.MustCompile(`(?i)(?:reset|try again|retry)\s+(?:in|after)\s+(?:about\s+)?(\d+)\s*(seconds?|secs?|s|minutes?|mins?|m|hours?|hrs?|h)\b`)
	// Absolute reset clock, e.g. "Your limit will reset at 14:11 UTC" — used when
	// the provider omits the relative form. Deliberately requires a reset-ish
	// keyword nearby so an unrelated timestamp in the body doesn't parse.
	resetClockRe             = regexp.MustCompile(`(?i)(?:reset(?:s|ting)?|try again|retry|available|resumes?)[^.\n]{0,32}?\bat\s+(\d{1,2}):(\d{2})\s*(?:utc|gmt)\b`)
	retryAfterRe             = regexp.MustCompile(`(?i)retry-after:\s*(\d{1,6})\b`)
	defaultRateLimitCooldown = time.Minute
)

// clampCooldown keeps a parsed reset window inside [30s, 60min]: shorter windows
// are not worth re-probing, longer ones would bench a recovered account for hours.
func clampCooldown(d time.Duration) time.Duration {
	if d < 30*time.Second {
		return 30 * time.Second
	}
	if d > 60*time.Minute {
		return 60 * time.Minute
	}
	return d
}

// resetClockCooldown converts an "at HH:MM UTC" wall clock into a duration from
// now. Times already past today are read as tomorrow's occurrence.
func resetClockCooldown(hour, min int, now time.Time) time.Duration {
	if hour < 0 || hour > 23 || min < 0 || min > 59 {
		return 0
	}
	u := now.UTC()
	target := time.Date(u.Year(), u.Month(), u.Day(), hour, min, 0, 0, time.UTC)
	if !target.After(u) {
		target = target.Add(24 * time.Hour)
	}
	return target.Sub(u)
}

// rateLimitCooldown extracts the rate-limit cooling-off window from an error.
// Order of precedence: explicit relative window ("reset in 30 minutes"), explicit
// absolute clock ("reset at 14:11 UTC"), an echoed Retry-After header, and finally
// — for any bare HTTP 429 — a short default cooldown. A non-zero return makes the
// breaker open on the FIRST rate-limit failure for that long instead of waiting
// for softTripAfter consecutive failures: with pacing limiters in place, a 429
// that still reaches the pool means the account genuinely exhausted its usage
// window, and the backup account should serve traffic meanwhile. Returns 0 when
// the error is not rate-limit-shaped at all.
func rateLimitCooldown(err error) time.Duration {
	return rateLimitCooldownAt(err, time.Now())
}

func rateLimitCooldownAt(err error, now time.Time) time.Duration {
	if err == nil {
		return 0
	}
	msg := err.Error()
	if statusOf(err) != 429 && !rateLimitMarkerRe.MatchString(msg) {
		return 0
	}
	var rel time.Duration
	if m := resetWindowRe.FindStringSubmatch(msg); len(m) >= 3 {
		if n, convErr := strconv.Atoi(m[1]); convErr == nil && n > 0 {
			switch strings.ToLower(m[2][:1]) {
			case "h":
				rel = time.Duration(n) * time.Hour
			case "m":
				rel = time.Duration(n) * time.Minute
			default:
				rel = time.Duration(n) * time.Second
			}
		}
	}
	var clock time.Duration
	if m := resetClockRe.FindStringSubmatch(msg); len(m) >= 3 {
		hour, hErr := strconv.Atoi(m[1])
		min, mErr := strconv.Atoi(m[2])
		if hErr == nil && mErr == nil {
			if d := resetClockCooldown(hour, min, now); d > 0 {
				clock = d
			}
		}
	}
	if rel > 0 && clock > 0 && rel < 5*time.Minute && clock > rel && clock-rel <= 2*time.Minute {
		return clampCooldown(clock)
	}
	if rel > 0 {
		return clampCooldown(rel)
	}
	if clock > 0 {
		return clampCooldown(clock)
	}
	if m := retryAfterRe.FindStringSubmatch(msg); len(m) >= 2 {
		if n, convErr := strconv.Atoi(m[1]); convErr == nil && n > 0 {
			return clampCooldown(time.Duration(n) * time.Second)
		}
	}
	if statusOf(err) == 429 {
		return defaultRateLimitCooldown
	}
	return 0
}

// trimErr shortens an error for logs/UI — provider bodies can be long.
func trimErr(err error) string {
	s := strings.TrimSpace(strings.ReplaceAll(err.Error(), "\n", " "))
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

// estimateTokens roughly sizes a request so members whose context window clearly
// can't hold it are skipped. Deliberately crude (~3.5 chars/token) and biased to
// over-estimate slightly; it only needs to tell "fits" from "nowhere near".
func estimateTokens(req llm.CompletionRequest) int {
	n := 0
	for _, s := range req.System {
		n += len(s)
	}
	for _, m := range req.Messages {
		n += blocksLen(m.Content)
	}
	for _, t := range req.Tools {
		// InputSchema is a decoded map, so its serialized size isn't available
		// cheaply — charge a flat ~120 chars per top-level property instead.
		n += len(t.Name) + len(t.Description) + len(t.InputSchema)*120
	}
	return n * 2 / 7 // ≈ len/3.5
}

func blocksLen(bs []llm.ContentBlock) int {
	n := 0
	for _, b := range bs {
		n += len(b.Text) + len(b.Thinking) + len(b.Input) + len(b.Name)
		if len(b.Content) > 0 {
			n += blocksLen(b.Content)
		}
	}
	return n
}
