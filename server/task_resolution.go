package server

import (
	"net/http"

	"github.com/Autumn-27/norma/llm"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/locale"
)

type taskLLMResolution struct {
	ProfileID                *int64                 `json:"profile_id,omitempty"`
	Name                     string                 `json:"name"`
	Format                   string                 `json:"format"`
	Model                    string                 `json:"model"`
	BaseURL                  string                 `json:"base_url,omitempty"`
	ProviderRouting          *db.ProviderRouting    `json:"provider_routing,omitempty"`
	OpenRouterOverride       *db.OpenRouterOverride `json:"openrouter_override,omitempty"`
	Source                   string                 `json:"source"`
	Available                bool                   `json:"available"`
	Reason                   string                 `json:"reason,omitempty"`
	EffectiveProfileID       *int64                 `json:"effective_profile_id"`
	EffectiveProfileName     string                 `json:"effective_profile_name"`
	EffectiveModel           string                 `json:"effective_model"`
	EffectiveBaseURL         string                 `json:"effective_base_url,omitempty"`
	EffectiveProvider        string                 `json:"effective_provider"`
	EffectiveProviderRouting *db.ProviderRouting    `json:"effective_provider_routing,omitempty"`
	OverrideSource           string                 `json:"override_source"`
}

func (s *Server) resolutionFromProfile(p *db.LLMProfile, source string) taskLLMResolution {
	return s.resolutionFromProfileForLanguage(p, source, locale.ServerDefault())
}

func (s *Server) resolutionFromProfileForLanguage(p *db.LLMProfile, source string, lang locale.Lang) taskLLMResolution {
	return s.resolutionFromProfileWithOverrides(p, source, lang, nil, nil)
}

// Only built-in availability reasons are localized; profile names and model IDs remain untouched.
func (s *Server) resolutionFromProfileWithOverrides(p *db.LLMProfile, source string, lang locale.Lang, agentOv, taskOv *db.OpenRouterOverride) taskLLMResolution {
	if p == nil {
		return taskLLMResolution{Source: source, OverrideSource: source, Reason: locale.Text(lang, "LLM profile not found")}
	}
	id := p.ID
	effOv := mergeOpenRouterOverrides(agentOv, taskOv)
	ovSource := source
	isOpenRouterProfile := p.Format == string(llm.FormatOpenAI) && isOpenRouterURL(p.BaseURL)
	var reportedRouting *db.ProviderRouting
	var reportedOverride *db.OpenRouterOverride
	if isOpenRouterProfile {
		reportedRouting = p.ProviderRouting
		reportedOverride = effOv
	}
	result := taskLLMResolution{
		ProfileID:            &id,
		Name:                 p.Name,
		Format:               p.Format,
		Model:                p.Model,
		BaseURL:              p.BaseURL,
		ProviderRouting:      reportedRouting,
		OpenRouterOverride:   reportedOverride,
		Source:               source,
		EffectiveProfileID:   &id,
		EffectiveProfileName: p.Name,
		EffectiveModel:       p.Model,
		EffectiveBaseURL:     p.BaseURL,
		EffectiveProvider:    p.Format,
		OverrideSource:       ovSource,
	}
	cfg, ready := s.buildProfileConfig(p)
	if !ready {
		result.Reason = locale.Text(lang, "LLM profile has no API key")
		return result
	}
	if isOpenRouterConfig(cfg) {
		if agentOv != nil {
			if updated, ok := applyOpenRouterOverride(cfg, agentOv); ok {
				cfg = updated
				ovSource = "agent_override"
			}
		}
		if taskOv != nil {
			if updated, ok := applyOpenRouterOverride(cfg, taskOv); ok {
				cfg = updated
				ovSource = "task_override"
			}
		}
		result.ProviderRouting = fromLLMProviderRouting(cfg.ProviderRouting)
		result.OpenRouterOverride = effOv
	} else {
		result.ProviderRouting = nil
		result.OpenRouterOverride = nil
	}
	result.Model = cfg.Model
	result.BaseURL = cfg.BaseURL
	result.EffectiveModel = cfg.Model
	result.EffectiveBaseURL = cfg.BaseURL
	result.EffectiveProvider = cfg.Provider()
	result.EffectiveProviderRouting = result.ProviderRouting
	result.OverrideSource = ovSource

	if _, _, ok := s.providerForProfileWithOverride(p.ID, effOv); !ok {
		result.Reason = locale.Text(lang, "LLM profile format or parameters are invalid")
		return result
	}
	result.Available = true
	return result
}

// resolveTaskRoleLLM mirrors taskLLMRuntime.current without creating a provider:
// role Agent binding -> explicit task chain -> active/global environment config.
// Database failures are returned rather than represented as an unavailable model.
func (s *Server) resolveTaskRoleLLM(t *Task, agentKey string) (taskLLMResolution, error) {
	return s.resolveTaskRoleLLMForLanguage(t, agentKey, locale.ServerDefault())
}

func (s *Server) resolveTaskRoleLLMForLanguage(t *Task, agentKey string, lang locale.Lang) (taskLLMResolution, error) {
	if s == nil || s.m == nil || s.m.pg == nil {
		return taskLLMResolution{}, locale.Errorf("database unavailable")
	}
	a, err := s.m.pg.GetAgentByKey(agentKey)
	if err != nil {
		return taskLLMResolution{}, locale.Errorf("load agent %q: %w", agentKey, err)
	}
	var agentOv, taskOv *db.OpenRouterOverride
	if a != nil {
		agentOv = a.OpenRouterOverride.Normalized()
	}
	if taskNum, parseErr := parseTaskID(t.ID); parseErr == nil {
		if pt, ptErr := s.m.pg.GetTask(taskNum); ptErr == nil && pt != nil {
			taskOv = pt.OpenRouterOverride.Normalized()
		}
	}
	effOv := mergeOpenRouterOverrides(agentOv, taskOv)
	if a != nil && a.LLMProfileID != nil {
		p, err := s.m.pg.ProfileByID(*a.LLMProfileID)
		if err != nil {
			return taskLLMResolution{}, locale.Errorf("load agent LLM profile: %w", err)
		}
		if p != nil {
			resolved := s.resolutionFromProfileWithOverrides(p, "agent_binding", lang, agentOv, taskOv)
			if resolved.Available {
				return resolved, nil
			}
		}
	}
	state := t.llmStateSnapshot()
	if len(state.ProfileIDs) > 0 {
		if state.ActiveID == nil {
			return taskLLMResolution{Source: "task_chain", OverrideSource: "task_chain", OpenRouterOverride: effOv, Reason: locale.Text(lang, "The task LLM profile chain has exhausted its quota")}, nil
		}
		p, err := s.m.pg.ProfileByID(*state.ActiveID)
		if err != nil {
			return taskLLMResolution{}, locale.Errorf("load task LLM profile: %w", err)
		}
		return s.resolutionFromProfileWithOverrides(p, "task_chain", lang, agentOv, taskOv), nil
	}
	p, err := s.m.pg.ActiveProfile()
	if err != nil {
		return taskLLMResolution{}, locale.Errorf("load global LLM profile: %w", err)
	}
	if p != nil {
		resolved := s.resolutionFromProfileWithOverrides(p, "global_profile", lang, agentOv, taskOv)
		if resolved.Available {
			return resolved, nil
		}
	}
	s.cfgMu.Lock()
	on, name, cfg := s.llmOn, s.llmProf, s.llmCfg
	s.cfgMu.Unlock()
	if on {
		if name == "" {
			name = locale.Text(lang, "Global configuration")
		}
		ovSource := "environment"
		var routing *db.ProviderRouting
		var reportedOv *db.OpenRouterOverride
		if isOpenRouterConfig(cfg) {
			reportedOv = effOv
			if agentOv != nil {
				if updated, ok := applyOpenRouterOverride(cfg, agentOv); ok {
					cfg = updated
					ovSource = "agent_override"
				}
			}
			if taskOv != nil {
				if updated, ok := applyOpenRouterOverride(cfg, taskOv); ok {
					cfg = updated
					ovSource = "task_override"
				}
			}
			routing = fromLLMProviderRouting(cfg.ProviderRouting)
		}
		return taskLLMResolution{
			Name: name, Format: cfg.Provider(), Model: cfg.Model, BaseURL: cfg.BaseURL,
			ProviderRouting: routing, OpenRouterOverride: reportedOv,
			Source: "environment", Available: true,
			EffectiveProfileName: name, EffectiveModel: cfg.Model, EffectiveBaseURL: cfg.BaseURL,
			EffectiveProvider: cfg.Provider(), EffectiveProviderRouting: routing, OverrideSource: ovSource,
		}, nil
	}
	return taskLLMResolution{Source: "global", OverrideSource: "none", Reason: locale.Text(lang, "No LLM profile is available")}, nil
}

func (s *Server) taskLLMResolutionHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	roles := map[string]taskLLMResolution{}
	for responseKey, agentKey := range map[string]string{
		"mainagent": "mainagent",
		"planner":   "planner",
		"worker":    "worker",
	} {
		resolved, err := s.resolveTaskRoleLLMForLanguage(t, agentKey, responseLanguage(w))
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		roles[responseKey] = resolved
	}
	writeJSON(w, http.StatusOK, roles)
}
