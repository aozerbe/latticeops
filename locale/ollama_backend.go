package locale

func init() {
	RegisterAll(map[string]map[Lang]string{
		"ollama: HTTP 404: model %s was not found; run ollama pull %s: %s":                                                         {En: "ollama: HTTP 404: model %s was not found; run ollama pull %s: %s"},
		"ollama: HTTP %d: native endpoint unavailable; choose the OpenAI format for a compatible server or check the base URL: %s": {En: "ollama: HTTP %d: native endpoint unavailable; choose the OpenAI format for a compatible server or check the base URL: %s"},
		"ollama: connection failed: %w":                                                   {En: "ollama: connection failed: %w"},
		"ollama: invalid stream response: %w":                                             {En: "ollama: invalid stream response: %w"},
		"local_llm_only: proxies are not allowed":                                         {En: "local_llm_only: proxies are not allowed"},
		"llm: invalid proxy: %w":                                                          {En: "llm: invalid proxy: %w"},
		"llm: proxy requires a host":                                                      {En: "llm: proxy requires a host"},
		"local_llm_only: invalid allowed CIDR %q: %w":                                     {En: "local_llm_only: invalid allowed CIDR %q: %w"},
		"local_llm_only: no addresses for %s":                                             {En: "local_llm_only: no addresses for %s"},
		"local_llm_only: LLM destination %s (%s) is not local or allowlisted":             {En: "local_llm_only: LLM destination %s (%s) is not local or allowlisted"},
		"llm: API key required for non-local compatible endpoint":                         {En: "llm: API key required for non-local compatible endpoint"},
		"ollama: invalid base URL %q":                                                     {En: "ollama: invalid base URL %q"},
		"ollama: HTTP client is required":                                                 {En: "ollama: HTTP client is required"},
		"ollama: HTTP %d: %s":                                                             {En: "ollama: HTTP %d: %s"},
		"ollama: invalid response: %w":                                                    {En: "ollama: invalid response: %w"},
		"ollama: %s":                                                                      {En: "ollama: %s"},
		"ollama: model warm-up returned an incomplete response":                           {En: "ollama: model warm-up returned an incomplete response"},
		"ollama: diagnostic completion was incomplete":                                    {En: "ollama: diagnostic completion was incomplete"},
		"ollama: model %s does not declare tools capability; select a tool-capable model": {En: "ollama: model %s does not declare tools capability; select a tool-capable model"},
		"ollama: model %s did not execute the diagnostic tool call":                       {En: "ollama: model %s did not execute the diagnostic tool call"},
		"ollama: requested context %d was not verified in /api/ps (reported %d)":          {En: "ollama: requested context %d was not verified in /api/ps (reported %d)"},
		"ollama: invalid arguments for tool %s":                                           {En: "ollama: invalid arguments for tool %s"},
		"ollama: unsupported message block type %q":                                       {En: "ollama: unsupported message block type %q"},
		"ollama: incomplete response (missing done)":                                      {En: "ollama: incomplete response (missing done)"},
		"ollama: incomplete stream (missing done)":                                        {En: "ollama: incomplete stream (missing done)"},
		"ollama: model returned no content":                                               {En: "ollama: model returned no content"},
	})
}
