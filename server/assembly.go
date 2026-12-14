package server

import (
	"context"
	"encoding/json"
	"github.com/aozerbe/latticeops/locale"
	"io"
	"log"
	"path/filepath"
	"strings"

	"github.com/Autumn-27/norma/skill"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/traffic"
)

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

		// --- mcp: connect enabled servers that are directly visible to this agent
		// OR referenced by a visible skill's mcps field. Directly-visible MCPs are
		// always global (unlocked from session start). MCPs that are only referenced
		// by a visible skill remain skill-gated until that skill is invoked.
		var closers []io.Closer
		serverTools := map[string][]string{} // server name → its tool names
		var allNames, globalNames []string
		globalSet := map[string]bool{}
		{
			mcpIDs, _ := pg.AgentVisible(a.ID, "mcp")
			want := idSet(mcpIDs)
			all, _ := pg.ListMCP()
			for _, m := range all {
				if !m.Enabled {
					continue
				}
				directVisible := want[m.ID]
				skillGated := gated[m.Name]
				if !directVisible && !skillGated {
					continue // neither directly visible nor referenced by a visible skill
				}
				cl, err := connectMCP(ctx, m)
				if err != nil {
					log.Printf(locale.Text(locale.ServerDefault(), "[mcp] Connection to %s failed: %v"), m.Name, err)
					continue
				}
				closers = append(closers, cl)
				ts, err := cl.Tools(ctx)
				if err != nil {
					log.Printf(locale.Text(locale.ServerDefault(), "[mcp] %s tools/list failed: %v"), m.Name, err)
					continue
				}
				for _, t := range ts {
					extra = append(extra, t)
					allNames = append(allNames, t.Name())
					serverTools[m.Name] = append(serverTools[m.Name], t.Name())
					if mcpGlobalVisible(directVisible, skillGated) || promote[m.Name] {
						// directly visible (or promoted by an injected toolkit skill)
						// → available from session start, even if a skill also references it
						globalNames = append(globalNames, t.Name())
						globalSet[t.Name()] = true
					}
					// skill-only tools stay out of globalNames; unlocked via unlockSkill()
				}
			}
		}

		// Shared call-gate: global MCP tools are unlocked from the start; skill-gated
		// ones are unlocked when their skill loads (or replayed from history — C2).
		unlock := actool.NewUnlockSet(globalNames...)
		unlockSkill := newUnlockSkill(reg, serverTools, unlock)

		// Skill meta-tool: on load, unlock the skill's MCPs and reveal their names
		// (the ones not already in the global block).
		if reg != nil {
			reg.OnInvoke = func(s skill.Skill) string {
				unlockSkill(s.Name)
				var reveal []string
				for _, srv := range s.MCPs {
					for _, n := range serverTools[srv] {
						if !globalSet[n] {
							reveal = append(reveal, n)
						}
					}
				}
				return actool.RenderDeferredToolsBlock(reveal)
			}
			// Attribution for the usage ledger: ToolAugment only gets (ctx, agentKey),
			// so the run's task/session ids ride in on the ctx (agent.RunInfo). Read it
			// once here — this closure is rebuilt per run, so the captured value always
			// belongs to this run.
			extra = append(extra, meterSkillTool(reg.Tool(), pg, reg, a.Key, ri))
		}

		// host tools (traffic / orchestration / custom) — added to every agent's base;
		// ToolResolve then keeps them only for agents the tool is bound to. Custom
		// tools flagged deferred contribute their names to the deferred wiring so
		// their schema is withheld (SearchExtraTools/ExecuteExtraTool), same as MCP.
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
			for _, c := range closers {
				_ = c.Close()
			}
		}
		def := agent.DeferredInfo{
			Deferred:     allNames,
			GlobalNames:  globalNames,
			Unlock:       unlock,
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
	return func(skillName string) {
		if reg == nil {
			return
		}
		if s, ok := reg.Get(skillName); ok {
			for _, srv := range s.MCPs {
				unlock.Add(serverTools[srv]...)
			}
		}
	}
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
			if !known { // MCP/skill/host tool: no row → untouched
				out = append(out, t)
				continue
			}
			if !row.Enabled || !contains(row.Agents, agentKey) {
				continue // disabled globally or not bound to this agent → drop
			}
			out = append(out, resolve(t, row))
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
				out = append(out, resolve(inst, row))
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
