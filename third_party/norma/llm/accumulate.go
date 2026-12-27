package llm

import (
	"encoding/json"
	"strings"
)

// Accumulator reassembles a complete assistant Message from a stream of
// normalized StreamEvents. The harness feeds every event to Add; once the
// stream ends, Message returns the finished assistant turn (text, thinking, and
// tool_use blocks in arrival order).
type Accumulator struct {
	blocks     []ContentBlock
	toolInputs []*strings.Builder
	textBuf    *strings.Builder
	thinkBuf   *strings.Builder
	thinkSig   string // signature for the current thinking block
	StopReason string
	Usage      Usage
}

// NewAccumulator returns an empty Accumulator.
func NewAccumulator() *Accumulator { return &Accumulator{} }

// Add folds one event into the accumulator.
func (a *Accumulator) Add(ev StreamEvent) {
	switch ev.Type {
	case SEMessageStart:
		a.Usage.Add(ev.Usage)
	case SETextDelta:
		if a.textBuf == nil {
			a.flushThinking()
			a.textBuf = &strings.Builder{}
		}
		a.textBuf.WriteString(ev.Text)
	case SEThinkingDelta:
		if a.thinkBuf == nil {
			a.flushText()
			a.thinkBuf = &strings.Builder{}
		}
		a.thinkBuf.WriteString(ev.Text)
	case SEThinkingSignature:
		a.thinkSig = ev.Text
	case SEToolUseStart:
		a.flushText()
		a.flushThinking()
		a.blocks = append(a.blocks, ContentBlock{Type: BlockToolUse, ID: ev.ToolID, Name: ev.ToolName})
		a.toolInputs = append(a.toolInputs, &strings.Builder{})
	case SEToolInputJSON:
		if n := len(a.toolInputs); n > 0 {
			a.toolInputs[n-1].WriteString(ev.Text)
		}
	case SEMessageDelta:
		if ev.StopReason != "" {
			a.StopReason = ev.StopReason
		}
		a.Usage.Add(ev.Usage)
	case SEMessageStop:
		a.flushText()
		a.flushThinking()
	}
}

func (a *Accumulator) flushText() {
	if a.textBuf != nil {
		if s := a.textBuf.String(); s != "" {
			a.blocks = append(a.blocks, TextBlock(s))
		}
		a.textBuf = nil
	}
}

func (a *Accumulator) flushThinking() {
	if a.thinkBuf != nil {
		if s := a.thinkBuf.String(); s != "" {
			a.blocks = append(a.blocks, ContentBlock{
				Type:      BlockThinking,
				Thinking:  s,
				Signature: a.thinkSig,
			})
		}
		a.thinkBuf = nil
		a.thinkSig = ""
	}
}

// ToolInputError records a tool call whose non-empty streamed arguments failed JSON parsing.
type ToolInputError struct {
	Index    int
	ToolID   string
	ToolName string
	Raw      string
	Err      error
}

// ValidateToolInput trims raw streamed tool arguments and checks JSON validity.
// Empty inputs normalize to "{}" with nil error. Non-empty invalid JSON returns
// "{}" as a safe API-replay fallback alongside the underlying parse error.
func ValidateToolInput(raw string) (normalized string, parseErr error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "{}", nil
	}
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return "{}", err
	}
	return s, nil
}

// ToolInputErrors returns diagnostics for every tool_use block in the stream
// whose non-empty arguments were not valid JSON.
func (a *Accumulator) ToolInputErrors() []ToolInputError {
	var errs []ToolInputError
	ti := 0
	for _, b := range a.blocks {
		if b.Type != BlockToolUse {
			continue
		}
		raw := strings.TrimSpace(a.toolInputs[ti].String())
		if _, err := ValidateToolInput(raw); err != nil {
			errs = append(errs, ToolInputError{
				Index:    ti,
				ToolID:   b.ID,
				ToolName: b.Name,
				Raw:      raw,
				Err:      err,
			})
		}
		ti++
	}
	return errs
}

// ToolInputError returns the JSON argument parse error for the given tool_use ID, if any.
func (a *Accumulator) ToolInputError(toolID string) (ToolInputError, bool) {
	if toolID == "" {
		return ToolInputError{}, false
	}
	for _, e := range a.ToolInputErrors() {
		if e.ToolID == toolID {
			return e, true
		}
	}
	return ToolInputError{}, false
}

// Message finalizes and returns the assembled assistant message. Empty or
// malformed tool inputs fall back to "{}" for API replay safety while parse
// failures remain queryable via ToolInputErrors.
func (a *Accumulator) Message() Message {
	a.flushText()
	a.flushThinking()
	ti := 0
	out := make([]ContentBlock, len(a.blocks))
	for i, b := range a.blocks {
		if b.Type == BlockToolUse {
			raw, _ := ValidateToolInput(a.toolInputs[ti].String())
			ti++
			b.Input = json.RawMessage(raw)
		}
		out[i] = b
	}
	return Message{Role: RoleAssistant, Content: out}
}
