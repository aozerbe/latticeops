package db

import (
	"encoding/json"
	"testing"
)

func TestOpenRouterNormalizationAndOverrideHelpers(t *testing.T) {
	neg := -0.5
	zero := 0.0
	pos := 0.0001
	zdrTrue := true
	r := (&ProviderRouting{
		Order:          []string{" DeepInfra ", "deepinfra", "Relace"},
		Only:           []string{"Relace", ""},
		Ignore:         []string{"Bad", "bad"},
		Sort:           "THROUGHPUT",
		Partition:      "MODEL",
		DataCollection: "DENY",
		ZDR:            &zdrTrue,
		Quantizations:  []string{"FP8", "bf16", "fp8"},
		MaxPrice:       &ProviderMaxPrice{Prompt: &pos, Completion: &zero, Request: &neg},
	}).Normalize()
	if r == nil {
		t.Fatal("expected normalized routing")
	}
	if r.Sort != "throughput" || r.Partition != "model" || r.DataCollection != "deny" {
		t.Fatalf("unexpected enums: %+v", r)
	}
	if len(r.Order) != 2 || len(r.Only) != 1 || len(r.Ignore) != 1 || len(r.Quantizations) != 2 || r.Quantizations[0] != "fp8" {
		t.Fatalf("unexpected slices: %+v", r)
	}
	if r.MaxPrice == nil || r.MaxPrice.Prompt == nil || *r.MaxPrice.Prompt != pos || r.MaxPrice.Completion == nil || *r.MaxPrice.Completion != 0 || r.MaxPrice.Request != nil {
		t.Fatalf("unexpected max_price: %+v", r.MaxPrice)
	}

	if enc := encodeProviderRouting(nil); enc != "" {
		t.Fatalf("expected empty string for nil routing, got %q", enc)
	}
	if dec := decodeProviderRouting(`{"sort":"invalid","max_price":{"prompt":-1}}`); dec != nil {
		t.Fatalf("expected nil for all-invalid routing, got %+v", dec)
	}

	badMaxTok := 0
	ov := (&OpenRouterOverride{
		Model:              "  deepseek/deepseek-chat ",
		ProviderModels:     []string{"a", "A", "b"},
		Transforms:         []string{" middle-out "},
		ReasoningEffort:    "HIGH",
		ThinkingType:       "ENABLED",
		ReasoningMaxTokens: &badMaxTok,
	}).Normalize()
	if ov == nil || ov.Model != "deepseek/deepseek-chat" || len(ov.ProviderModels) != 2 || ov.ReasoningMaxTokens != nil || ov.ReasoningEffort != "high" || ov.ThinkingType != "enabled" {
		t.Fatalf("unexpected normalized override: %+v", ov)
	}
	if ov.Hash() == "" || ov.Hash() != ov.Normalize().Hash() {
		t.Fatalf("override hash not deterministic: %q", ov.Hash())
	}
	if (*OpenRouterOverride)(nil).Hash() != "" || (&OpenRouterOverride{}).Hash() != "" {
		t.Fatal("empty override must have empty hash")
	}
	raw := EncodeOpenRouterOverride(ov)
	decoded := DecodeOpenRouterOverride(raw)
	if decoded == nil || decoded.Hash() != ov.Hash() {
		t.Fatalf("encode/decode override mismatch: %+v", decoded)
	}
}

func TestOpenRouterProfileOverrideAndMCPSchemaRoundTrip(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { d.Close() })

	allowFalse := false
	reqParamsTrue := true
	zdrTrue := true
	maxTok := 2048
	exclTrue := true
	neg := -1.0
	promptPrice := 0.000002

	id, err := d.SaveProfile(&LLMProfile{
		Name:               "t-openrouter-full",
		Format:             "openai",
		BaseURL:            "https://openrouter.ai/api/v1",
		Model:              "deepseek/deepseek-chat",
		APIKey:             "sk-or-test",
		ProviderModels:     []string{"qwen/qwen3-coder", "deepseek/deepseek-chat"},
		Transforms:         []string{"middle-out"},
		ReasoningMaxTokens: &maxTok,
		ReasoningExclude:   &exclTrue,
		ProviderRouting: &ProviderRouting{
			Order:             []string{"Relace"},
			Only:              []string{"Relace", "DeepInfra"},
			Ignore:            []string{"BadProv"},
			Sort:              "latency",
			Partition:         "model",
			AllowFallbacks:    &allowFalse,
			RequireParameters: &reqParamsTrue,
			DataCollection:    "deny",
			ZDR:               &zdrTrue,
			Quantizations:     []string{"FP8", "bf16"},
			MaxPrice:          &ProviderMaxPrice{Prompt: &promptPrice, Request: &neg},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id) })

	p, err := d.ProfileByID(id)
	if err != nil || p == nil {
		t.Fatalf("ProfileByID: %v p=%v", err, p)
	}
	if len(p.ProviderModels) != 2 || len(p.Transforms) != 1 || p.Transforms[0] != "middle-out" {
		t.Fatalf("unexpected models/transforms: %+v", p)
	}
	if p.ReasoningMaxTokens == nil || *p.ReasoningMaxTokens != 2048 || p.ReasoningExclude == nil || !*p.ReasoningExclude {
		t.Fatalf("unexpected reasoning fields: max=%v excl=%v", p.ReasoningMaxTokens, p.ReasoningExclude)
	}
	if p.ProviderRouting == nil || p.ProviderRouting.DataCollection != "deny" || p.ProviderRouting.ZDR == nil || !*p.ProviderRouting.ZDR || p.ProviderRouting.MaxPrice == nil || p.ProviderRouting.MaxPrice.Request != nil {
		t.Fatalf("unexpected routing: %+v", p.ProviderRouting)
	}

	// Blank-key update preserves key and updates new fields.
	p.APIKey = ""
	p.Transforms = []string{"middle-out", "custom"}
	exclFalse := false
	p.ReasoningExclude = &exclFalse
	if _, err := d.SaveProfile(p); err != nil {
		t.Fatal(err)
	}
	p2, err := d.ProfileByID(id)
	if err != nil || p2 == nil {
		t.Fatal(err)
	}
	if p2.APIKey != "sk-or-test" || len(p2.Transforms) != 2 || p2.ReasoningExclude == nil || *p2.ReasoningExclude {
		t.Fatalf("blank-key update mismatch: %+v", p2)
	}

	// Agent OpenRouterOverride round-trip.
	agentKey := "t_or_agent"
	_, _ = d.Exec(`DELETE FROM agents WHERE key=$1`, agentKey)
	if _, err := d.CreateAgent(agentKey, "Test OR Agent", ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agents WHERE key=$1`, agentKey) })

	if err := d.SetAgentOpenRouterOverride(agentKey, &OpenRouterOverride{
		Model:           "qwen/qwen3-coder",
		ProviderRouting: &ProviderRouting{Only: []string{"Relace"}},
	}); err != nil {
		t.Fatal(err)
	}
	ag, err := d.GetAgentByKey(agentKey)
	if err != nil || ag == nil || ag.OpenRouterOverride == nil || ag.OpenRouterOverride.Model != "qwen/qwen3-coder" {
		t.Fatalf("agent override mismatch: %+v err=%v", ag, err)
	}
	if err := d.SetAgentOpenRouterOverride(agentKey, nil); err != nil {
		t.Fatal(err)
	}
	agCleared, _ := d.GetAgentByKey(agentKey)
	if agCleared == nil || agCleared.OpenRouterOverride != nil {
		t.Fatalf("expected cleared agent override, got %+v", agCleared)
	}

	// Task OpenRouterOverride round-trip.
	tk, err := d.CreateTaskWithOptions("test-or-task", "goal", TaskCreateOptions{
		OpenRouterOverride: &OpenRouterOverride{Model: "deepseek/deepseek-r1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(tk.ID) })
	loadedTk, err := d.GetTask(tk.ID)
	if err != nil || loadedTk == nil || loadedTk.OpenRouterOverride == nil || loadedTk.OpenRouterOverride.Model != "deepseek/deepseek-r1" {
		t.Fatalf("task override mismatch: %+v err=%v", loadedTk, err)
	}
	if err := d.SetTaskOpenRouterOverride(tk.ID, &OpenRouterOverride{Transforms: []string{"middle-out"}}); err != nil {
		t.Fatal(err)
	}
	ovs, err := d.TaskOpenRouterOverrides()
	if err != nil || ovs[tk.ID] == nil || len(ovs[tk.ID].Transforms) != 1 || ovs[tk.ID].Transforms[0] != "middle-out" {
		t.Fatalf("TaskOpenRouterOverrides mismatch: %+v err=%v", ovs[tk.ID], err)
	}

	// MCPTool Schema round-trip + COALESCE for NULL schema.
	mid, err := d.SaveMCP(&MCPServer{Name: "t-mcp-schema", Transport: "stdio", Command: "/bin/true", Args: json.RawMessage("[]"), Env: json.RawMessage("{}")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteMCP(mid) })
	if err := d.SaveMCPTools(mid, []MCPTool{
		{Name: "with_schema", Description: "d1", Schema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`)},
		{Name: "null_schema", Description: "d2"},
	}); err != nil {
		t.Fatal(err)
	}
	tools, err := d.MCPToolsDetailed(mid)
	if err != nil || len(tools) != 2 {
		t.Fatalf("MCPToolsDetailed err=%v tools=%+v", err, tools)
	}
	if tools[0].Name != "null_schema" || string(tools[0].Schema) != "{}" {
		t.Fatalf("expected NULL schema to coalesce to {}, got %s", string(tools[0].Schema))
	}
	if tools[1].Name != "with_schema" || string(tools[1].Schema) == "" || string(tools[1].Schema) == "{}" {
		t.Fatalf("expected saved schema on with_schema, got %s", string(tools[1].Schema))
	}
}
