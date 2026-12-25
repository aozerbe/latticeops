package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/locale"
)

// TestBuiltinToolSeeds ensures the catalog builds from a nil-store ToolSet without
// panicking, has stable keys, unions agent bindings, and carries real descriptions.
func TestBuiltinToolSeeds(t *testing.T) {
	seeds := BuiltinToolSeeds()
	if len(seeds) == 0 {
		t.Fatal("no seeds")
	}
	byKey := map[string]ToolSeed{}
	for _, s := range seeds {
		if s.Key == "" || s.Desc == "" {
			t.Errorf("seed %q missing key/desc", s.Key)
		}
		byKey[s.Key] = s
	}
	// record_fact is bound to worker (also mainagent, which can log confirmed facts).
	rf, ok := byKey["record_fact"]
	hasWorker := false
	for _, a := range rf.Agents {
		if a == "worker" {
			hasWorker = true
		}
	}
	if !ok || !hasWorker {
		t.Errorf("record_fact agents = %v, want to include worker", rf.Agents)
	}
	// add_task_scope is bound to the planner (deliberate scope widening).
	if ts, ok := byKey["add_task_scope"]; !ok || len(ts.Agents) == 0 {
		t.Errorf("add_task_scope not seeded / has no agent binding: %v", ts.Agents)
	}
	// SDK generic tools (incl. sleep, now part of DefaultTools) are deliberately NOT
	// seeded — every agent owns them; they flow through ToolResolve untouched.
	for _, k := range []string{"Bash", "Read", "Write", "Edit", "Grep", "sleep"} {
		if _, ok := byKey[k]; ok {
			t.Errorf("SDK tool %q should not be seeded", k)
		}
	}
}

// TestDecorateToolInjectsDefaults verifies a schema "default" fills a missing param
// before the underlying handler runs, and an explicitly-provided value is kept.
func TestDecorateToolInjectsDefaults(t *testing.T) {
	var seen map[string]any
	base := actool.Build(actool.Spec{
		Name: "probe", Description: "orig",
		Run: func(_ context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			_ = json.Unmarshal(in, &seen)
			return actool.Text("ok"), nil
		},
	})
	schema := map[string]any{"type": "object", "properties": map[string]any{
		"limit": map[string]any{"type": "integer", "description": "n", "default": float64(3)},
		"q":     map[string]any{"type": "string", "description": "query"},
	}}
	dec := DecorateTool(base, "new desc", schema)
	if dec.Description() != "new desc" {
		t.Errorf("description = %q", dec.Description())
	}

	// limit omitted → default 3 injected; q kept.
	if _, err := dec.Call(context.Background(), json.RawMessage(`{"q":"x"}`), nil); err != nil {
		t.Fatal(err)
	}
	if seen["limit"] != float64(3) || seen["q"] != "x" {
		t.Errorf("injected = %v, want limit=3 q=x", seen)
	}

	// limit provided → default does NOT override.
	if _, err := dec.Call(context.Background(), json.RawMessage(`{"limit":9}`), nil); err != nil {
		t.Fatal(err)
	}
	if seen["limit"] != float64(9) {
		t.Errorf("limit = %v, want 9 (no override)", seen["limit"])
	}
}

func assertUsageTutorial(t *testing.T, name, desc string) {
	t.Helper()
	idx := strings.Index(desc, "Usage:")
	if idx < 0 {
		t.Fatalf("tool %s description missing Usage: tutorial: %q", name, desc)
	}
	usageBlock := strings.TrimSpace(desc[idx:])
	lines := strings.Split(usageBlock, "\n")
	if len(lines) > 4 {
		t.Fatalf("tool %s Usage: block has %d lines (max 4): %q", name, len(lines), usageBlock)
	}
}

func TestBuiltinAndSDKToolTutorialsAndSchemas(t *testing.T) {
	ts := NewToolSet(nil, "", locale.En)
	all := append([]actool.CoreTool{}, ts.AllDomainTools()...)
	all = append(all, actool.DefaultTools()...)
	all = append(all, actool.ShellSessionTools()...)

	byName := map[string]actool.CoreTool{}
	for _, tl := range all {
		byName[tl.Name()] = tl
		assertUsageTutorial(t, tl.Name(), tl.Description())
		sc := tl.InputSchema()
		if sc == nil || sc["type"] != "object" {
			t.Errorf("tool %s missing object InputSchema", tl.Name())
		}
	}

	// expand_digest must be read-only and error on missing digest
	exp := byName["expand_digest"]
	if !exp.IsReadOnly(nil) || !exp.IsConcurrencySafe(nil) {
		t.Fatalf("expand_digest must be read-only and concurrency-safe")
	}

	// add_company_scope requires reason
	acs := byName["add_company_scope"].InputSchema()
	if !containsStr(acs["required"], "reason") {
		t.Fatalf("add_company_scope required=%v must include reason", acs["required"])
	}

	// add_task_scope has entries.items properties and kind enum
	ats := byName["add_task_scope"].InputSchema()
	atsProps := ats["properties"].(map[string]any)
	atsItems := atsProps["entries"].(map[string]any)["items"].(map[string]any)
	if _, ok := atsItems["properties"].(map[string]any)["kind"]; !ok {
		t.Fatalf("add_task_scope entries.items missing kind property")
	}

	// insert_assets exposes service_ip, proto, and structured auth/params items
	iaItems := byName["insert_assets"].InputSchema()["properties"].(map[string]any)["assets"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
	for _, key := range []string{"service_ip", "proto"} {
		if iaItems[key] == nil {
			t.Fatalf("insert_assets missing %s property", key)
		}
	}
	if iaItems["auth"].(map[string]any)["items"].(map[string]any)["properties"] == nil {
		t.Fatalf("insert_assets auth.items missing properties")
	}
	if iaItems["params"].(map[string]any)["items"].(map[string]any)["properties"] == nil {
		t.Fatalf("insert_assets params.items missing properties")
	}

	// record_fact has confidence enum and structured facts.items
	rfProps := byName["record_fact"].InputSchema()["properties"].(map[string]any)
	if rfProps["confidence"].(map[string]any)["enum"] == nil {
		t.Fatalf("record_fact confidence missing enum")
	}
	if rfProps["facts"].(map[string]any)["items"].(map[string]any)["properties"] == nil {
		t.Fatalf("record_fact facts.items missing properties")
	}

	// set_goals & set_constraints structured items
	sgItems := byName["set_goals"].InputSchema()["properties"].(map[string]any)["goals"].(map[string]any)["items"].(map[string]any)
	if sgItems["properties"].(map[string]any)["text"] == nil {
		t.Fatalf("set_goals goals.items missing text")
	}
	scProps := byName["set_constraints"].InputSchema()["properties"].(map[string]any)
	if scProps["type"].(map[string]any)["enum"] == nil {
		t.Fatalf("set_constraints type missing enum")
	}
	if scProps["constraints"].(map[string]any)["items"].(map[string]any)["properties"] == nil {
		t.Fatalf("set_constraints constraints.items missing properties")
	}

	// report_finding severity enum
	if byName["report_finding"].InputSchema()["properties"].(map[string]any)["severity"].(map[string]any)["enum"] == nil {
		t.Fatalf("report_finding severity missing enum")
	}
}

func containsStr(raw any, target string) bool {
	switch v := raw.(type) {
	case []string:
		for _, s := range v {
			if s == target {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && s == target {
				return true
			}
		}
	}
	return false
}

func TestGetWorkerOutputLivePreviewAndExpandDigestError(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTaskWithOptions("live-preview", "test live preview", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })

	es := d.Exploration(task.ExplorationID)
	intentID, err := es.AddIntent(map[string]any{"summary": "probe service"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := es.SetIntentState(intentID, "running"); err != nil {
		t.Fatal(err)
	}
	if _, err := es.AppendActivity(db.Activity{NodeID: &intentID, Worker: "w1", Kind: "tool_use", Tool: "Bash", Summary: "curl -I http://127.0.0.1:8080"}); err != nil {
		t.Fatal(err)
	}
	if _, err := es.AppendActivity(db.Activity{NodeID: &intentID, Worker: "w1", Kind: "tool_result", Tool: "Bash", Summary: "HTTP/1.1 200 OK"}); err != nil {
		t.Fatal(err)
	}

	ts := NewToolSet(es, "mainagent", locale.En)
	res, err := ts.getWorkerOutput().Call(context.Background(), json.RawMessage(`{"intent_id":`+itoa64(intentID)+`}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("get_worker_output live preview failed: err=%v res=%+v", err, res)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Flatten()), &out); err != nil {
		t.Fatalf("expected json live preview, got %q: %v", res.Flatten(), err)
	}
	if out["in_progress"] != true || out["status"] != "running" {
		t.Fatalf("expected in_progress=true status=running, got %+v", out)
	}
	if lp, _ := out["live_preview"].(string); !strings.Contains(lp, "curl -I") {
		t.Fatalf("live_preview missing step summary: %q", lp)
	}

	// expand_digest on non-digest node must set IsError=true
	expRes, err := ts.expandDigest().Call(context.Background(), json.RawMessage(`{"id":`+itoa64(intentID)+`}`), nil)
	if err != nil || !expRes.IsError {
		t.Fatalf("expand_digest on non-digest must return IsError=true, got err=%v res=%+v", err, expRes)
	}

	// set_constraints accepts kind alias
	scRes, err := ts.setConstraints().Call(context.Background(), json.RawMessage(`{"constraints":[{"kind":"allow","text":"Test localhost only"}]}`), nil)
	if err != nil || scRes.IsError {
		t.Fatalf("set_constraints kind alias failed: err=%v res=%+v", err, scRes)
	}
}

func itoa64(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
