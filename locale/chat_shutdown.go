package locale

func init() {
	RegisterAll(map[string]map[Lang]string{
		"server is shutting down": {En: "server is shutting down"},
	})
}
