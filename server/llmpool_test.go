package server

import (
	"context"
	"testing"
	"time"

	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/llmpool"
)

// prof builds a bare LLMProfile for failover-ordering tests.
func prof(id int64, name, model, baseURL string, priority int, def bool) *db.LLMProfile {
	return &db.LLMProfile{
		ID: id, Name: name, Model: model, BaseURL: baseURL,
		Priority: priority, IsDefault: def, Format: "openai",
	}
}

// twoAccountProfiles mirrors the production 2-account × 2-tier matrix:
// swe-2-1-high + swe-2-flash-high, each on the :4098 secondary and the :4099
// primary-failover bridge.
func twoAccountProfiles() []*db.LLMProfile {
	return []*db.LLMProfile{
		prof(1, "high-secondary", "swe-2-1-high", "http://127.0.0.1:4098/v1", 30, true),
		prof(2, "high-failover", "swe-2-1-high", "http://127.0.0.1:4099/v1", 20, false),
		prof(3, "flash-secondary", "swe-2-flash-high", "http://127.0.0.1:4098/v1", 15, false),
		prof(4, "flash-failover", "swe-2-flash-high", "http://127.0.0.1:4099/v1", 10, false),
	}
}

func rankedNames(head *db.LLMProfile, profs []*db.LLMProfile) []string {
	out := []string{}
	for _, fb := range rankFallbacks(head, profs) {
		out = append(out, fb.p.Name)
	}
	return out
}

// A rate-limited Flash head on :4098 must fail over to Flash on :4099 first —
// not to the heavy model on the SAME (already failing) account, regardless of
// the heavy profile's higher priority and default flag.
func TestFailoverOrderFlashHeadPrefersSameModelCrossAccount(t *testing.T) {
	profs := twoAccountProfiles()
	got := rankedNames(profs[2], profs) // flash-secondary heads (bound agent)
	want := []string{"flash-failover", "high-failover", "high-secondary"}
	if len(got) != len(want) {
		t.Fatalf("fallbacks = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("fallbacks = %v, want %v", got, want)
		}
	}
}

// The mirror image: a heavy head on :4098 goes to heavy on :4099 first, then
// cross-model prefers the account that didn't just fail.
func TestFailoverOrderHighHeadPrefersSameModelCrossAccount(t *testing.T) {
	profs := twoAccountProfiles()
	got := rankedNames(profs[0], profs) // high-secondary heads (active profile)
	want := []string{"high-failover", "flash-failover", "flash-secondary"}
	if len(got) != len(want) {
		t.Fatalf("fallbacks = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("fallbacks = %v, want %v", got, want)
		}
	}
}

// Same-model affinity must beat the active profile's historical first-fallback
// privilege: the default heavy profile on the head's own (failed) account sorts
// LAST for a Flash head, despite is_default and the highest priority.
func TestFailoverOrderDefaultDoesNotBeatModelAffinity(t *testing.T) {
	profs := twoAccountProfiles()
	ranked := rankFallbacks(profs[2], profs) // flash-secondary head
	if ranked[len(ranked)-1].p.Name != "high-secondary" {
		names := []string{}
		for _, r := range ranked {
			names = append(names, r.p.Name)
		}
		t.Fatalf("default same-account cross-model profile should sort last, got %v", names)
	}
}

// Endpoint spelling variants must not defeat account affinity: localhost and
// 127.0.0.1 are the same loopback endpoint, so a same-model profile differing
// only in spelling is NOT a cross-account failover.
func TestFailoverTierEndpointNormalization(t *testing.T) {
	head := prof(1, "h", "m", "http://localhost:4098/v1", 10, true)
	same := prof(2, "same", "m", "http://127.0.0.1:4098/v1/", 5, false)
	if got := failoverTier(head, same); got != 1 {
		t.Errorf("localhost vs 127.0.0.1 same-model tier = %d, want 1 (same endpoint)", got)
	}
	cross := prof(3, "cross", "m", "http://127.0.0.1:4099/v1", 5, false)
	if got := failoverTier(head, cross); got != 0 {
		t.Errorf("same-model different-port tier = %d, want 0", got)
	}
	other := prof(4, "other", "m2", "http://localhost:4098/v1", 5, false)
	if got := failoverTier(head, other); got != 3 {
		t.Errorf("cross-model same-endpoint tier = %d, want 3", got)
	}
	otherAcct := prof(5, "other-acct", "m2", "http://127.0.0.1:4099/v1", 5, false)
	if got := failoverTier(head, otherAcct); got != 2 {
		t.Errorf("cross-model different-endpoint tier = %d, want 2", got)
	}
}

// Genuinely interchangeable fallbacks (same tier, same priority) share one rank
// so the pool round-robins them, while distinct groups get strictly descending
// ranks with the head's RankActive above everything.
func TestFallbackRanksShareWithinGroup(t *testing.T) {
	head := prof(1, "head", "m", "http://a:1/v1", 30, true)
	profs := []*db.LLMProfile{
		head,
		prof(2, "peer-a", "m", "http://b:1/v1", 10, false),
		prof(3, "peer-b", "m", "http://c:1/v1", 10, false), // same tier+priority as peer-a
		prof(4, "other", "x", "http://d:1/v1", 10, false),
	}
	ranked := rankFallbacks(head, profs)
	if len(ranked) != 3 {
		t.Fatalf("ranked %d fallbacks, want 3", len(ranked))
	}
	if ranked[0].rank != ranked[1].rank {
		t.Errorf("interchangeable peers should share a rank: %d vs %d", ranked[0].rank, ranked[1].rank)
	}
	if ranked[2].rank >= ranked[0].rank {
		t.Errorf("cross-model tier must rank strictly below same-model peers: %d vs %d", ranked[2].rank, ranked[0].rank)
	}
	if ranked[0].rank >= llmpool.RankActive {
		t.Errorf("no fallback may reach the head's rank: %d vs %d", ranked[0].rank, llmpool.RankActive)
	}
}

// The head itself must never appear among its own fallbacks.
func TestRankFallbacksExcludesHead(t *testing.T) {
	profs := twoAccountProfiles()
	for _, fb := range rankFallbacks(profs[0], profs) {
		if fb.p.ID == profs[0].ID {
			t.Fatal("head appeared in its own fallback list")
		}
	}
}

// The status list drives the "Failover order" strip in the UI, so it has to match the
// order PoolProfiles actually runs: active first, then priority DESC, then id ASC
// (input arrives id-ordered, so equal priorities must keep their relative order).
func TestSortPoolStatusMatchesChainOrder(t *testing.T) {
	in := []LLMPoolMemberStatus{
		{ProfileID: "1", Name: "low", Priority: 0},
		{ProfileID: "2", Name: "active", Priority: 0, Active: true},
		{ProfileID: "3", Name: "high", Priority: 10},
		{ProfileID: "4", Name: "mid-a", Priority: 5},
		{ProfileID: "5", Name: "mid-b", Priority: 5},
	}
	sortPoolStatus(in)

	want := []string{"active", "high", "mid-a", "mid-b", "low"}
	for i, w := range want {
		if in[i].Name != w {
			got := make([]string, len(in))
			for j, m := range in {
				got[j] = m.Name
			}
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

// The active profile heads the chain no matter how low its own priority is —
// that's the documented precedence, and the UI must not imply otherwise.
func TestActiveProfileHeadsStatusList(t *testing.T) {
	in := []LLMPoolMemberStatus{
		{ProfileID: "1", Name: "loud", Priority: 999},
		{ProfileID: "2", Name: "active", Priority: -5, Active: true},
	}
	sortPoolStatus(in)
	if in[0].Name != "active" {
		t.Fatalf("head = %q, want the active profile regardless of priority", in[0].Name)
	}
}

func TestLLMPoolStatusReflectsAndResetsEndpointCooldown(t *testing.T) {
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

	pHighID, err := m.pg.SaveProfile(&db.LLMProfile{
		Name:    t.Name() + "-high",
		Format:  "openai",
		BaseURL: "http://127.0.0.1:4098/v1",
		Model:   "swe-2-1-high",
		APIKey:  "test-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m.pg.DeleteProfile(pHighID)

	pFlashID, err := m.pg.SaveProfile(&db.LLMProfile{
		Name:    t.Name() + "-flash",
		Format:  "openai",
		BaseURL: "http://127.0.0.1:4098/v1",
		Model:   "swe-2-flash-high",
		APIKey:  "test-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m.pg.DeleteProfile(pFlashID)

	epKey := normalizeEndpointKey("http://127.0.0.1:4098/v1")
	s.llmHealth.TripWithCooldown(pHighID, "429 rate limit", false, time.Minute)
	s.llmHealth.TripEndpoint(epKey, "429 rate limit", time.Minute)

	findRow := func(name string) (LLMPoolMemberStatus, bool) {
		status := s.llmPoolStatus()
		rows := status["chain"].([]LLMPoolMemberStatus)
		for _, row := range rows {
			if row.Name == name {
				return row, true
			}
		}
		return LLMPoolMemberStatus{}, false
	}

	flashRow, ok := findRow(t.Name() + "-flash")
	if !ok {
		t.Fatal("flash profile missing from llmPoolStatus")
	}
	if flashRow.State != "tripped" || flashRow.CooldownSecs <= 0 {
		t.Fatalf("sibling flash profile state=%q cooldown=%d, want tripped with >0 cooldown", flashRow.State, flashRow.CooldownSecs)
	}

	s.llmHealth.Reset(pHighID)
	s.llmHealth.ResetEndpoint(epKey)
	flashRow, ok = findRow(t.Name() + "-flash")
	if !ok {
		t.Fatal("flash profile missing after reset")
	}
	if flashRow.State != "ok" || flashRow.CooldownSecs != 0 {
		t.Fatalf("sibling flash profile after ResetEndpoint: state=%q cooldown=%d, want ok / 0", flashRow.State, flashRow.CooldownSecs)
	}
}
