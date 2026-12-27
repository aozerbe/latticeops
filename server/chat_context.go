package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/chatstate"
	"github.com/aozerbe/latticeops/db"
)

type pendingChatContext struct {
	ref   chatstate.SessionRef
	runID string
	view  chatstate.ContextView
}

func (s *Server) captureChatContext(_ context.Context, ref chatstate.SessionRef, runID string, view chatstate.ContextView) error {
	s.side.mu.Lock()
	defer s.side.mu.Unlock()
	old, ok := s.side.contextPending[ref.Key()]
	if !ok || old.runID != runID || old.view.Sequence < view.Sequence {
		s.side.contextPending[ref.Key()] = pendingChatContext{ref, runID, view}
	}
	return nil
}
func (s *Server) flushChatContexts() error {
	s.side.mu.Lock()
	pending := make([]pendingChatContext, 0, len(s.side.contextPending))
	for _, v := range s.side.contextPending {
		pending = append(pending, v)
	}
	s.side.mu.Unlock()
	var flushErr error
	for _, v := range pending {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := s.m.pg.SaveChatContext(ctx, v.ref, v.runID, v.view)
		cancel()
		if err == nil || errors.Is(err, chatstate.ErrGone) || errors.Is(err, chatstate.ErrConflict) {
			s.side.mu.Lock()
			if old, ok := s.side.contextPending[v.ref.Key()]; ok && old.runID == v.runID && old.view.Sequence == v.view.Sequence {
				delete(s.side.contextPending, v.ref.Key())
			}
			s.side.mu.Unlock()
		} else {
			flushErr = errors.Join(flushErr, fmt.Errorf("chat context %s: %w", v.ref.Key(), err))
		}
	}
	return flushErr
}

// Resolve capacity from the current selection, even before its next completion.
func (s *Server) chatContextBudget(ref chatstate.SessionRef) (agent.Config, int64, bool) {
	cfg, id, _, ok := s.chatContextBudgetWithLLM(ref)
	return cfg, id, ok
}

func (s *Server) chatContextBudgetWithLLM(ref chatstate.SessionRef) (agent.Config, int64, *EffectiveLLMDTO, bool) {
	cfg, id, effLLM, _, ok := s.chatContextBudgetWithOverride(ref)
	return cfg, id, effLLM, ok
}

func (s *Server) chatContextBudgetWithOverride(ref chatstate.SessionRef) (agent.Config, int64, *EffectiveLLMDTO, *db.OpenRouterOverride, bool) {
	if ref.ConversationID > 0 {
		c, err := s.m.pg.GetConversation(ref.ConversationID)
		if err != nil || c == nil {
			return agent.Config{}, 0, nil, nil, false
		}
		var agRow *db.Agent
		if c.AgentKey != "" {
			agRow, _ = s.m.pg.GetAgentByKey(c.AgentKey)
		}
		var taskRow *db.Task
		if c.LLMProfileID == nil && c.ContextTaskID != nil && *c.ContextTaskID > 0 {
			taskRow, _ = s.m.pg.GetTask(*c.ContextTaskID)
		}
		// Conversations inherit taskRow.OpenRouterOverride when conv.llm_profile_id == nil,
		// not taskRow.ActiveLLMProfileID (task_chain); keep effective_llm aligned with
		// resolveChatAgent, resolveMasterAgent, and actual context budgeting below.
		effLLM := s.resolveEffectiveLLMForAgentWithTaskInheritance(agRow, c.LLMProfileID, taskRow, false)
		var agentOv, taskOv *db.OpenRouterOverride
		if agRow != nil {
			agentOv = agRow.OpenRouterOverride
		}
		if taskRow != nil {
			taskOv = taskRow.OpenRouterOverride
		}
		effOv := mergeOpenRouterOverrides(agentOv, taskOv)
		if id := s.effectiveProfileForAgent(c.AgentKey, c.LLMProfileID); id != nil {
			cfg, ok := s.loadProfileConfigWithOverride(*id, effOv)
			return cfg, *id, effLLM, effOv, ok
		}
		cfg, id, ok := s.globalChatContextBudget(effOv)
		return cfg, id, effLLM, effOv, ok
	}
	runtime := taskLLMRuntime{s: s, taskID: strconv.FormatInt(ref.TaskID, 10), agentKey: "mainagent"}
	agRow, _ := s.m.pg.GetAgentByKey("mainagent")
	t, _ := s.m.pg.GetTask(ref.TaskID)
	effLLM := s.resolveEffectiveLLMForAgentWithTaskInheritance(agRow, nil, t, true)
	var agentOv, taskOv *db.OpenRouterOverride
	if agRow != nil {
		agentOv = agRow.OpenRouterOverride
	}
	if t != nil {
		taskOv = t.OpenRouterOverride
	}
	effOv := mergeOpenRouterOverrides(agentOv, taskOv)
	if id := s.effectiveProfileForAgent("mainagent", nil); id != nil {
		cfg, ok := s.loadProfileConfigWithOverride(*id, effOv)
		return cfg, *id, effLLM, effOv, ok
	}
	if t != nil && t.ActiveLLMProfileID != nil {
		cfg, ok := s.loadProfileConfigWithOverride(*t.ActiveLLMProfileID, effOv)
		return cfg, *t.ActiveLLMProfileID, effLLM, effOv, ok
	}
	if cfg, id, ok := s.globalChatContextBudget(effOv); ok {
		return cfg, id, effLLM, effOv, ok
	}
	cfg, ok := runtime.activeCfg()
	return cfg, 0, effLLM, effOv, ok
}

type chatContextResponse struct {
	chatstate.ContextView
	EffectiveLLM *EffectiveLLMDTO `json:"effective_llm,omitempty"`
}

func (s *Server) chatContextHTTP(w http.ResponseWriter, r *http.Request, ref chatstate.SessionRef) {
	v, err := s.m.pg.ChatContext(r.Context(), ref)
	if err != nil {
		chatControlError(w, err)
		return
	}
	if s.side != nil {
		s.side.mu.Lock()
		p, ok := s.side.contextPending[ref.Key()]
		s.side.mu.Unlock()
		if ok {
			state, e := s.m.pg.ChatControlState(r.Context(), ref)
			if e == nil && p.view.HistoryRevision == state.HistoryRevision && state.LatestRunID == p.runID {
				v = p.view
			}
		}
	}
	var effLLM *EffectiveLLMDTO
	if cfg, id, resolved, ok := s.chatContextBudgetWithLLM(ref); ok {
		model := sideModel(cfg, id, "")
		v = agent.RebudgetChatContext(v, id, cfg.Model, cfg.CompactionWindow(), cfg.MaxTokens, model.Identity)
		effLLM = resolved
	}
	writeJSON(w, 200, chatContextResponse{ContextView: v, EffectiveLLM: effLLM})
}

func (s *Server) globalChatContextBudget(ov *db.OpenRouterOverride) (agent.Config, int64, bool) {
	s.cfgMu.Lock()
	cfg, on := s.llmCfg, s.llmOn
	s.cfgMu.Unlock()
	if active, _ := s.m.pg.ActiveProfile(); active != nil {
		if current, ok := s.loadProfileConfig(active.ID); ok && sameLLMConfig(current, cfg) {
			overridden, _ := applyOpenRouterOverride(current, ov)
			return overridden, active.ID, on
		}
	}
	overridden, _ := applyOpenRouterOverride(cfg, ov)
	return overridden, 0, on
}
