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
	en := renderSystem("planner", plannerDefaultTmpl, PlannerVars{Goal: "用户目标 / 원문"}, locale.En)
	ko := renderSystem("planner", plannerDefaultTmpl, PlannerVars{Goal: "用户目标 / 원문"}, locale.Ko)
	if !strings.Contains(en, "You are the planner") || !strings.Contains(ko, "당신은") {
		t.Fatal("prompt language selection failed")
	}
	for _, text := range []string{en, ko} {
		if !strings.Contains(text, "用户目标 / 원문") || strings.Contains(text, "{{.Goal}}") {
			t.Fatal("goal altered or not interpolated")
		}
	}
}

func TestEditedPromptIsNotTranslated(t *testing.T) {
	old := PromptOverride
	defer func() { PromptOverride = old }()
	const custom = "用户自己写的模板 {{.Goal}}"
	PromptOverride = func(string) (string, bool) { return custom, true }
	got := renderSystem("planner", plannerDefaultTmpl, PlannerVars{Goal: "original"}, locale.Ko)
	if got != "用户自己写的模板 original" {
		t.Fatalf("edited prompt changed: %q", got)
	}
}

func TestBuiltinPromptTranslationCoverage(t *testing.T) {
	for _, p := range []string{goalsDefaultTmpl, goalsScopeTail, plannerDefaultTmpl, workerDefaultTmpl, mainAgentDefaultTmpl, autoDefaultTmpl, pentestDefaultTmpl, DefaultAssistantPrompt, ReporterDefaultPrompt, RetesterDefaultPrompt} {
		ko, ok := locale.Lookup(locale.Ko, p)
		if !ok || ko == p || strings.TrimSpace(ko) == "" {
			t.Fatalf("missing Korean prompt: %.60s", p)
		}
		for _, contract := range []string{"{{.Goal}}", "set_constraints", "add_task_scope", "report_finding", "update_finding_report", "record_finding_retest_result"} {
			if strings.Contains(p, contract) != strings.Contains(ko, contract) {
				t.Fatalf("translation lost contract %q", contract)
			}
		}
	}
}

func TestBuiltinToolMetadataLanguagePreservesEdits(t *testing.T) {
	en := NewToolSet(nil, "", locale.En).nodeDetail()
	original := en.InputSchema()
	// Simulate a stored English default overriding a runtime Korean tool.
	ko := localizeBuiltinTools([]actool.CoreTool{en}, locale.Ko)[0]
	if ko.Description() == en.Description() {
		t.Fatal("built-in description was not localized")
	}
	if en.Description() != NewToolSet(nil, "", locale.En).nodeDetail().Description() {
		t.Fatal("shared English metadata mutated")
	}
	data, _ := json.Marshal(original)
	var edited map[string]any
	_ = json.Unmarshal(data, &edited)
	props := edited["properties"].(map[string]any)
	props["id"].(map[string]any)["description"] = "用户原文 custom description"
	custom := DecorateTool(en, "用户原文 custom tool", edited)
	localized := localizeBuiltinTools([]actool.CoreTool{custom}, locale.Ko)[0]
	if localized.Description() != "用户原文 custom tool" || localized.InputSchema()["properties"].(map[string]any)["id"].(map[string]any)["description"] != "用户原文 custom description" {
		t.Fatal("edited metadata changed")
	}
	if localized.Name() != en.Name() {
		t.Fatal("machine tool name changed")
	}
}

func TestAllShippedBuiltinPromptTranslations(t *testing.T) {
	templates := []string{goalsDefaultTmpl, goalsScopeTail, plannerDefaultTmpl, workerDefaultTmpl, mainAgentDefaultTmpl, autoDefaultTmpl, pentestDefaultTmpl, DefaultAssistantPrompt, ReporterDefaultPrompt, RetesterDefaultPrompt, settleWrapUpPrompt, plannerWrapUpDefault, mainAgentWrapUpDefault, genericWrapUpDefault, workerTaskTimeoutDefault, plannerTaskTimeoutDefault}
	if len(templates) != 16 {
		t.Fatal("external agent template inventory changed")
	}
	if err := locale.ValidateTextTranslations(templates); err != nil {
		t.Fatal(err)
	}
	for _, lang := range locale.Languages() {
		for _, english := range templates {
			translated, ok := locale.Raw(lang, english)
			if !ok {
				t.Fatal("fallback masked a missing translation")
			}
			if CanonicalBuiltinPrompt(translated) != english {
				t.Fatalf("%s stock prompt not recognized", lang)
			}
			if CanonicalBuiltinPrompt(translated+" custom edit") != translated+" custom edit" {
				t.Fatal("edited prompt canonicalized")
			}
			for _, contract := range []string{"{{.Goal}}", "set_constraints", "add_task_scope", "report_finding", "update_finding_report", "record_finding_retest_result", "confidence", "evidence_version", "frontier_open=0", "100%", "40%"} {
				if strings.Contains(english, contract) && !strings.Contains(translated, contract) {
					t.Fatalf("%s prompt %.60s lost contract %q", lang, english, contract)
				}
			}
			if strings.Contains(english, "confidence=observed") && (!strings.Contains(translated, "confidence") || !strings.Contains(translated, "observed")) {
				t.Fatalf("%s lost confidence enum", lang)
			}
		}
	}
	old := PromptOverride
	PromptOverride = nil
	defer func() { PromptOverride = old }()
	raw := "用户目标 / 원문 / {{.Goal}}"
	rendered := renderSystem("planner", plannerDefaultTmpl, PlannerVars{Goal: raw}, locale.ZhHans)
	if !strings.Contains(rendered, "你是") || !strings.Contains(rendered, raw) || strings.Contains(rendered, "%!") {
		t.Fatalf("Chinese interpolation corrupted: %s", rendered)
	}
	if !strings.Contains(outputLanguageInstruction(locale.ZhHans), "不得翻译") {
		t.Fatal("Chinese raw-content boundary missing")
	}
	for _, lang := range locale.Languages() {
		rendered := renderSystem("planner", plannerDefaultTmpl, PlannerVars{Goal: raw}, lang)
		if !strings.Contains(rendered, raw) || strings.Contains(rendered, "%!") {
			t.Fatalf("%s interpolation altered raw goal", lang)
		}
		instruction := outputLanguageInstruction(lang)
		if lang != locale.En && instruction == outputLanguageInstruction(locale.En) {
			t.Fatalf("%s output instruction fell back to English", lang)
		}
		for _, identifier := range []string{"URL", "JSON"} {
			if !strings.Contains(instruction, identifier) {
				t.Fatalf("%s output boundary lost %s", lang, identifier)
			}
		}
	}
}

func TestAddIntentPriorStockMetadataRecognizedByLocaleHashes(t *testing.T) {
	old := map[locale.Lang][2]string{
		locale.En: {
			"Create exploration directions in the frontier and link them into the exploration graph. Intents are open-ended: describe what to explore/verify/exploit in one summary sentence.\n" +
				"Prefer batching: submit this round's new directions together in intents. Returned ids match input length/order; failed items have id=0 and details in errors. For one item, omit intents and provide top-level summary.",
			"Preferred: new directions processed in order. Each item uses summary/asset_ids/parent_ids/priority. Returned ids match input length/order.",
		},
		locale.Ko: {
			"frontier에 탐색 방향을 만들고 탐색 그래프에 연결합니다. 의도는 고정 유형이 아닙니다. 탐색/검증할 내용을 summary 한 문장으로 설명하세요.\n일괄 제출을 우선하세요. 이번 라운드의 새 방향을 intents에 모아 제출하세요. ids는 입력과 같은 길이/순서이며 실패 항목은 id=0, 상세는 errors입니다. 단일 항목은 intents 없이 최상위 summary를 사용하세요.",
			"권장: 순서대로 처리할 새 방향 배열. 각 항목은 summary/asset_ids/parent_ids/priority를 사용하며 ids는 같은 길이/순서입니다.",
		},
		locale.ZhHans: {
			"生成【探索方向】写入 frontier，并连入探索链路。意图是开放的探索方向，不是固定类型——用 summary 一句话自由描述要探索/验证/利用什么。\n★优先批量：一轮筛出的多个新方向放进 intents 数组一次提交（比逐条调用省往返）。返回 ids 数组，与 intents 等长同序（失败项 id=0，详情见 errors）。单条则省略 intents 直接给顶层 summary。",
			"【优先用这个】要新增的探索方向数组，按顺序处理。每个元素字段同下方顶层字段（summary/asset_ids/parent_ids/priority）。返回 ids 与本数组等长、同序。",
		},
		locale.ZhHant: {
			"生成【探索方向】寫入 frontier，並連入探索鏈路。意圖是開放的探索方向，不是固定型別——用 summary 一句話自由描述要探索/驗證/利用什麼。\n★優先批次：一輪篩出的多個新方向放進 intents 陣列一次提交（比逐條呼叫省往返）。返回 ids 陣列，與 intents 等長同序（失敗項 id=0，詳情見 errors）。單條則省略 intents 直接給頂層 summary。",
			"【優先用這個】要新增的探索方向陣列，按順序處理。每個元素欄位同下方頂層欄位（summary/asset_ids/parent_ids/priority）。返回 ids 與本陣列等長、同序。",
		},
		locale.Ja: {
			"未探索領域に探索方向を作成し、探索グラフに紐付けます。探索方針は自由な探索です。探索・検証・悪用検証する内容を summary の 1 文で記述してください。\nバッチを推奨します。このラウンドの新しい方向を intents でまとめて送信してください。返される ids は入力の長さ・順序に一致し、失敗項目は id=0 で errors に詳細があります。単一項目では intents を省略し、最上位の summary を指定します。",
			"推奨: 新しい方向を順に処理。各項目は summary/asset_ids/parent_ids/priority を使用し、返される ids は入力の長さ・順序に一致",
		},
		locale.Es: {
			"Crear direcciones de exploración en la frontera y vincularlas al grafo de exploración. Las intenciones son abiertas: describir qué explorar/verificar/explotar en una frase de resumen.\nPrefiere lotes: envía juntas en intents las nuevas direcciones de esta ronda. Los ids coinciden en longitud/orden de entrada; los elementos fallidos tienen id=0 y detalles en errors. Para uno, omite intents y proporciona summary de nivel superior.",
			"Preferido: direcciones nuevas procesadas en orden. Cada elemento usa summary/asset_ids/parent_ids/priority. Los ids coinciden con longitud/orden de entrada.",
		},
	}
	for _, lang := range locale.Languages() {
		pair, ok := old[lang]
		if !ok {
			t.Fatalf("missing old stock fixture for %s", lang)
		}
		current := NewToolSet(nil, "", lang).addIntent()
		schema := cloneToolSchema(current.InputSchema())
		schema["properties"].(map[string]any)["intents"].(map[string]any)["description"] = pair[1]
		persisted := DecorateTool(current, pair[0], schema)
		upgraded := localizeBuiltinTools([]actool.CoreTool{persisted}, lang)[0]
		if upgraded.Description() != current.Description() {
			t.Fatalf("%s old stock description did not upgrade\ngot:  %q\nwant: %q", lang, upgraded.Description(), current.Description())
		}
		actual := upgraded.InputSchema()["properties"].(map[string]any)["intents"].(map[string]any)["description"]
		wanted := current.InputSchema()["properties"].(map[string]any)["intents"].(map[string]any)["description"]
		if actual != wanted {
			t.Fatalf("%s old stock schema did not upgrade\ngot:  %q\nwant: %q", lang, actual, wanted)
		}
		if !strings.Contains(upgraded.Description(), "1-2") || !strings.Contains(actual.(string), "1-2") {
			t.Fatalf("%s upgraded metadata does not state the 1-2 item batch limit", lang)
		}
	}
	for _, path := range []string{"description", "schema/properties/intents/description"} {
		seen := map[string]bool{}
		for _, hash := range legacyMetadataHashes("add_intent")[path] {
			seen[hash] = true
		}
		if len(seen) < 6 {
			t.Fatalf("%s has %d unique legacy hashes, want all six shipped locales", path, len(seen))
		}
	}
}

func TestToolMetadataAllShippedLanguagesAndReverse(t *testing.T) {
	original := NewToolSet(nil, "", locale.En).nodeDetail()
	for _, lang := range locale.Languages() {
		translated := localizeBuiltinTools([]actool.CoreTool{original}, lang)[0]
		wanted := NewToolSet(nil, "", lang).nodeDetail()
		if translated.Description() != wanted.Description() {
			t.Fatalf("%s wrong stock description", lang)
		}
		translatedSchema, _ := json.Marshal(translated.InputSchema())
		wantedSchema, _ := json.Marshal(wanted.InputSchema())
		if string(translatedSchema) != string(wantedSchema) {
			t.Fatalf("%s wrong schema descriptions", lang)
		}
		reversed := localizeBuiltinTools([]actool.CoreTool{translated}, locale.En)[0]
		reversedSchema, _ := json.Marshal(reversed.InputSchema())
		originalSchema, _ := json.Marshal(original.InputSchema())
		if reversed.Description() != original.Description() || string(reversedSchema) != string(originalSchema) {
			t.Fatal("stock metadata reverse translation failed")
		}
	}
	editedSchema := cloneToolSchema(original.InputSchema())
	property := editedSchema["properties"].(map[string]any)["id"].(map[string]any)
	property["description"] = "用户 raw custom"
	property["default"] = "用户 raw default"
	edited := DecorateTool(original, "用户 raw prose", editedSchema)
	translated := localizeBuiltinTools([]actool.CoreTool{edited}, locale.ZhHans)[0]
	actual := translated.InputSchema()["properties"].(map[string]any)["id"].(map[string]any)
	if translated.Description() != edited.Description() || actual["description"] != property["description"] || actual["default"] != property["default"] {
		t.Fatal("custom fields/defaults modified")
	}
}
