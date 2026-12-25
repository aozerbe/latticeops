package locale

func init() {
	RegisterAll(map[string]map[Lang]string{
		"%w: running intent %d must be stopped before hard deletion": {
			En: "%w: running intent %d must be stopped before hard deletion",
		},
	})
}
