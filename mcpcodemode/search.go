package mcpcodemode

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
)

const (
	defaultSearchLimit = 10
	maxSearchLimit     = 30
	autoSchemaMaxItems = 8
)

// ServerSummary describes one visible enabled MCP server for listServers / search.
type ServerSummary struct {
	Name            string `json:"name"`
	JSIdent         string `json:"js_ident"`
	Transport       string `json:"transport"`
	CachedToolCount int    `json:"cached_tool_count"`
	Unlocked        bool   `json:"unlocked"`
	RequiredSkill   string `json:"required_skill,omitempty"`
}

// SearchParams configures a tool discovery query.
type SearchParams struct {
	Query         string `json:"query"`
	Server        string `json:"server,omitempty"`
	IncludeSchema *bool  `json:"include_schema,omitempty"`
	Limit         int    `json:"limit,omitempty"`
}

// SearchEntry is one discovered MCP tool entry returned by mcp_search / mcp.search.
type SearchEntry struct {
	Server        string          `json:"server"`
	Tool          string          `json:"tool"`
	CanonicalName string          `json:"canonical_name"`
	JSBinding     string          `json:"js_binding"`
	Description   string          `json:"description"`
	Unlocked      bool            `json:"unlocked"`
	RequiredSkill string          `json:"required_skill,omitempty"`
	InputSchema   json.RawMessage `json:"input_schema,omitempty"`
}

// SearchResponse is the structured output of mcp_search.
type SearchResponse struct {
	Query         string          `json:"query"`
	TotalMatches  int             `json:"total_matches"`
	Returned      int             `json:"returned"`
	IncludeSchema bool            `json:"include_schema"`
	Results       []SearchEntry   `json:"results"`
	LockedServers []ServerSummary `json:"locked_servers,omitempty"`
}

// NewSearchTool builds the mcp_search CoreTool from cfg.
func NewSearchTool(cfg Config) actool.CoreTool {
	return NewRuntime(cfg).SearchTool()
}

// SearchTool returns the mcp_search CoreTool backed by this Runtime.
func (r *Runtime) SearchTool() actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: SearchToolName,
		Description: "Discover available MCP tools across visible MCP servers, returning exact tool names, JS bindings (`mcp.<server>.<tool>(args)`), skill-gate status, and JSON input schemas.\n" +
			"Usage:\n" +
			"1) Query with keywords, server name, or '*' before calling mcp_exec.\n" +
			"2) Example: {\"query\":\"searchsploit\",\"server\":\"blackarch-intel\"}",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"description": "Keywords, tool/server name, or '*' to list tools.",
				},
				"server": map[string]any{
					"type":        "string",
					"description": "Optional exact MCP server name (or JS identifier) filter.",
				},
				"include_schema": map[string]any{
					"type":        "boolean",
					"description": "Include full JSON input_schema for unlocked matches (defaults to true when <=8 matches, false for compact index).",
				},
				"limit": map[string]any{
					"type":        "integer",
					"minimum":     1,
					"maximum":     maxSearchLimit,
					"description": "Maximum results to return (default 10, max 30).",
				},
			},
			"required": []any{"query"},
		},
		ReadOnly: func(json.RawMessage) bool { return true },
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
			var args SearchParams
			if err := json.Unmarshal(in, &args); err != nil {
				return actool.Errorf(fmt.Sprintf("Error: invalid arguments: %v", err)), nil
			}
			if strings.TrimSpace(args.Query) == "" && strings.TrimSpace(args.Server) != "" {
				args.Query = "*"
			}
			if strings.TrimSpace(args.Query) == "" {
				return actool.Errorf("Error: query is required"), nil
			}
			resp, err := r.Search(ctx, args)
			if err != nil {
				return actool.Errorf("Error: " + err.Error()), nil
			}
			raw, err := json.Marshal(resp)
			if err != nil {
				return actool.Errorf("Error: " + err.Error()), nil
			}
			return actool.Text(actool.CaptureOnce(tc, string(raw))), nil
		},
	})
}

// ListServers returns summaries of all visible enabled MCP servers.
func (r *Runtime) ListServers() []ServerSummary {
	ordered := append([]ServerSpec(nil), r.cfg.Servers...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].Name != ordered[j].Name {
			return ordered[i].Name < ordered[j].Name
		}
		return ordered[i].ID < ordered[j].ID
	})
	out := make([]ServerSummary, 0, len(ordered))
	for _, s := range ordered {
		unlocked, reqSkill := r.serverUnlockStatus(s)
		r.mu.Lock()
		count := len(r.toolSpecsByServer[s.ID])
		r.mu.Unlock()
		out = append(out, ServerSummary{
			Name:            s.Name,
			JSIdent:         s.JSIdent,
			Transport:       s.Transport,
			CachedToolCount: count,
			Unlocked:        unlocked,
			RequiredSkill:   reqSkill,
		})
	}
	return out
}

// Search searches cached (and lazily live-discovered for uncached unlocked
// servers) tool metadata across visible enabled MCP servers.
func (r *Runtime) Search(ctx context.Context, args SearchParams) (SearchResponse, error) {
	q := strings.TrimSpace(args.Query)
	if q == "" {
		return SearchResponse{}, fmt.Errorf("query is required")
	}
	limit := args.Limit
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}
	serverFilter := strings.TrimSpace(args.Server)
	pc := r.resolvePermissionContext(ctx, nil)

	type candidate struct {
		srv  ServerSpec
		spec ToolSpec
	}

	var matched []candidate
	var lockedServers []ServerSummary
	seenServer := map[int64]bool{}

	for _, srv := range r.cfg.Servers {
		if serverFilter != "" && !matchServerName(srv, serverFilter) {
			continue
		}
		unlocked, reqSkill := r.serverUnlockStatus(srv)
		specs := r.specsForServer(ctx, srv, unlocked)
		if !unlocked && len(specs) == 0 && !seenServer[srv.ID] {
			if q == "*" || serverFilter != "" || tokensMatch(q, srv.Name+" "+srv.JSIdent+" "+reqSkill) {
				seenServer[srv.ID] = true
				lockedServers = append(lockedServers, ServerSummary{
					Name:          srv.Name,
					JSIdent:       srv.JSIdent,
					Transport:     srv.Transport,
					Unlocked:      false,
					RequiredSkill: reqSkill,
				})
			}
			continue
		}
		for _, spec := range specs {
			if matchDisallowed(pc.Disallowed, spec.CanonicalName) {
				continue
			}
			if q == "*" || tokensMatch(q, buildSearchHaystack(srv, spec)) {
				matched = append(matched, candidate{srv: srv, spec: spec})
			}
		}
	}

	sort.Slice(matched, func(i, j int) bool {
		if matched[i].spec.ServerName != matched[j].spec.ServerName {
			return matched[i].spec.ServerName < matched[j].spec.ServerName
		}
		return matched[i].spec.RawToolName < matched[j].spec.RawToolName
	})

	includeSchema := len(matched) <= autoSchemaMaxItems
	if args.IncludeSchema != nil {
		includeSchema = *args.IncludeSchema
	}

	total := len(matched)
	if len(matched) > limit {
		matched = matched[:limit]
	}
	results := make([]SearchEntry, 0, len(matched))
	for _, m := range matched {
		unlocked, reqSkill := r.toolUnlockStatus(m.srv, m.spec.CanonicalName)
		entry := SearchEntry{
			Server:        m.spec.ServerName,
			Tool:          m.spec.RawToolName,
			CanonicalName: m.spec.CanonicalName,
			JSBinding:     m.spec.JSBinding,
			Description:   m.spec.Description,
			Unlocked:      unlocked,
		}
		if !unlocked {
			entry.RequiredSkill = reqSkill
		} else if includeSchema {
			entry.InputSchema = m.spec.InputSchema
		}
		results = append(results, entry)
	}

	return SearchResponse{
		Query:         q,
		TotalMatches:  total,
		Returned:      len(results),
		IncludeSchema: includeSchema,
		Results:       results,
		LockedServers: lockedServers,
	}, nil
}

// Describe returns detailed metadata and JSON input schema for a single
// unlocked visible MCP tool.
func (r *Runtime) Describe(ctx context.Context, server, toolName string) (SearchEntry, error) {
	srv, ok := r.findServer(server)
	if !ok {
		return SearchEntry{}, fmt.Errorf("unknown or invisible MCP server %q", server)
	}
	unlocked, reqSkill := r.serverUnlockStatus(srv)
	if !unlocked {
		if reqSkill != "" {
			return SearchEntry{}, fmt.Errorf("MCP server %q is locked — load skill %q via Skill first", srv.Name, reqSkill)
		}
		return SearchEntry{}, fmt.Errorf("MCP server %q is locked — load its providing skill via Skill first", srv.Name)
	}
	specs := r.specsForServer(ctx, srv, true)
	var found *ToolSpec
	for i := range specs {
		if matchToolName(specs[i], toolName) {
			found = &specs[i]
			break
		}
	}
	if found == nil {
		return SearchEntry{}, fmt.Errorf("unknown MCP tool %q on server %q", toolName, srv.Name)
	}
	pc := r.resolvePermissionContext(ctx, nil)
	if matchDisallowed(pc.Disallowed, found.CanonicalName) {
		return SearchEntry{}, fmt.Errorf("denied: tool %q is disallowed by policy", found.CanonicalName)
	}
	toolUnlocked, toolSkill := r.toolUnlockStatus(srv, found.CanonicalName)
	if !toolUnlocked {
		if toolSkill != "" {
			return SearchEntry{}, fmt.Errorf("tool %s is locked — load skill %q via Skill first", found.CanonicalName, toolSkill)
		}
		return SearchEntry{}, fmt.Errorf("tool %s is locked — load its providing skill via Skill first", found.CanonicalName)
	}
	return SearchEntry{
		Server:        found.ServerName,
		Tool:          found.RawToolName,
		CanonicalName: found.CanonicalName,
		JSBinding:     found.JSBinding,
		Description:   found.Description,
		Unlocked:      true,
		InputSchema:   found.InputSchema,
	}, nil
}

func (r *Runtime) findServer(name string) (ServerSpec, bool) {
	q := strings.TrimSpace(name)
	if q == "" {
		return ServerSpec{}, false
	}
	for _, s := range r.cfg.Servers {
		if matchServerName(s, q) {
			return s, true
		}
	}
	return ServerSpec{}, false
}

func matchServerName(s ServerSpec, q string) bool {
	return s.Name == q || s.SanitizedName == q || s.JSIdent == q
}

func matchToolName(t ToolSpec, q string) bool {
	return t.RawToolName == q || t.CanonicalName == q || t.JSTool == q || SanitizeMCPToken(t.RawToolName) == q
}

func (r *Runtime) serverUnlockStatus(srv ServerSpec) (bool, string) {
	if r.cfg.Unlock == nil {
		return true, ""
	}
	prefix := "mcp__" + srv.SanitizedName + "__"
	if r.cfg.Unlock.Allowed(prefix) {
		return true, ""
	}
	r.mu.Lock()
	specs := r.toolSpecsByServer[srv.ID]
	r.mu.Unlock()
	for _, t := range specs {
		if r.cfg.Unlock.Allowed(t.CanonicalName) {
			return true, ""
		}
	}
	sk := r.cfg.Unlock.SkillGate(prefix)
	if sk == "" {
		sk = srv.RequiredSkill
	}
	return false, sk
}

func (r *Runtime) toolUnlockStatus(srv ServerSpec, canonical string) (bool, string) {
	if r.cfg.Unlock == nil {
		return true, ""
	}
	if r.cfg.Unlock.Allowed(canonical) {
		return true, ""
	}
	sk := r.cfg.Unlock.SkillGate(canonical)
	if sk == "" {
		sk = r.cfg.Unlock.SkillGate("mcp__" + srv.SanitizedName + "__")
	}
	if sk == "" {
		sk = srv.RequiredSkill
	}
	return false, sk
}

func (r *Runtime) specsForServer(ctx context.Context, srv ServerSpec, allowLive bool) []ToolSpec {
	r.mu.Lock()
	cached := append([]ToolSpec(nil), r.toolSpecsByServer[srv.ID]...)
	r.mu.Unlock()
	if len(cached) > 0 || !allowLive || r.cfg.AcquireTools == nil {
		return cached
	}
	live, err := r.ensureLiveTools(ctx, srv)
	if err != nil {
		return nil
	}
	specs := make([]ToolSpec, 0, len(live))
	for _, lt := range live {
		specs = append(specs, lt.Spec)
	}
	return specs
}

func (r *Runtime) ensureLiveTools(ctx context.Context, srv ServerSpec) ([]LiveTool, error) {
	r.mu.Lock()
	if existing, ok := r.liveByServer[srv.ID]; ok {
		r.mu.Unlock()
		return existing, nil
	}
	r.mu.Unlock()

	if r.cfg.AcquireTools == nil {
		return nil, fmt.Errorf("no MCP tool acquirer configured for server %q", srv.Name)
	}
	acquired, err := r.cfg.AcquireTools(ctx, srv)
	if err != nil {
		return nil, err
	}
	normalized := make([]LiveTool, 0, len(acquired))
	specs := make([]ToolSpec, 0, len(acquired))
	for _, lt := range acquired {
		if lt.Tool == nil {
			continue
		}
		var schemaJSON json.RawMessage
		if len(lt.Spec.InputSchema) > 0 {
			schemaJSON = lt.Spec.InputSchema
		} else if s := lt.Tool.InputSchema(); len(s) > 0 {
			if raw, merr := json.Marshal(s); merr == nil {
				schemaJSON = raw
			}
		}
		rawName := lt.Spec.RawToolName
		if rawName == "" {
			rawName = lt.Tool.Name()
		}
		desc := lt.Spec.Description
		if desc == "" {
			desc = lt.Tool.Description()
		}
		ro := lt.Spec.ReadOnly || lt.Tool.IsReadOnly(nil)
		spec := BuildToolSpec(srv, rawName, desc, schemaJSON, ro)
		normalized = append(normalized, LiveTool{Spec: spec, Tool: lt.Tool})
		specs = append(specs, spec)
	}

	r.mu.Lock()
	if existing, ok := r.liveByServer[srv.ID]; ok {
		r.mu.Unlock()
		return existing, nil
	}
	r.liveByServer[srv.ID] = normalized
	if len(specs) > 0 {
		r.toolSpecsByServer[srv.ID] = specs
	}
	r.mu.Unlock()
	return normalized, nil
}

func buildSearchHaystack(srv ServerSpec, spec ToolSpec) string {
	raw := strings.Join([]string{
		srv.Name,
		srv.SanitizedName,
		srv.JSIdent,
		spec.RawToolName,
		spec.JSTool,
		spec.CanonicalName,
		spec.Description,
	}, " ")
	normalized := strings.NewReplacer("__", " ", "-", " ", "_", " ", ".", " ").Replace(raw)
	return strings.ToLower(raw + " " + normalized)
}

func tokensMatch(query, haystack string) bool {
	h := strings.ToLower(haystack)
	for _, tok := range strings.Fields(strings.ToLower(query)) {
		if !strings.Contains(h, tok) {
			return false
		}
	}
	return true
}

func matchDisallowed(rules []string, toolName string) bool {
	for _, r := range rules {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if r == "*" || r == toolName {
			return true
		}
		if strings.HasSuffix(r, "*") && strings.HasPrefix(toolName, strings.TrimSuffix(r, "*")) {
			return true
		}
		if i := strings.IndexByte(r, '('); i > 0 && r[:i] == toolName {
			return true
		}
	}
	return false
}
