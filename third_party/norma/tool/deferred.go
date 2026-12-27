package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/Autumn-27/norma/permission"
)

// Deferred tools: a mechanism to keep a tool callable while withholding its schema
// from the model's tool list (saving context tokens). Only the tool NAME surfaces
// (via RenderDeferredToolsBlock, placed by the host in the cached system prompt).
// The model discovers a deferred tool's schema with SearchExtraTools, then invokes
// it with ExecuteExtraTool. Both access tools stay in the model's list (never
// deferred).

// Fixed names of the two always-loaded access tools.
const (
	SearchExtraToolsName = "SearchExtraTools"
	ExecuteExtraToolName = "ExecuteExtraTool"
)

// UnlockSet is a session-scoped, concurrency-safe set of deferred-tool names that
// are currently callable via ExecuteExtraTool. Globally-available deferred tools
// are seeded at construction; skill-gated ones are added at runtime when their
// skill loads. Withholding the schema (deferred) is separate from gating the call
// (unlock): a name may be listed yet locked until its skill is invoked.
type UnlockSet struct {
	mu          sync.RWMutex
	names       map[string]bool
	gates       map[string]string // optional tool -> skill name hint
	prefixes    map[string]bool   // unlocked tool-name prefixes (e.g. "mcp__srv__")
	prefixGates map[string]string // optional prefix -> skill name hint
}

// NewUnlockSet builds an unlock set seeded with the given tool names.
func NewUnlockSet(initial ...string) *UnlockSet {
	s := &UnlockSet{
		names:       make(map[string]bool, len(initial)),
		gates:       map[string]string{},
		prefixes:    map[string]bool{},
		prefixGates: map[string]string{},
	}
	for _, n := range initial {
		s.names[n] = true
	}
	return s
}

// SetSkillGate records which skill unlocks toolName (for SearchExtraTools / mcp_search hints).
func (s *UnlockSet) SetSkillGate(toolName, skillName string) {
	if s == nil || toolName == "" || skillName == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gates == nil {
		s.gates = map[string]string{}
	}
	s.gates[toolName] = skillName
}

// SetPrefixSkillGate records which skill unlocks any tool matching prefix (e.g. "mcp__srv__").
func (s *UnlockSet) SetPrefixSkillGate(prefix, skillName string) {
	if s == nil || prefix == "" || skillName == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.prefixGates == nil {
		s.prefixGates = map[string]string{}
	}
	s.prefixGates[prefix] = skillName
}

// SkillGate returns the skill name that unlocks toolName, if recorded.
func (s *UnlockSet) SkillGate(toolName string) string {
	if s == nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if sk := s.gates[toolName]; sk != "" {
		return sk
	}
	for p, sk := range s.prefixGates {
		if strings.HasPrefix(toolName, p) {
			return sk
		}
	}
	return ""
}

// Add unlocks the given tool names (idempotent).
func (s *UnlockSet) Add(names ...string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.names == nil {
		s.names = map[string]bool{}
	}
	for _, n := range names {
		s.names[n] = true
	}
}

// AddPrefix unlocks any tool whose name begins with any of the given prefixes (idempotent).
func (s *UnlockSet) AddPrefix(prefixes ...string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.prefixes == nil {
		s.prefixes = map[string]bool{}
	}
	for _, p := range prefixes {
		if p != "" {
			s.prefixes[p] = true
		}
	}
}

// Has reports whether name is currently unlocked (callable).
func (s *UnlockSet) Has(name string) bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.names[name] {
		return true
	}
	for p := range s.prefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// Allowed reports whether name is permitted by the unlock set. A nil UnlockSet
// imposes no skill gate and allows all tools.
func (s *UnlockSet) Allowed(name string) bool {
	if s == nil {
		return true
	}
	return s.Has(name)
}

// List returns the unlocked names, sorted.
func (s *UnlockSet) List() []string {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.names))
	for n := range s.names {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// RenderDeferredToolsBlock renders the <available-deferred-tools> block: the given
// tool names (one per line, sorted) plus the fixed usage instruction. Returns "" if
// names is empty. Hosts place this in the CACHED system-prompt prefix (a SystemPrompt
// segment before DynamicBoundary) — see design doc §2.1 / C1.
func RenderDeferredToolsBlock(names []string) string {
	if len(names) == 0 {
		return ""
	}
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	var b strings.Builder
	b.WriteString("<available-deferred-tools>\n")
	for _, n := range sorted {
		b.WriteString(n)
		b.WriteByte('\n')
	}
	b.WriteString("</available-deferred-tools>\n")
	b.WriteString("IMPORTANT: The tools listed above are deferred — they are NOT in your tool list. ")
	b.WriteString("To use one you MUST first discover it via " + SearchExtraToolsName +
		" (returns its schema), then invoke it via " + ExecuteExtraToolName + ".\n")
	b.WriteString("Tool priority: use core tools for core tasks (e.g. bash/curl for HTTP); " +
		"only use " + ExecuteExtraToolName + " for a deferred tool when the task truly needs it.")
	return b.String()
}

// NewSearchExtraTools builds the always-loaded discovery tool. deferred is the set
// of tool names whose schemas are withheld; the tool searches those names in reg
// and returns each match's name + description + params schema. Optional unlock
// annotates skill-locked tools in the search results.
func NewSearchExtraTools(reg *Registry, deferred []string, unlock ...*UnlockSet) CoreTool {
	var unlockSet *UnlockSet
	if len(unlock) > 0 {
		unlockSet = unlock[0]
	}
	deferredSet := make(map[string]bool, len(deferred))
	for _, n := range deferred {
		deferredSet[n] = true
	}
	ordered := append([]string(nil), deferred...)
	sort.Strings(ordered)
	return Build(Spec{
		Name: SearchExtraToolsName,
		Description: "Discover deferred tools (not in your tool list) and get their schemas, then invoke via " +
			ExecuteExtraToolName + ". Query forms: \"select:Name\" exact, \"select:A,B\" multiple, or free keywords to match name/description.\n" +
			"Usage:\n1) Call before ExecuteExtraTool to fetch a deferred tool's schema.\n2) Example: {\"query\":\"select:mcp__playwright__navigate\"}",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"description": "\"select:<name>\" exact (comma-separated for multiple), or keywords.",
				},
			},
			"required": []any{"query"},
		},
		ReadOnly: func(json.RawMessage) bool { return true },
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(_ context.Context, in json.RawMessage, _ *ToolContext) (Result, error) {
			var args struct {
				Query string `json:"query"`
			}
			_ = json.Unmarshal(in, &args)
			q := strings.TrimSpace(args.Query)
			if q == "" {
				return Errorf("Error: query is required"), nil
			}
			var matches []CoreTool
			seen := map[string]bool{}
			addByFullName := func(name string) {
				if seen[name] || !deferredSet[name] {
					return
				}
				if t, ok := reg.Get(name); ok {
					seen[name] = true
					matches = append(matches, t)
				}
			}
			// addByQuery resolves one query token: exact full-name first, then
			// case-insensitive suffix match against each deferred tool name so that
			// short MCP tool names like "list_projects" also find
			// "mcp__scopesentry__list_projects".
			addByQuery := func(token string) {
				token = strings.TrimSpace(token)
				if token == "" {
					return
				}
				// 1. exact match
				addByFullName(token)
				if seen[token] {
					return
				}
				// 2. suffix / substring match (case-insensitive) for short names
				lower := strings.ToLower(token)
				for _, name := range ordered {
					lname := strings.ToLower(name)
					// match if full name equals, ends with __token, or contains token
					if lname == lower ||
						strings.HasSuffix(lname, "__"+lower) ||
						strings.Contains(lname, lower) {
						addByFullName(name)
					}
				}
			}
			if strings.HasPrefix(q, "select:") {
				for _, part := range strings.Split(strings.TrimPrefix(q, "select:"), ",") {
					addByQuery(part)
				}
			} else {
				// Multi-token keyword search: every space-separated token must appear
				// in the normalised haystack (__ replaced by space for MCP tool names).
				tokens := strings.Fields(strings.ToLower(q))
				for _, name := range ordered {
					t, ok := reg.Get(name)
					if !ok {
						continue
					}
					// normalise __ → space so "scopesentry list_projects" finds
					// "mcp__scopesentry__list_projects".
					haystack := strings.ReplaceAll(
						strings.ToLower(t.Name()+" "+t.Description()), "__", " ")
					allMatch := true
					for _, tok := range tokens {
						if !strings.Contains(haystack, tok) {
							allMatch = false
							break
						}
					}
					if allMatch {
						addByFullName(name)
					}
				}
			}
			if len(matches) == 0 {
				return Text("No matching deferred tools for query: " + q), nil
			}
			var b strings.Builder
			fmt.Fprintf(&b, "Found %d deferred tool(s). Invoke with %s({\"tool_name\":\"<name>\",\"params\":{...}}):\n",
				len(matches), ExecuteExtraToolName)
			for _, t := range matches {
				schemaJSON, _ := json.Marshal(t.InputSchema())
				status := ""
				if unlockSet != nil && !unlockSet.Has(t.Name()) {
					if sk := unlockSet.SkillGate(t.Name()); sk != "" {
						status = fmt.Sprintf(" [LOCKED — load skill %q via Skill first]", sk)
					} else {
						status = " [LOCKED — load its providing skill via Skill first]"
					}
				}
				fmt.Fprintf(&b, "\n## %s%s\n%s\nparams schema: %s\n", t.Name(), status, t.Description(), string(schemaJSON))
			}
			return Text(b.String()), nil
		},
	})
}

func resolveDeferredMCPName(reg *Registry, shortName string) []string {
	if reg == nil || strings.HasPrefix(shortName, "mcp__") {
		return nil
	}
	suffix := "__" + shortName
	matches := []string{}
	for _, name := range reg.Names() {
		if strings.HasPrefix(name, "mcp__") && strings.HasSuffix(name, suffix) {
			matches = append(matches, name)
		}
	}
	sort.Strings(matches)
	return matches
}

func resolveDeferredTool(reg *Registry, name string) (string, CoreTool, string) {
	if reg == nil || name == "" {
		return name, nil, "Error: tool_name is required"
	}
	if t, ok := reg.Get(name); ok {
		return name, t, ""
	}
	matches := resolveDeferredMCPName(reg, name)
	switch len(matches) {
	case 1:
		t, _ := reg.Get(matches[0])
		return matches[0], t, ""
	case 0:
		return name, nil, "Error: unknown tool " + name
	default:
		return name, nil, "Error: ambiguous tool name " + name + "; specify one of: " + strings.Join(matches, ", ")
	}
}

func matchPermissionRule(rules []string, toolName string) bool {
	for _, r := range rules {
		r = strings.TrimSpace(r)
		if r == "*" || r == toolName {
			return true
		}
		if i := strings.IndexByte(r, '('); i > 0 && r[:i] == toolName {
			return true
		}
	}
	return false
}

// NewExecuteExtraTool builds the always-loaded invoker for deferred tools. It runs
// the named tool from reg, but only if it is currently in the unlock set and passes
// permission checks. Schema is validated before the call. unlock may be nil (then
// every registry tool is callable — no skill gating).
func NewExecuteExtraTool(reg *Registry, unlock *UnlockSet) CoreTool {
	return Build(Spec{
		Name: ExecuteExtraToolName,
		Description: "Invoke a deferred tool discovered via " + SearchExtraToolsName +
			". tool_name is the deferred tool's exact name; params must match its schema.\n" +
			"Usage:\n1) Discover schema via SearchExtraTools first, then invoke with exact tool_name.\n2) Example: {\"tool_name\":\"mcp__srv__tool\",\"params\":{}}",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"tool_name": map[string]any{
					"type":        "string",
					"description": "Exact name of the deferred tool (from " + SearchExtraToolsName + " / <available-deferred-tools>).",
				},
				"params": map[string]any{
					"type":        "object",
					"description": "Parameters for the tool, matching its schema.",
				},
			},
			"required": []any{"tool_name"},
		},
		Permissions: func(ctx context.Context, in json.RawMessage, pc permission.Context) permission.Decision {
			var args struct {
				ToolName string          `json:"tool_name"`
				Params   json.RawMessage `json:"params"`
			}
			if err := json.Unmarshal(in, &args); err != nil {
				return permission.Allowed()
			}
			resolvedName, t, errMsg := resolveDeferredTool(reg, args.ToolName)
			if errMsg != "" || t == nil {
				return permission.Allowed() // let Run report unknown/ambiguous tool
			}
			if matchPermissionRule(pc.Disallowed, resolvedName) {
				return permission.Denied("denied: tool '" + resolvedName + "' is disallowed by policy")
			}
			params := args.Params
			if len(params) == 0 {
				params = json.RawMessage("{}")
			}
			dec := t.CheckPermissions(ctx, params, pc)
			if dec.Behavior == permission.Deny {
				return dec
			}
			if pc.Mode == permission.ModeBypass || matchPermissionRule(pc.Allowed, resolvedName) || t.IsReadOnly(params) {
				return permission.Allowed()
			}
			if pc.Mode == permission.ModePlan {
				return permission.Denied("denied: plan mode permits read-only tools only")
			}
			if dec.Behavior == permission.Allow {
				return dec
			}
			if pc.Mode == permission.ModeDontAsk {
				return permission.Denied("denied: '" + resolvedName + "' requires approval but mode is dontAsk")
			}
			if pc.Mode == permission.ModeAuto {
				return permission.Denied("denied: '" + resolvedName + "' not permitted by rules in auto mode")
			}
			return dec
		},
		Run: func(ctx context.Context, in json.RawMessage, tc *ToolContext) (Result, error) {
			var args struct {
				ToolName string          `json:"tool_name"`
				Params   json.RawMessage `json:"params"`
			}
			if err := json.Unmarshal(in, &args); err != nil {
				return Errorf("Error: " + err.Error()), nil
			}
			if args.ToolName == "" {
				return Errorf("Error: tool_name is required"), nil
			}
			resolvedName, t, errMsg := resolveDeferredTool(reg, args.ToolName)
			if errMsg != "" || t == nil {
				return Errorf(errMsg), nil
			}
			if unlock != nil && !unlock.Has(resolvedName) {
				hint := "load the skill that provides it first."
				if sk := unlock.SkillGate(resolvedName); sk != "" {
					hint = fmt.Sprintf("load skill %q via Skill first.", sk)
				}
				return Errorf("Error: tool " + resolvedName +
					" is not unlocked in this session — " + hint), nil
			}
			params := args.Params
			if len(params) == 0 {
				params = json.RawMessage("{}")
			}
			if err := ValidateInput(t.InputSchema(), params); err != nil {
				return Errorf("Error: invalid params for " + args.ToolName + ": " + err.Error()), nil
			}
			var wd string
			if tc != nil {
				wd = tc.WorkingDir
			}
			if dec := t.CheckPermissions(ctx, params, permission.Context{WorkingDir: wd}); dec.Behavior == permission.Deny {
				msg := dec.Message
				if msg == "" {
					msg = "denied"
				}
				return Errorf("Error: tool call was not permitted: " + msg), nil
			} else if len(dec.UpdatedInput) > 0 {
				params = dec.UpdatedInput
			}
			return t.Call(ctx, params, tc)
		},
	})
}
