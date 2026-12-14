package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/skill"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/internal/dbtest"
)

// hasSkillTool reports whether the packed tool set contains the Skill meta-tool.
func hasSkillTool(tools []actool.CoreTool) bool {
	for _, t := range tools {
		if t.Name() == "Skill" {
			return true
		}
	}
	return false
}

func TestAssembleDirectMCPNotSuppressedBySkillGating(t *testing.T) {
	cases := []struct {
		directVisible bool
		skillGated    bool
		want          bool
	}{
		{directVisible: true, skillGated: false, want: true},
		{directVisible: true, skillGated: true, want: true},
		{directVisible: false, skillGated: true, want: false},
		{directVisible: false, skillGated: false, want: false},
	}
	for _, tc := range cases {
		if got := mcpGlobalVisible(tc.directVisible, tc.skillGated); got != tc.want {
			t.Fatalf("mcpGlobalVisible(%v, %v)=%v, want %v", tc.directVisible, tc.skillGated, got, tc.want)
		}
	}
}

// TestAssembleVisibleSkill verifies a filesystem skill made visible to an agent is
// packed into that agent's tool set (as the single Skill meta-tool) via the wired
// ToolAugment hook. Skills live on disk under skillDir; visibility is a per-agent
// (agent × skill_name) row keyed by the skill's directory name.
func TestAssembleVisibleSkill(t *testing.T) {
	dsn := dbtest.DSN(t)
	pg, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer pg.Close()

	// Filesystem skill fixture: <skillDir>/t-assemble/SKILL.md. The directory name
	// (t-assemble) is the visibility key matched against AgentSkillNames.
	skillDir := t.TempDir()
	const skillName = "t-assemble"
	if err := os.MkdirAll(filepath.Join(skillDir, skillName), 0o755); err != nil {
		t.Fatal(err)
	}
	md := "---\nname: t-assemble\ndescription: do the thing\n---\ndo the thing"
	if err := os.WriteFile(filepath.Join(skillDir, skillName, "SKILL.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}

	wireAgentAugment(pg, skillDir, nil, nil)
	t.Cleanup(func() { agent.ToolAugment = nil })

	ag, _ := pg.GetAgentByKey("planner")
	if ag == nil {
		t.Fatal("planner agent missing")
	}

	// Isolate this test from whatever skill visibility the planner already has in the
	// shared DB: clear it now, restore it on cleanup.
	orig, _ := pg.AgentSkillNames(ag.ID)
	if err := pg.SetAgentSkillVisibility(ag.ID, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.SetAgentSkillVisibility(ag.ID, orig) })

	// before: skill not visible → no Skill meta-tool
	extra, _, cleanup := agent.ToolAugment(context.Background(), "planner")
	cleanup()
	if hasSkillTool(extra) {
		t.Fatalf("expected no Skill meta-tool before the skill is made visible")
	}

	// make the skill visible to planner
	if err := pg.ToggleSkillVisibility(ag.ID, skillName, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.ToggleSkillVisibility(ag.ID, skillName, false) })

	// after: the Skill meta-tool is packed in
	extra, _, cleanup = agent.ToolAugment(context.Background(), "planner")
	defer cleanup()
	if !hasSkillTool(extra) {
		t.Fatalf("expected the Skill meta-tool after making the skill visible")
	}

	// AugmentTools appends extra to base without filtering base
	combined, _, c2 := agent.AugmentTools(context.Background(), "planner", nil)
	defer c2()
	if !hasSkillTool(combined) {
		t.Fatalf("AugmentTools should surface the Skill meta-tool")
	}
}

// TestToolkitInjections covers the preload selection: only pentest executors,
// only when the host toolkit applies, and only for a visible toolkit skill.
// The gated `mcps:` servers of an injected skill are promoted to global.
func TestToolkitInjections(t *testing.T) {
	reg := skill.NewRegistry(
		skill.Skill{
			Name:         "blackarch-toolkit",
			Instructions: "guidance uses ${SKILL_DIR}/ref",
			MCPs:         []string{"blackarch-intel"},
			Dir:          "/skills/blackarch-toolkit",
		},
		skill.Skill{Name: "api-recon", Instructions: "other", Dir: "/skills/api-recon"},
	)

	injected, promote := toolkitInjections(reg, "worker", true)
	if len(injected) != 1 || injected[0].Name != "blackarch-toolkit" {
		t.Fatalf("expected one blackarch-toolkit injection, got %+v", injected)
	}
	if !strings.Contains(injected[0].Body, "/skills/blackarch-toolkit/ref") {
		t.Fatalf("${SKILL_DIR} was not resolved: %q", injected[0].Body)
	}
	if !promote["blackarch-intel"] {
		t.Fatalf("blackarch-intel must be promoted for an injected skill")
	}
	for _, key := range []string{"pentest", "retester"} {
		if inj, _ := toolkitInjections(reg, key, true); len(inj) != 1 {
			t.Fatalf("%s must also be injected", key)
		}
	}
	// Non-executor agents get nothing even when the toolkit applies.
	for _, key := range []string{"planner", "mainagent", "auto"} {
		if inj, pro := toolkitInjections(reg, key, true); len(inj) != 0 || len(pro) != 0 {
			t.Fatalf("%s must not be injected", key)
		}
	}
	// Toolkit absent on the host → nothing.
	if inj, pro := toolkitInjections(reg, "worker", false); len(inj) != 0 || len(pro) != 0 {
		t.Fatal("non-toolkit host must not inject")
	}
	// Skill not visible (no registry) → nothing.
	if inj, _ := toolkitInjections(nil, "worker", true); len(inj) != 0 {
		t.Fatal("missing skill must not inject")
	}
	// Visible skills without the toolkit name are not injected.
	other := skill.NewRegistry(skill.Skill{Name: "api-recon", Dir: "/skills/api-recon"})
	if inj, _ := toolkitInjections(other, "worker", true); len(inj) != 0 {
		t.Fatal("non-toolkit skills must not be injected")
	}
}

// TestNewUnlockSkillUnlocksGatedMCPs proves the skill→unlock path: invoking a
// skill adds the deferred tool names of its `mcps:` servers to the session
// UnlockSet, while skills without mcps and unknown names unlock nothing.
func TestNewUnlockSkillUnlocksGatedMCPs(t *testing.T) {
	reg := skill.NewRegistry(
		skill.Skill{Name: "lan-recon", MCPs: []string{"blackarch-intel"}},
		skill.Skill{Name: "api-recon"},
	)
	serverTools := map[string][]string{
		"blackarch-intel": {"mcp__blackarch-intel__a", "mcp__blackarch-intel__b"},
	}
	unlock := actool.NewUnlockSet()
	newUnlockSkill(reg, serverTools, unlock)("lan-recon")
	if !unlock.Has("mcp__blackarch-intel__a") || !unlock.Has("mcp__blackarch-intel__b") {
		t.Fatalf("loading lan-recon must unlock blackarch-intel tools: %v", unlock.List())
	}
	unlock2 := actool.NewUnlockSet()
	fn := newUnlockSkill(reg, serverTools, unlock2)
	fn("api-recon")
	fn("does-not-exist")
	if len(unlock2.List()) != 0 {
		t.Fatalf("no mcps / unknown skill must unlock nothing, got %v", unlock2.List())
	}
	// nil registry → no-op, no panic.
	newUnlockSkill(nil, serverTools, unlock2)("lan-recon")
	if len(unlock2.List()) != 0 {
		t.Fatal("nil registry must unlock nothing")
	}
}
