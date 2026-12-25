package locale

func init() {
	RegisterAll(map[string]map[Lang]string{
		"[prompt] agent=%q: template parsing failed; using role default": {
			En: "[prompt] agent=%q: template parsing failed; using role default",
		},
		"[prompt] agent=%q: template execution failed; using role default": {
			En: "[prompt] agent=%q: template execution failed; using role default",
		},
	})
}
