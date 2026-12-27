package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
)

type openaiProvider struct {
	cfg               Config
	omitStreamOptions atomic.Bool
	omitThinking      atomic.Bool
}

type oaMessage struct {
	Role             string       `json:"role"`
	Content          string       `json:"content,omitempty"`
	ReasoningContent string       `json:"reasoning_content,omitempty"`
	ToolCalls        []oaToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string       `json:"tool_call_id,omitempty"`
}

type oaToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Index    *int   `json:"index,omitempty"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// oaTextContent unmarshals OpenAI message/delta content whether the endpoint
// emits a plain JSON string, null, or an array of content-part objects.
type oaTextContent string

func (c *oaTextContent) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*c = ""
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*c = oaTextContent(s)
		return nil
	}
	if trimmed[0] == '[' {
		var parts []struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal(trimmed, &parts); err != nil {
			return err
		}
		var sb strings.Builder
		for _, p := range parts {
			if p.Type == "" || p.Type == "text" || p.Type == "output_text" {
				if p.Text != "" {
					sb.WriteString(p.Text)
				} else if p.Content != "" {
					sb.WriteString(p.Content)
				}
			}
		}
		*c = oaTextContent(sb.String())
		return nil
	}
	if trimmed[0] == '{' {
		var part struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(trimmed, &part); err == nil {
			*c = oaTextContent(part.Text)
			return nil
		}
	}
	return fmt.Errorf("openai: unsupported content JSON shape")
}

type oaTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Parameters  map[string]any `json:"parameters"`
	} `json:"function"`
}

type oaThinking struct {
	Type string `json:"type"`
}

type oaReasoningDetail struct {
	Type    string `json:"type"`
	Text    string `json:"text"`
	Summary string `json:"summary"`
}

type oaOpenRouterReasoning struct {
	Effort    string `json:"effort,omitempty"`
	MaxTokens *int   `json:"max_tokens,omitempty"`
	Exclude   *bool  `json:"exclude,omitempty"`
}

type oaReq struct {
	Model    string      `json:"model"`
	Messages []oaMessage `json:"messages"`
	Tools    []oaTool    `json:"tools,omitempty"`
	// MaxTokens and MaxCompletionTokens are mutually exclusive: buildBody fills
	// exactly one of them per Config.MaxTokensField, and omitempty drops the
	// other. Sending both would make OpenAI reject the request.
	MaxTokens           int                    `json:"max_tokens,omitempty"`
	MaxCompletionTokens int                    `json:"max_completion_tokens,omitempty"`
	Temperature         *float64               `json:"temperature,omitempty"`
	Stop                []string               `json:"stop,omitempty"`
	Thinking            *oaThinking            `json:"thinking,omitempty"`
	ReasoningEffort     string                 `json:"reasoning_effort,omitempty"`
	Reasoning           *oaOpenRouterReasoning `json:"reasoning,omitempty"`
	Provider            *ProviderRouting       `json:"provider,omitempty"`
	Models              []string               `json:"models,omitempty"`
	Transforms          []string               `json:"transforms,omitempty"`
	Stream              bool                   `json:"stream"`
	StreamOptions       *oaStreamOpts          `json:"stream_options,omitempty"`
}

type oaStreamOpts struct {
	IncludeUsage bool `json:"include_usage"`
}

// toOpenAIMessages flattens the unified model into OpenAI's role-based format:
// assistant tool_use → tool_calls; user-embedded tool_result → standalone
// role:tool messages; system prompt → leading system message (FR-03.6).
func toOpenAIMessages(system string, msgs []Message) []oaMessage {
	out := make([]oaMessage, 0, len(msgs)+1)
	if system != "" {
		out = append(out, oaMessage{Role: "system", Content: system})
	}
	for _, m := range msgs {
		switch m.Role {
		case RoleAssistant:
			om := oaMessage{Role: "assistant"}
			var text strings.Builder
			var reasoning strings.Builder
			for _, b := range m.Content {
				switch b.Type {
				case BlockText:
					text.WriteString(b.Text)
				case BlockThinking:
					// DeepSeek-style thinking mode requires the previous turn's
					// reasoning_content to be passed back verbatim; dropping it
					// makes the API reject the request with a 400. Thinking text
					// lives in b.Thinking (not b.Text) — see ContentBlock.
					reasoning.WriteString(b.Thinking)
				case BlockToolUse:
					tc := oaToolCall{ID: b.ID, Type: "function"}
					tc.Function.Name = b.Name
					tc.Function.Arguments = string(b.Input)
					if tc.Function.Arguments == "" {
						tc.Function.Arguments = "{}"
					}
					om.ToolCalls = append(om.ToolCalls, tc)
				}
			}
			om.Content = text.String()
			if s := reasoning.String(); s != "" {
				om.ReasoningContent = s
			}
			// OpenAI requires every assistant message to carry content or
			// tool_calls; Content's omitempty would otherwise serialize a
			// content-less turn to a bare {"role":"assistant"} and the API 400s
			// with "content or tool_calls must be set". Rather than drop such a
			// turn, keep it with a minimal placeholder: a thinking-only turn must
			// stay so its reasoning_content is passed back (DeepSeek-style
			// thinking mode requires it), and keeping the assistant turn also
			// preserves user/assistant alternation for gateways that enforce it
			// (dropping it would leave two adjacent user messages).
			if om.Content == "" && len(om.ToolCalls) == 0 {
				om.Content = "…"
			}
			out = append(out, om)
		case RoleUser:
			var text strings.Builder
			var toolMsgs []oaMessage
			for _, b := range m.Content {
				switch b.Type {
				case BlockText:
					text.WriteString(b.Text)
				case BlockToolResult:
					toolMsgs = append(toolMsgs, oaMessage{Role: "tool", ToolCallID: b.ToolUseID, Content: flattenText(b.Content)})
				}
			}
			out = append(out, toolMsgs...)
			if s := text.String(); s != "" {
				out = append(out, oaMessage{Role: "user", Content: s})
			}
		}
	}
	return out
}

// reasoningElidedPlaceholder stands in for a thinking turn's reasoning_content
// when it was lost upstream (context compaction) yet the turn still replays
// tool_calls. Sending a minimal non-empty value keeps the request valid for
// providers that only require the field to be present; the real content is
// preserved by the compaction layer, so this path is a last resort.
const reasoningElidedPlaceholder = "(reasoning elided by context compaction)"

// sanitizeOpenAIMessages enforces, at the provider boundary, the two structural
// invariants OpenAI-compatible endpoints validate — regardless of what produced
// req.Messages (noa compaction, the built-in compactor, or a host that assembled
// them directly):
//
//   - Every assistant tool_call is answered by a following role:tool message,
//     and every role:tool answers a tool_call still present. A half-pair in
//     either direction is a 400 ("tool_calls must be followed by tool messages"
//     / an unexpected tool message).
//   - In thinking mode, an assistant message replaying tool_calls carries
//     reasoning_content. If a gap slips through despite the upstream repair, a
//     minimal placeholder is sent rather than letting a strict provider reject
//     the bare tool_calls turn.
//
// It is a defensive backstop, not the primary repair: the fixes that keep the
// real content whole upstream should mean the placeholder path never runs. The
// input slice is mutated in place and also returned.
func sanitizeOpenAIMessages(msgs []oaMessage, thinking bool) []oaMessage {
	// Which tool_call ids actually have a role:tool response.
	responded := map[string]bool{}
	for _, m := range msgs {
		if m.Role == "tool" && m.ToolCallID != "" {
			responded[m.ToolCallID] = true
		}
	}
	// Pass 1: drop unanswered tool_calls from each assistant message.
	for i := range msgs {
		if !thinking {
			msgs[i].ReasoningContent = ""
		}
		if msgs[i].Role != "assistant" || len(msgs[i].ToolCalls) == 0 {
			continue
		}
		kept := make([]oaToolCall, 0, len(msgs[i].ToolCalls))
		for _, tc := range msgs[i].ToolCalls {
			if responded[tc.ID] {
				kept = append(kept, tc)
			}
		}
		msgs[i].ToolCalls = kept
		if thinking && len(kept) > 0 && msgs[i].ReasoningContent == "" {
			msgs[i].ReasoningContent = reasoningElidedPlaceholder
		}
		// An assistant message must carry content or tool_calls; a turn emptied by
		// the drop above would serialize to a bare {"role":"assistant"} and 400.
		if msgs[i].Content == "" && len(msgs[i].ToolCalls) == 0 {
			msgs[i].Content = "…"
		}
	}
	// Pass 2: drop role:tool messages whose call no longer survives.
	surviving := map[string]bool{}
	for _, m := range msgs {
		if m.Role == "assistant" {
			for _, tc := range m.ToolCalls {
				surviving[tc.ID] = true
			}
		}
	}
	out := make([]oaMessage, 0, len(msgs))
	for _, m := range msgs {
		if m.Role == "tool" && m.ToolCallID != "" && !surviving[m.ToolCallID] {
			continue
		}
		out = append(out, m)
	}
	return out
}

func flattenText(blocks []ContentBlock) string {
	var s strings.Builder
	for _, b := range blocks {
		if b.Type == BlockText {
			s.WriteString(b.Text)
		}
	}
	return s.String()
}

func normalizeToolSchema(schema map[string]any) map[string]any {
	if schema == nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	t, _ := schema["type"].(string)
	props, hasProps := schema["properties"]
	_, hasAnyOf := schema["anyOf"]
	_, hasOneOf := schema["oneOf"]
	_, hasAllOf := schema["allOf"]
	needsType := t == "" && !hasAnyOf && !hasOneOf && !hasAllOf
	needsProps := (t == "object" || needsType) && (!hasProps || props == nil)
	if !needsType && !needsProps {
		return schema
	}
	cp := make(map[string]any, len(schema)+2)
	for k, v := range schema {
		cp[k] = v
	}
	if needsType {
		cp["type"] = "object"
	}
	if needsProps {
		cp["properties"] = map[string]any{}
	}
	return cp
}

func peekLeadingJSON(r io.Reader) ([]byte, bool, io.Reader, error) {
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		b, err := br.ReadByte()
		if err != nil {
			if err == io.EOF {
				return nil, false, br, nil
			}
			return nil, false, br, err
		}
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
			continue
		}
		_ = br.UnreadByte()
		if b == '{' {
			raw, rerr := io.ReadAll(io.LimitReader(br, 4<<20))
			return raw, true, nil, rerr
		}
		return nil, false, br, nil
	}
}

func openAIHost(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
}

func isOpenRouterBaseURL(rawURL string) bool {
	host := openAIHost(rawURL)
	return host == "openrouter.ai" || strings.HasSuffix(host, ".openrouter.ai")
}

func supportsOpenAIThinkingField(cfg Config) bool {
	switch openAIHost(cfg.BaseURL) {
	case "api.openai.com", "api.groq.com", "openrouter.ai", "api.together.xyz",
		"api.fireworks.ai", "api.mistral.ai", "api.perplexity.ai", "generativelanguage.googleapis.com":
		return false
	}
	m := strings.ToLower(strings.TrimSpace(cfg.Model))
	for _, prefix := range []string{
		"gpt-", "o1", "o3", "o4", "chatgpt-", "codex-",
		"llama", "meta-llama/", "mistral", "mixtral", "gemma",
		"qwen", "kimi", "moonshot", "swe-", "google/", "anthropic/", "openai/",
	} {
		if strings.HasPrefix(m, prefix) {
			return false
		}
	}
	return true
}

func supportsOpenAIStreamOptions(cfg Config) bool {
	switch openAIHost(cfg.BaseURL) {
	case "api.mistral.ai", "api.perplexity.ai":
		return false
	}
	return true
}

func isCompatParam400(err error, paramMarkers ...string) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	if !strings.Contains(s, "status 400") {
		return false
	}
	hasParam := false
	for _, p := range paramMarkers {
		if strings.Contains(s, p) {
			hasParam = true
			break
		}
	}
	if !hasParam {
		return false
	}
	for _, reject := range []string{
		"unsupported", "unknown", "unrecognized", "extra", "invalid", "not permitted", "unexpected",
	} {
		if strings.Contains(s, reject) {
			return true
		}
	}
	return false
}

func (p *openaiProvider) buildBody(req CompletionRequest, stream bool) ([]byte, error) {
	// A non-empty per-request override (req.Thinking) wins over Config.ThinkingType.
	thinkingType := p.cfg.ThinkingType
	if req.Thinking != "" {
		thinkingType = req.Thinking
	}
	allowThinking := !p.omitThinking.Load() && supportsOpenAIThinkingField(p.cfg)
	// The request is in thinking mode when thinking is actively enabled (not
	// "disabled") or reasoning effort is set without disabling thinking, AND the
	// endpoint supports that dialect.
	thinking := allowThinking && thinkingType != "disabled" && (thinkingType != "" || p.cfg.ReasoningEffort != "")

	msgs := toOpenAIMessages(joinSystem(req.System), req.Messages)
	msgs = sanitizeOpenAIMessages(msgs, thinking)

	body := oaReq{
		Model:       p.cfg.Model,
		Messages:    msgs,
		Temperature: req.Temperature,
		Stop:        req.Stop,
		Stream:      stream,
	}
	// The output cap goes into exactly one key. Reasoning models accept only
	// "max_completion_tokens"; everything else still takes "max_tokens", which
	// stays the default so existing configs are untouched.
	if p.cfg.MaxTokensField == MaxTokensFieldCompletion {
		body.MaxCompletionTokens = req.MaxTokens
	} else {
		body.MaxTokens = req.MaxTokens
	}
	// stream_options.include_usage is a streaming-only field; some gateways reject
	// it, so omit when known-unsupported or after a 400 compatibility fallback.
	if stream && !p.omitStreamOptions.Load() && supportsOpenAIStreamOptions(p.cfg) {
		body.StreamOptions = &oaStreamOpts{IncludeUsage: true}
	}
	if isOpenRouterBaseURL(p.cfg.BaseURL) {
		effort := strings.TrimSpace(p.cfg.ReasoningEffort)
		var maxTokens *int
		if p.cfg.ReasoningMaxTokens != nil && *p.cfg.ReasoningMaxTokens > 0 {
			v := *p.cfg.ReasoningMaxTokens
			maxTokens = &v
		}
		var exclude *bool
		if p.cfg.ReasoningExclude != nil {
			v := *p.cfg.ReasoningExclude
			exclude = &v
		} else if thinkingType == "disabled" {
			v := true
			exclude = &v
		}
		if effort != "" || maxTokens != nil || exclude != nil {
			body.Reasoning = &oaOpenRouterReasoning{
				Effort:    effort,
				MaxTokens: maxTokens,
				Exclude:   exclude,
			}
		}
		if routing := p.cfg.ProviderRouting.Normalized(); routing != nil {
			body.Provider = routing
		}
		if models := cleanRoutingList(p.cfg.ProviderModels, false); len(models) > 0 {
			body.Models = models
		}
		if transforms := cleanRoutingList(p.cfg.Transforms, false); len(transforms) > 0 {
			body.Transforms = transforms
		}
	} else {
		if thinkingType != "" && allowThinking {
			body.Thinking = &oaThinking{Type: thinkingType}
		}
		body.ReasoningEffort = p.cfg.ReasoningEffort // omitempty drops it when unset
	}
	for _, t := range req.Tools {
		var ot oaTool
		ot.Type = "function"
		ot.Function.Name = t.Name
		ot.Function.Description = t.Description
		ot.Function.Parameters = normalizeToolSchema(t.InputSchema)
		body.Tools = append(body.Tools, ot)
	}
	return json.Marshal(body)
}

// emptyResponseRetries is the DEFAULT bound on how many times a completed-but-
// empty response is re-requested before it is surfaced as-is (override per
// Config with EmptyResponseRetries). Kept low and separate from the
// network-level retries() knob: an empty-response retry re-sends the whole
// prompt (expensive on large contexts), and the failure is effectively binary —
// a transient parser/sampling glitch clears on the next attempt, a deterministic
// stall never does — so a third+ attempt mostly burns tokens.
const emptyResponseRetries = 2

// isEmptyResponseRetryable reports whether a completed response that produced no
// content blocks should be retried. Only a normal stop qualifies: a max_tokens
// truncation is the harness's to escalate (retrying would fight that), and any
// stop that actually carried content never reaches this check.
func isEmptyResponseRetryable(stopReason string) bool {
	return stopReason == "end_turn" || stopReason == ""
}

// errStreamTruncated marks a stream that ended without any completion marker
// (no finish_reason chunk, no [DONE] sentinel) — a dropped mid-turn connection
// rather than a finished response.
var errStreamTruncated = errors.New("openai: stream ended before completion marker")

func (p *openaiProvider) doWithCompatFallback(ctx context.Context, req CompletionRequest, stream bool, accept string) (*http.Response, error) {
	for compatTry := 0; compatTry < 3; compatTry++ {
		body, err := p.buildBody(req, stream)
		if err != nil {
			return nil, err
		}
		resp, err := doStream(ctx, p.cfg, p.cfg.BaseURL+"/chat/completions", body, func(r *http.Request) {
			r.Header.Set("content-type", "application/json")
			r.Header.Set("authorization", "Bearer "+p.cfg.APIKey)
			r.Header.Set("accept", accept)
			if isOpenRouterBaseURL(p.cfg.BaseURL) {
				r.Header.Set("HTTP-Referer", "https://latticeops.local")
				r.Header.Set("X-Title", "LatticeOps")
			}
		}, "openai")
		if err == nil {
			return resp, nil
		}
		retried := false
		if stream && !p.omitStreamOptions.Load() && isCompatParam400(err, "stream_options", "include_usage") {
			p.omitStreamOptions.Store(true)
			retried = true
		}
		if !p.omitThinking.Load() && isCompatParam400(err, "thinking", "reasoning_content") {
			p.omitThinking.Store(true)
			retried = true
		}
		if !retried {
			return nil, enrichOpenAIHTTPError(err)
		}
	}
	return nil, errors.New("openai: compatibility fallback retries exhausted")
}

func (p *openaiProvider) Stream(ctx context.Context, req CompletionRequest) iter.Seq2[StreamEvent, error] {
	return func(yield func(StreamEvent, error) bool) {
		for attempt := 0; ; attempt++ {
			resp, err := p.doWithCompatFallback(ctx, req, true, "text/event-stream")
			if err != nil {
				yield(StreamEvent{}, err)
				return
			}

			rawJSON, isJSON, bodyReader, perr := peekLeadingJSON(resp.Body)
			if perr != nil {
				resp.Body.Close()
				yield(StreamEvent{}, perr)
				return
			}
			if isJSON {
				resp.Body.Close()
				if ferr := parseOpenAIFrameError(string(rawJSON)); ferr != nil {
					yield(StreamEvent{}, ferr)
					return
				}
				yield(StreamEvent{}, fmt.Errorf("openai: unexpected JSON response on stream: %s", truncate(string(bytes.TrimSpace(rawJSON)), 500)))
				return
			}

			// Consume one attempt's stream. State is fresh per attempt (a retry
			// re-reads from a new response). emitted tracks whether any content
			// event was yielded — a retry only happens when nothing was, so the
			// consumer never sees duplicated content across attempts.
			scan := newSSEScanner(bodyReader)
			state := newOpenAIStreamState()
			var stopReason string
			var usage Usage
			emitted := false
			consumerStopped := false
			var streamErr error
			// terminated records whether the stream carried ANY completion
			// marker: a chunk with finish_reason, or the [DONE] sentinel. A
			// clean completion always has at least one; a connection that drops
			// mid-turn (or a gateway that silently gives up after headers are
			// sent, as the devin-acp bridge does on a failed upstream turn)
			// delivers neither.
			terminated := false
			for {
				_, data, serr := scan.next()
				if serr == io.EOF {
					break
				}
				if serr != nil {
					streamErr = serr
					break
				}
				data = strings.TrimSpace(data)
				if data == "" {
					continue
				}
				if data == "[DONE]" {
					terminated = true
					break
				}
				if ferr := parseOpenAIFrameError(data); ferr != nil {
					streamErr = ferr
					break
				}
				evs, sr, u, ok := parseOpenAIFrameState(data, state)
				if sr != "" {
					stopReason = sr
					terminated = true
				}
				if ok {
					usage = u
				}
				for _, ev := range evs {
					emitted = true
					if !yield(ev, nil) {
						consumerStopped = true
						break
					}
				}
				if consumerStopped {
					break
				}
			}
			resp.Body.Close()

			if consumerStopped {
				return
			}
			if streamErr != nil {
				yield(StreamEvent{}, streamErr)
				return
			}
			if !terminated {
				// Truncated stream: the connection ended without a completion
				// marker. Treating this as end_turn would fabricate a clean
				// completion out of a failed turn — pending tool calls
				// silently dropped, token usage misrecorded as a healthy
				// zero-output response. When nothing was emitted yet the retry
				// is duplication-safe, mirroring the empty-completion path.
				if !emitted && attempt < p.cfg.emptyRetries() {
					if !backoffSleep(ctx, p.cfg.emptyRetryDelay(attempt)) {
						yield(StreamEvent{}, ctx.Err())
						return
					}
					continue
				}
				yield(StreamEvent{}, errStreamTruncated)
				return
			}
			// Empty completion: re-request a few times before surfacing it. Safe
			// to retry because nothing was yielded downstream this attempt.
			if !emitted && isEmptyResponseRetryable(stopReason) && attempt < p.cfg.emptyRetries() {
				if !backoffSleep(ctx, p.cfg.emptyRetryDelay(attempt)) {
					yield(StreamEvent{}, ctx.Err())
					return
				}
				continue
			}
			if !yield(StreamEvent{Type: SEMessageDelta, StopReason: stopReason, Usage: usage}, nil) {
				return
			}
			yield(StreamEvent{Type: SEMessageStop}, nil)
			return
		}
	}
}

// Complete performs a real non-streaming completion: it sends stream:false and
// parses the single JSON response body into a full assistant Message. It returns
// the assembled message, the normalized stop reason, and token usage. A 200
// response whose body is an error object (some gateways do this instead of a 4xx)
// is surfaced as an error rather than an empty completion.
func (p *openaiProvider) Complete(ctx context.Context, req CompletionRequest) (Message, string, Usage, error) {
	for attempt := 0; ; attempt++ {
		resp, err := p.doWithCompatFallback(ctx, req, false, "application/json")
		if err != nil {
			return Message{}, "", Usage{}, err
		}
		raw, rerr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if rerr != nil {
			return Message{}, "", Usage{}, rerr
		}
		msg, stop, usage, perr := parseOpenAIResponse(raw)
		if perr != nil {
			return Message{}, "", Usage{}, perr
		}
		// Empty completion (no content blocks): re-request a few times before
		// returning it, mirroring the streaming path.
		if len(msg.Content) == 0 && isEmptyResponseRetryable(stop) && attempt < p.cfg.emptyRetries() {
			if !backoffSleep(ctx, p.cfg.emptyRetryDelay(attempt)) {
				return Message{}, "", Usage{}, ctx.Err()
			}
			continue
		}
		return msg, stop, usage, nil
	}
}

// parseOpenAIResponse decodes a non-streaming Chat Completions response body into
// the neutral Message model. reasoning_content/reasoning (a reasoning model's
// thinking) is mapped to a thinking block; content to a text block; tool_calls to
// tool_use blocks — the same shape the streaming path accumulates.
func parseOpenAIResponse(raw []byte) (Message, string, Usage, error) {
	var r struct {
		Choices []struct {
			Message struct {
				Content          oaTextContent       `json:"content"`
				ReasoningContent string              `json:"reasoning_content"`
				Reasoning        string              `json:"reasoning"`
				ReasoningText    string              `json:"reasoning_text"`
				ReasoningDetails []oaReasoningDetail `json:"reasoning_details"`
				Refusal          string              `json:"refusal"`
				ToolCalls        []oaToolCall        `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *struct {
			PromptTokens        int `json:"prompt_tokens"`
			CompletionTokens    int `json:"completion_tokens"`
			PromptTokensDetails struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
		Error *struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return Message{}, "", Usage{}, fmt.Errorf("openai: decode response: %w (body: %s)", err, truncate(string(raw), 500))
	}
	if r.Error != nil {
		if ferr := parseOpenAIFrameError(string(raw)); ferr != nil {
			return Message{}, "", Usage{}, ferr
		}
		return Message{}, "", Usage{}, fmt.Errorf("openai: %s", r.Error.Message)
	}
	var usage Usage
	if r.Usage != nil {
		usage = Usage{
			InputTokens:     r.Usage.PromptTokens,
			OutputTokens:    r.Usage.CompletionTokens,
			CacheReadTokens: r.Usage.PromptTokensDetails.CachedTokens,
		}
	}
	if len(r.Choices) == 0 {
		return Message{}, "", usage, fmt.Errorf("openai: empty response (no choices; body: %s)", truncate(string(raw), 500))
	}
	ch := r.Choices[0]
	var blocks []ContentBlock
	think := pickReasoning(ch.Message.ReasoningContent, ch.Message.Reasoning, ch.Message.ReasoningText)
	if think == "" {
		think = pickReasoningDetails(ch.Message.ReasoningDetails)
	}
	if think != "" {
		blocks = append(blocks, ContentBlock{Type: BlockThinking, Thinking: think})
	}
	if ch.Message.Content != "" {
		blocks = append(blocks, TextBlock(string(ch.Message.Content)))
	} else if ch.Message.Refusal != "" {
		// A refused turn carries content:null and the reason in `refusal`. Reading
		// only content would hand the caller an empty assistant turn — the model
		// did answer, it just declined.
		blocks = append(blocks, TextBlock(ch.Message.Refusal))
	}
	for _, tc := range ch.Message.ToolCalls {
		in := tc.Function.Arguments
		if strings.TrimSpace(in) == "" {
			in = "{}"
		}
		blocks = append(blocks, ContentBlock{Type: BlockToolUse, ID: tc.ID, Name: tc.Function.Name, Input: []byte(in)})
	}
	return Message{Role: RoleAssistant, Content: blocks}, mapOpenAIFinish(ch.FinishReason), usage, nil
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

// pickReasoning returns the thinking text a Chat Completions payload carries,
// taking the first non-empty field in priority order. Gateways disagree on the
// name: reasoning_content is the DeepSeek style; `reasoning` is what OpenRouter
// and vLLM's reasoning parsers emit; `reasoning_text` shows up on some others.
// Reading only one silently drops a whole turn of thinking — and when the model
// puts everything there (an unclosed </think>), the turn decodes to an empty
// message that looks like the model just said nothing. Trying them in order also
// deduplicates: a gateway that echoes the same text in two fields (e.g. chutes.ai
// sends reasoning_content AND reasoning) contributes it once, not twice.
func pickReasoning(fields ...string) string {
	for _, f := range fields {
		if f != "" {
			return f
		}
	}
	return ""
}

func pickReasoningDetails(details []oaReasoningDetail) string {
	if len(details) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, d := range details {
		if d.Text != "" {
			sb.WriteString(d.Text)
		} else if d.Summary != "" {
			sb.WriteString(d.Summary)
		}
	}
	return sb.String()
}

type openAIErrorMetadata struct {
	ProviderName string          `json:"provider_name"`
	ModelSlug    string          `json:"model_slug"`
	Raw          json.RawMessage `json:"raw"`
	Reasons      json.RawMessage `json:"reasons"`
}

func formatOpenRouterRaw(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return truncate(strings.TrimSpace(s), 300)
		}
	}
	var buf bytes.Buffer
	if json.Compact(&buf, trimmed) == nil {
		return truncate(buf.String(), 300)
	}
	return truncate(string(trimmed), 300)
}

func formatOpenRouterReasons(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var list []string
	if json.Unmarshal(trimmed, &list) == nil {
		var clean []string
		for _, item := range list {
			if s := strings.TrimSpace(item); s != "" {
				clean = append(clean, s)
			}
		}
		return truncate(strings.Join(clean, "; "), 300)
	}
	var m map[string]any
	if json.Unmarshal(trimmed, &m) == nil && len(m) > 0 {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%v", k, m[k]))
		}
		return truncate(strings.Join(parts, "; "), 300)
	}
	return formatOpenRouterRaw(trimmed)
}

func decodeErrorCode(raw json.RawMessage) (str string, num int) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", 0
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			s = strings.TrimSpace(s)
			if n, err := strconv.Atoi(s); err == nil {
				return s, n
			}
			return s, 0
		}
	}
	var n int
	if json.Unmarshal(trimmed, &n) == nil {
		return strconv.Itoa(n), n
	}
	return string(trimmed), 0
}

func enrichOpenAIHTTPError(err error) error {
	if err == nil {
		return nil
	}
	s := err.Error()
	const prefix = "openai: status "
	if !strings.HasPrefix(s, prefix) {
		return err
	}
	rest := s[len(prefix):]
	colon := strings.Index(rest, ": ")
	if colon <= 0 {
		return err
	}
	statusCode, convErr := strconv.Atoi(strings.TrimSpace(rest[:colon]))
	if convErr != nil {
		return err
	}
	body := strings.TrimSpace(rest[colon+2:])
	if body == "" || body[0] != '{' {
		return err
	}
	if parsed := parseOpenAIErrorWithStatus(body, statusCode); parsed != nil {
		return parsed
	}
	return err
}

func parseOpenAIFrameError(data string) error {
	return parseOpenAIErrorWithStatus(data, 0)
}

func parseOpenAIErrorWithStatus(data string, httpStatus int) error {
	var f struct {
		Error *struct {
			Message  string               `json:"message"`
			Type     string               `json:"type"`
			Code     json.RawMessage      `json:"code"`
			Metadata *openAIErrorMetadata `json:"metadata"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(data), &f); err != nil || f.Error == nil {
		return nil
	}
	msg := strings.TrimSpace(f.Error.Message)
	if msg == "" {
		msg = strings.TrimSpace(f.Error.Type)
	}
	if msg == "" {
		msg = "stream error"
	}
	codeStr, codeNum := decodeErrorCode(f.Error.Code)
	statusCode := httpStatus
	if statusCode == 0 && codeNum >= 400 && codeNum <= 599 {
		statusCode = codeNum
	}

	var details []string
	details = append(details, msg)
	lowerMsg := strings.ToLower(msg)
	if strings.Contains(lowerMsg, "no endpoints found") || strings.Contains(lowerMsg, "no allowed providers") {
		details = append(details, "No upstream providers match routing filters (only/ignore/quantizations/zdr/require_parameters)")
	}
	var providerName string
	if f.Error.Metadata != nil {
		providerName = strings.TrimSpace(f.Error.Metadata.ProviderName)
		if slug := strings.TrimSpace(f.Error.Metadata.ModelSlug); slug != "" {
			details = append(details, "model="+slug)
		}
		if raw := formatOpenRouterRaw(f.Error.Metadata.Raw); raw != "" && !strings.Contains(msg, raw) {
			details = append(details, "raw="+raw)
		}
		if reasons := formatOpenRouterReasons(f.Error.Metadata.Reasons); reasons != "" {
			details = append(details, "reasons="+reasons)
		}
	}

	bodyText := strings.Join(details, "; ")
	if providerName != "" {
		bodyText = fmt.Sprintf("OpenRouter [%s]: %s", providerName, bodyText)
	}
	if statusCode == 429 || strings.EqualFold(f.Error.Type, "rate_limit_error") || strings.EqualFold(codeStr, "rate_limit_exceeded") {
		return fmt.Errorf("openai: status 429: %s", bodyText)
	}
	if statusCode > 0 {
		if codeStr != "" && codeNum == 0 && !strings.Contains(strings.ToLower(bodyText), strings.ToLower(codeStr)) {
			return fmt.Errorf("openai: status %d: %s (%s)", statusCode, bodyText, codeStr)
		}
		return fmt.Errorf("openai: status %d: %s", statusCode, bodyText)
	}
	if strings.Contains(strings.ToLower(codeStr), "quota") && !strings.Contains(strings.ToLower(bodyText), strings.ToLower(codeStr)) {
		return fmt.Errorf("openai: %s (%s)", bodyText, codeStr)
	}
	return fmt.Errorf("openai: %s", bodyText)
}

type openAIStreamState struct {
	startedIdx map[int]bool
	seenIDs    map[string]bool
}

func newOpenAIStreamState() *openAIStreamState {
	return &openAIStreamState{
		startedIdx: map[int]bool{},
		seenIDs:    map[string]bool{},
	}
}

func parseOpenAIFrame(data string, started map[int]bool) (evs []StreamEvent, stopReason string, usage Usage, hasUsage bool) {
	if started == nil {
		started = map[int]bool{}
	}
	return parseOpenAIFrameState(data, &openAIStreamState{startedIdx: started, seenIDs: map[string]bool{}})
}

func parseOpenAIFrameState(data string, state *openAIStreamState) (evs []StreamEvent, stopReason string, usage Usage, hasUsage bool) {
	var f struct {
		Choices []struct {
			Delta struct {
				Content          oaTextContent       `json:"content"`
				ReasoningContent string              `json:"reasoning_content"`
				Reasoning        string              `json:"reasoning"`
				ReasoningText    string              `json:"reasoning_text"`
				ReasoningDetails []oaReasoningDetail `json:"reasoning_details"`
				Refusal          string              `json:"refusal"`
				ToolCalls        []oaToolCall        `json:"tool_calls"`
			} `json:"delta"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *struct {
			PromptTokens        int `json:"prompt_tokens"`
			CompletionTokens    int `json:"completion_tokens"`
			PromptTokensDetails struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal([]byte(data), &f); err != nil {
		return nil, "", Usage{}, false
	}
	if f.Usage != nil {
		usage = Usage{InputTokens: f.Usage.PromptTokens, OutputTokens: f.Usage.CompletionTokens, CacheReadTokens: f.Usage.PromptTokensDetails.CachedTokens}
		hasUsage = true
	}
	if len(f.Choices) == 0 {
		return nil, "", usage, hasUsage
	}
	ch := f.Choices[0]
	think := pickReasoning(ch.Delta.ReasoningContent, ch.Delta.Reasoning, ch.Delta.ReasoningText)
	if think == "" {
		think = pickReasoningDetails(ch.Delta.ReasoningDetails)
	}
	if think != "" {
		evs = append(evs, StreamEvent{Type: SEThinkingDelta, Text: think})
	}
	if ch.Delta.Content != "" {
		evs = append(evs, StreamEvent{Type: SETextDelta, Text: string(ch.Delta.Content)})
	}
	if ch.Delta.Refusal != "" {
		// See parseOpenAIResponse: a refusal streams in `refusal`, not `content`.
		evs = append(evs, StreamEvent{Type: SETextDelta, Text: ch.Delta.Refusal})
	}
	for _, tc := range ch.Delta.ToolCalls {
		if tc.ID != "" {
			if !state.seenIDs[tc.ID] {
				state.seenIDs[tc.ID] = true
				if tc.Index != nil {
					state.startedIdx[*tc.Index] = true
				}
				evs = append(evs, StreamEvent{Type: SEToolUseStart, ToolID: tc.ID, ToolName: tc.Function.Name})
			}
		} else if tc.Index != nil {
			if !state.startedIdx[*tc.Index] && tc.Function.Name != "" {
				state.startedIdx[*tc.Index] = true
				evs = append(evs, StreamEvent{Type: SEToolUseStart, ToolID: tc.ID, ToolName: tc.Function.Name})
			}
		} else if tc.Function.Name != "" {
			evs = append(evs, StreamEvent{Type: SEToolUseStart, ToolID: tc.ID, ToolName: tc.Function.Name})
		}
		if tc.Function.Arguments != "" {
			evs = append(evs, StreamEvent{Type: SEToolInputJSON, Text: tc.Function.Arguments})
		}
	}
	if ch.FinishReason != "" {
		stopReason = mapOpenAIFinish(ch.FinishReason)
	}
	return evs, stopReason, usage, hasUsage
}

func mapOpenAIFinish(r string) string {
	switch r {
	case "tool_calls":
		return "tool_use"
	case "stop":
		return "end_turn"
	case "length":
		return "max_tokens"
	default:
		return r
	}
}
