package server

import (
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/locale"
	"testing"
)

func TestSeededAgentMetadataPreservesEdits(t *testing.T) {
	for _, tc := range []struct{ key, name string }{
		{"reporter", "Report writer"},
		{db.FindingRetestAgentKey, "Finding retest"},
	} {
		original := &db.Agent{Key: tc.key, Name: tc.name, Description: "Custom description"}
		result := agentDTO(original, locale.En)
		if result.Name != tc.name || result.Description != original.Description || original.Name != tc.name {
			t.Fatalf("stock metadata changed custom/stored content: %+v", result)
		}
		original.Name = "Custom name"
		if result := agentDTO(original, locale.En); result.Name != original.Name {
			t.Fatal("custom name changed")
		}
	}
}

func TestSeededMetadataEnglishAndCustom(t *testing.T) {
	a := &db.Agent{Key: "reporter", Name: "Report writer", Description: "Writes detailed vulnerability reports: triggered by findings, reads evidence and execution traces, then saves a Markdown report."}
	localizeSeededAgentMetadata(a, locale.En)
	if a.Name != "Report writer" || a.Description != "Writes detailed vulnerability reports: triggered by findings, reads evidence and execution traces, then saves a Markdown report." {
		t.Fatal("stock metadata changed")
	}
	a.Name = "Custom name"
	a.Description = "Custom description"
	localizeSeededAgentMetadata(a, locale.En)
	if a.Name != "Custom name" || a.Description != "Custom description" {
		t.Fatal("edited metadata changed")
	}
}
