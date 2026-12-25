package locale

func init() {
	RegisterAll(map[string]map[Lang]string{
		"transcript path is not a directory: %s": {
			En: "transcript path is not a directory: %s",
		},
	})
}
