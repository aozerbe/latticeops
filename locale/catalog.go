package locale

import (
	"fmt"
	"strings"
)

// catalog holds English message templates keyed by their stable English key.
var catalog = map[string]map[Lang]string{}

// Register adds (or overrides) the English catalog entry for a message key.
func Register(key string, en string, _ string) {
	m := catalog[key]
	if m == nil {
		m = map[Lang]string{}
		catalog[key] = m
	}
	m[En] = en
}

// RegisterAll bulk-registers English entries from entries[key][En].
func RegisterAll(entries map[string]map[Lang]string) {
	for key, langs := range entries {
		text, ok := langs[En]
		if !ok {
			continue
		}
		m := catalog[key]
		if m == nil {
			m = map[Lang]string{}
			catalog[key] = m
		}
		m[En] = text
	}
}

// Lookup returns the raw (un-interpolated) English template for key.
func Lookup(_ Lang, key string) (string, bool) {
	m, exists := catalog[key]
	if !exists {
		return key, false
	}
	if s, ok := m[En]; ok {
		return s, true
	}
	return key, false
}

// T resolves key in English and interpolates args with fmt.Sprintf when any are given.
func T(l Lang, key string, args ...any) string {
	s, _ := Lookup(l, key)
	if len(args) == 0 {
		return s
	}
	return fmt.Sprintf(s, args...)
}

// Has reports whether key exists in the catalog.
func Has(key string) bool {
	_, ok := catalog[key]
	return ok
}

// Text returns the formatted English string.
func Text(l Lang, english string, args ...any) string { return T(l, english, args...) }

// Raw returns a registered template without fallback.
func Raw(l Lang, key string) (string, bool) {
	m := catalog[key]
	value, ok := m[l]
	return value, ok
}

// Keys returns registered message keys.
func Keys() []string {
	keys := make([]string, 0, len(catalog))
	for key := range catalog {
		keys = append(keys, key)
	}
	return keys
}

// SupportedLanguageNames describes accepted canonical settings values.
func SupportedLanguageNames() string {
	ids := Languages()
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = string(id)
	}
	return strings.Join(names, ", ")
}
