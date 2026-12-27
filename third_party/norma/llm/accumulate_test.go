package llm

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAccumulatorTracksInvalidToolJSONDiagnostics(t *testing.T) {
	acc := NewAccumulator()
	for _, ev := range []StreamEvent{
		{Type: SEToolUseStart, ToolID: "t_bad", ToolName: "Bash"},
		{Type: SEToolInputJSON, Text: `{"command":"echo hi`}, // truncated invalid JSON
		{Type: SEToolUseStart, ToolID: "t_empty", ToolName: "TaskList"},
		{Type: SEToolUseStart, ToolID: "t_ok", ToolName: "Read"},
		{Type: SEToolInputJSON, Text: `{"file_path":"/tmp/x"}`},
		{Type: SEMessageStop},
	} {
		acc.Add(ev)
	}

	errs := acc.ToolInputErrors()
	if len(errs) != 1 {
		t.Fatalf("ToolInputErrors() len = %d, want 1 (%+v)", len(errs), errs)
	}
	if errs[0].ToolID != "t_bad" || errs[0].ToolName != "Bash" || errs[0].Raw != `{"command":"echo hi` || errs[0].Err == nil {
		t.Fatalf("unexpected ToolInputError: %+v", errs[0])
	}
	if got, ok := acc.ToolInputError("t_bad"); !ok || got.ToolName != "Bash" {
		t.Fatalf("ToolInputError(t_bad) = %+v, ok=%v", got, ok)
	}
	if _, ok := acc.ToolInputError("t_empty"); ok {
		t.Fatal("empty tool input must not be reported as invalid JSON")
	}
	if _, ok := acc.ToolInputError("t_ok"); ok {
		t.Fatal("valid tool input must not be reported as invalid JSON")
	}

	msg := acc.Message()
	uses := msg.ToolUses()
	if len(uses) != 3 {
		t.Fatalf("ToolUses() len = %d, want 3", len(uses))
	}
	// API-replay message remains valid JSON even for the broken call.
	for i, u := range uses {
		if !json.Valid(u.Input) {
			t.Fatalf("ToolUses[%d].Input is not valid JSON: %q", i, u.Input)
		}
	}
	if string(uses[0].Input) != "{}" {
		t.Fatalf("invalid tool input replay fallback = %q, want {}", uses[0].Input)
	}
	if string(uses[1].Input) != "{}" {
		t.Fatalf("empty tool input = %q, want {}", uses[1].Input)
	}
	if string(uses[2].Input) != `{"file_path":"/tmp/x"}` {
		t.Fatalf("valid tool input = %q", uses[2].Input)
	}

	if _, err := ValidateToolInput(`not-json`); err == nil || !strings.Contains(err.Error(), "invalid character") {
		t.Fatalf("ValidateToolInput(not-json) = %v, want JSON syntax error", err)
	}
}
