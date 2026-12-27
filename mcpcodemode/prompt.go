package mcpcodemode

import (
	"fmt"
	"sort"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
)

// RenderMCPCodeModeBlock renders the compact <mcp-code-mode> system prompt
// block listing only the agent's visible enabled MCP servers (name, transport,
// cached_tool_count, and skill-gate note if locked) plus 2-line discovery and
// execution instructions. Returns "" when servers is empty.
func RenderMCPCodeModeBlock(servers []ServerSpec, unlock ...*actool.UnlockSet) string {
	if len(servers) == 0 {
		return ""
	}
	var unlockSet *actool.UnlockSet
	if len(unlock) > 0 {
		unlockSet = unlock[0]
	}
	ordered := append([]ServerSpec(nil), servers...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].Name != ordered[j].Name {
			return ordered[i].Name < ordered[j].Name
		}
		return ordered[i].ID < ordered[j].ID
	})

	var b strings.Builder
	b.WriteString("<mcp-code-mode>\n")
	b.WriteString("Visible MCP servers:\n")
	for _, s := range ordered {
		jsIdent := s.JSIdent
		if jsIdent == "" {
			jsIdent = SanitizeJSIdent(s.Name)
		}
		sanitized := s.SanitizedName
		if sanitized == "" {
			sanitized = SanitizeMCPToken(s.Name)
		}
		prefix := "mcp__" + sanitized + "__"
		locked := false
		if unlockSet != nil {
			locked = !unlockSet.Allowed(prefix)
		} else if s.RequiredSkill != "" && !s.DirectVisible {
			locked = true
		}
		gateNote := ""
		if locked {
			skill := s.RequiredSkill
			if skill == "" && unlockSet != nil {
				skill = unlockSet.SkillGate(prefix)
			}
			if skill != "" {
				gateNote = fmt.Sprintf(", locked: requires Skill(%q)", skill)
			} else {
				gateNote = ", locked: requires Skill"
			}
		}
		fmt.Fprintf(&b, "- %s (js: mcp.%s, transport: %s, cached_tools: %d%s)\n",
			s.Name, jsIdent, s.Transport, len(s.CachedTools), gateNote)
	}
	b.WriteString("</mcp-code-mode>\n")
	b.WriteString("To use an MCP capability, call `mcp_search` first to discover exact tool names, JS bindings, and JSON schemas, then run async JS in `mcp_exec` (`await mcp.<server>.<tool>(args)` or `Promise.all(...)`).\n")
	b.WriteString("Prefer core built-in tools for core tasks; use `mcp_search`/`mcp_exec` only when an MCP server capability is needed.")
	return b.String()
}

// RenderBlock is an alias for RenderMCPCodeModeBlock.
func RenderBlock(servers []ServerSpec, unlock ...*actool.UnlockSet) string {
	return RenderMCPCodeModeBlock(servers, unlock...)
}
