package locale

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSharedMatchingVectors(t *testing.T) {
	raw, err := matchingVectors.ReadFile("matching-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Vectors []struct {
			Input    string `json:"input"`
			Expected string `json:"expected"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, vector := range fixture.Vectors {
		got, ok := Normalize(vector.Input)
		if vector.Expected == "" {
			if ok {
				t.Errorf("%q unexpectedly resolved to %q", vector.Input, got)
			}
			continue
		}
		if !ok || string(got) != vector.Expected {
			t.Errorf("%q: got (%q,%v), want %q", vector.Input, got, ok, vector.Expected)
		}
	}
}

func TestDefinitionDrivenEnglishOnly(t *testing.T) {
	defs := Definitions()
	if len(defs) != 1 || defs[0].ID != En {
		t.Fatalf("expected English-only definitions, got %+v", defs)
	}
	got, ok := matchDefinitions("en-us", strings.Split("en-us", "-"), defs)
	if !ok || got != En {
		t.Errorf("definition-driven match en-us = (%s,%v), want en", got, ok)
	}
	if _, ok := Normalize("en;legacy=1"); !ok {
		t.Fatal("historical Go semicolon acceptance lost")
	}
	copy := Definitions()
	copy[0].Aliases[0] = "mutated"
	if Definitions()[0].Aliases[0] == "mutated" {
		t.Fatal("declaration aliases leaked mutable state")
	}
}

func TestRegisterAllEnglishAndFallback(t *testing.T) {
	const key = "test.keyed"
	defer delete(catalog, key)
	RegisterAll(map[string]map[Lang]string{key: {En: "Hello %s"}})
	Register(key, "Hi %s", "")
	if got := T("unknown", key, "world"); got != "Hi world" {
		t.Fatalf("English fallback changed: %s", got)
	}
	if err := ValidateTranslations([]string{key}); err != nil {
		t.Fatal(err)
	}
}
