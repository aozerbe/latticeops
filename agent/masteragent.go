package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/guard"
	"github.com/aozerbe/latticeops/intercept"
	"github.com/aozerbe/latticeops/locale"
)

// MasterStreamCallbacks delivers live incremental deltas, tool lifecycle
// events, and coalesced DB activity records from a MasterAgent run.
type MasterStreamCallbacks struct {
	OnDelta      func(text string)
	OnToolStart  func(toolUseID, tool string, input json.RawMessage)
	OnToolResult func(toolUseID, tool, output string, isError bool, durationMs int64)
	OnActivity   func(act db.Activity)
}

// MasterAgent drives the authorized local operator control plane behind /master.
type MasterAgent struct {
	nativeOllamaFn func() bool
	prov           llm.Provider
	model          string
	workDir        string
	tx             *transcript.Store
	window         int
	proxyAddr      string
	proxyCACert    string
	webSearch      WebSearchOpts
	guard          *guard.Guard
	nonStreamingFn func() bool
	noaEnabledFn   func() bool
	maxTokensFn    func() int
}

// NewMasterAgent constructs a MasterAgent backed by prov/model, rooted at workDir.
func NewMasterAgent(prov llm.Provider, model, workDir string, tx *transcript.Store, window int) *MasterAgent {
	return &MasterAgent{prov: prov, model: model, workDir: workDir, tx: tx, window: window}
}

func (m *MasterAgent) SetNativeOllamaResolver(fn func() bool) { m.nativeOllamaFn = fn }
func (m *MasterAgent) SetNonStreaming(fn func() bool)         { m.nonStreamingFn = fn }
func (m *MasterAgent) SetNoaEnabled(fn func() bool)           { m.noaEnabledFn = fn }
func (m *MasterAgent) SetMaxTokens(fn func() int)             { m.maxTokensFn = fn }
func (m *MasterAgent) SetProxy(addr, caCert string)           { m.proxyAddr, m.proxyCACert = addr, caCert }
func (m *MasterAgent) SetWebSearch(o WebSearchOpts)           { m.webSearch = o }
func (m *MasterAgent) SetGuard(g *guard.Guard)                { m.guard = g }

func (m *MasterAgent) nonStreaming() bool { return m.nonStreamingFn != nil && m.nonStreamingFn() }

func (m *MasterAgent) maxTokens() int {
	if m.maxTokensFn == nil {
		return 0
	}
	return m.maxTokensFn()
}

type masterVars struct {
	ContextTaskID string
	DataDir       string
	Now           string
	TaskKind      string
	SourceDir     string
	WorkspacePath string
}

func masterSystem(dataDir, workDir string, contextTaskID *int64, langs ...locale.Lang) string {
	return masterSystemWithContext(TaskContext{}, dataDir, workDir, contextTaskID, langs...)
}

func masterSystemWithContext(tc TaskContext, dataDir, workDir string, contextTaskID *int64, langs ...locale.Lang) string {
	ctxTask := "none"
	if contextTaskID != nil && *contextTaskID > 0 {
		ctxTask = fmt.Sprintf("%d", *contextTaskID)
	}
	system := renderSystem("master", MasterAgentDefaultPrompt, masterVars{
		ContextTaskID: ctxTask,
		DataDir:       dataDir,
		Now:           nowStr(),
		TaskKind:      tc.TaskKind,
		SourceDir:     tc.SourceDir,
		WorkspacePath: tc.WorkspacePath,
	}, langs...)
	var b strings.Builder
	b.WriteString(system)
	if contextTaskID != nil && *contextTaskID > 0 {
		fmt.Fprintf(&b, "\n\n**Active session task context**: Task #%d is attached to this session. Prefer inspecting or acting on Task #%d when the operator refers to \"this task\" or omits a task_id.", *contextTaskID, *contextTaskID)
	}
	b.WriteString(renderTaskWorkspaceContext(tc, dataDir, langs...))
	fmt.Fprintf(&b, "\n\n**Workspace & scratch directory**: Default working directory is %s (under LatticeOps data root %s). Store session scratch files inside %s. When staging target binaries, archives, or source code for a new task's source_dir, place them under %s/workspaces/<slug>/ (NOT inside %s) and pass source_dir as \"workspaces/<slug>\" (relative to %s, the shared LatticeOps workspace root).", workDir, dataDir, workDir, dataDir, workDir, dataDir)
	return b.String()
}

// Run executes one Master Agent turn, persisting transcript history under
// "master-<sessionID>", executing Master control-plane + SDK tools, and
// streaming real-time callbacks.
func (m *MasterAgent) Run(
	ctx context.Context,
	sessionID string,
	contextTaskID *int64,
	extraTools []actool.CoreTool,
	message string,
	maxTurns int,
	maxDuration time.Duration,
	webSearch bool,
	cb MasterStreamCallbacks,
) (string, error) {
	ws := m.webSearch
	if !webSearch {
		ws.Enabled = false
	}

	rootDir := strings.TrimSpace(m.workDir)
	if rootDir == "" {
		rootDir = filepath.Join(os.TempDir(), "latticeops-master")
	}
	sessionWorkDir := filepath.Join(rootDir, "master", sessionID)
	if err := os.MkdirAll(sessionWorkDir, 0o755); err != nil {
		// Fall back to a writable temp scratch directory if rootDir is read-only.
		sessionWorkDir = filepath.Join(os.TempDir(), "latticeops-master", sessionID)
		_ = os.MkdirAll(sessionWorkDir, 0o755)
	}
	ctx = intercept.WithReviewWorkingDirectory(ctx, sessionWorkDir)

	base := make([]actool.CoreTool, 0, len(extraTools)+10)
	base = append(base, extraTools...)
	base = append(base, actool.DefaultTools()...)

	toolWrap := resolveToolWrap(ctx)
	runInfo := RunInfo{SessionID: "master-" + sessionID, ToolWrap: toolWrap}
	if contextTaskID != nil && *contextTaskID > 0 {
		runInfo.TaskID = *contextTaskID
	}
	ctx = WithRunInfo(ctx, runInfo)
	if m.guard != nil {
		ctx = WithToolHooks(ctx, m.guard.Hooks())
	}
	tools, def, cleanup := AugmentTools(ctx, "master", base)
	defer cleanup()

	system, boundary := deferredSystem(masterSystemWithContext(TaskContextFrom(ctx), rootDir, sessionWorkDir, contextTaskID, locale.FromContext(ctx)), def)
	opts := agentcore.Options{
		Provider:              m.prov,
		SystemPrompt:          append(system, outputLanguageInstruction(locale.FromContext(ctx))),
		DynamicBoundary:       boundary,
		Tools:                 tools,
		ToolWrap:              toolWrap,
		DeferredTools:         def.Deferred,
		UnlockSet:             def.Unlock,
		PermissionMode:        permission.ModeBypass,
		EnableWebFetch:        true,
		WebFetchProxy:         m.proxyAddr,
		WebFetchCACert:        m.proxyCACert,
		EnableWebSearch:       ws.Enabled,
		WebSearchBackend:      ws.Backend,
		BraveSearchAPIKey:     ws.BraveKey,
		TavilySearchAPIKey:    ws.TavilyKey,
		DeepSeekSearchBaseURL: ws.DeepSeekBaseURL,
		DeepSeekSearchAPIKey:  ws.DeepSeekAPIKey,
		DeepSeekSearchModel:   ws.DeepSeekModel,
		WebSearchProxy:        ws.Proxy,
		BashEnv:               proxyEnv(m.proxyAddr, m.proxyCACert),
		WorkingDir:            sessionWorkDir,
		MaxTurns:              maxTurns,
		MaxDuration:           maxDuration,
		Compaction:            compactionConfig(m.window),
		Todos:                 actool.NewTodoStore(),
		ToolOutputDir:         filepath.Join(sessionWorkDir, "cmd-output"),
		Settlement:            wrapupSettlement("master", nil, locale.FromContext(ctx)),
		NonStreaming:          m.nonStreaming(),
		MaxTokens:             m.maxTokens(),
	}
	if m.guard != nil {
		opts.Hooks = m.guard.Hooks()
	}
	transcriptID := "master-" + sessionID
	if m.tx != nil {
		opts.Transcript = m.tx
		opts.SessionID = transcriptID
	}
	secureWebSearch(&opts, ws.PolicyResolver, ws.DeepSeekMeter)
	if err := bindChatRunOptions(ctx, &opts); err != nil {
		return "", err
	}
	applyRuntimePolicy(&opts, RuntimePolicy{
		NativeOllama:  m.nativeOllamaFn != nil && m.nativeOllamaFn(),
		ContextWindow: m.window,
	})
	noaSessionState := enableNoa(&opts, m.noaEnabledFn, rootDir, chatNoaSession(ctx, transcriptID), noaWarn(transcriptID))
	ctx = attachChatContext(ctx, &opts, def, noaSessionState)
	ctx = attachSideCapture(ctx, &opts)

	s := newOwnedSession(ctx, opts)
	defer s.Close()
	if m.tx != nil {
		if err := s.Resume(opts.SessionID); err != nil {
			return "", err
		}
	}
	seedUnlockFromHistory(s.Messages(), def.UnlockSkill)

	toolStartTimes := map[string]time.Time{}
	toolNames := map[string]string{}
	observer := func(ev harness.Event) {
		switch ev.Kind {
		case harness.KindText:
			if ev.Text != "" && cb.OnDelta != nil {
				cb.OnDelta(ev.Text)
			}
		case harness.KindToolUse:
			if ev.ToolUse != nil {
				toolStartTimes[ev.ToolUse.ID] = time.Now()
				toolNames[ev.ToolUse.ID] = ev.ToolUse.Name
				if cb.OnToolStart != nil {
					cb.OnToolStart(ev.ToolUse.ID, ev.ToolUse.Name, ev.ToolUse.Input)
				}
			}
		case harness.KindToolResult:
			if ev.ToolResult != nil {
				var durMs int64
				if started, ok := toolStartTimes[ev.ToolResult.ToolUseID]; ok {
					durMs = time.Since(started).Milliseconds()
					delete(toolStartTimes, ev.ToolResult.ToolUseID)
				}
				name := toolNames[ev.ToolResult.ToolUseID]
				if cb.OnToolResult != nil {
					cb.OnToolResult(ev.ToolResult.ToolUseID, name, blocksText(ev.ToolResult.Content), ev.ToolResult.IsError, durMs)
				}
			}
		}
	}

	text, _, err := captureRunSession(ctx, s, message, func(r db.Activity) {
		if cb.OnActivity != nil {
			r.Worker = "master"
			cb.OnActivity(r)
		}
	}, observer)
	return text, err
}
