package config

import "os"

var envPrefixes = []string{"LATTICEOPS_", "SCOPEWEAVER_", "ARTEX_"}

// LookupEnv resolves an environment variable suffix using the current product
// prefix first, then the ScopeWeaver and ARTEX migration fallbacks.
func LookupEnv(suffix string) (string, bool) {
	for _, prefix := range envPrefixes {
		if value, ok := os.LookupEnv(prefix + suffix); ok {
			return value, true
		}
	}
	return "", false
}

// EnvNames returns every accepted variable name for diagnostics/tests.
func EnvNames(suffix string) []string {
	names := make([]string, 0, len(envPrefixes))
	for _, prefix := range envPrefixes {
		names = append(names, prefix+suffix)
	}
	return names
}
