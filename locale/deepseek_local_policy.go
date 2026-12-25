package locale

func init() {
	RegisterAll(map[string]map[Lang]string{
		"DeepSeek web search uses a remote LLM and is unavailable while local_llm_only is enabled": {
			En: "DeepSeek web search uses a remote LLM and is unavailable while local_llm_only is enabled",
		},
	})
}
