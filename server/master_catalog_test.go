package server

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFilterAPICatalogMultiTokenAndSchemaMatching(t *testing.T) {
	// Multi-token queries must match across summary/description/path regardless of exact substring adjacency.
	cases := []struct {
		query      string
		wantMethod string
		wantPath   string
	}{
		{"create task", "POST", "/api/tasks"},
		{"task_kind", "POST", "/api/tasks"},
		{"pause resume task", "POST", "/api/tasks/{id}/control"},
		{"active task", "POST", "/api/active"},
		{"asset intercept", "GET", "/api/asset-intercept/rules"},
	}
	for _, tc := range cases {
		matches := FilterAPICatalog("", "", tc.query)
		found := false
		for _, ep := range matches {
			if ep.Method == tc.wantMethod && ep.Path == tc.wantPath {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("FilterAPICatalog(%q) missing expected %s %s; got %d results", tc.query, tc.wantMethod, tc.wantPath, len(matches))
		}
	}

	// Partial token fallback still finds endpoints when fewer than all optional terms match.
	partial := FilterAPICatalog("", "", "tasks zzznonexistenttokenzzz")
	if len(partial) == 0 {
		t.Fatal("expected partial match fallback when at least one token matches")
	}

	// Explicit create/active catalog documentation alignment.
	var createEp, activeEp *APIEndpointSpec
	for i := range MasterAPICatalog {
		ep := &MasterAPICatalog[i]
		if ep.Method == "POST" && ep.Path == "/api/tasks" {
			createEp = ep
		}
		if ep.Method == "POST" && ep.Path == "/api/active" {
			activeEp = ep
		}
	}
	if createEp == nil || activeEp == nil {
		t.Fatal("expected POST /api/tasks and POST /api/active in catalog")
	}
	rawBody, _ := json.Marshal(createEp.BodySchema)
	if !strings.Contains(string(rawBody), "task_kind") || !strings.Contains(string(rawBody), "source_dir") {
		t.Fatalf("POST /api/tasks body_schema missing task_kind/source_dir: %s", string(rawBody))
	}
	if strings.TrimSpace(createEp.ResponseSummary) == "" {
		t.Fatal("POST /api/tasks missing response_summary metadata")
	}
}
