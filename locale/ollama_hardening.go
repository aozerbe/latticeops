package locale

func init() {
	RegisterAll(map[string]map[Lang]string{
		"Web search is unavailable while local_llm_only is enabled":                   {En: "Web search is unavailable while local_llm_only is enabled"},
		"Update checks and downloads are unavailable while local_llm_only is enabled": {En: "Update checks and downloads are unavailable while local_llm_only is enabled"},
		"local_llm_only: redirects are not allowed":                                   {En: "local_llm_only: redirects are not allowed"},
		"local_llm_only: LLM destination %s (%s) is not loopback or allowlisted":      {En: "local_llm_only: LLM destination %s (%s) is not loopback or allowlisted"},
		"Native Ollama prompt token count is near the configured context limit (model %s, prompt_eval_count %d, num_ctx %d); this heuristic does not prove truncation": {En: "Native Ollama prompt token count is near the configured context limit (model %s, prompt_eval_count %d, num_ctx %d); this heuristic does not prove truncation"},
	})
}
