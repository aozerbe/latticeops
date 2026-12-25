package report

import (
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/locale"
	"strings"
	"testing"
	"time"
)

func TestReportPreservesUserContent(t *testing.T) {
	f := &db.DBFinding{ID: 1, Name: "Raw finding title", Summary: "<raw> summary", Evidence: "GET /test HTTP/1.1", Report: "# User report", Severity: "high", Status: "pending"}
	en := FindingsMarkdown([]*db.DBFinding{f}, time.Unix(0, 0), locale.En)
	if !strings.Contains(en, "# Vulnerability findings report") {
		t.Fatalf("missing heading: %q", en)
	}
	for _, content := range []string{f.Name, f.Summary, f.Evidence, f.Report} {
		if !strings.Contains(en, content) {
			t.Fatalf("stored content changed: %q", content)
		}
	}
	if strings.Contains(en, "%!") {
		t.Fatal("invalid report interpolation")
	}
	if !strings.Contains(string(FindingsCSV([]*db.DBFinding{f}, locale.En)), "Traffic evidence count") {
		t.Fatal("CSV headings missing")
	}
}

func TestEmptyReport(t *testing.T) {
	text := Markdown(Input{Language: locale.En, GeneratedAt: time.Unix(0, 0), Goal: "Keep goal"})
	if !strings.Contains(text, "No vulnerabilities were confirmed.") || !strings.Contains(text, "Keep goal") {
		t.Fatalf("wrong report or altered goal: %q", text)
	}
}

func TestAllShippedReportLanguagesPreserveEvidenceAndMachineValues(t *testing.T) {
	raw := "original evidence <raw> 100% {unchanged}"
	f := &db.DBFinding{ID: 7, Name: raw, Summary: raw, Evidence: raw, Report: raw, Severity: "high", Status: "pending"}
	for _, lang := range locale.Languages() {
		t.Run(string(lang), func(t *testing.T) {
			text := FindingsMarkdown([]*db.DBFinding{f}, time.Unix(0, 0), lang)
			heading, ok := locale.Raw(lang, "# Vulnerability findings report\n\n")
			if !ok || !strings.HasPrefix(text, heading) || !strings.Contains(text, raw) || strings.Contains(text, "%!") {
				t.Fatal("report rendering or content preservation failed")
			}
			csv := string(FindingsCSV([]*db.DBFinding{f}, lang))
			if !strings.Contains(csv, "high") || !strings.Contains(csv, "pending") || !strings.Contains(csv, raw) {
				t.Fatal("CSV machine values or raw evidence changed")
			}
			if severityLabel(lang, "custom") != "CUSTOM" || statusLabel(lang, "custom") != "custom" {
				t.Fatal("unknown report value fallback changed")
			}
		})
	}
}

func TestFindingReportInfoAndEmptySeverity(t *testing.T) {
	for _, severity := range []string{"info", "", "custom"} {
		t.Run(severity, func(t *testing.T) {
			raw := "raw evidence"
			finding := &db.DBFinding{ID: 23, Name: raw, Summary: raw, Evidence: raw, Severity: severity, Status: "pending"}
			want := "INFO"
			if severity == "custom" {
				want = "CUSTOM"
			}
			for name, text := range map[string]string{
				"findings": FindingsMarkdown([]*db.DBFinding{finding}, time.Unix(0, 0), locale.En),
				"finding":  SingleFindingMarkdown(finding, time.Unix(0, 0), locale.En),
			} {
				if !strings.Contains(text, "["+want+"] "+raw) {
					t.Errorf("%s report heading lacks [%s]: %s", name, want, text)
				}
				if !strings.Contains(text, raw) || finding.Severity != severity {
					t.Fatal("raw finding content/severity changed")
				}
			}
		})
	}
	if severityLabel(locale.En, "") != "" || severityLabel(locale.En, "custom") != "CUSTOM" {
		t.Error("en raw fallback changed")
	}
}
