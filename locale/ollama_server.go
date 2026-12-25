package locale

func init() {
	RegisterAll(map[string]map[Lang]string{
		"Ollama model %q does not support tool calling": {
			En: "Ollama model %q does not support tool calling"},
		"invalid local LLM allowed CIDR %q: %w": {
			En: "invalid local LLM allowed CIDR %q: %w"},
	})
}
