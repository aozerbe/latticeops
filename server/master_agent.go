package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/locale"
	"github.com/gorilla/websocket"
)

const (
	maxMasterSessionEvents = 1000
	defaultMasterTitle     = "Master Session"
)

// masterStreamEvent mirrors web/src/lib/types.ts MasterStreamEvent.
type masterStreamEvent struct {
	Type      string          `json:"type"`
	ID        int64           `json:"id,omitempty"`
	SessionID int64           `json:"session_id,omitempty"`
	RunID     string          `json:"run_id,omitempty"`
	Status    string          `json:"status,omitempty"`
	RunStatus string          `json:"run_status,omitempty"`
	Running   *bool           `json:"running,omitempty"`
	Delta     string          `json:"delta,omitempty"`
	Text      string          `json:"text,omitempty"`
	Content   string          `json:"content,omitempty"`
	Tool      string          `json:"tool,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Args      json.RawMessage `json:"args,omitempty"`
	Output    string          `json:"output,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
	Duration  int64           `json:"duration_ms,omitempty"`
	Error     string          `json:"error,omitempty"`
	Message   string          `json:"message,omitempty"`
	TS        string          `json:"ts,omitempty"`
}

type masterSessionStream struct {
	running     bool
	activeRunID string
	runStatus   string
	cancel      context.CancelCauseFunc
	done        chan struct{}
	events      []masterStreamEvent
	subs        map[chan masterStreamEvent]struct{}
}

type masterHub struct {
	mu       sync.Mutex
	seq      int64
	sessions map[int64]*masterSessionStream
}

func newMasterHub() *masterHub {
	return &masterHub{
		sessions: map[int64]*masterSessionStream{},
	}
}

func (s *Server) ensureMasterHub() *masterHub {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if s.master == nil {
		s.master = newMasterHub()
	}
	return s.master
}

func (h *masterHub) streamLocked(sessionID int64) *masterSessionStream {
	st, ok := h.sessions[sessionID]
	if !ok {
		st = &masterSessionStream{
			runStatus: "idle",
			subs:      map[chan masterStreamEvent]struct{}{},
		}
		h.sessions[sessionID] = st
	}
	return st
}

func (h *masterHub) publish(sessionID int64, ev masterStreamEvent) masterStreamEvent {
	h.mu.Lock()
	h.seq++
	ev.ID = h.seq
	ev.SessionID = sessionID
	if ev.TS == "" {
		ev.TS = time.Now().UTC().Format(time.RFC3339Nano)
	}
	st := h.streamLocked(sessionID)
	st.events = append(st.events, ev)
	if len(st.events) > maxMasterSessionEvents {
		st.events = st.events[len(st.events)-maxMasterSessionEvents:]
	}
	subs := make([]chan masterStreamEvent, 0, len(st.subs))
	for ch := range st.subs {
		subs = append(subs, ch)
	}
	h.mu.Unlock()

	for _, ch := range subs {
		select {
		case ch <- ev:
		default:
		}
	}
	return ev
}

func (h *masterHub) subscribe(sessionID, sinceID int64) ([]masterStreamEvent, chan masterStreamEvent, func()) {
	ch := make(chan masterStreamEvent, 128)
	h.mu.Lock()
	st := h.streamLocked(sessionID)
	var replay []masterStreamEvent
	for _, ev := range st.events {
		if ev.ID > sinceID {
			replay = append(replay, ev)
		}
	}
	st.subs[ch] = struct{}{}
	h.mu.Unlock()

	unsub := func() {
		h.mu.Lock()
		if s, ok := h.sessions[sessionID]; ok {
			delete(s.subs, ch)
		}
		h.mu.Unlock()
	}
	return replay, ch, unsub
}

func (h *masterHub) state(sessionID int64) (running bool, activeRunID, runStatus string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st, ok := h.sessions[sessionID]
	if !ok {
		return false, "", ""
	}
	return st.running, st.activeRunID, st.runStatus
}

func (s *Server) registerMasterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/master/capabilities", s.masterCapabilities)
	mux.HandleFunc("GET /api/master/sessions", s.masterListSessions)
	mux.HandleFunc("POST /api/master/sessions", s.masterCreateSession)
	mux.HandleFunc("GET /api/master/sessions/{id}", s.masterGetSession)
	mux.HandleFunc("DELETE /api/master/sessions/{id}", s.masterDeleteSession)
	mux.HandleFunc("POST /api/master/sessions/{id}/messages", s.masterSendMessage)
	mux.HandleFunc("POST /api/master/sessions/{id}/stop", s.masterStopSession)
	mux.HandleFunc("GET /api/master/sessions/{id}/events", s.masterSessionEvents)
	mux.HandleFunc("GET /api/master/sessions/{id}/ws", s.masterSessionWS)
}

func (s *Server) recoverMasterRuns() error {
	if s.m == nil || s.m.pg == nil {
		return nil
	}
	ids, err := s.m.pg.RecoverMasterRuns(s.ctx)
	if err != nil {
		return err
	}
	if len(ids) > 0 {
		log.Printf("[master] recovered %d interrupted master session(s) on startup", len(ids))
	}
	return nil
}

func newMasterRunID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("mrun-%d", time.Now().UnixNano())
	}
	return "mrun-" + hex.EncodeToString(b[:])
}

func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return strings.Trim(hostport, "[]")
}

func isLoopbackOrSameOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	origHost := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	if origHost == "127.0.0.1" || origHost == "localhost" || origHost == "::1" {
		return true
	}
	reqHost := strings.ToLower(hostOnly(r.Host))
	return reqHost != "" && origHost == reqHost
}

var masterWSUpgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin:     isLoopbackOrSameOrigin,
}

func (s *Server) masterSessionByID(w http.ResponseWriter, r *http.Request) (*db.DB, *db.Conversation, bool) {
	pg := s.pg(w)
	if pg == nil {
		return nil, nil, false
	}
	id, ok := pathInt(r, "id")
	if !ok || id <= 0 {
		writeErr(w, http.StatusBadRequest, "bad master session id")
		return nil, nil, false
	}
	c, err := pg.GetMasterConversation(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return nil, nil, false
	}
	if c == nil {
		writeErr(w, http.StatusNotFound, "master session not found")
		return nil, nil, false
	}
	return pg, c, true
}

func masterSessionDTO(c *db.Conversation, hub *masterHub) db.MasterSession {
	runStatus := c.RunStatus
	if runStatus == "" {
		runStatus = "idle"
	}
	activeRunID := c.ActiveRunID
	running := runStatus == "running" || runStatus == "streaming" || runStatus == "executing"
	if hub != nil {
		if liveRunning, liveRunID, liveStatus := hub.state(c.ID); liveStatus != "" {
			running = liveRunning
			activeRunID = liveRunID
			runStatus = liveStatus
		}
	}
	return db.MasterSession{
		ID:            c.ID,
		Title:         c.Title,
		AgentKey:      c.AgentKey,
		Kind:          c.Kind,
		LLMProfileID:  c.LLMProfileID,
		ContextTaskID: c.ContextTaskID,
		WorkspacePath: c.WorkspacePath,
		ActiveRunID:   activeRunID,
		RunStatus:     runStatus,
		Status:        runStatus,
		Running:       running,
		CreatedAt:     c.CreatedAt,
		UpdatedAt:     c.UpdatedAt,
	}
}

func (s *Server) masterToolNames(interactiveShell bool) []string {
	seen := map[string]bool{}
	var out []string
	add := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		out = append(out, name)
	}
	for _, t := range s.masterTools(s.ctx) {
		add(t.Name())
	}
	for _, t := range actool.DefaultTools() {
		add(t.Name())
	}
	if interactiveShell && !actool.InteractiveShellDisabled() {
		for _, t := range actool.ShellSessionTools() {
			add(t.Name())
		}
	}
	if s.m != nil && s.m.pg != nil {
		if rows, err := s.m.pg.ListTools(); err == nil {
			for _, row := range rows {
				if row.Enabled && contains(row.Agents, "master") {
					add(row.Key)
				}
			}
		}
	}
	return out
}

// GET /api/master/capabilities
func (s *Server) masterCapabilities(w http.ResponseWriter, r *http.Request) {
	var (
		agName           = "Master Agent"
		agDesc           = "Authorized local operator control plane for LatticeOps: full API, task, log, database, agent, and workspace control."
		interactiveShell = true
		maxTurns         = 0
		boundProfileID   *int64
		agRow            *db.Agent
		agOv             *db.OpenRouterOverride
	)
	if s.m != nil && s.m.pg != nil {
		if a, err := s.m.pg.GetAgentByKey("master"); err == nil && a != nil {
			agRow = a
			agName = a.Name
			agDesc = a.Description
			interactiveShell = a.InteractiveShell
			maxTurns = a.MaxTurns
			boundProfileID = a.LLMProfileID
			agOv = a.OpenRouterOverride
		}
	}
	effLLM := s.resolveEffectiveLLMForAgent(agRow, nil)

	var profileName, modelName string
	var effectiveID *int64 = boundProfileID
	if effLLM != nil && effLLM.EffectiveModel != "" {
		effectiveID = effLLM.EffectiveProfileID
		profileName = effLLM.EffectiveProfileName
		modelName = effLLM.EffectiveModel
	} else {
		if effectiveID != nil && s.m != nil && s.m.pg != nil {
			if p, err := s.m.pg.ProfileByID(*effectiveID); err == nil && p != nil {
				profileName = p.Name
				modelName = p.Model
			}
		}
		if modelName == "" {
			s.cfgMu.Lock()
			if s.llmOn {
				modelName = s.llmCfg.Model
				profileName = s.llmProf
			}
			s.cfgMu.Unlock()
			if effectiveID == nil && s.m != nil && s.m.pg != nil {
				if active, err := s.m.pg.ActiveProfile(); err == nil && active != nil {
					id := active.ID
					effectiveID = &id
					if profileName == "" {
						profileName = active.Name
					}
					if modelName == "" {
						modelName = active.Model
					}
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"agent": map[string]any{
			"key":                 "master",
			"name":                agName,
			"description":         agDesc,
			"llm_profile_id":      boundProfileID,
			"openrouter_override": agOv,
			"effective_llm":       effLLM,
			"interactive_shell":   interactiveShell,
			"max_turns":           maxTurns,
		},
		"llm_profile_id":      effectiveID,
		"llm_profile_name":    profileName,
		"model":               modelName,
		"openrouter_override": agOv,
		"effective_llm":       effLLM,
		"tools":               s.masterToolNames(interactiveShell),
		"catalog":             MasterAPICatalog,
	})
}

// GET /api/master/sessions
func (s *Server) masterListSessions(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	list, err := pg.ListMasterConversations()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	hub := s.ensureMasterHub()
	for i := range list {
		if liveRunning, liveRunID, liveStatus := hub.state(list[i].ID); liveStatus != "" {
			list[i].Running = liveRunning
			list[i].ActiveRunID = liveRunID
			list[i].RunStatus = liveStatus
			list[i].Status = liveStatus
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": list})
}

// POST /api/master/sessions
func (s *Server) masterCreateSession(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req struct {
		Title          string `json:"title"`
		ModelProfileID *int64 `json:"model_profile_id"`
		LLMProfileID   *int64 `json:"llm_profile_id"`
		ContextTaskID  *int64 `json:"context_task_id"`
		WorkspacePath  string `json:"workspace_path"`
	}
	if !decodeConversationRequest(w, r, &req) {
		return
	}
	profileID := req.LLMProfileID
	if profileID == nil {
		profileID = req.ModelProfileID
	}
	if profileID != nil {
		if _, ok := s.loadProfileConfig(*profileID); !ok {
			writeErr(w, http.StatusBadRequest, "The selected LLM configuration does not exist or has no API key")
			return
		}
	}
	var ctxTaskID *int64
	if req.ContextTaskID != nil && *req.ContextTaskID > 0 {
		pt, err := pg.GetTask(*req.ContextTaskID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if pt == nil {
			writeErr(w, http.StatusBadRequest, "context_task_id does not exist")
			return
		}
		id := *req.ContextTaskID
		ctxTaskID = &id
	}
	wsPath, err := s.resolveWorkspaceContextPath(req.WorkspacePath)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = defaultMasterTitle
	}
	if utf8.RuneCountInString(title) > maxConversationTitleRunes {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("Title must not exceed %d characters", maxConversationTitleRunes))
		return
	}
	c, err := pg.CreateMasterConversationWithWorkspace(title, profileID, ctxTaskID, wsPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusCreated, masterSessionDTO(c, s.ensureMasterHub()))
}

// GET /api/master/sessions/{id}
func (s *Server) masterGetSession(w http.ResponseWriter, r *http.Request) {
	pg, c, ok := s.masterSessionByID(w, r)
	if !ok {
		return
	}
	acts, err := pg.ConvActivityFullList(c.ID, 500)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	hub := s.ensureMasterHub()
	sess := masterSessionDTO(c, hub)
	writeJSON(w, http.StatusOK, map[string]any{
		"session":       sess,
		"activities":    activityDTOs(acts),
		"running":       sess.Running,
		"active_run_id": sess.ActiveRunID,
		"run_status":    sess.RunStatus,
	})
}

// DELETE /api/master/sessions/{id}
func (s *Server) masterDeleteSession(w http.ResponseWriter, r *http.Request) {
	pg, c, ok := s.masterSessionByID(w, r)
	if !ok {
		return
	}
	s.stopMasterRunAndWait(c.ID, 5*time.Second)
	if err := pg.DeleteMasterConversation(c.ID); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	hub := s.ensureMasterHub()
	hub.mu.Lock()
	delete(hub.sessions, c.ID)
	hub.mu.Unlock()
	if s.m != nil && strings.TrimSpace(s.m.dir) != "" {
		_ = os.RemoveAll(filepath.Join(s.m.dir, "master", strconv.FormatInt(c.ID, 10)))
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "ok": true})
}

func (s *Server) resolveMasterAgent(c *db.Conversation) *agent.MasterAgent {
	var (
		prov  llm.Provider
		cfg   agent.Config
		ready bool
	)
	agentOv := s.agentOpenRouterOverride("master")
	var taskOv *db.OpenRouterOverride
	if c != nil && c.LLMProfileID == nil && c.ContextTaskID != nil && *c.ContextTaskID > 0 {
		taskOv = s.taskOpenRouterOverride(*c.ContextTaskID)
	}
	effOv := mergeOpenRouterOverrides(agentOv, taskOv)
	var convPin *int64
	if c != nil {
		convPin = c.LLMProfileID
	}
	if eff := s.effectiveProfileForAgent("master", convPin); eff != nil {
		if p, cCfg, ok := s.providerForProfileWithOverride(*eff, effOv); ok {
			prov = s.poolForBinding(*eff, p, cCfg)
			cfg = cCfg
			ready = true
		}
	}
	if !ready && effOv != nil {
		if p, cCfg, ok := s.globalProviderWithOverride(effOv); ok {
			prov = p
			cfg = cCfg
			ready = true
		}
	}
	if !ready {
		s.cfgMu.Lock()
		if s.llmOn && s.llmProv != nil {
			prov = s.llmProv
			cfg = s.llmCfg
			ready = true
		}
		s.cfgMu.Unlock()
	}
	if !ready || prov == nil {
		return nil
	}
	tx := transcript.NewStore(s.m.transcriptsDir())
	ma := agent.NewMasterAgent(prov, cfg.Model, s.m.dir, tx, cfg.CompactionWindow())
	ma.SetGuard(s.chatGuard())
	ma.SetProxy(s.m.ProxyAddr(), s.m.ProxyCACert())
	ma.SetWebSearch(s.m.WebSearchOpts())
	ma.SetNonStreaming(nonStreamingResolver(cfg))
	ma.SetMaxTokens(maxTokensResolver(cfg))
	ma.SetNativeOllamaResolver(func() bool { return cfg.Format == llm.Format("ollama") })
	ma.SetNoaEnabled(s.m.NoaCompactionEnabled)
	return ma
}

func boolPtr(b bool) *bool { return &b }

func (s *Server) startMasterMessage(ctx context.Context, sessionID int64, content string, contextTaskID *int64, async bool) (runID string, msgID int64, status string, code int, err error) {
	return s.startMasterMessageWithWorkspace(ctx, sessionID, content, contextTaskID, nil, async)
}

func (s *Server) startMasterMessageWithWorkspace(ctx context.Context, sessionID int64, content string, contextTaskID *int64, workspacePath *string, async bool) (runID string, msgID int64, status string, code int, err error) {
	pg := s.m.pg
	if pg == nil {
		return "", 0, "", http.StatusServiceUnavailable, fmt.Errorf("management database (PostgreSQL) is not connected")
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return "", 0, "", http.StatusBadRequest, fmt.Errorf("content is required")
	}
	if err := s.checkVPNPreflightForTargets(extractTargetsFromText(content)...); err != nil {
		return "", 0, "", http.StatusConflict, err
	}
	c, err := pg.GetMasterConversation(sessionID)
	if err != nil {
		return "", 0, "", http.StatusInternalServerError, err
	}
	if c == nil {
		return "", 0, "", http.StatusNotFound, fmt.Errorf("master session not found")
	}

	var resolvedWS string
	setWS := false
	if workspacePath != nil {
		ws, err := s.resolveWorkspaceContextPath(*workspacePath)
		if err != nil {
			return "", 0, "", http.StatusBadRequest, err
		}
		resolvedWS = ws
		setWS = true
	}

	if contextTaskID != nil || setWS {
		var setVal *int64
		if contextTaskID != nil && *contextTaskID > 0 {
			pt, err := pg.GetTask(*contextTaskID)
			if err != nil {
				return "", 0, "", http.StatusInternalServerError, err
			}
			if pt == nil {
				return "", 0, "", http.StatusBadRequest, fmt.Errorf("context_task_id does not exist")
			}
			v := *contextTaskID
			setVal = &v
		}
		if updated, err := pg.UpdateMasterConversationFullContext(c.ID, contextTaskID != nil, setVal, nil, setWS, resolvedWS); err == nil && updated != nil {
			c = updated
		}
	}

	ma := s.resolveMasterAgent(c)
	if ma == nil {
		return "", 0, "", http.StatusServiceUnavailable, errors.New(s.chatUnavailableReason(locale.FromContext(ctx)))
	}

	hub := s.ensureMasterHub()
	runID = newMasterRunID()

	hub.mu.Lock()
	st := hub.streamLocked(c.ID)
	if st.running {
		hub.mu.Unlock()
		return "", 0, "", http.StatusConflict, fmt.Errorf("master session already has an active run")
	}
	runCtx, cancel := context.WithCancelCause(locale.WithLang(s.ctx, locale.FromContext(ctx)))
	runCtx = agent.WithTaskContext(runCtx, s.conversationAgentContext(c))
	done := make(chan struct{})
	st.running = true
	st.activeRunID = runID
	st.runStatus = "streaming"
	st.cancel = cancel
	st.done = done
	hub.mu.Unlock()

	msgID, err = pg.AppendConvActivity(c.ID, db.Activity{
		Worker:  "operator",
		Kind:    "user",
		Summary: firstLine(content, 200),
		Detail:  content,
		RunID:   runID,
	})
	if err != nil {
		hub.mu.Lock()
		st.running = false
		st.activeRunID = ""
		st.runStatus = "idle"
		st.cancel = nil
		close(done)
		st.done = nil
		hub.mu.Unlock()
		cancel(err)
		return "", 0, "", http.StatusInternalServerError, err
	}

	if c.Title == "" || c.Title == defaultMasterTitle || isDefaultConversationTitle(c.Title) {
		if t := firstLine(content, 48); t != "" {
			_, _ = pg.UpdateMasterConversationContext(c.ID, false, nil, &t)
		}
	}
	_ = pg.SetMasterRunState(c.ID, runID, "streaming")

	hub.publish(c.ID, masterStreamEvent{
		Type:      "session_state",
		RunID:     runID,
		Status:    "streaming",
		RunStatus: "streaming",
		Running:   boolPtr(true),
	})

	runFn := func() {
		defer close(done)
		defer cancel(agent.AbortChatTurnFinished)

		maxTurns := s.agentMaxTurns("master")
		maxDuration := time.Duration(s.agentRunSeconds("master")) * time.Second
		webSearch := false
		if a, err := pg.GetAgentByKey("master"); err == nil && a != nil {
			webSearch = a.WebSearch
		}

		extraTools := s.masterTools(runCtx)
		cb := agent.MasterStreamCallbacks{
			OnDelta: func(delta string) {
				hub.publish(c.ID, masterStreamEvent{
					Type:    "assistant_delta",
					RunID:   runID,
					Delta:   delta,
					Content: delta,
				})
			},
			OnToolStart: func(toolUseID, tool string, input json.RawMessage) {
				hub.mu.Lock()
				st.runStatus = "executing"
				hub.mu.Unlock()
				hub.publish(c.ID, masterStreamEvent{
					Type:      "tool_start",
					RunID:     runID,
					Tool:      tool,
					ToolUseID: toolUseID,
					Args:      input,
				})
			},
			OnToolResult: func(toolUseID, tool, output string, isError bool, durationMs int64) {
				hub.mu.Lock()
				st.runStatus = "streaming"
				hub.mu.Unlock()
				hub.publish(c.ID, masterStreamEvent{
					Type:      "tool_result",
					RunID:     runID,
					Tool:      tool,
					ToolUseID: toolUseID,
					Output:    redactSensitiveText(output),
					IsError:   isError,
					Duration:  durationMs,
				})
			},
			OnActivity: func(act db.Activity) {
				act.RunID = runID
				if _, err := pg.AppendConvActivity(c.ID, act); err != nil {
					log.Printf("[master %d] append activity: %v", c.ID, err)
				}
			},
		}

		sessionSlug := strconv.FormatInt(c.ID, 10)
		_, runErr := ma.Run(runCtx, sessionSlug, c.ContextTaskID, extraTools, content, maxTurns, maxDuration, webSearch, cb)
		_ = pg.TouchConversation(c.ID)

		finalStatus := "idle"
		if s.ctx.Err() != nil {
			finalStatus = "interrupted"
		}
		_ = pg.SetMasterRunState(c.ID, "", finalStatus)

		hub.mu.Lock()
		st.running = false
		st.activeRunID = ""
		st.runStatus = finalStatus
		st.cancel = nil
		st.done = nil
		hub.mu.Unlock()

		if runErr != nil && runCtx.Err() == nil {
			errMsg := locale.ErrorMessage(locale.FromContext(runCtx), runErr)
			_, _ = pg.AppendConvActivity(c.ID, db.Activity{
				Worker:  "master",
				Kind:    "text",
				IsError: true,
				Summary: firstLine(errMsg, 200),
				Detail:  errMsg,
				RunID:   runID,
			})
			hub.publish(c.ID, masterStreamEvent{
				Type:    "error",
				RunID:   runID,
				Error:   errMsg,
				Message: errMsg,
				Status:  finalStatus,
				Running: boolPtr(false),
			})
		} else {
			hub.publish(c.ID, masterStreamEvent{
				Type:      "assistant_done",
				RunID:     runID,
				Status:    finalStatus,
				RunStatus: finalStatus,
				Running:   boolPtr(false),
			})
		}
		hub.publish(c.ID, masterStreamEvent{
			Type:      "session_state",
			RunID:     "",
			Status:    finalStatus,
			RunStatus: finalStatus,
			Running:   boolPtr(false),
		})
	}

	s.backgroundWG.Go(runFn)
	if !async {
		select {
		case <-done:
			return runID, msgID, "done", http.StatusOK, nil
		case <-ctx.Done():
			return runID, msgID, "streaming", http.StatusAccepted, nil
		}
	}
	return runID, msgID, "streaming", http.StatusAccepted, nil
}

// POST /api/master/sessions/{id}/messages
func (s *Server) masterSendMessage(w http.ResponseWriter, r *http.Request) {
	_, c, ok := s.masterSessionByID(w, r)
	if !ok {
		return
	}
	var req struct {
		Content       string  `json:"content"`
		ContextTaskID *int64  `json:"context_task_id"`
		WorkspacePath *string `json:"workspace_path"`
		Async         *bool   `json:"async"`
	}
	if !decodeConversationRequest(w, r, &req) {
		return
	}
	async := true
	if req.Async != nil {
		async = *req.Async
	}
	runID, msgID, status, code, err := s.startMasterMessageWithWorkspace(r.Context(), c.ID, req.Content, req.ContextTaskID, req.WorkspacePath, async)
	if err != nil {
		writeErr(w, code, err.Error())
		return
	}
	writeJSON(w, code, map[string]any{
		"run_id":     runID,
		"message_id": msgID,
		"status":     status,
	})
}

func (s *Server) stopMasterRun(sessionID int64) chan struct{} {
	hub := s.ensureMasterHub()
	hub.mu.Lock()
	st, ok := hub.sessions[sessionID]
	var cancel context.CancelCauseFunc
	var done chan struct{}
	if ok && st.running {
		cancel = st.cancel
		done = st.done
	}
	hub.mu.Unlock()
	if cancel != nil {
		cancel(agent.AbortChatStoppedByUser)
	}
	return done
}

func (s *Server) stopMasterRunAndWait(sessionID int64, timeout time.Duration) {
	done := s.stopMasterRun(sessionID)
	if done == nil {
		return
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	}
}

// POST /api/master/sessions/{id}/stop
func (s *Server) masterStopSession(w http.ResponseWriter, r *http.Request) {
	pg, c, ok := s.masterSessionByID(w, r)
	if !ok {
		return
	}
	s.stopMasterRunAndWait(c.ID, 3*time.Second)
	_ = pg.SetMasterRunState(c.ID, "", "idle")
	s.ensureMasterHub().publish(c.ID, masterStreamEvent{
		Type:      "session_state",
		Status:    "idle",
		RunStatus: "idle",
		Running:   boolPtr(false),
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "idle"})
}

// GET /api/master/sessions/{id}/events
func (s *Server) masterSessionEvents(w http.ResponseWriter, r *http.Request) {
	_, c, ok := s.masterSessionByID(w, r)
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unavailable")
		return
	}
	since := int64(atoiDefault(r.URL.Query().Get("since"), 0))
	if le := strings.TrimSpace(r.Header.Get("Last-Event-ID")); le != "" {
		if n, err := strconv.ParseInt(le, 10, 64); err == nil {
			since = n
		}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	hub := s.ensureMasterHub()
	replay, ch, unsub := hub.subscribe(c.ID, since)
	defer unsub()

	writeEvent := func(ev masterStreamEvent) {
		b, _ := json.Marshal(ev)
		if ev.ID > 0 {
			fmt.Fprintf(w, "id: %d\n", ev.ID)
		}
		if ev.Type != "" {
			fmt.Fprintf(w, "event: %s\n", ev.Type)
		}
		fmt.Fprintf(w, "data: %s\n\n", b)
		flusher.Flush()
	}

	if len(replay) == 0 {
		sess := masterSessionDTO(c, hub)
		writeEvent(masterStreamEvent{
			Type:      "session_state",
			SessionID: c.ID,
			RunID:     sess.ActiveRunID,
			Status:    sess.RunStatus,
			RunStatus: sess.RunStatus,
			Running:   boolPtr(sess.Running),
			TS:        time.Now().UTC().Format(time.RFC3339Nano),
		})
	} else {
		for _, ev := range replay {
			if ev.ID > since {
				since = ev.ID
			}
			writeEvent(ev)
		}
	}

	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		case ev := <-ch:
			if ev.ID > 0 && ev.ID <= since {
				continue
			}
			if ev.ID > since {
				since = ev.ID
			}
			writeEvent(ev)
		case <-ping.C:
			writeEvent(masterStreamEvent{
				Type:      "ping",
				SessionID: c.ID,
				TS:        time.Now().UTC().Format(time.RFC3339Nano),
			})
		}
	}
}

// GET /api/master/sessions/{id}/ws
func (s *Server) masterSessionWS(w http.ResponseWriter, r *http.Request) {
	_, c, ok := s.masterSessionByID(w, r)
	if !ok {
		return
	}
	// Unwrap middleware ResponseWriters (e.g. localeWriter) so gorilla/websocket
	// can type-assert http.Hijacker on the underlying net/http writer.
	rawW := w
	for {
		u, hasUnwrap := rawW.(interface{ Unwrap() http.ResponseWriter })
		if !hasUnwrap {
			break
		}
		rawW = u.Unwrap()
	}
	conn, err := masterWSUpgrader.Upgrade(rawW, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	since := int64(atoiDefault(r.URL.Query().Get("since"), 0))
	hub := s.ensureMasterHub()
	replay, ch, unsub := hub.subscribe(c.ID, since)
	defer unsub()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	var writeMu sync.Mutex
	sendJSON := func(ev masterStreamEvent) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteJSON(ev)
	}

	sess := masterSessionDTO(c, hub)
	_ = sendJSON(masterStreamEvent{
		Type:      "session_state",
		SessionID: c.ID,
		RunID:     sess.ActiveRunID,
		Status:    sess.RunStatus,
		RunStatus: sess.RunStatus,
		Running:   boolPtr(sess.Running),
		TS:        time.Now().UTC().Format(time.RFC3339Nano),
	})
	for _, ev := range replay {
		if ev.ID > since {
			since = ev.ID
		}
		if err := sendJSON(ev); err != nil {
			return
		}
	}

	// Outbound stream writer goroutine
	go func() {
		defer cancel()
		ping := time.NewTicker(25 * time.Second)
		defer ping.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.ctx.Done():
				return
			case ev := <-ch:
				if ev.ID > 0 && ev.ID <= since {
					continue
				}
				if ev.ID > since {
					since = ev.ID
				}
				if err := sendJSON(ev); err != nil {
					return
				}
			case <-ping.C:
				if err := sendJSON(masterStreamEvent{
					Type:      "ping",
					SessionID: c.ID,
					TS:        time.Now().UTC().Format(time.RFC3339Nano),
				}); err != nil {
					return
				}
			}
		}
	}()

	// Inbound control reader loop
	for {
		var msg struct {
			Type          string `json:"type"`
			Content       string `json:"content"`
			ContextTaskID *int64 `json:"context_task_id"`
		}
		if err := conn.ReadJSON(&msg); err != nil {
			return
		}
		switch strings.ToLower(strings.TrimSpace(msg.Type)) {
		case "ping":
			_ = sendJSON(masterStreamEvent{
				Type:      "ping",
				SessionID: c.ID,
				TS:        time.Now().UTC().Format(time.RFC3339Nano),
			})
		case "stop":
			s.stopMasterRunAndWait(c.ID, 3*time.Second)
			_ = s.m.pg.SetMasterRunState(c.ID, "", "idle")
			hub.publish(c.ID, masterStreamEvent{
				Type:      "session_state",
				Status:    "idle",
				RunStatus: "idle",
				Running:   boolPtr(false),
			})
		case "send":
			if _, _, _, _, err := s.startMasterMessage(ctx, c.ID, msg.Content, msg.ContextTaskID, true); err != nil {
				_ = sendJSON(masterStreamEvent{
					Type:      "error",
					SessionID: c.ID,
					Error:     err.Error(),
					Message:   err.Error(),
				})
			}
		}
	}
}
