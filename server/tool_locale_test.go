package server

import (
	"encoding/json"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/locale"
	"testing"
)

func TestStoredToolEnglishAndCustomFields(t *testing.T) {
	s := &Server{}
	variants := s.knownToolLanguages()
	for _, key := range []string{"node_detail", "get_finding_traffic"} {
		tools := variants[key]
		if tools[locale.En] == nil {
			t.Fatalf("missing stock tool %s", key)
		}
		source := tools[locale.En]
		raw, _ := json.Marshal(source.InputSchema())
		row := &db.Tool{Key: key, System: true, Description: source.Description(), Schema: raw}
		checked := translatedStoredTool(row, variants, locale.En)
		expected, _ := json.Marshal(source.InputSchema())
		if checked.Description != source.Description() || string(checked.Schema) != string(expected) {
			t.Fatalf("%s stock metadata mismatch", key)
		}
		row.System = false
		custom := translatedStoredTool(row, variants, locale.En)
		if custom.Description != row.Description || string(custom.Schema) != string(row.Schema) {
			t.Fatal("custom tool changed")
		}
		row.System = true
		row.Description = "user custom"
		custom = translatedStoredTool(row, variants, locale.En)
		if custom.Description != row.Description || row.Description != "user custom" {
			t.Fatal("edited description mutated")
		}
	}
}
