package intercept

import (
	"github.com/aozerbe/latticeops/locale"
	"strings"
	"testing"
)

func TestVerdictContractsRemainStrict(t *testing.T) {
	if v := ParseVerdict(`{"decision":"allow","comment":"Operation: read file; Effect if successful: return text; Rule: A5"}`); v.Action == "" {
		t.Fatal("valid English verdict rejected")
	}
	for _, input := range []string{
		`{"decision":"allow","comment":"Operation: read; Effect if successful: ; Rule: A5"}`,
		`{"decision":"allow","comment":"Operation: read; Effect if successful: text; Rule: A5","extra":"bypass"}`,
		`{"decision":"ALLOW","comment":"Operation: read; Effect if successful: text; Rule: A5"}`,
	} {
		if v := ParseVerdict(input); v.Action != "" {
			t.Fatalf("invalid contract accepted: %s", input)
		}
	}
}

func TestJudgePromptPreservesPolicyAndCustomText(t *testing.T) {
	p := EffectiveJudgePrompt(DefaultJudgePrompt, locale.En)
	for _, rule := range []string{"D1", "D2", "D3", "D4", "D5", "D6", "A1", "A2", "A3", "A4", "A5", "A6", "ASK", "DEFAULT", "tool_name", "arguments"} {
		if !strings.Contains(p, rule) {
			t.Fatalf("en prompt lost %s", rule)
		}
	}
	contract := locale.Text(locale.En, JudgeOutputContract)
	if strings.Count(p, contract) != 1 {
		t.Fatal("en duplicated/missing output contract")
	}
	custom := "custom operator policy"
	if got := EffectiveJudgePrompt(custom, locale.En); !strings.HasPrefix(got, custom) {
		t.Fatal("custom policy rewritten")
	}
}
