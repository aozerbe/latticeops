package agent

import (
	"encoding/json"
	"strings"

	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
)

// deferredSystem builds an agent's system-prompt segments and cache boundary from
// its DeferredInfo. When MCP Code Mode servers or globally-available non-MCP
// deferred tools are present, their blocks render into the LAST system-prompt
// segment, with DynamicBoundary set so the whole (session-fixed) system prompt —
// including the block — is cached. Skill-gated MCP servers stay locked until their
// skill loads. Without any block, the single system segment is still cached.
func deferredSystem(sysText string, def DeferredInfo) (system []string, boundary int) {
	sysText += def.FindingGuidance
	var blocks []string
	if mb := strings.TrimSpace(def.MCPBlock); mb != "" {
		blocks = append(blocks, mb)
	}
	if db := actool.RenderDeferredToolsBlock(def.GlobalNames); db != "" {
		blocks = append(blocks, db)
	}
	if len(blocks) == 0 {
		return []string{sysText}, 1
	}
	system = []string{sysText, strings.Join(blocks, "\n\n")}
	boundary = len(system) // b >= len → whole system prompt cached (SDK guard)
	return system, boundary
}

// seedUnlockFromHistory replays prior Skill() invocations in the conversation so
// their skill-gated MCPs are re-unlocked on a resumed session (design doc C2). The
// main agent builds a fresh session each turn; its in-memory unlock set would
// otherwise reset, leaving the model able to see a skill-revealed tool name yet
// unable to call it. No-op when unlockSkill is nil (no deferred tools).
func seedUnlockFromHistory(msgs []llm.Message, unlockSkill func(string)) {
	if unlockSkill == nil {
		return
	}
	for _, m := range msgs {
		for _, b := range m.ToolUses() {
			if b.Name != "Skill" {
				continue
			}
			var in struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(b.Input, &in) == nil && in.Name != "" {
				unlockSkill(in.Name)
			}
		}
	}
}
