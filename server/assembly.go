package server

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/aozerbe/latticeops/locale"
	"io"
	"log"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/skill"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/mcpcodemode"
	"github.com/aozerbe/latticeops/traffic"
)

// MCPDiag holds structured connection/discovery diagnostics for one MCP server.
type MCPDiag struct {
	LastError     string     `json:"last_error,omitempty"`
	LastCheckedAt *time.Time `json:"last_checked_at,omitempty"`
	LatencyMS     int64      `json:"latency_ms,omitempty"`
	Healthy       *bool      `json:"healthy,omitempty"`
}

type mcpPoolKey struct {
	serverID int64
	scope    string
}

type pooledMCP struct {
	client     mcpClient
	configHash string
	stateful   bool
	callMu     sync.Mutex
	toolsMu    sync.Mutex
	cached     []actool.CoreTool
}

// mcpPool manages stateful per-task/session/intent MCP connections and shared
// stateless HTTP MCP connections, supporting synchronous Invalidate and CloseAll.
type mcpPool struct {
	mu          sync.Mutex
	entries     map[mcpPoolKey]*pooledMCP
	diag        map[int64]MCPDiag
	ctxBound    map[context.Context]bool
}

var (
	mcpPoolsMu sync.Mutex
	mcpPools   = map[*db.DB]*mcpPool{}
)

func mcpPoolForDB(pg *db.DB) *mcpPool {
	mcpPoolsMu.Lock()
	defer mcpPoolsMu.Unlock()
	p := mcpPools[pg]
	if p == nil {
		p = &mcpPool{
			entries:  map[mcpPoolKey]*pooledMCP{},
			diag:     map[int64]MCPDiag{},
			ctxBound: map[context.Context]bool{},
		}
		mcpPools[pg] = p
	}
	return p
}

func (s *Server) mcpPool() *mcpPool {
	var pg *db.DB
	if s != nil && s.m != nil {
		pg = s.m.pg
	}
	p := mcpPoolForDB(pg)
	if s != nil && s.ctx != nil {
		p.mu.Lock()
		if !p.ctxBound[s.ctx] {
			p.ctxBound[s.ctx] = true
			ctx := s.ctx
			context.AfterFunc(ctx, func() {
				p.CloseAll()
			})
		}
		p.mu.Unlock()
	}
	return p
}

// CloseMCPPool closes all pooled MCP clients associated with this server.
func (s *Server) CloseMCPPool() {
	if s == nil {
		return
	}
	s.mcpPool().CloseAll()
}

func mcpConfigHash(m *db.MCPServer) string {
	return fmt.Sprintf("%s|%s|%s|%s|%s|%t",
		m.Transport, m.Command, string(m.Args), string(m.Env), m.URL, m.Insecure)
}

func mcpScopeKey(m *db.MCPServer, agentKey string, ri agent.RunInfo) string {
	if m.Transport == "http" {
		return "global"
	}
	switch {
	case ri.IntentID > 0:
		return fmt.Sprintf("task:%d:intent:%d", ri.TaskID, ri.IntentID)
	case ri.TaskID > 0:
		return fmt.Sprintf("task:%d:agent:%s", ri.TaskID, agentKey)
	case ri.SessionID != "":
		return "session:" + ri.SessionID
	default:
		return "" // non-pooled ephemeral test/ad-hoc run
	}
}

func (p *mcpPool) RecordDiag(serverID int64, err error, latency time.Duration) {
	if p == nil || serverID <= 0 {
		return
	}
	now := time.Now().UTC()
	healthy := err == nil
	diag := MCPDiag{
		LastCheckedAt: &now,
		LatencyMS:     latency.Milliseconds(),
		Healthy:       &healthy,
	}
	if err != nil {
		diag.LastError = err.Error()
	}
	p.mu.Lock()
	p.diag[serverID] = diag
	p.mu.Unlock()
}

func (p *mcpPool) GetDiag(serverID int64) (MCPDiag, bool) {
	if p == nil || serverID <= 0 {
		return MCPDiag{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	d, ok := p.diag[serverID]
	return d, ok
}

func (p *mcpPool) ClearDiag(serverID int64) {
	if p == nil || serverID <= 0 {
		return
	}
	p.mu.Lock()
	delete(p.diag, serverID)
	p.mu.Unlock()
}

// Invalidate closes and evicts all pooled clients for serverID.
func (p *mcpPool) Invalidate(serverID int64) {
	if p == nil {
		return
	}
	var toClose []mcpClient
	p.mu.Lock()
	for k, ent := range p.entries {
		if k.serverID == serverID {
			delete(p.entries, k)
			if ent.client != nil {
				toClose = append(toClose, ent.client)
			}
		}
	}
	p.mu.Unlock()
	for _, cl := range toClose {
		_ = cl.Close()
	}
}

// CloseAll closes and evicts every pooled MCP client.
func (p *mcpPool) CloseAll() {
	if p == nil {
		return
	}
	var toClose []mcpClient
	p.mu.Lock()
	for k, ent := range p.entries {
		delete(p.entries, k)
		if ent.client != nil {
			toClose = append(toClose, ent.client)
		}
	}
	p.mu.Unlock()
	for _, cl := range toClose {
		_ = cl.Close()
	}
}

func (p *mcpPool) acquire(ctx context.Context, m *db.MCPServer, scope string) (*pooledMCP, []actool.CoreTool, error) {
	hash := mcpConfigHash(m)
	key := mcpPoolKey{serverID: m.ID, scope: scope}

	p.mu.Lock()
	ent := p.entries[key]
	if ent != nil && ent.configHash != hash {
		delete(p.entries, key)
		stale := ent.client
		ent = nil
		p.mu.Unlock()
		if stale != nil {
			_ = stale.Close()
		}
	} else {
		p.mu.Unlock()
	}

	if ent != nil {
		ts, err := p.listEntryTools(ctx, ent)
		if err == nil {
			return ent, ts, nil
		}
		// Evict broken client and re-dial once.
		p.mu.Lock()
		if cur := p.entries[key]; cur == ent {
			delete(p.entries, key)
		}
		p.mu.Unlock()
		if ent.client != nil {
			_ = ent.client.Close()
		}
	}

	start := time.Now()
	cl, err := connectMCP(ctx, m)
	if err != nil {
		p.RecordDiag(m.ID, err, time.Since(start))
		return nil, nil, err
	}
	stateful := m.Transport != "http"
	newEnt := &pooledMCP{
		client:     cl,
		configHash: hash,
		stateful:   stateful,
	}
	ts, err := p.listEntryTools(ctx, newEnt)
	p.RecordDiag(m.ID, err, time.Since(start))
	if err != nil {
		_ = cl.Close()
		return nil, nil, err
	}

	p.mu.Lock()
	if prev := p.entries[key]; prev != nil {
		// Another goroutine raced us; reuse theirs and close ours.
		p.mu.Unlock()
		_ = cl.Close()
		tsPrev, perr := p.listEntryTools(ctx, prev)
		if perr != nil {
			return nil, nil, perr
		}
		return prev, tsPrev, nil
	}
	p.entries[key] = newEnt
	p.mu.Unlock()
	return newEnt, ts, nil
}

func (p *mcpPool) listEntryTools(ctx context.Context, ent *pooledMCP) ([]actool.CoreTool, error) {
	if !ent.stateful {
		ent.toolsMu.Lock()
		defer ent.toolsMu.Unlock()
		if len(ent.cached) > 0 {
			return append([]actool.CoreTool(nil), ent.cached...), nil
		}
		ts, err := ent.client.Tools(ctx)
		if err != nil {
			return nil, err
		}
		ent.cached = append([]actool.CoreTool(nil), ts...)
		return ts, nil
	}
	ent.callMu.Lock()
	defer ent.callMu.Unlock()
	return ent.client.Tools(ctx)
}

func sanitizeMCPToken(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		return "mcp"
	}
	return out
}

// sanitizeMCPServerNames deterministically maps each enabled MCP server ID to a
// collision-free [a-zA-Z0-9_-] token (disambiguating collisions by _<id>).
func sanitizeMCPServerNames(servers []*db.MCPServer) map[int64]string {
	enabled := make([]*db.MCPServer, 0, len(servers))
	for _, m := range servers {
		if m != nil && m.Enabled {
			enabled = append(enabled, m)
		}
	}
	sort.Slice(enabled, func(i, j int) bool { return enabled[i].ID < enabled[j].ID })
	used := map[string]bool{}
	out := make(map[int64]string, len(enabled))
	for _, m := range enabled {
		base := sanitizeMCPToken(m.Name)
		cand := base
		if used[cand] {
			cand = fmt.Sprintf("%s_%d", base, m.ID)
			for used[cand] {
				cand += "_"
			}
		}
		used[cand] = true
		out[m.ID] = cand
	}
	return out
}

// sanitizeMCPJSNames deterministically maps each enabled MCP server ID to a
// collision-free JavaScript identifier avoiding mcp root method names.
func sanitizeMCPJSNames(servers []*db.MCPServer) map[int64]string {
	enabled := make([]*db.MCPServer, 0, len(servers))
	for _, m := range servers {
		if m != nil && m.Enabled {
			enabled = append(enabled, m)
		}
	}
	sort.Slice(enabled, func(i, j int) bool { return enabled[i].ID < enabled[j].ID })
	used := map[string]bool{
		"listServers": true,
		"search":      true,
		"describe":    true,
		"call":        true,
		"then":        true,
		"catch":       true,
		"finally":     true,
		"toJSON":      true,
		"constructor": true,
		"prototype":   true,
		"__proto__":   true,
	}
	out := make(map[int64]string, len(enabled))
	for _, m := range enabled {
		base := mcpcodemode.SanitizeJSIdent(m.Name)
		cand := base
		if used[cand] {
			cand = fmt.Sprintf("%s_%d", base, m.ID)
			for used[cand] {
				cand += "_"
			}
		}
		used[cand] = true
		out[m.ID] = cand
	}
	return out
}

func sanitizeMCPToolFullName(serverName, sanitizedServer, rawFullName string) string {
	return mcpcodemode.CanonicalToolName(serverName, sanitizedServer, rawFullName)
}

type wrappedMCPTool struct {
	actool.CoreTool
	name string
	mu   *sync.Mutex
}

func (w *wrappedMCPTool) Name() string { return w.name }

func (w *wrappedMCPTool) IsReadOnly(in json.RawMessage) bool { return w.CoreTool.IsReadOnly(in) }

func (w *wrappedMCPTool) IsConcurrencySafe(in json.RawMessage) bool {
	if w.mu != nil {
		return false
	}
	return w.CoreTool.IsConcurrencySafe(in)
}

func (w *wrappedMCPTool) CheckPermissions(ctx context.Context, in json.RawMessage, pc permission.Context) permission.Decision {
	return w.CoreTool.CheckPermissions(ctx, in, pc)
}

func (w *wrappedMCPTool) Call(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	if w.mu != nil {
		w.mu.Lock()
		defer w.mu.Unlock()
	}
	return w.CoreTool.Call(ctx, in, tc)
}

// wireAgentAugment connects the PG agent_visibility table into the agent runtime:
// an agent's visible skills are loaded from the filesystem and packed into one
// Skill meta-tool; its visible stdio MCP servers are spawned and expanded to
// mcp__server__tool. skillDir is the root directory of all skill subdirectories.
// hostTools, if set, returns runtime host tools (currently the traffic tools when
// capture is on) to add to EVERY agent's base list — the DB tools table then
// filters them per-agent binding. Empty/nil → no host tools this run (capture off).
// hostToolkit, if set, reports whether this host runs an Arch/BlackArch toolkit;
// when true, pentest executors get the toolkit skill's body preloaded into their
// system prompt (see toolkitInjections). nil → never preload.
func wireAgentAugment(pg *db.DB, skillDir string, hostTools func(context.Context) ([]actool.CoreTool, map[string][]string), hostToolkit func(context.Context) bool) {
	agent.ToolAugment = func(ctx context.Context, agentKey string) ([]actool.CoreTool, agent.DeferredInfo, func()) {
		a, err := pg.GetAgentByKey(agentKey)
		if err != nil || a == nil {
			return nil, agent.DeferredInfo{}, nil
		}
		var extra []actool.CoreTool

		// --- skills: load visible skills into reg (used for the Skill meta-tool
		// and to know which MCP servers are skill-gated). ---
		var reg *skill.Registry
		if names, _ := pg.AgentSkillNames(a.ID); len(names) > 0 {
			nameSet := make(map[string]bool, len(names))
			for _, n := range names {
				nameSet[n] = true
			}
			if allReg, err := skill.LoadDir(skillDir); err == nil && allReg != nil {
				reg = skill.NewRegistry()
				for _, s := range allReg.List() {
					// match by directory name (Base of Dir), not by skill display Name
					if s.Dir != "" && nameSet[filepath.Base(s.Dir)] {
						reg.Add(s)
					}
				}
				if len(reg.List()) == 0 {
					reg = nil
				}
			}
		}
		// A server named only by a visible skill's `mcps:` is skill-gated: its tools
		// are deferred + locked (not in the global block) until that skill loads.
		gated := map[string]bool{}
		if reg != nil {
			for _, s := range reg.List() {
				for _, srv := range s.MCPs {
					gated[srv] = true
				}
			}
		}

		// Toolkit preload: when the host index reports an Arch/BlackArch toolkit,
		// pentest executors get the toolkit skill's body injected into their system
		// prompt — reliable, no Skill-selection step to miss — and the MCP servers
		// it gates are promoted to global deferred availability (names listed in
		// the system block, callable via ExecuteExtraTool from turn one).
		injected, promote := toolkitInjections(reg, a.Key, hostToolkit != nil && hostToolkit(ctx))
		ri := agent.RunInfoFrom(ctx)
		for _, sk := range injected {
			// Ledger row marking the auto-load: the metering path only covers real
			// Skill() calls, so preloaded guidance would otherwise be invisible in
			// skill_usage. Best-effort, same contract as meteredSkill.record.
			if err := pg.InsertSkillUsage(&db.SkillUsage{
				Skill: sk.Name, AgentKey: a.Key, TaskID: ri.TaskID,
				ExplorationID: ri.ExplorationID, IntentID: ri.IntentID,
				SessionID: ri.SessionID, Found: true,
			}); err != nil {
				log.Printf("[skillusage] inject: %v", err)
			}
		}

		// --- mcp: assemble visible enabled MCP servers using MCP Code Mode
		// (progressive discovery via mcp_search + sandboxed execution via mcp_exec).
		// Connections are acquired lazily on first search (if uncached) or tool call
		// via mcpPool.acquire / connectMCP, rather than spawning every MCP server
		// upfront or injecting mcp__* schemas into the prompt. ---
		var (
			ephemeralMu    sync.Mutex
			closers        []io.Closer
			ephemeralCache = map[int64][]mcpcodemode.LiveTool{}
		)
		serverTools := map[string][]string{} // canonical server name -> cached canonical tool names
		serverPrefixes := map[string]string{}
		serverSpecByName := map[string]mcpcodemode.ServerSpec{}
		serverByID := map[int64]*db.MCPServer{}
		var (
			visibleServers []mcpcodemode.ServerSpec
			globalPrefixes []string
			gatedPrefixes  = map[string]string{}
			gatedTools     = map[string]string{}
			allNames       []string // non-MCP deferred custom tools only
			globalNames    []string // non-MCP deferred custom tools only
		)
		globalSet := map[string]bool{}
		pool := mcpPoolForDB(pg)
		{
			mcpIDs, _ := pg.AgentVisible(a.ID, "mcp")
			want := idSet(mcpIDs)
			all, _ := pg.ListMCP()
			sanitizedServers := sanitizeMCPServerNames(all)
			jsServers := sanitizeMCPJSNames(all)
			for _, m := range all {
				if !m.Enabled {
					continue
				}
				directVisible := want[m.ID]
				skillGated := gated[m.Name]
				if !directVisible && !skillGated {
					continue // neither directly visible nor referenced by a visible skill
				}
				sanitizedServer := sanitizedServers[m.ID]
				if sanitizedServer == "" {
					sanitizedServer = sanitizeMCPToken(m.Name)
				}
				jsIdent := jsServers[m.ID]
				if jsIdent == "" {
					jsIdent = mcpcodemode.SanitizeJSIdent(m.Name)
				}
				prefix := "mcp__" + sanitizedServer + "__"
				unlockedByDefault := mcpGlobalVisible(directVisible, skillGated) || promote[m.Name]
				reqSkill := ""
				if !unlockedByDefault && reg != nil {
					for _, sk := range reg.List() {
						if contains(sk.MCPs, m.Name) {
							reqSkill = sk.Name
							break
						}
					}
				}
				srvSpec := mcpcodemode.ServerSpec{
					ID:            m.ID,
					Name:          m.Name,
					SanitizedName: sanitizedServer,
					JSIdent:       jsIdent,
					Transport:     m.Transport,
					DirectVisible: directVisible || promote[m.Name],
					SkillGated:    skillGated,
					RequiredSkill: reqSkill,
				}
				detailed, _ := pg.MCPToolsDetailed(m.ID)
				cachedSpecs := make([]mcpcodemode.ToolSpec, 0, len(detailed))
				for _, dt := range detailed {
					tspec := mcpcodemode.BuildToolSpec(srvSpec, dt.Name, dt.Description, dt.Schema, false)
					cachedSpecs = append(cachedSpecs, tspec)
					serverTools[m.Name] = append(serverTools[m.Name], tspec.CanonicalName)
					if !unlockedByDefault && reqSkill != "" {
						gatedTools[tspec.CanonicalName] = reqSkill
					}
				}
				srvSpec.CachedTools = cachedSpecs
				visibleServers = append(visibleServers, srvSpec)
				serverByID[m.ID] = m
				serverPrefixes[m.Name] = prefix
				serverSpecByName[m.Name] = srvSpec
				if unlockedByDefault {
					globalPrefixes = append(globalPrefixes, prefix)
				} else if reqSkill != "" {
					gatedPrefixes[prefix] = reqSkill
				}
			}
		}

		// Shared call-gate: directly-visible (and promoted toolkit) MCP servers are
		// unlocked from session start; skill-gated ones stay locked until their skill
		// loads (or replayed from history — C2).
		unlock := actool.NewUnlockSet(globalNames...)
		unlock.AddPrefix(globalPrefixes...)
		for prefix, sk := range gatedPrefixes {
			unlock.SetPrefixSkillGate(prefix, sk)
		}
		for tn, sk := range gatedTools {
			unlock.SetSkillGate(tn, sk)
		}
		unlockSkill := newUnlockSkillWithPrefixes(reg, serverTools, serverPrefixes, unlock)

		// Skill meta-tool: on load, unlock the skill's MCPs and reveal their Code Mode
		// namespaces (or any non-MCP deferred tools).
		if reg != nil {
			reg.OnInvoke = func(s skill.Skill) string {
				unlockSkill(s.Name)
				var unlockedServers []string
				for _, srv := range s.MCPs {
					if spec, ok := serverSpecByName[srv]; ok {
						unlockedServers = append(unlockedServers, fmt.Sprintf("- %s (js: mcp.%s) — now unlocked; use mcp_search(server=%q) and mcp_exec", spec.Name, spec.JSIdent, spec.Name))
					}
				}
				var parts []string
				if len(unlockedServers) > 0 {
					parts = append(parts, "<mcp-servers-unlocked>\n"+strings.Join(unlockedServers, "\n")+"\n</mcp-servers-unlocked>")
				}
				var reveal []string
				for _, srv := range s.MCPs {
					for _, n := range serverTools[srv] {
						if !strings.HasPrefix(n, "mcp__") && !globalSet[n] {
							reveal = append(reveal, n)
						}
					}
				}
				if b := actool.RenderDeferredToolsBlock(reveal); b != "" {
					parts = append(parts, b)
				}
				return strings.Join(parts, "\n")
			}
			// Attribution for the usage ledger: ToolAugment only gets (ctx, agentKey),
			// so the run's task/session ids ride in on the ctx (agent.RunInfo). Read it
			// once here — this closure is rebuilt per run, so the captured value always
			// belongs to this run.
			extra = append(extra, meterSkillTool(reg.Tool(), pg, reg, a.Key, ri))
		}

		var mcpBlock string
		if len(visibleServers) > 0 {
			acquireFn := func(actx context.Context, srv mcpcodemode.ServerSpec) ([]mcpcodemode.LiveTool, error) {
				m := serverByID[srv.ID]
				if m == nil {
					return nil, fmt.Errorf("unknown MCP server %q", srv.Name)
				}
				scope := mcpScopeKey(m, a.Key, ri)
				if scope == "" {
					ephemeralMu.Lock()
					if cached, ok := ephemeralCache[m.ID]; ok {
						ephemeralMu.Unlock()
						return cached, nil
					}
					ephemeralMu.Unlock()

					start := time.Now()
					cl, cerr := connectMCP(actx, m)
					if cerr != nil {
						pool.RecordDiag(m.ID, cerr, time.Since(start))
						return nil, cerr
					}
					ts, terr := cl.Tools(actx)
					pool.RecordDiag(m.ID, terr, time.Since(start))
					if terr != nil {
						_ = cl.Close()
						return nil, terr
					}
					var mu *sync.Mutex
					if m.Transport != "http" {
						mu = &sync.Mutex{}
					}
					live := wrapLiveMCPTools(pg, m, srv, ts, mu)

					ephemeralMu.Lock()
					if cached, ok := ephemeralCache[m.ID]; ok {
						ephemeralMu.Unlock()
						_ = cl.Close()
						return cached, nil
					}
					closers = append(closers, cl)
					ephemeralCache[m.ID] = live
					ephemeralMu.Unlock()

					if len(srv.CachedTools) == 0 {
						cacheDiscoveredMCPTools(pg, m.ID, ts)
					}
					return live, nil
				}

				ent, ts, err := pool.acquire(actx, m, scope)
				if err != nil {
					return nil, err
				}
				var mu *sync.Mutex
				if ent.stateful {
					mu = &ent.callMu
				}
				if len(srv.CachedTools) == 0 {
					cacheDiscoveredMCPTools(pg, m.ID, ts)
				}
				return wrapLiveMCPTools(pg, m, srv, ts, mu), nil
			}

			rt := mcpcodemode.NewRuntime(mcpcodemode.Config{
				Servers:      visibleServers,
				Unlock:       unlock,
				Hooks:        agent.ToolHooksFrom(ctx),
				AcquireTools: acquireFn,
			})
			extra = append(extra, rt.SearchTool(), rt.ExecTool())
			mcpBlock = mcpcodemode.RenderMCPCodeModeBlock(visibleServers, unlock)
		}

		// host tools (traffic / orchestration / custom) — added to every agent's base;
		// ToolResolve then keeps them only for agents the tool is bound to. Custom
		// tools flagged deferred contribute their names to the deferred wiring so
		// their schema is withheld (SearchExtraTools/ExecuteExtraTool).
		if hostTools != nil {
			ht, deferredBinds := hostTools(ctx)
			extra = append(extra, ht...)
			for name, boundAgents := range deferredBinds {
				if !contains(boundAgents, a.Key) {
					continue // only defer names this agent is actually bound to
				}
				allNames = append(allNames, name)       // schema withheld from the prompt
				globalNames = append(globalNames, name) // advertised in the deferred block
				globalSet[name] = true
				if unlock != nil {
					unlock.Add(name) // global deferred → callable from the start
				}
			}
		}

		cleanup := func() {
			ephemeralMu.Lock()
			toClose := append([]io.Closer(nil), closers...)
			closers = nil
			ephemeralCache = map[int64][]mcpcodemode.LiveTool{}
			ephemeralMu.Unlock()
			for _, c := range toClose {
				_ = c.Close()
			}
		}
		var outUnlock *actool.UnlockSet
		if len(visibleServers) > 0 || len(allNames) > 0 {
			outUnlock = unlock
		}
		def := agent.DeferredInfo{
			MCPBlock:     mcpBlock,
			Deferred:     allNames,
			GlobalNames:  globalNames,
			Unlock:       outUnlock,
			UnlockSkill:  unlockSkill,
			InjectSkills: injected,
		}
		return extra, def, cleanup
	}
}

// toolkitSkillDirs are the directory-name keys of skills eligible for prompt
// preload — today only the bundled BlackArch toolkit. Keyed on the directory
// base, same as agent_skill_visibility.skill_name.
var toolkitSkillDirs = map[string]bool{"blackarch-toolkit": true}

// toolkitExecutorKeys are the agents that actually run host commands and so get
// the injected toolkit guidance. Planner/mainagent are excluded on purpose —
// they don't run Bash, so the body would only burn context.
var toolkitExecutorKeys = map[string]bool{"worker": true, "pentest": true, "retester": true}

// toolkitInjections selects the visible skills whose instruction bodies are
// injected into the agent's system prompt as code-owned guidance (appended after
// hostToolingSpec), plus the set of MCP server names those skills gate — the
// servers promoted to global deferred availability because the guidance is
// always present. applies is the host-index verdict (Arch/BlackArch toolkit);
// nil reg or a non-executor agent yields nothing.
func toolkitInjections(reg *skill.Registry, agentKey string, applies bool) ([]agent.InjectedSkill, map[string]bool) {
	if !applies || reg == nil || !toolkitExecutorKeys[agentKey] {
		return nil, nil
	}
	var injected []agent.InjectedSkill
	promote := map[string]bool{}
	for _, s := range reg.List() {
		if !toolkitSkillDirs[filepath.Base(s.Dir)] && !toolkitSkillDirs[s.Name] {
			continue
		}
		name := s.Name
		if s.Dir != "" {
			name = filepath.Base(s.Dir)
		}
		injected = append(injected, agent.InjectedSkill{
			Name: name,
			Body: strings.ReplaceAll(s.Instructions, "${SKILL_DIR}", s.Dir),
		})
		for _, srv := range s.MCPs {
			promote[srv] = true
		}
	}
	return injected, promote
}

// newUnlockSkill returns the skill→MCP unlock function: loading a skill adds
// the deferred tool names of every server its `mcps:` declares to the session's
// shared UnlockSet. reg nil → no-op.
func newUnlockSkill(reg *skill.Registry, serverTools map[string][]string, unlock *actool.UnlockSet) func(string) {
	return newUnlockSkillWithPrefixes(reg, serverTools, nil, unlock)
}

func newUnlockSkillWithPrefixes(reg *skill.Registry, serverTools map[string][]string, serverPrefixes map[string]string, unlock *actool.UnlockSet) func(string) {
	return func(skillName string) {
		if reg == nil || unlock == nil {
			return
		}
		if s, ok := reg.Get(skillName); ok {
			for _, srv := range s.MCPs {
				if p := serverPrefixes[srv]; p != "" {
					unlock.AddPrefix(p)
				}
				unlock.Add(serverTools[srv]...)
			}
		}
	}
}

func wrapLiveMCPTools(pg *db.DB, m *db.MCPServer, srv mcpcodemode.ServerSpec, ts []actool.CoreTool, mu *sync.Mutex) []mcpcodemode.LiveTool {
	seen := map[string]bool{}
	out := make([]mcpcodemode.LiveTool, 0, len(ts))
	for _, t := range ts {
		var schemaJSON json.RawMessage
		if s := t.InputSchema(); len(s) > 0 {
			if raw, err := json.Marshal(s); err == nil {
				schemaJSON = raw
			}
		}
		spec := mcpcodemode.BuildToolSpec(srv, t.Name(), t.Description(), schemaJSON, t.IsReadOnly(nil))
		if seen[spec.CanonicalName] {
			continue
		}
		seen[spec.CanonicalName] = true
		wrapped := &wrappedMCPTool{CoreTool: t, name: spec.CanonicalName, mu: mu}
		final := agent.GuardPanic(wrapVPNTool(pg, wrapped))
		out = append(out, mcpcodemode.LiveTool{Spec: spec, Tool: final})
	}
	return out
}

func cacheDiscoveredMCPTools(pg *db.DB, serverID int64, ts []actool.CoreTool) {
	if pg == nil || serverID <= 0 {
		return
	}
	tools := make([]db.MCPTool, 0, len(ts))
	for _, t := range ts {
		var schemaJSON json.RawMessage
		if s := t.InputSchema(); len(s) > 0 {
			if raw, err := json.Marshal(s); err == nil {
				schemaJSON = raw
			}
		}
		if len(schemaJSON) == 0 {
			schemaJSON = json.RawMessage(`{}`)
		}
		tools = append(tools, db.MCPTool{
			Name:        t.Name(),
			Description: t.Description(),
			Schema:      schemaJSON,
		})
	}
	_ = pg.SaveMCPTools(serverID, tools)
}

func mcpGlobalVisible(directVisible, _ bool) bool {
	return directVisible
}

func idSet(ids []int64) map[int64]bool {
	m := make(map[int64]bool, len(ids))
	for _, id := range ids {
		m[id] = true
	}
	return m
}

// seedPrompts writes each built-in agent's code-default prompt body into
// agent_prompts on startup — first-insert only (SeedPromptIfEmpty is a no-op once
// any version exists), so the DB becomes the authoritative editable source while
// user edits survive restarts. Runs after seedBuiltins has created the agent rows.
func seedPrompts(pg *db.DB) {
	for key, tmpl := range agent.BuiltinPromptSeeds() {
		a, err := pg.GetAgentByKey(key)
		if err != nil || a == nil {
			log.Printf(locale.Text(locale.ServerDefault(), "[prompts] Skipping seed %s: agent not found (%v)"), key, err)
			continue
		}
		if err := pg.SeedPromptIfEmpty(a.ID, tmpl); err != nil {
			log.Printf(locale.Text(locale.ServerDefault(), "[prompts] Could not seed %s: %v"), key, err)
		}
	}
}

// wireTools seeds the built-in tool catalog (idempotent, first-insert only so page
// edits survive restart) and wires the DB tools table into the agent runtime: at
// tool-assembly time each built-in tool is filtered by its agent binding / enabled
// flag and, if kept, wrapped so the model sees the DB-overridden description/schema
// and default arguments are injected. MCP/skill/host tools have no row and pass through.
func wireTools(pg *db.DB, domainReg map[string]actool.CoreTool, metadata ...map[string]map[locale.Lang]actool.CoreTool) {
	var localized map[string]map[locale.Lang]actool.CoreTool
	if len(metadata) > 0 {
		localized = metadata[0]
	}
	agent.FindingTrafficBindingEnabled = func() bool { return pg.GetBool(settingAgentTrafficBinding, false) }
	agent.WrapTool = func(t actool.CoreTool) actool.CoreTool { return wrapVPNTool(pg, t) }
	// Seed the built-in domain tools (first-insert only; DO NOTHING preserves edits).
	// No startup prune: rows we didn't seed are left alone so future user-defined
	// custom tools (system=false, added via the UI) survive restarts.
	for _, s := range agent.BuiltinToolSeeds() {
		schema, _ := json.Marshal(s.Schema)
		agents, _ := json.Marshal(s.Agents)
		if err := pg.SeedTool(s.Key, s.Desc, schema, agents); err != nil {
			log.Printf(locale.Text(locale.ServerDefault(), "[tools] Could not seed %s: %v"), s.Key, err)
		}
	}
	// Seed the traffic host tools so they're bindable per-agent like built-ins.
	// Default binding = worker (preserves prior behavior). Their runtime availability
	// is still gated by the global capture switch (hostTools() returns them only when
	// capture is on), so an off-capture binding simply never surfaces the tool.
	trafficAgents, _ := json.Marshal([]string{"worker"})
	for _, t := range traffic.SeedToolMetas() {
		schema, _ := json.Marshal(t.InputSchema())
		if err := pg.SeedTool(t.Name(), t.Description(), schema, trafficAgents); err != nil {
			log.Printf(locale.Text(locale.ServerDefault(), "[tools] Could not seed %s: %v"), t.Name(), err)
		}
	}
	// bashInteractiveShellNote is appended to Bash's description ONLY for agents whose
	// interactive_shell is on, so Bash points at shell_open for interactive programs
	// without ever referencing a tool that isn't injected (§14.1/§14.2).
	const bashInteractiveShellNote = "\n\nPrograms requiring interactive input (msfconsole, interactive ssh, mysql/psql/python REPLs, password or yes/no prompts, nc reverse shells) must use shell_open, not Bash, which has no stdin and can hang. Close with shell_close. Keep using Bash for one-shot noninteractive commands."
	agent.ToolResolve = func(ctx context.Context, agentKey string, tools []actool.CoreTool) []actool.CoreTool {
		rows, err := pg.ListTools()
		if err != nil {
			log.Printf(locale.Text(locale.ServerDefault(), "[tools] Could not read tool registry; retaining code defaults: %v"), err)
			return tools
		}
		byKey := make(map[string]*db.Tool, len(rows))
		for _, t := range rows {
			byKey[t.Key] = t
		}
		runInfo := agent.RunInfoFrom(ctx)
		resolve := func(t actool.CoreTool, row *db.Tool) actool.CoreTool {
			var schema map[string]any
			if len(row.Schema) > 0 {
				_ = json.Unmarshal(row.Schema, &schema)
			}
			// Exact prior-stock schemas (e.g. the bare add_intent intents.items) resolve
			// to the corrected current stock schema; customized rows pass through untouched.
			schema = agent.ResolveLegacyStockSchema(t.Name(), schema, t.InputSchema())
			prepared := agent.DecorateTool(t, row.Description, schema)
			if row.System {
				prepared = translatedToolMetadata(prepared, localized[row.Key], locale.FromContext(ctx))
			}
			return meterTool(prepared, pg, row.Key, agentKey, runInfo)
		}
		out := tools[:0:0]
		for _, t := range tools {
			row, known := byKey[t.Name()]
			if !known { // MCP/skill/host tool: no row → pass through with VPN guard if applicable
				out = append(out, wrapVPNTool(pg, t))
				continue
			}
			if !row.Enabled || !contains(row.Agents, agentKey) {
				continue // disabled globally or not bound to this agent → drop
			}
			out = append(out, wrapVPNTool(pg, resolve(t, row)))
		}
		// inject: domain tools bound to this agent in the DB but absent from the
		// incoming list. Covers agents (Auto, custom) whose base only has DefaultTools
		// and therefore never includes ToolSet-backed domain tools. Per-task instances
		// in the base always win: inList is built from the original incoming list so a
		// worker's own upsert_asset is never shadowed by the server-level registry copy.
		if len(domainReg) > 0 {
			inList := make(map[string]bool, len(tools))
			for _, t := range tools {
				inList[t.Name()] = true
			}
			for _, row := range rows {
				if row.Kind == "shell" || !row.Enabled || !contains(row.Agents, agentKey) || inList[row.Key] {
					continue
				}
				inst, ok := domainReg[row.Key]
				if !ok {
					continue // not a domain tool; custom/host tools are injected via hostTools()
				}
				out = append(out, wrapVPNTool(pg, resolve(inst, row)))
			}
		}
		// shell hints: user-defined kind="shell" tools are not callable — they are
		// environment declarations that tell the model which command-line tools are
		// installed. Collect the ones bound to this agent and append to Bash's description.
		var shellHints []string
		for _, row := range rows {
			if row.Kind == "shell" && row.Enabled && contains(row.Agents, agentKey) {
				shellHints = append(shellHints, "- "+row.Key+": "+row.Description)
			}
		}
		if len(shellHints) > 0 {
			note := locale.Text(locale.ServerDefault(), "\n\nThese tools are installed in this Bash environment. They are inventory hints, not separate callable tools; invoke the binary through Bash/shell commands:\n") + strings.Join(shellHints, "\n")
			for i, t := range out {
				if t.Name() == "Bash" {
					out[i] = agent.DecorateTool(t, t.Description()+note, t.InputSchema())
					break
				}
			}
		}
		// interactive shell: gated purely by the agent's interactive_shell flag (like
		// web_search), NOT by tools-table binding. When on, inject the 5 shell_* tools
		// and COUPLE the Bash description addendum so it points at shell_open — and never
		// dangles when off. See the interactive-shell design document, section 14.2.
		if !actool.InteractiveShellDisabled() {
			if a, err := pg.GetAgentByKey(agentKey); err == nil && a != nil && a.InteractiveShell {
				out = append(out, actool.ShellSessionTools()...)
				for i, t := range out {
					if t.Name() == "Bash" {
						out[i] = agent.DecorateTool(t, t.Description()+locale.Text(locale.FromContext(ctx), bashInteractiveShellNote), t.InputSchema())
						break
					}
				}
			}
		}
		return out
	}
}

func contains(ss []string, v string) bool {
	for _, s := range ss {
		if s == v {
			return true
		}
	}
	return false
}

// buildDomainReg builds a name→CoreTool registry from a server-level ToolSet
// (real AssetStore, nil ExplorationStore, taskID=0). Used by ToolResolve to inject
// domain tools into agents (Auto, custom) that don't own a per-task ToolSet.
// nil as → returns nil (no injection, graceful degradation).
//
// The nil ExplorationStore is deliberate — these instances are task-less by
// construction — so every tool here must tolerate it. Asset/company tools do
// (they only need the AssetStore); the exploration-graph tools refuse with a
// clear message via ToolSet.needExploration. Binding one of them to a task-less
// agent in the tools table is therefore a useless tool, not a crash.
func buildDomainReg(as *db.AssetStore) map[string]actool.CoreTool {
	if as == nil {
		return nil
	}
	serverTS := agent.NewToolSet(nil, "")
	serverTS.SetAssetStore(as, as.Companies())
	reg := make(map[string]actool.CoreTool)
	for _, t := range serverTS.AllDomainTools() {
		// list_untested_assets requires an active per-task ToolSet (taskID > 0
		// and ExplorationStore) and is also explicitly stripped by DropCoverageTools
		// when coverage_enabled is false. Never re-inject a task-less copy here.
		if t.Name() == "list_untested_assets" {
			continue
		}
		reg[t.Name()] = t
	}
	return reg
}

func jsonStrSlice(raw json.RawMessage) []string {
	var out []string
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

func jsonStrMap(raw json.RawMessage) map[string]string {
	out := map[string]string{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}
