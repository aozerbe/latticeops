package agent

import (
	"encoding/json"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/aozerbe/latticeops/locale"
	"strings"
	"testing"
)

func TestBuiltinPromptLanguageAndInterpolation(t *testing.T) {
	old := PromptOverride
	PromptOverride = nil
	defer func() { PromptOverride = old }()
	en := renderSystem("planner", plannerDefaultTmpl, PlannerVars{Goal: "raw target goal"}, locale.En)
	if !strings.Contains(en, "You are the planner") {
		t.Fatal("prompt rendering failed")
	}
	if !strings.Contains(en, "raw target goal") || strings.Contains(en, "{{.Goal}}") {
		t.Fatal("goal altered or not interpolated")
	}
}

func TestEditedPromptIsNotModified(t *testing.T) {
	old := PromptOverride
	defer func() { PromptOverride = old }()
	const custom = "Custom template {{.Goal}}"
	PromptOverride = func(string) (string, bool) { return custom, true }
	got := renderSystem("planner", plannerDefaultTmpl, PlannerVars{Goal: "original"}, locale.En)
	if got != "Custom template original" {
		t.Fatalf("edited prompt changed: %q", got)
	}
}

func TestBuiltinToolMetadataPreservesEdits(t *testing.T) {
	en := NewToolSet(nil, "", locale.En).nodeDetail()
	original := en.InputSchema()
	localizedStock := localizeBuiltinTools([]actool.CoreTool{en}, locale.En)[0]
	if localizedStock.Description() != en.Description() {
		t.Fatal("stock description changed unexpectedly")
	}
	data, _ := json.Marshal(original)
	var edited map[string]any
	_ = json.Unmarshal(data, &edited)
	props := edited["properties"].(map[string]any)
	props["id"].(map[string]any)["description"] = "raw custom description"
	custom := DecorateTool(en, "raw custom tool", edited)
	localized := localizeBuiltinTools([]actool.CoreTool{custom}, locale.En)[0]
	if localized.Description() != "raw custom tool" || localized.InputSchema()["properties"].(map[string]any)["id"].(map[string]any)["description"] != "raw custom description" {
		t.Fatal("edited metadata changed")
	}
	if localized.Name() != en.Name() {
		t.Fatal("machine tool name changed")
	}
}

func TestAllShippedBuiltinPrompts(t *testing.T) {
	templates := []string{goalsDefaultTmpl, goalsScopeTail, plannerDefaultTmpl, workerDefaultTmpl, mainAgentDefaultTmpl, autoDefaultTmpl, pentestDefaultTmpl, MasterAgentDefaultPrompt, DefaultAssistantPrompt, ReporterDefaultPrompt, RetesterDefaultPrompt, settleWrapUpPrompt, plannerWrapUpDefault, mainAgentWrapUpDefault, genericWrapUpDefault, workerTaskTimeoutDefault, plannerTaskTimeoutDefault}
	if len(templates) != 17 {
		t.Fatal("external agent template inventory changed")
	}
	for _, english := range templates {
		if CanonicalBuiltinPrompt(english) != english {
			t.Fatal("en stock prompt not recognized")
		}
		if CanonicalBuiltinPrompt(english+" custom edit") != english+" custom edit" {
			t.Fatal("edited prompt canonicalized")
		}
	}
	old := PromptOverride
	PromptOverride = nil
	defer func() { PromptOverride = old }()
	raw := "raw target / {{.Goal}}"
	rendered := renderSystem("planner", plannerDefaultTmpl, PlannerVars{Goal: raw}, locale.En)
	if !strings.Contains(rendered, raw) || strings.Contains(rendered, "%!") {
		t.Fatalf("en interpolation altered raw goal: %s", rendered)
	}
	instruction := outputLanguageInstruction(locale.En)
	for _, identifier := range []string{"English", "URL", "JSON"} {
		if !strings.Contains(instruction, identifier) {
			t.Fatalf("output boundary lost %s", identifier)
		}
	}
}

func TestAddIntentPriorStockMetadataRecognizedByHashes(t *testing.T) {
	oldDesc := "Create exploration directions in the frontier and link them into the exploration graph. Intents are open-ended: describe what to explore/verify/exploit in one summary sentence.\n" +
		"Prefer batching: submit this round's new directions together in intents. Returned ids match input length/order; failed items have id=0 and details in errors. For one item, omit intents and provide top-level summary."
	oldIntents := "Preferred: new directions processed in order. Each item uses summary/asset_ids/parent_ids/priority. Returned ids match input length/order."
	current := NewToolSet(nil, "", locale.En).addIntent()
	schema := cloneToolSchema(current.InputSchema())
	schema["properties"].(map[string]any)["intents"].(map[string]any)["description"] = oldIntents
	persisted := DecorateTool(current, oldDesc, schema)
	upgraded := localizeBuiltinTools([]actool.CoreTool{persisted}, locale.En)[0]
	if upgraded.Description() != current.Description() {
		t.Fatalf("old stock description did not upgrade\ngot:  %q\nwant: %q", upgraded.Description(), current.Description())
	}
	actual := upgraded.InputSchema()["properties"].(map[string]any)["intents"].(map[string]any)["description"]
	wanted := current.InputSchema()["properties"].(map[string]any)["intents"].(map[string]any)["description"]
	if actual != wanted {
		t.Fatalf("old stock schema did not upgrade\ngot:  %q\nwant: %q", actual, wanted)
	}
	if !strings.Contains(upgraded.Description(), "1-2") || !strings.Contains(actual.(string), "1-2") {
		t.Fatalf("upgraded metadata does not state the 1-2 item batch limit")
	}
}

func TestToolMetadataEnglishPreservesCustomEdits(t *testing.T) {
	original := NewToolSet(nil, "", locale.En).nodeDetail()
	translated := localizeBuiltinTools([]actool.CoreTool{original}, locale.En)[0]
	if translated.Description() != original.Description() {
		t.Fatal("wrong stock description")
	}
	translatedSchema, _ := json.Marshal(translated.InputSchema())
	originalSchema, _ := json.Marshal(original.InputSchema())
	if string(translatedSchema) != string(originalSchema) {
		t.Fatal("wrong schema descriptions")
	}
	editedSchema := cloneToolSchema(original.InputSchema())
	property := editedSchema["properties"].(map[string]any)["id"].(map[string]any)
	property["description"] = "raw custom"
	property["default"] = "raw default"
	edited := DecorateTool(original, "raw prose", editedSchema)
	checked := localizeBuiltinTools([]actool.CoreTool{edited}, locale.En)[0]
	actual := checked.InputSchema()["properties"].(map[string]any)["id"].(map[string]any)
	if checked.Description() != edited.Description() || actual["description"] != property["description"] || actual["default"] != property["default"] {
		t.Fatal("custom fields/defaults modified")
	}
}
