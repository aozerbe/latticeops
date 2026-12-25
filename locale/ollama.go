package locale

// Profile-form validation messages for native Ollama and per-profile concurrency.
// Keys are the exact English text passed to writeErr. Runtime transport, policy
// and model errors are registered by ollama_backend.go and ollama_server.go;
// keep each key in one file so translations cannot silently override each other.
// The global setting's "zero (unlimited)" key stays in server_engine.go: a profile
// 0 does not mean unlimited, so profile validation uses its own key.
func init() {
	RegisterAll(map[string]map[Lang]string{
		"profile llm_max_concurrent must be zero or greater (0 uses the global setting; native Ollama uses 1)": {
			En: "profile llm_max_concurrent must be zero or greater (0 uses the global setting; native Ollama uses 1)",
		},
	})
}
