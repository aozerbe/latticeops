package server

import (
	"github.com/aozerbe/latticeops/locale"
	"log"
	"sort"
	"strconv"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/llmpool"
)

// Server wiring for LLM pool failover; see the LLM pool design:
//   - Only the globally active path (no agent binding or task pin) uses automatic failover.
//   - Bound/pinned paths use that profile exclusively by default; llm_pool_bind_fallback enables fallback.
//   - Chain order: active profile, then remaining profiles by descending priority, excluding pool_exclude.
//   - Circuit-breaker state is process-wide (s.llmHealth) and survives pool reconstruction.

// newLLMHealthRegistry builds the process-wide circuit-breaker registry, mirroring
// state into PG so a cooling-off window survives a restart. Writes are async and
// best-effort — the in-memory copy is authoritative.
func newLLMHealthRegistry(pg *db.DB, start func(func()) bool) *llmpool.Registry {
	if pg == nil {
		return llmpool.NewRegistry(nil, nil)
	}
	persist := func(id int64, st llmpool.State) {
		h := db.LLMHealth{ProfileID: id, Fails: st.Fails, Trips: st.Trips, LastError: st.LastError}
		if !st.OpenUntil.IsZero() {
			t := st.OpenUntil
			h.OpenUntil = &t
		}
		start(func() {
			if err := pg.SaveLLMHealth(h); err != nil {
				log.Printf(locale.Text(locale.ServerDefault(), "[llmpool] Could not persist circuit-breaker state: %v"), err)
			}
		})
	}
	forget := func(id int64) {
		start(func() { _ = pg.ClearLLMHealth(id) })
	}
	reg := llmpool.NewRegistry(persist, forget)
	// Restore only windows that haven't expired (LoadLLMHealth filters), so a
	// profile that finished cooling while we were down comes back healthy.
	if rows, err := pg.LoadLLMHealth(); err == nil {
		for _, h := range rows {
			st := llmpool.State{Fails: h.Fails, Trips: h.Trips, LastError: h.LastError, LastAt: h.LastAt}
			if h.OpenUntil != nil {
				st.OpenUntil = *h.OpenUntil
			}
			reg.Restore(h.ProfileID, st)
			log.Printf(locale.Text(locale.ServerDefault(), "[llmpool] Restored circuit-breaker state: profile #%d cools down until %s"), h.ProfileID, st.OpenUntil.Format(time.RFC3339))
		}
	}
	return reg
}

// poolMember builds one chain member from a profile, reusing the per-profile
// provider cache so every agent pointing at the same profile shares one provider
// (hence one rate limiter). Returns nil when the profile can't be built.
func (s *Server) poolMember(p *db.LLMProfile, rank int) *llmpool.Member {
	prov, cfg, ok := s.providerForProfile(p.ID)
	if !ok {
		return nil
	}
	return &llmpool.Member{
		ID: p.ID, Name: p.Name, Model: p.Model, Format: p.Format,
		EndpointKey: normalizeEndpointKey(p.BaseURL),
		Priority:    p.Priority, Active: p.IsDefault, Rank: rank,
		WindowTokens: cfg.CompactionWindow(),
		NonStreaming: !cfg.Stream,
		MaxTokens:    cfg.MaxTokens,
		Prov:         prov,
	}
}

// failoverTier ranks a fallback profile relative to the chain head. Lower tiers
// are tried first:
//
//	0 — same model on a DIFFERENT endpoint: the ideal failover. A rate limit or
//	    quota exhaustion that hit the head is almost always per-account, so the
//	    same model on the second account keeps full capability with a healthy
//	    backend.
//	1 — same model on the SAME endpoint: a duplicate configuration; harmless to
//	    try but usually hits the same account-level limit.
//	2 — different model on a DIFFERENT endpoint: degraded capability, but at
//	    least on an account that didn't just fail.
//	3 — different model on the SAME endpoint: last resort — both the capability
//	    changes AND the backend is the one that just failed.
func failoverTier(head *db.LLMProfile, p *db.LLMProfile) int {
	sameModel := p.Model == head.Model
	sameEndpoint := normalizeEndpointKey(p.BaseURL) == normalizeEndpointKey(head.BaseURL)
	switch {
	case sameModel && !sameEndpoint:
		return 0
	case sameModel:
		return 1
	case !sameEndpoint:
		return 2
	default:
		return 3
	}
}

// fallbackLess orders two fallback profiles for the failover chain: tier first,
// then the globally active profile, then priority DESC, then id ASC. The tier
// dominates the historical default/priority ordering because model affinity and
// account diversity matter more than configured priority once several model
// tiers share one pool.
func fallbackLess(tierI, tierJ int, pi, pj *db.LLMProfile) bool {
	if tierI != tierJ {
		return tierI < tierJ
	}
	if pi.IsDefault != pj.IsDefault {
		return pi.IsDefault
	}
	if pi.Priority != pj.Priority {
		return pi.Priority > pj.Priority
	}
	return pi.ID < pj.ID
}

// fallbackGroupKey identifies members that are genuinely interchangeable for
// ordering purposes; equal keys share one Rank so the pool's round-robin load
// spreading still rotates them.
func fallbackGroupKey(tier int, p *db.LLMProfile) string {
	return i64s(int64(tier)) + "/" + strconv.FormatBool(p.IsDefault) + "/" + i64s(int64(p.Priority))
}

// rankedFallback pairs a fallback profile with its computed chain rank.
type rankedFallback struct {
	p    *db.LLMProfile
	rank int
}

// rankFallbacks sorts the non-head pool profiles into failover order and assigns
// ranks: strictly descending across preference groups, shared within groups of
// genuinely interchangeable profiles (same tier + same default flag + same
// priority) so the pool's round-robin load spreading still rotates them. Pure
// function — the DB-touching chain assembly is poolChain.
func rankFallbacks(head *db.LLMProfile, profs []*db.LLMProfile) []rankedFallback {
	type fallback struct {
		p    *db.LLMProfile
		tier int
	}
	fbs := make([]fallback, 0, len(profs))
	for _, p := range profs {
		if p.ID == head.ID {
			continue
		}
		fbs = append(fbs, fallback{p: p, tier: failoverTier(head, p)})
	}
	sort.SliceStable(fbs, func(i, j int) bool {
		return fallbackLess(fbs[i].tier, fbs[j].tier, fbs[i].p, fbs[j].p)
	})
	out := make([]rankedFallback, 0, len(fbs))
	rank := llmpool.RankActive - 1
	for i, fb := range fbs {
		if i > 0 && fallbackGroupKey(fb.tier, fb.p) != fallbackGroupKey(fbs[i-1].tier, fbs[i-1].p) {
			rank--
		}
		out = append(out, rankedFallback{p: fb.p, rank: rank})
	}
	return out
}

// poolChain reads the failover chain from the DB. headID/headProv/headCfg describe
// the member that must lead the chain — the globally active profile on the normal
// path, or an explicitly bound one when bound-profile fallback is on. The head is
// passed in (rather than resolved through the cache) so applyLLM's already-built
// provider is reused instead of duplicated.
//
// Fallback ordering is model-aware: with several model tiers sharing the pool
// (e.g. a fast tier for orchestration plus a heavy tier for verification), a
// rate-limited head must first fail over to the SAME model on the alternate
// account — not to a different model on the account that is already failing.
// Within one tier the active profile outranks the rest, then priority DESC.
//
// Returns nil when failover is off or the chain has fewer than two usable members
// — callers then use the bare provider, which is byte-for-byte the old behavior.
func (s *Server) poolChain(headID int64, headProv llm.Provider, headCfg agent.Config) *llmpool.Pool {
	if s.m == nil || s.m.pg == nil || !s.m.LLMPoolEnabled() {
		return nil
	}
	profs, err := s.m.pg.PoolProfiles()
	if err != nil {
		log.Printf(locale.Text(locale.ServerDefault(), "[llmpool] Could not load failover chain: %v"), err)
		return nil
	}
	var head *db.LLMProfile
	for _, p := range profs {
		if p.ID == headID {
			head = p
			break
		}
	}
	if head == nil { // head excluded from the chain (bound + pool_exclude) — still leads
		if p, err := s.m.pg.ProfileByID(headID); err == nil && p != nil {
			head = p
		} else {
			return nil
		}
	}
	members := []*llmpool.Member{{
		ID: head.ID, Name: head.Name, Model: head.Model, Format: head.Format,
		EndpointKey: normalizeEndpointKey(head.BaseURL),
		Priority:    head.Priority, Active: head.IsDefault, Rank: llmpool.RankActive,
		WindowTokens: headCfg.CompactionWindow(),
		NonStreaming: !headCfg.Stream,
		MaxTokens:    headCfg.MaxTokens,
		Prov:         headProv,
	}}
	for _, fb := range rankFallbacks(head, profs) {
		if m := s.poolMember(fb.p, fb.rank); m != nil {
			members = append(members, m)
		}
	}
	if len(members) < 2 {
		return nil // nothing to fail over to
	}
	return llmpool.New(members, s.llmHealth)
}

// poolForActive wraps the globally-active provider in the failover chain. Returns
// prov unchanged when failover is off or there's nothing to fall back to.
func (s *Server) poolForActive(activeID int64, prov llm.Provider, cfg agent.Config) llm.Provider {
	pool := s.poolChain(activeID, prov, cfg)
	if pool == nil {
		return prov
	}
	names := make([]string, 0, len(pool.Members()))
	for _, m := range pool.Members() {
		names = append(names, m.Name+"/"+m.Model)
	}
	log.Printf(locale.Text(locale.ServerDefault(), "[llmpool] LLM failover enabled, chain (%d): %v"), len(names), names)
	return pool
}

// poolForBinding wraps a BOUND profile's provider so it falls back to the chain.
// Only active when both the failover master switch and the bound-fallback switch
// are on; otherwise a bound profile stays exclusive (fails hard), which is the
// default and the documented precedence.
func (s *Server) poolForBinding(id int64, prov llm.Provider, cfg agent.Config) llm.Provider {
	if s.m == nil || !s.m.LLMPoolEnabled() || !s.m.LLMPoolBindFallback() {
		return prov
	}
	if pool := s.poolChain(id, prov, cfg); pool != nil {
		return pool
	}
	return prov
}

// poolForTaskChain wraps a task's active chain profile in an llmpool.Pool when
// global pool failover is enabled:
//   - Single-profile task pin (len == 1): follows poolForBinding (falls back to
//     the global pool when llm_pool_bind_fallback is on).
//   - Multi-profile task chain (len > 1): builds a pool restricted to the task's
//     explicit profile IDs (active head first, remaining profiles in chain order),
//     so transient 429/5xx failures fail over across the task's own accounts while
//     respecting its explicit profile list.
func (s *Server) poolForTaskChain(activeID int64, chainIDs []int64, headProv llm.Provider, headCfg agent.Config) llm.Provider {
	if len(chainIDs) <= 1 {
		return s.poolForBinding(activeID, headProv, headCfg)
	}
	if s.m == nil || s.m.pg == nil || !s.m.LLMPoolEnabled() {
		return headProv
	}
	headProf, err := s.m.pg.ProfileByID(activeID)
	if err != nil || headProf == nil {
		return headProv
	}
	members := []*llmpool.Member{{
		ID: headProf.ID, Name: headProf.Name, Model: headProf.Model, Format: headProf.Format,
		EndpointKey: normalizeEndpointKey(headProf.BaseURL),
		Priority:    headProf.Priority, Active: headProf.IsDefault, Rank: llmpool.RankActive,
		WindowTokens: headCfg.CompactionWindow(),
		NonStreaming: !headCfg.Stream,
		MaxTokens:    headCfg.MaxTokens,
		Prov:         headProv,
	}}
	seen := map[int64]bool{activeID: true}
	rank := llmpool.RankActive - 1
	for _, pid := range chainIDs {
		if seen[pid] {
			continue
		}
		seen[pid] = true
		p, err := s.m.pg.ProfileByID(pid)
		if err != nil || p == nil {
			continue
		}
		if m := s.poolMember(p, rank); m != nil {
			members = append(members, m)
			rank--
		}
	}
	if len(members) < 2 {
		return headProv
	}
	return llmpool.New(members, s.llmHealth)
}

// LLMPoolMemberStatus is one chain entry as shown in the UI.
type LLMPoolMemberStatus struct {
	ProfileID string `json:"profile_id"`
	Name      string `json:"name"`
	Model     string `json:"model"`
	Format    string `json:"format"`
	BaseURL   string `json:"base_url,omitempty"`
	Priority  int    `json:"priority"`
	Active    bool   `json:"active"`   // is the globally-activated profile
	Excluded  bool   `json:"excluded"` // pool_exclude — not a failover target
	// Health: state is "ok" | "degraded" (failing but not tripped) | "tripped".
	State        string `json:"state"`
	Fails        int    `json:"fails"`
	Trips        int    `json:"trips"`
	CooldownSecs int    `json:"cooldown_secs"` // remaining cooling-off seconds; 0 = none
	LastError    string `json:"last_error,omitempty"`
	LastAt       string `json:"last_at,omitempty"`
}

// llmPoolStatus reports the whole picture for the LLM page: whether failover is
// on, the resolved chain order, and each profile's breaker state. Excluded
// profiles are listed too (flagged), so the user can see why one isn't in line.
func (s *Server) llmPoolStatus() map[string]any {
	out := map[string]any{
		"enabled":       false,
		"bind_fallback": false,
		"chain":         []LLMPoolMemberStatus{},
	}
	if s.m == nil || s.m.pg == nil {
		return out
	}
	out["enabled"] = s.m.LLMPoolEnabled()
	out["bind_fallback"] = s.m.LLMPoolBindFallback()

	all, err := s.m.pg.ListProfiles()
	if err != nil {
		return out
	}
	health := s.llmHealth.Snapshot()
	now := time.Now()
	// Chain order: active first, then priority DESC / id ASC — the same ordering
	// PoolProfiles applies, recomputed here so excluded ones can be shown in place.
	chain := make([]LLMPoolMemberStatus, 0, len(all))
	for _, p := range all {
		st := health[p.ID]
		m := LLMPoolMemberStatus{
			ProfileID: i64s(p.ID), Name: p.Name, Model: p.Model, Format: p.Format,
			BaseURL: p.BaseURL,
			Priority: p.Priority, Active: p.IsDefault, Excluded: p.PoolExclude,
			State: "ok", Fails: st.Fails, Trips: st.Trips,
			LastError: st.LastError,
		}
		if st.Open() {
			m.State = "tripped"
			m.CooldownSecs = int(st.OpenUntil.Sub(now).Seconds()) + 1
		} else if epSt := s.llmHealth.EndpointState(normalizeEndpointKey(p.BaseURL)); epSt.Open() {
			m.State = "tripped"
			m.CooldownSecs = int(epSt.OpenUntil.Sub(now).Seconds()) + 1
			if m.LastError == "" {
				m.LastError = epSt.LastError
			}
			if st.LastAt.IsZero() && !epSt.LastAt.IsZero() {
				m.LastAt = epSt.LastAt.Format(time.RFC3339)
			}
		} else if st.Fails > 0 {
			m.State = "degraded"
		}
		if !st.LastAt.IsZero() {
			m.LastAt = st.LastAt.Format(time.RFC3339)
		}
		chain = append(chain, m)
	}
	sortPoolStatus(chain)
	out["chain"] = chain
	return out
}

// sortPoolStatus orders the status rows exactly like the live global chain:
// the active profile first, then fallbacks in model-aware tier order relative
// to that head (same model / different endpoint first), then priority DESC.
// The incoming slice is id-ordered, so a stable insertion sort keeps equal keys
// in id order.
func sortPoolStatus(in []LLMPoolMemberStatus) {
	var head *LLMPoolMemberStatus
	for i := range in {
		if in[i].Active {
			h := in[i] // copy: insertion sort swaps slots, so a slice pointer would go stale
			head = &h
			break
		}
	}
	for i := 1; i < len(in); i++ {
		for j := i; j > 0 && poolLess(head, in[j], in[j-1]); j-- {
			in[j], in[j-1] = in[j-1], in[j]
		}
	}
}

func poolLess(head *LLMPoolMemberStatus, a, b LLMPoolMemberStatus) bool {
	if a.Active != b.Active {
		return a.Active
	}
	if head != nil {
		ta, tb := statusTier(*head, a), statusTier(*head, b)
		if ta != tb {
			return ta < tb
		}
	}
	return a.Priority > b.Priority
}

// statusTier mirrors failoverTier for the status strip, whose rows carry only
// the display fields rather than the DB profile.
func statusTier(head, m LLMPoolMemberStatus) int {
	sameModel := m.Model == head.Model
	sameEndpoint := normalizeEndpointKey(m.BaseURL) == normalizeEndpointKey(head.BaseURL)
	switch {
	case sameModel && !sameEndpoint:
		return 0
	case sameModel:
		return 1
	case !sameEndpoint:
		return 2
	default:
		return 3
	}
}
