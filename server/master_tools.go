package server

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/aozerbe/latticeops/agent"
	"github.com/aozerbe/latticeops/chatstate"
)

const (
	maxMasterAPIResponseBytes = 256 * 1024
	masterAPITimeout          = 30 * time.Second
	defaultReadOnlyMaxRows    = 100
	maxReadOnlyMaxRows        = 500
	maxStreamTailDurationMs   = 10000
	maxStreamTailEvents       = 100
)

var (
	reRedactKV     = regexp.MustCompile(`(?i)(["']?)(\b(?:[a-z0-9_]+_(?:token|secret|key)|token|password|passwd|authorization|secret|api_key|apikey|jwt_key|private_key|bot_token|access_token|refresh_token|auth_hash)\b)(["']?\s*[:=]\s*)("[^"\\]*(?:\\.[^"\\]*)*"|'[^'\\]*(?:\\.[^'\\]*)*'|[^\s,;&}\]]+)`)
	reRedactBearer = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	reRedactPGDSN  = regexp.MustCompile(`(?i)(postgres(?:ql)?://[^:\s/]+:)([^@\s]+)(@)`)
	reSecretIdent  = regexp.MustCompile(`(?i)(password|passwd|secret|token|api_key|apikey|private_key|jwt_key|auth_hash|credential)`)
	reSecretRowKey = regexp.MustCompile(`(?i)(^auth\.|password|passwd|secret|token|key|jwt)`)
)

const masterRedactReplacement = "[REDACTED]"

func toolErrf(format string, args ...any) actool.Result {
	return actool.Errorf(fmt.Sprintf(format, args...))
}

func isIgnoredKeyName(k string) bool {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "key", "agent_key", "setting_key", "primary_key", "foreign_key", "sort_key", "row_key", "cache_key":
		return true
	}
	return false
}

func isSecretKeyName(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" || isIgnoredKeyName(k) {
		return false
	}
	if strings.HasSuffix(k, "_token") || strings.HasSuffix(k, "_secret") || strings.HasSuffix(k, "_key") {
		return true
	}
	return reSecretIdent.MatchString(k) || k == "authorization" || k == "credentials" || k == "webhook_url"
}

func redactSensitiveText(s string) string {
	if s == "" {
		return ""
	}
	s = reRedactPGDSN.ReplaceAllString(s, "${1}[REDACTED]${3}")
	s = reRedactBearer.ReplaceAllString(s, "$1 [REDACTED]")
	s = reRedactKV.ReplaceAllStringFunc(s, func(m string) string {
		sub := reRedactKV.FindStringSubmatch(m)
		if len(sub) != 5 {
			return masterRedactReplacement
		}
		if isIgnoredKeyName(sub[2]) {
			return m
		}
		prefix := sub[1] + sub[2] + sub[3]
		val := sub[4]
		if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
			return prefix + `"[REDACTED]"`
		}
		if len(val) >= 2 && val[0] == '\'' && val[len(val)-1] == '\'' {
			return prefix + `'[REDACTED]'`
		}
		return prefix + masterRedactReplacement
	})
	return s
}

func redactJSONValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		isSecretObj := false
		if kv, ok := x["key"].(string); ok && reSecretRowKey.MatchString(strings.TrimSpace(kv)) {
			isSecretObj = true
		}
		if kv, ok := x["setting_key"].(string); ok && reSecretRowKey.MatchString(strings.TrimSpace(kv)) {
			isSecretObj = true
		}
		for k, val := range x {
			if isSecretKeyName(k) {
				out[k] = masterRedactReplacement
				continue
			}
			if isSecretObj && (strings.EqualFold(k, "value") || strings.EqualFold(k, "val") || strings.EqualFold(k, "data")) {
				out[k] = masterRedactReplacement
				continue
			}
			out[k] = redactJSONValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = redactJSONValue(item)
		}
		return out
	case string:
		if redacted, ok := sanitizeJSONStringIfValid(x); ok {
			return redacted
		}
		return redactSensitiveText(x)
	default:
		return v
	}
}

func sanitizeJSONStringIfValid(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return "", false
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return "", false
	}
	b, err := json.Marshal(redactJSONValue(parsed))
	if err != nil {
		return "", false
	}
	return string(b), true
}

func redactAllJSONValues(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", false
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return "", false
	}
	out := make(map[string]any, len(parsed))
	for k := range parsed {
		out[k] = masterRedactReplacement
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", false
	}
	return string(b), true
}

func jsonResultWithError(v any, isErr bool) (actool.Result, error) {
	res, err := jsonResult(v)
	if err != nil {
		return res, err
	}
	res.IsError = isErr
	return res, nil
}

func wrapInternalAPIResult(status int, raw []byte, truncated bool, dataKey string) (actool.Result, error) {
	if dataKey == "" {
		dataKey = "data"
	}
	isErr := status >= 400
	out := map[string]any{
		"status":    status,
		"truncated": truncated,
	}
	trimmed := bytes.TrimSpace(raw)
	if !truncated && len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
		var parsed any
		if json.Unmarshal(trimmed, &parsed) == nil {
			out[dataKey] = redactJSONValue(parsed)
			return jsonResultWithError(out, isErr)
		}
	}
	out["body_text"] = redactSensitiveText(string(raw))
	return jsonResultWithError(out, isErr)
}

func (s *Server) masterTools(ctx context.Context) []actool.CoreTool {
	return []actool.CoreTool{
		s.toolMasterAPICatalog(),
		s.toolMasterAPICall(),
		s.toolMasterStreamTail(),
		s.toolMasterInspectLogs(),
		s.toolMasterDBSchemaOverview(),
		s.toolMasterQueryDBReadonly(),
		s.toolMasterManageTask(),
		s.toolMasterManageChatQueue(),
		s.toolMasterManageAgent(),
		s.toolMasterManageSettings(),
	}
}

// ---- 1. latticeops_api_catalog ----

func (s *Server) toolMasterAPICatalog() actool.CoreTool {
	return roTool("latticeops_api_catalog",
		"Search and inspect the complete embedded LatticeOps REST, SSE, and WebSocket API catalog. Always consult this before calling unfamiliar or mutating endpoints via latticeops_api.\n"+
			"Usage:\n1) Filter by category, method, or space-separated query tokens before calling latticeops_api.\n2) Example: {\"category\":\"tasks\",\"query\":\"control\"}",
		objSchema(map[string]any{
			"category": strParam("Optional category filter (e.g. master, tasks, exploration, assets, agents, tools, mcp, skills, llm, settings, intercept, chat, logs, traffic, workspace, notify)"),
			"method":   map[string]any{"type": "string", "enum": []string{"GET", "POST", "PUT", "PATCH", "DELETE", "ANY"}, "description": "Optional HTTP method filter (GET, POST, PUT, PATCH, DELETE, ANY)"},
			"query":    strParam("Optional keyword filter (space-separated tokens must all match across path, category, summary, description, params, or response)"),
			"limit":    map[string]any{"type": "integer", "description": "Maximum endpoints to return (default 100, max 500)"},
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var args struct {
				Category string `json:"category"`
				Method   string `json:"method"`
				Query    string `json:"query"`
				Limit    int    `json:"limit"`
			}
			_ = json.Unmarshal(in, &args)
			matches := FilterAPICatalog(args.Category, args.Method, args.Query)
			limit := args.Limit
			if limit <= 0 {
				limit = 100
			}
			if limit > 500 {
				limit = 500
			}
			total := len(matches)
			if len(matches) > limit {
				matches = matches[:limit]
			}
			return jsonResult(map[string]any{
				"total":     total,
				"count":     len(matches),
				"endpoints": matches,
			})
		})
}

// ---- 2. latticeops_api ----

func validateInternalAPIPath(rawPath string) (*url.URL, error) {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return nil, fmt.Errorf("path is required")
	}
	if strings.Contains(p, "://") || strings.HasPrefix(p, "//") {
		return nil, fmt.Errorf("external URLs are forbidden; path must start with /api/")
	}
	if !strings.HasPrefix(p, "/api/") {
		return nil, fmt.Errorf("path must start with /api/")
	}
	u, err := url.Parse(p)
	if err != nil {
		return nil, fmt.Errorf("invalid path: %w", err)
	}
	if u.Scheme != "" || u.Host != "" {
		return nil, fmt.Errorf("external host/scheme is forbidden")
	}
	if strings.Contains(u.Path, "..") {
		return nil, fmt.Errorf("path traversal is forbidden")
	}
	return u, nil
}

func (s *Server) internalOperatorToken() (string, error) {
	if len(s.jwtKey) == 0 {
		return "", fmt.Errorf("server JWT key is unavailable")
	}
	return signJWT(s.jwtKey)
}

func (s *Server) dispatchInternalAPI(
	ctx context.Context,
	method string,
	rawPath string,
	query map[string]any,
	headers map[string]string,
	body any,
) (int, http.Header, []byte, bool, error) {
	m := strings.ToUpper(strings.TrimSpace(method))
	if m == "" {
		m = http.MethodGet
	}
	switch m {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return 0, nil, nil, false, fmt.Errorf("unsupported HTTP method %q", method)
	}
	u, err := validateInternalAPIPath(rawPath)
	if err != nil {
		return 0, nil, nil, false, err
	}
	q := u.Query()
	for k, v := range query {
		if v == nil {
			continue
		}
		q.Set(k, fmt.Sprint(v))
	}
	u.RawQuery = q.Encode()

	var bodyReader io.Reader
	hasBody := false
	if body != nil {
		switch v := body.(type) {
		case string:
			if v != "" {
				bodyReader = strings.NewReader(v)
				hasBody = true
			}
		default:
			b, err := json.Marshal(v)
			if err != nil {
				return 0, nil, nil, false, fmt.Errorf("marshal body: %w", err)
			}
			bodyReader = bytes.NewReader(b)
			hasBody = true
		}
	}

	callCtx, cancel := context.WithTimeout(ctx, masterAPITimeout)
	defer cancel()

	req := httptest.NewRequest(m, u.String(), bodyReader).WithContext(callCtx)
	for k, v := range headers {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "" || lk == "authorization" || lk == "cookie" || lk == "host" {
			continue
		}
		req.Header.Set(k, v)
	}
	if hasBody && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	tok, err := s.internalOperatorToken()
	if err != nil {
		return 0, nil, nil, false, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	resp := rec.Result()
	defer resp.Body.Close()

	limited, err := io.ReadAll(io.LimitReader(resp.Body, maxMasterAPIResponseBytes+1))
	if err != nil {
		return resp.StatusCode, resp.Header, nil, false, err
	}
	truncated := len(limited) > maxMasterAPIResponseBytes
	if truncated {
		limited = limited[:maxMasterAPIResponseBytes]
	}
	return resp.StatusCode, resp.Header, limited, truncated, nil
}

func (s *Server) toolMasterAPICall() actool.CoreTool {
	return wrTool("latticeops_api",
		"Execute any LatticeOps REST API endpoint (/api/*) in-process with authenticated operator context (30s timeout, 256KB max response). External URLs and non-/api/ paths are rejected.\n"+
			"Usage:\n1) Confirm endpoint path, method, and payload in latticeops_api_catalog first.\n2) Example: {\"method\":\"POST\",\"path\":\"/api/tasks/9/control\",\"body\":{\"action\":\"pause\"}}",
		objSchema(map[string]any{
			"method":  map[string]any{"type": "string", "enum": []string{"GET", "POST", "PUT", "PATCH", "DELETE"}, "description": "HTTP method: GET, POST, PUT, PATCH, or DELETE"},
			"path":    strParam("Internal LatticeOps API path starting with /api/ (e.g. /api/tasks, /api/tasks/9/control)"),
			"query":   map[string]any{"type": "object", "description": "Optional query parameters map"},
			"headers": map[string]any{"type": "object", "description": "Optional HTTP headers map"},
			"body":    map[string]any{"description": "Optional JSON request body object or string"},
		}, "method", "path"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var args struct {
				Method  string            `json:"method"`
				Path    string            `json:"path"`
				Query   map[string]any    `json:"query"`
				Headers map[string]string `json:"headers"`
				Body    any               `json:"body"`
			}
			if err := json.Unmarshal(in, &args); err != nil {
				return toolErrf("invalid arguments: %v", err), nil
			}
			status, hdr, raw, truncated, err := s.dispatchInternalAPI(ctx, args.Method, args.Path, args.Query, args.Headers, args.Body)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			isErr := status >= 400
			out := map[string]any{
				"status":       status,
				"content_type": hdr.Get("Content-Type"),
				"truncated":    truncated,
			}
			trimmed := bytes.TrimSpace(raw)
			if !truncated && len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
				var parsed any
				if json.Unmarshal(trimmed, &parsed) == nil {
					out["body"] = redactJSONValue(parsed)
					return jsonResultWithError(out, isErr)
				}
			}
			out["body_text"] = redactSensitiveText(string(raw))
			return jsonResultWithError(out, isErr)
		})
}

// ---- 3. latticeops_stream_tail ----

type capturedSSEEvent struct {
	ID    string `json:"id,omitempty"`
	Event string `json:"event,omitempty"`
	Data  any    `json:"data"`
}

type sseCaptureWriter struct {
	mu      sync.Mutex
	header  http.Header
	status  int
	buf     bytes.Buffer
	events  []capturedSSEEvent
	maxEv   int
	cancel  context.CancelFunc
	curID   string
	curEvt  string
	curData []string
}

func newSSECaptureWriter(maxEv int, cancel context.CancelFunc) *sseCaptureWriter {
	return &sseCaptureWriter{
		header: make(http.Header),
		status: http.StatusOK,
		maxEv:  maxEv,
		cancel: cancel,
	}
}

func (w *sseCaptureWriter) Header() http.Header { return w.header }

func (w *sseCaptureWriter) WriteHeader(code int) { w.status = code }

func (w *sseCaptureWriter) Flush() {}

func (w *sseCaptureWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	for {
		line, err := w.buf.ReadString('\n')
		if err != nil {
			// Put partial line back for the next Write.
			if line != "" {
				rest := w.buf.Bytes()
				var next bytes.Buffer
				next.WriteString(line)
				next.Write(rest)
				w.buf = next
			}
			break
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			w.flushFrameLocked()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, val, hasColon := strings.Cut(line, ":")
		if hasColon && strings.HasPrefix(val, " ") {
			val = val[1:]
		}
		switch field {
		case "id":
			w.curID = val
		case "event":
			w.curEvt = val
		case "data":
			w.curData = append(w.curData, val)
		}
	}
	return len(p), nil
}

func (w *sseCaptureWriter) flushFrameLocked() {
	if len(w.curData) == 0 && w.curEvt == "" && w.curID == "" {
		return
	}
	raw := strings.Join(w.curData, "\n")
	var data any = redactSensitiveText(raw)
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		var parsed any
		if json.Unmarshal([]byte(trimmed), &parsed) == nil {
			data = parsed
		}
	}
	w.events = append(w.events, capturedSSEEvent{
		ID:    w.curID,
		Event: w.curEvt,
		Data:  data,
	})
	w.curID = ""
	w.curEvt = ""
	w.curData = nil
	if len(w.events) >= w.maxEv && w.cancel != nil {
		w.cancel()
	}
}

func (w *sseCaptureWriter) snapshot() (int, []capturedSSEEvent) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.flushFrameLocked()
	out := make([]capturedSSEEvent, len(w.events))
	copy(out, w.events)
	return w.status, out
}

func (s *Server) toolMasterStreamTail() actool.CoreTool {
	return roTool("latticeops_stream_tail",
		"Attach briefly to an internal LatticeOps SSE endpoint (e.g. /api/logs/stream, /api/exploration/activity/stream?task=9, /api/master/sessions/{id}/events) and capture bounded real-time events.\n"+
			"Usage:\n1) Tail an internal /api/* SSE stream with bounded duration_ms (<=10000) and max_events (<=100).\n2) Example: {\"path\":\"/api/logs/stream\",\"duration_ms\":2000,\"max_events\":25}",
		objSchema(map[string]any{
			"path":        strParam("Internal SSE path starting with /api/"),
			"query":       map[string]any{"type": "object", "description": "Optional query parameters"},
			"duration_ms": map[string]any{"type": "integer", "description": "Max capture duration in ms (default 2000, max 10000)"},
			"max_events":  map[string]any{"type": "integer", "description": "Max SSE events to capture before closing (default 25, max 100)"},
		}, "path"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var args struct {
				Path       string         `json:"path"`
				Query      map[string]any `json:"query"`
				DurationMs int            `json:"duration_ms"`
				MaxEvents  int            `json:"max_events"`
			}
			if err := json.Unmarshal(in, &args); err != nil {
				return toolErrf("invalid arguments: %v", err), nil
			}
			u, err := validateInternalAPIPath(args.Path)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			q := u.Query()
			for k, v := range args.Query {
				if v != nil {
					q.Set(k, fmt.Sprint(v))
				}
			}
			u.RawQuery = q.Encode()

			durMs := args.DurationMs
			if durMs <= 0 {
				durMs = 2000
			}
			if durMs > maxStreamTailDurationMs {
				durMs = maxStreamTailDurationMs
			}
			maxEv := args.MaxEvents
			if maxEv <= 0 {
				maxEv = 25
			}
			if maxEv > maxStreamTailEvents {
				maxEv = maxStreamTailEvents
			}
			tok, err := s.internalOperatorToken()
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			tailCtx, cancel := context.WithTimeout(ctx, time.Duration(durMs)*time.Millisecond)
			defer cancel()

			req := httptest.NewRequest(http.MethodGet, u.String(), nil).WithContext(tailCtx)
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Accept", "text/event-stream")

			cw := newSSECaptureWriter(maxEv, cancel)
			done := make(chan struct{})
			go func() {
				defer close(done)
				s.Handler().ServeHTTP(cw, req)
			}()
			<-done
			status, events := cw.snapshot()
			return jsonResult(map[string]any{
				"status":      status,
				"path":        u.String(),
				"duration_ms": durMs,
				"count":       len(events),
				"events":      events,
			})
		})
}

// ---- 4. inspect_logs ----

func resolveSymlinksBestEffort(p string) (string, error) {
	resolved, err := filepath.EvalSymlinks(p)
	if err == nil {
		return resolved, nil
	}
	if !os.IsNotExist(err) {
		return "", err
	}
	dir := filepath.Dir(p)
	base := filepath.Base(p)
	if dir == p {
		return p, nil
	}
	parentResolved, err2 := resolveSymlinksBestEffort(dir)
	if err2 != nil {
		return "", err2
	}
	return filepath.Join(parentResolved, base), nil
}

func isForbiddenInspectBase(base string) bool {
	b := strings.ToLower(base)
	return b == "jwt.key" || b == "config.json" || strings.HasSuffix(b, ".key") || strings.HasSuffix(b, ".pem")
}

func (s *Server) isAllowedInspectFile(candidate string) (string, error) {
	cleaned := filepath.Clean(candidate)
	if !filepath.IsAbs(cleaned) {
		if s.m != nil && strings.TrimSpace(s.m.dir) != "" {
			cleaned = filepath.Join(s.m.dir, cleaned)
		} else {
			return "", fmt.Errorf("relative file_path requires workspace data directory")
		}
	}
	abs, err := filepath.Abs(cleaned)
	if err != nil {
		return "", err
	}
	if isForbiddenInspectBase(filepath.Base(abs)) {
		return "", fmt.Errorf("access to credential/key file %q is forbidden", strings.ToLower(filepath.Base(abs)))
	}
	if fi, lerr := os.Lstat(abs); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		if _, rerr := filepath.EvalSymlinks(abs); rerr != nil {
			return "", fmt.Errorf("dangling symlink %q is forbidden", filepath.Base(abs))
		}
	}
	resolved, err := resolveSymlinksBestEffort(abs)
	if err != nil {
		return "", fmt.Errorf("cannot resolve path: %w", err)
	}
	if isForbiddenInspectBase(filepath.Base(resolved)) {
		return "", fmt.Errorf("access to credential/key file %q is forbidden", strings.ToLower(filepath.Base(resolved)))
	}
	rawRoots := []string{"/opt/latticeops", os.TempDir()}
	if s.m != nil && strings.TrimSpace(s.m.dir) != "" {
		if dAbs, err := filepath.Abs(s.m.dir); err == nil {
			rawRoots = append(rawRoots, dAbs)
		}
	}
	for _, r := range rawRoots {
		rClean := filepath.Clean(r)
		if rRes, err := resolveSymlinksBestEffort(rClean); err == nil {
			rClean = rRes
		}
		if resolved == rClean || strings.HasPrefix(resolved, rClean+string(filepath.Separator)) {
			return resolved, nil
		}
	}
	return "", fmt.Errorf("file_path must reside under LatticeOps dataDir or /opt/latticeops")
}

func (s *Server) toolMasterInspectLogs() actool.CoreTool {
	return roTool("inspect_logs",
		"Inspect LatticeOps logs safely under systemd privilege boundaries. Primary sources: in-memory log ring, PostgreSQL server_logs, DB exploration/conversation activities, and readable local files under dataDir / /opt/latticeops. Optional journalctl degrades cleanly on EACCES. Sensitive secrets/tokens are automatically redacted.\n"+
			"Usage:\n1) Keep source=auto or pick memory/db/activity/file/journal; pass task_id or session_id for activity logs.\n2) Example: {\"source\":\"activity\",\"task_id\":9,\"limit\":50}",
		objSchema(map[string]any{
			"source":     map[string]any{"type": "string", "enum": []string{"auto", "memory", "db", "activity", "file", "journal"}, "description": "Log source: auto (default), memory, db, activity, file, or journal"},
			"limit":      map[string]any{"type": "integer", "description": "Max entries/lines to return (default 50, max 200)"},
			"query":      strParam("Optional case-insensitive substring filter"),
			"task_id":    map[string]any{"type": "integer", "description": "Optional task ID for task activity table inspection"},
			"session_id": map[string]any{"type": "integer", "description": "Optional conversation/session ID for conversation_activities inspection"},
			"file_path":  strParam("Local file path to tail when source=file (under dataDir or /opt/latticeops)"),
			"unit":       strParam("Systemd unit name for optional journalctl fallback (default latticeops)"),
		}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var args struct {
				Source    string `json:"source"`
				Limit     int    `json:"limit"`
				Query     string `json:"query"`
				TaskID    int64  `json:"task_id"`
				SessionID int64  `json:"session_id"`
				FilePath  string `json:"file_path"`
				Unit      string `json:"unit"`
			}
			_ = json.Unmarshal(in, &args)
			source := strings.ToLower(strings.TrimSpace(args.Source))
			if source == "" {
				source = "auto"
			}
			limit := args.Limit
			if limit <= 0 {
				limit = 50
			}
			if limit > 200 {
				limit = 200
			}
			q := strings.ToLower(strings.TrimSpace(args.Query))
			matchesQuery := func(parts ...string) bool {
				if q == "" {
					return true
				}
				for _, p := range parts {
					if strings.Contains(strings.ToLower(p), q) {
						return true
					}
				}
				return false
			}

			out := map[string]any{"source": source}

			if source == "auto" || source == "memory" {
				raw, _ := logSink.recent(0, limit*2)
				var mem []LogLine
				for i := len(raw) - 1; i >= 0 && len(mem) < limit; i-- {
					l := raw[i]
					l.Text = redactSensitiveText(l.Text)
					if matchesQuery(l.Tag, l.Text, l.Level) {
						mem = append(mem, l)
					}
				}
				out["memory_logs"] = mem
			}

			if (source == "auto" || source == "db") && s.m != nil && s.m.pg != nil {
				rows, err := s.m.pg.RecentLogsContext(ctx, limit*2)
				if err != nil {
					out["db_logs_error"] = err.Error()
				} else {
					var dbLogs []LogLine
					for i := len(rows) - 1; i >= 0 && len(dbLogs) < limit; i-- {
						r := rows[i]
						txt := redactSensitiveText(r.Text)
						if matchesQuery(r.Tag, txt, r.Level) {
							dbLogs = append(dbLogs, LogLine{
								DBID:  r.ID,
								TS:    r.CreatedAt.Format(time.RFC3339),
								Level: r.Level,
								Tag:   r.Tag,
								Text:  txt,
							})
						}
					}
					out["db_logs"] = dbLogs
				}
			}

			if (source == "activity" || args.TaskID > 0 || args.SessionID > 0) && s.m != nil && s.m.pg != nil {
				if args.TaskID > 0 {
					rows, err := s.m.pg.QueryContext(ctx, `
SELECT a.id, COALESCE(a.worker,''), COALESCE(a.kind,''), COALESCE(a.tool,''), a.is_error, COALESCE(a.summary,''), a.created_at
FROM activity a
JOIN tasks t ON t.exploration_id = a.exploration_id
WHERE t.id = $1
ORDER BY a.id DESC LIMIT $2`, args.TaskID, limit)
					if err != nil {
						out["task_activity_error"] = err.Error()
					} else {
						var items []map[string]any
						for rows.Next() {
							var id int64
							var worker, kind, tool, summary string
							var isErr bool
							var ts time.Time
							if rows.Scan(&id, &worker, &kind, &tool, &isErr, &summary, &ts) == nil {
								summary = redactSensitiveText(summary)
								if matchesQuery(worker, kind, tool, summary) {
									items = append(items, map[string]any{
										"id": id, "worker": worker, "kind": kind, "tool": tool,
										"is_error": isErr, "summary": summary, "ts": ts.Format(time.RFC3339),
									})
								}
							}
						}
						rows.Close()
						out["task_activities"] = items
					}
				}
				if args.SessionID > 0 {
					acts, err := s.m.pg.ConvActivityFullList(args.SessionID, limit)
					if err != nil {
						out["session_activity_error"] = err.Error()
					} else {
						var items []map[string]any
						for _, a := range acts {
							sum := redactSensitiveText(a.Summary)
							det := redactSensitiveText(a.Detail)
							if matchesQuery(a.Worker, a.Kind, a.Tool, sum, det) {
								items = append(items, map[string]any{
									"id": a.ID, "worker": a.Worker, "kind": a.Kind, "tool": a.Tool,
									"is_error": a.IsError, "summary": sum, "ts": a.CreatedAt.Format(time.RFC3339),
								})
							}
						}
						out["session_activities"] = items
					}
				}
			}

			if source == "file" {
				if strings.TrimSpace(args.FilePath) == "" {
					return actool.Errorf("file_path is required when source=file"), nil
				}
				abs, err := s.isAllowedInspectFile(args.FilePath)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				f, err := os.Open(abs)
				if err != nil {
					out["file_error"] = err.Error()
				} else {
					defer f.Close()
					var lines []string
					sc := bufio.NewScanner(f)
					sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
					for sc.Scan() {
						txt := redactSensitiveText(sc.Text())
						if matchesQuery(txt) {
							lines = append(lines, txt)
							if len(lines) > limit {
								lines = lines[1:]
							}
						}
					}
					out["file_path"] = abs
					out["file_lines"] = lines
				}
			}

			if source == "journal" {
				unit := strings.TrimSpace(args.Unit)
				if unit == "" {
					unit = "latticeops"
				}
				// Allow only safe unit name characters.
				for _, r := range unit {
					if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' && r != '.' && r != '@' {
						return toolErrf("invalid systemd unit name %q", unit), nil
					}
				}
				jCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				cmd := exec.CommandContext(jCtx, "journalctl", "-u", unit, "-n", strconv.Itoa(limit), "--no-pager", "-o", "short-iso")
				var stdout, stderr bytes.Buffer
				cmd.Stdout = &stdout
				cmd.Stderr = &stderr
				if err := cmd.Run(); err != nil {
					// Degrade cleanly on EACCES / ProtectSystem / missing systemd-journal group.
					out["journal_available"] = false
					out["journal_note"] = redactSensitiveText(strings.TrimSpace(stderr.String() + " " + err.Error()))
				} else {
					out["journal_available"] = true
					var jLines []string
					for _, ln := range strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n") {
						if ln == "" {
							continue
						}
						red := redactSensitiveText(ln)
						if matchesQuery(red) {
							jLines = append(jLines, red)
						}
					}
					out["journal_lines"] = jLines
				}
			}

			return jsonResult(out)
		})
}

// ---- 5. db_schema_overview ----

func (s *Server) toolMasterDBSchemaOverview() actool.CoreTool {
	return roTool("db_schema_overview",
		"Inspect PostgreSQL public schema tables and columns inside a read-only transaction with 5s statement_timeout.\n"+
			"Usage:\n1) Inspect public PostgreSQL table and column names before running query_db_readonly.\n2) Example: {\"table\":\"tasks\"}",
		objSchema(map[string]any{
			"table": strParam("Optional table name substring filter"),
		}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			if s.m == nil || s.m.pg == nil {
				return actool.Errorf("PostgreSQL database is not connected"), nil
			}
			var args struct {
				Table string `json:"table"`
			}
			_ = json.Unmarshal(in, &args)
			filter := strings.ToLower(strings.TrimSpace(args.Table))

			tx, err := s.m.pg.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
			if err != nil {
				return toolErrf("begin readonly tx: %v", err), nil
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, `SET LOCAL statement_timeout = '5000ms'`); err != nil {
				return toolErrf("set statement_timeout: %v", err), nil
			}

			rows, err := tx.QueryContext(ctx, `
SELECT c.table_name, c.column_name, c.data_type, c.is_nullable
FROM information_schema.columns c
JOIN information_schema.tables t
  ON t.table_schema = c.table_schema AND t.table_name = c.table_name
WHERE c.table_schema = 'public' AND t.table_type = 'BASE TABLE'
ORDER BY c.table_name, c.ordinal_position`)
			if err != nil {
				return toolErrf("query information_schema: %v", err), nil
			}
			defer rows.Close()

			type colInfo struct {
				Name     string `json:"name"`
				Type     string `json:"type"`
				Nullable bool   `json:"nullable"`
			}
			type tableInfo struct {
				Name    string    `json:"table"`
				Columns []colInfo `json:"columns"`
			}
			tableMap := map[string]*tableInfo{}
			var order []string
			for rows.Next() {
				var tbl, col, dtype, nullable string
				if err := rows.Scan(&tbl, &col, &dtype, &nullable); err != nil {
					return toolErrf("scan schema: %v", err), nil
				}
				if filter != "" && !strings.Contains(strings.ToLower(tbl), filter) {
					continue
				}
				ti, ok := tableMap[tbl]
				if !ok {
					ti = &tableInfo{Name: tbl}
					tableMap[tbl] = ti
					order = append(order, tbl)
				}
				ti.Columns = append(ti.Columns, colInfo{
					Name:     col,
					Type:     dtype,
					Nullable: strings.EqualFold(nullable, "YES"),
				})
			}
			if err := rows.Err(); err != nil {
				return toolErrf("schema rows: %v", err), nil
			}
			tables := make([]tableInfo, 0, len(order))
			for _, name := range order {
				tables = append(tables, *tableMap[name])
			}
			return jsonResult(map[string]any{
				"table_count": len(tables),
				"tables":      tables,
			})
		})
}

// ---- 6. query_db_readonly ----

var forbiddenReadOnlyKeywords = map[string]bool{
	"INSERT": true, "UPDATE": true, "DELETE": true, "MERGE": true,
	"CREATE": true, "ALTER": true, "DROP": true, "TRUNCATE": true,
	"GRANT": true, "REVOKE": true, "COPY": true, "CALL": true,
	"DO": true, "LOCK": true, "VACUUM": true, "CLUSTER": true,
	"REINDEX": true, "COMMENT": true, "SECURITY": true, "PREPARE": true,
	"EXECUTE": true, "DEALLOCATE": true, "LISTEN": true, "NOTIFY": true,
	"SET": true, "RESET": true, "BEGIN": true, "COMMIT": true,
	"ROLLBACK": true, "SAVEPOINT": true, "RELEASE": true, "INTO": true,
	"PG_TERMINATE_BACKEND": true, "PG_CANCEL_BACKEND": true,
	"PG_RELOAD_CONF": true, "PG_ROTATE_LOGFILE": true,
	"PG_READ_FILE": true, "PG_READ_BINARY_FILE": true, "PG_LS_DIR": true, "PG_STAT_FILE": true,
	"LO_IMPORT": true, "LO_EXPORT": true, "LO_UNLINK": true,
	"LO_CREATE": true, "LO_PUT": true, "LO_GET": true,
	"DBLINK": true, "DBLINK_EXEC": true, "DBLINK_CONNECT": true, "DBLINK_CONNECT_U": true,
	"DBLINK_SEND_QUERY": true, "DBLINK_GET_RESULT": true,
	"QUERY_TO_XML": true, "QUERY_TO_XML_AND_XMLSCHEMA": true, "CURSOR_TO_XML": true, "TABLE_TO_XML": true,
}

// tokenizeReadOnlySQL extracts SQL keywords/identifiers/semicolons outside string
// literals, dollar-quoted strings, and comments so writable CTEs, stacked
// statements, and EXPLAIN ANALYZE <DML> cannot bypass validation.
func tokenizeReadOnlySQL(q string) ([]string, bool, error) {
	var tokens []string
	hasInternalSemicolon := false
	i := 0
	n := len(q)
	for i < n {
		c := q[i]
		// Whitespace
		if unicode.IsSpace(rune(c)) {
			i++
			continue
		}
		// Line comment --
		if c == '-' && i+1 < n && q[i+1] == '-' {
			i += 2
			for i < n && q[i] != '\n' {
				i++
			}
			continue
		}
		// Block comment /* ... */
		if c == '/' && i+1 < n && q[i+1] == '*' {
			i += 2
			closed := false
			for i+1 < n {
				if q[i] == '*' && q[i+1] == '/' {
					i += 2
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, false, fmt.Errorf("unclosed SQL block comment")
			}
			continue
		}
		// PostgreSQL escape-string literal E'...' / e'...'
		if (c == 'E' || c == 'e') && i+1 < n && q[i+1] == '\'' {
			i += 2
			closed := false
			for i < n {
				if q[i] == '\\' {
					if i+1 >= n {
						return nil, false, fmt.Errorf("unclosed SQL escape string literal")
					}
					i += 2
					continue
				}
				if q[i] == '\'' {
					if i+1 < n && q[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, false, fmt.Errorf("unclosed SQL escape string literal")
			}
			tokens = append(tokens, "'STR'")
			continue
		}
		// Single-quoted string literal
		if c == '\'' {
			i++
			closed := false
			for i < n {
				if q[i] == '\'' {
					if i+1 < n && q[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, false, fmt.Errorf("unclosed SQL string literal")
			}
			tokens = append(tokens, "'STR'")
			continue
		}
		// Dollar-quoted literal $$...$$ or $tag$...$tag$
		if c == '$' {
			end := i + 1
			for end < n && (unicode.IsLetter(rune(q[end])) || unicode.IsDigit(rune(q[end])) || q[end] == '_') {
				end++
			}
			if end < n && q[end] == '$' {
				tag := q[i : end+1]
				restIdx := strings.Index(q[end+1:], tag)
				if restIdx < 0 {
					return nil, false, fmt.Errorf("unclosed dollar-quoted SQL literal")
				}
				i = end + 1 + restIdx + len(tag)
				tokens = append(tokens, "'STR'")
				continue
			}
		}
		// Double-quoted identifier
		if c == '"' {
			i++
			start := i
			closed := false
			for i < n {
				if q[i] == '"' {
					if i+1 < n && q[i+1] == '"' {
						i += 2
						continue
					}
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, false, fmt.Errorf("unclosed double-quoted identifier")
			}
			ident := strings.ToUpper(q[start:i])
			i++
			tokens = append(tokens, ident)
			continue
		}
		// Semicolon
		if c == ';' {
			// Check if anything non-whitespace/non-comment follows.
			rest := strings.TrimSpace(q[i+1:])
			if rest != "" {
				hasInternalSemicolon = true
			}
			i++
			continue
		}
		// Identifier / keyword
		if unicode.IsLetter(rune(c)) || c == '_' {
			start := i
			i++
			for i < n && (unicode.IsLetter(rune(q[i])) || unicode.IsDigit(rune(q[i])) || q[i] == '_') {
				i++
			}
			tokens = append(tokens, strings.ToUpper(q[start:i]))
			continue
		}
		i++
	}
	return tokens, hasInternalSemicolon, nil
}

func validateReadOnlySQL(raw string) (string, error) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return "", fmt.Errorf("sql query is required")
	}
	tokens, stacked, err := tokenizeReadOnlySQL(cleaned)
	if err != nil {
		return "", err
	}
	if stacked {
		return "", fmt.Errorf("stacked SQL statements are forbidden; submit a single read-only query")
	}
	if len(tokens) == 0 {
		return "", fmt.Errorf("sql query contains no executable tokens")
	}
	switch tokens[0] {
	case "SELECT", "WITH", "EXPLAIN":
	default:
		return "", fmt.Errorf("only SELECT, read-only WITH, or non-ANALYZE EXPLAIN queries are permitted (got %s)", tokens[0])
	}
	if tokens[0] == "EXPLAIN" {
		for _, tok := range tokens[1:] {
			if tok == "ANALYZE" || tok == "ANALYSE" {
				return "", fmt.Errorf("EXPLAIN %s is forbidden in read-only mode", tok)
			}
		}
	}
	for _, tok := range tokens {
		if forbiddenReadOnlyKeywords[tok] {
			return "", fmt.Errorf("forbidden SQL operation/function %q in read-only query", tok)
		}
		if strings.HasPrefix(tok, "LO_") || strings.HasPrefix(tok, "PG_TERMINATE") || strings.HasPrefix(tok, "PG_CANCEL") ||
			strings.HasPrefix(tok, "PG_READ_") || strings.HasPrefix(tok, "PG_LS_") || strings.HasPrefix(tok, "PG_STAT_FILE") ||
			strings.HasPrefix(tok, "DBLINK") {
			return "", fmt.Errorf("forbidden PostgreSQL function %q in read-only query", tok)
		}
	}
	// Strip at most one trailing semicolon for clean execution.
	cleaned = strings.TrimRight(cleaned, " \t\r\n")
	cleaned = strings.TrimSuffix(cleaned, ";")
	return strings.TrimSpace(cleaned), nil
}

func sanitizeDBCell(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case []byte:
		s := string(x)
		if redacted, ok := sanitizeJSONStringIfValid(s); ok {
			return redacted
		}
		return redactSensitiveText(s)
	case string:
		if redacted, ok := sanitizeJSONStringIfValid(x); ok {
			return redacted
		}
		return redactSensitiveText(x)
	case time.Time:
		return x.Format(time.RFC3339Nano)
	default:
		return v
	}
}

type sqlSensitiveContext struct {
	hasSettings      bool
	hasLLMProfiles   bool
	hasNotifChannels bool
	hasMCPServers    bool
	hasSecretIdent   bool
	hasConfigTok     bool
	hasEnvTok        bool
	hasAS            bool
}

var forbiddenJSONSerializationFuncs = map[string]bool{
	"ROW_TO_JSON": true, "TO_JSON": true, "TO_JSONB": true,
	"JSON_AGG": true, "JSONB_AGG": true, "ARRAY_TO_JSON": true,
	"JSON_BUILD_OBJECT": true, "JSONB_BUILD_OBJECT": true,
	"JSON_OBJECT": true, "JSONB_OBJECT": true,
	"STRING_AGG": true, "XMLFOREST": true, "XMLELEMENT": true,
	"CONCAT": true, "CONCAT_WS": true, "FORMAT": true,
}

func inspectSensitiveSQLTokens(tokens []string) (sqlSensitiveContext, error) {
	var ctxInfo sqlSensitiveContext
	selectCount := 0
	inFilterClause := false
	hasJSONFunc := false
	hasValueAfterFilter := false

	for _, tok := range tokens {
		switch tok {
		case "SELECT":
			selectCount++
			inFilterClause = false
		case "FROM":
			inFilterClause = false
		case "WHERE", "HAVING", "ORDER", "GROUP":
			inFilterClause = true
		case "SETTINGS":
			ctxInfo.hasSettings = true
		case "LLM_PROFILES":
			ctxInfo.hasLLMProfiles = true
		case "NOTIFICATION_CHANNELS":
			ctxInfo.hasNotifChannels = true
		case "MCP_SERVERS":
			ctxInfo.hasMCPServers = true
		case "AS":
			ctxInfo.hasAS = true
		case "CONFIG":
			ctxInfo.hasConfigTok = true
			if inFilterClause {
				hasValueAfterFilter = true
			}
		case "ENV":
			ctxInfo.hasEnvTok = true
			if inFilterClause {
				hasValueAfterFilter = true
			}
		case "VALUE":
			if inFilterClause {
				hasValueAfterFilter = true
			}
		}
		if forbiddenJSONSerializationFuncs[tok] {
			hasJSONFunc = true
		}
		if reSecretIdent.MatchString(tok) {
			ctxInfo.hasSecretIdent = true
			if inFilterClause {
				return ctxInfo, fmt.Errorf("filtering or sorting by secret column %q is forbidden in read-only mode", tok)
			}
		}
	}

	hasSensitiveTable := ctxInfo.hasSettings || ctxInfo.hasLLMProfiles || ctxInfo.hasNotifChannels || ctxInfo.hasMCPServers
	if hasSensitiveTable && selectCount > 1 {
		return ctxInfo, fmt.Errorf("subqueries or CTEs referencing sensitive tables are forbidden in read-only mode")
	}
	if hasSensitiveTable && hasJSONFunc {
		return ctxInfo, fmt.Errorf("JSON/row serialization functions on sensitive tables are forbidden in read-only mode")
	}
	if hasSensitiveTable && hasValueAfterFilter {
		return ctxInfo, fmt.Errorf("filtering or sorting on sensitive value/config/env columns is forbidden in read-only mode")
	}
	if ctxInfo.hasLLMProfiles && ctxInfo.hasSecretIdent && ctxInfo.hasAS {
		return ctxInfo, fmt.Errorf("aliasing secret columns on llm_profiles is forbidden in read-only mode")
	}
	if ctxInfo.hasNotifChannels && ctxInfo.hasConfigTok && ctxInfo.hasAS {
		return ctxInfo, fmt.Errorf("aliasing config column on notification_channels is forbidden in read-only mode")
	}
	if ctxInfo.hasMCPServers && ctxInfo.hasEnvTok && ctxInfo.hasAS {
		return ctxInfo, fmt.Errorf("aliasing env column on mcp_servers is forbidden in read-only mode")
	}
	return ctxInfo, nil
}

func (s *Server) toolMasterQueryDBReadonly() actool.CoreTool {
	return roTool("query_db_readonly",
		"Execute a strictly read-only SQL query (SELECT, read-only WITH, or non-ANALYZE EXPLAIN) inside sql.TxOptions{ReadOnly:true} with 5s timeout, stacked-statement/DML/DDL rejection, secret redaction, and row cap (default 100, max 500).\n"+
			"Usage:\n1) Run a single read-only SELECT, WITH, or non-ANALYZE EXPLAIN query.\n2) Example: {\"sql\":\"SELECT id, status FROM tasks ORDER BY id DESC LIMIT 20\"}",
		objSchema(map[string]any{
			"sql":      strParam("Single read-only PostgreSQL query (SELECT, read-only WITH, or non-ANALYZE EXPLAIN)"),
			"max_rows": map[string]any{"type": "integer", "description": "Maximum rows to return (default 100, max 500)"},
		}, "sql"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			if s.m == nil || s.m.pg == nil {
				return actool.Errorf("PostgreSQL database is not connected"), nil
			}
			var args struct {
				SQL     string `json:"sql"`
				MaxRows int    `json:"max_rows"`
			}
			if err := json.Unmarshal(in, &args); err != nil {
				return toolErrf("invalid arguments: %v", err), nil
			}
			cleanSQL, err := validateReadOnlySQL(args.SQL)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			tokens, _, err := tokenizeReadOnlySQL(cleanSQL)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			sensCtx, err := inspectSensitiveSQLTokens(tokens)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			maxRows := args.MaxRows
			if maxRows <= 0 {
				maxRows = defaultReadOnlyMaxRows
			}
			if maxRows > maxReadOnlyMaxRows {
				maxRows = maxReadOnlyMaxRows
			}

			tx, err := s.m.pg.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
			if err != nil {
				return toolErrf("begin readonly tx: %v", err), nil
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, `SET LOCAL statement_timeout = '5000ms'`); err != nil {
				return toolErrf("set statement_timeout: %v", err), nil
			}

			rows, err := tx.QueryContext(ctx, cleanSQL)
			if err != nil {
				return toolErrf("query error: %v", err), nil
			}
			defer rows.Close()

			cols, err := rows.Columns()
			if err != nil {
				return toolErrf("columns error: %v", err), nil
			}

			if sensCtx.hasLLMProfiles && sensCtx.hasSecretIdent {
				hasDirectSecretCol := false
				for _, c := range cols {
					if reSecretIdent.MatchString(c) {
						hasDirectSecretCol = true
						break
					}
				}
				if !hasDirectSecretCol {
					return actool.Errorf("transforming or omitting secret column name on llm_profiles is forbidden"), nil
				}
			}
			if sensCtx.hasNotifChannels && sensCtx.hasConfigTok {
				hasConfigCol := false
				for _, c := range cols {
					if strings.EqualFold(c, "config") {
						hasConfigCol = true
						break
					}
				}
				if !hasConfigCol {
					return actool.Errorf("transforming or aliasing notification_channels.config is forbidden"), nil
				}
			}
			if sensCtx.hasMCPServers && sensCtx.hasEnvTok {
				hasEnvCol := false
				for _, c := range cols {
					if strings.EqualFold(c, "env") {
						hasEnvCol = true
						break
					}
				}
				if !hasEnvCol {
					return actool.Errorf("transforming or aliasing mcp_servers.env is forbidden"), nil
				}
			}

			resultRows := make([]map[string]any, 0)
			truncated := false
			for rows.Next() {
				if len(resultRows) >= maxRows {
					truncated = true
					break
				}
				vals := make([]any, len(cols))
				ptrs := make([]any, len(cols))
				for i := range vals {
					ptrs[i] = &vals[i]
				}
				if err := rows.Scan(ptrs...); err != nil {
					return toolErrf("scan row: %v", err), nil
				}
				rowMap := make(map[string]any, len(cols))
				isSecretRow := false
				hasExplicitNonSecretKeyCol := false
				for i, col := range cols {
					var ks string
					switch v := vals[i].(type) {
					case string:
						ks = v
					case []byte:
						ks = string(v)
					}
					if strings.EqualFold(col, "key") || strings.EqualFold(col, "setting_key") || strings.EqualFold(col, "name") {
						if reSecretRowKey.MatchString(strings.TrimSpace(ks)) {
							isSecretRow = true
						} else if (strings.EqualFold(col, "key") || strings.EqualFold(col, "setting_key")) && strings.TrimSpace(ks) != "" {
							hasExplicitNonSecretKeyCol = true
						}
					} else if sensCtx.hasSettings && reSecretRowKey.MatchString(strings.TrimSpace(ks)) {
						isSecretRow = true
					}
				}
				for i, col := range cols {
					if reSecretIdent.MatchString(col) {
						rowMap[col] = masterRedactReplacement
						continue
					}
					if sensCtx.hasSettings && (!hasExplicitNonSecretKeyCol || isSecretRow) {
						if !strings.EqualFold(col, "key") && !strings.EqualFold(col, "setting_key") {
							rowMap[col] = masterRedactReplacement
							continue
						}
					}
					if isSecretRow && (strings.EqualFold(col, "value") || strings.EqualFold(col, "val") || strings.EqualFold(col, "data")) {
						rowMap[col] = masterRedactReplacement
						continue
					}
					if sensCtx.hasMCPServers && strings.EqualFold(col, "env") {
						switch ev := vals[i].(type) {
						case []byte:
							if redacted, ok := redactAllJSONValues(string(ev)); ok {
								rowMap[col] = redacted
								continue
							}
						case string:
							if redacted, ok := redactAllJSONValues(ev); ok {
								rowMap[col] = redacted
								continue
							}
						}
						rowMap[col] = masterRedactReplacement
						continue
					}
					rowMap[col] = sanitizeDBCell(vals[i])
				}
				resultRows = append(resultRows, rowMap)
			}
			if err := rows.Err(); err != nil {
				return toolErrf("rows error: %v", err), nil
			}

			return jsonResult(map[string]any{
				"columns":   cols,
				"rows":      resultRows,
				"row_count": len(resultRows),
				"truncated": truncated,
			})
		})
}

// ---- 7. manage_task ----

func (s *Server) toolMasterManageTask() actool.CoreTool {
	return wrTool("manage_task",
		"Full lifecycle and inspection control over LatticeOps tasks: list, get, create, start, pause, resume, stop, delete, intents, workers, findings, kill_work, steer_worker.\n"+
			"Usage:\n1) Specify action plus task_id (except list/create/findings) or intent_id (kill_work/steer_worker).\n2) Example: {\"action\":\"create\",\"description\":\"Audit app\",\"goal\":\"Find auth flaws\",\"task_kind\":\"source_audit\"}",
		objSchema(map[string]any{
			"action":                 map[string]any{"type": "string", "enum": []string{"list", "get", "create", "start", "pause", "resume", "stop", "delete", "intents", "workers", "findings", "kill_work", "steer_worker"}, "description": "Action: list | get | create | start | pause | resume | stop (compatibility alias for pause) | delete | intents | workers | findings | kill_work | steer_worker"},
			"task_id":                strParam("Target task ID (required for task-scoped actions)"),
			"intent_id":              map[string]any{"type": "integer", "description": "Target worker intent ID (for kill_work / steer_worker)"},
			"message":                strParam("Steering message (for steer_worker)"),
			"name":                   strParam("Task name (for create)"),
			"description":            strParam("Task description / target context (for create)"),
			"goal":                   strParam("Task objective (for create)"),
			"task_kind":              map[string]any{"type": "string", "enum": []string{"pentest", "reverse_engineering", "source_audit", "general"}, "description": "Task mode/kind for create: pentest (default), reverse_engineering, source_audit, or general"},
			"source_dir":             strParam("Optional workspace-relative directory under LatticeOps data root (e.g. 'workspaces/my-crackme', NOT inside master/<session_id>; absolute paths inside LatticeOps data root are normalized automatically)"),
			"constraints": map[string]any{
				"type": "array",
				"items": map[string]any{
					"anyOf": []any{
						map[string]any{"type": "string"},
						objSchema(map[string]any{
							"kind":    map[string]any{"type": "string", "enum": []string{"allow", "deny"}},
							"type":    map[string]any{"type": "string", "enum": []string{"allow", "deny"}},
							"text":    strParam("Constraint rule text"),
							"summary": strParam("Alias for text"),
						}),
					},
				},
				"description": "Optional operator constraints/guardrails for create (strings defaulting to deny, or {kind|type, text|summary})",
			},
			"scope":                  map[string]any{"description": "Optional scope entries for create (URLs/CIDRs/domains/paths or {scope_type, value, in_scope, notes})"},
			"destructive_allowed":    map[string]any{"type": "boolean", "description": "Optional policy flag allowing destructive testing actions (for create)"},
			"scanners_allowed":       map[string]any{"type": "boolean", "description": "Optional policy flag allowing automated scanners (for create)"},
			"review_policy":          strParam("Optional review policy recorded as an operator constraint (for create)"),
			"category_id":            map[string]any{"type": "integer", "description": "Optional category ID (for create)"},
			"llm_profile_ids":        map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Optional ordered LLM profile IDs (for create)"},
			"source_task_ids":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional source task IDs (for create)"},
			"company_ids":            map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Optional company scope IDs (for create)"},
			"timeout_seconds":        map[string]any{"type": "integer", "description": "Optional timeout seconds (for create)"},
			"plan_heartbeat_seconds": map[string]any{"type": "integer", "description": "Optional planner heartbeat seconds (for create)"},
			"seed_first_intent":      map[string]any{"type": "boolean", "description": "Seed initial intent immediately (for create)"},
			"coverage_enabled":       map[string]any{"type": "boolean", "description": "Enable coverage tracking (for create, default true)"},
			"delete_options":         map[string]any{"type": "object", "description": "Optional DeleteTaskOptions booleans for delete"},
		}, "action"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var args struct {
				Action               string            `json:"action"`
				TaskID               string            `json:"task_id"`
				IntentID             int64             `json:"intent_id"`
				Message              string            `json:"message"`
				Name                 string            `json:"name"`
				Description          string            `json:"description"`
				Goal                 string            `json:"goal"`
				TaskKind             string            `json:"task_kind"`
				SourceDir            string            `json:"source_dir"`
				Constraints          []any             `json:"constraints"`
				Scope                any               `json:"scope"`
				DestructiveAllowed   *bool             `json:"destructive_allowed"`
				ScannersAllowed      *bool             `json:"scanners_allowed"`
				ReviewPolicy         string            `json:"review_policy"`
				CategoryID           *int64            `json:"category_id"`
				LLMProfileIDs        []int64           `json:"llm_profile_ids"`
				SourceTaskIDs        []string          `json:"source_task_ids"`
				CompanyIDs           []int64           `json:"company_ids"`
				TimeoutSeconds       int               `json:"timeout_seconds"`
				PlanHeartbeatSeconds int               `json:"plan_heartbeat_seconds"`
				SeedFirstIntent      bool              `json:"seed_first_intent"`
				CoverageEnabled      *bool             `json:"coverage_enabled"`
				DeleteOptions        DeleteTaskOptions `json:"delete_options"`
			}
			if err := json.Unmarshal(in, &args); err != nil {
				return toolErrf("invalid arguments: %v", err), nil
			}
			act := strings.ToLower(strings.TrimSpace(args.Action))
			switch act {
			case "list":
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodGet, "/api/tasks", nil, nil, nil)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "data")

			case "get":
				if strings.TrimSpace(args.TaskID) == "" {
					return actool.Errorf("task_id is required"), nil
				}
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodGet, "/api/tasks/"+url.PathEscape(args.TaskID), nil, nil, nil)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "task")

			case "create":
				payload := map[string]any{
					"name":                   args.Name,
					"category_id":            args.CategoryID,
					"description":            args.Description,
					"goal":                   args.Goal,
					"llm_profile_ids":        args.LLMProfileIDs,
					"source_task_ids":        args.SourceTaskIDs,
					"company_ids":            args.CompanyIDs,
					"timeout_seconds":        args.TimeoutSeconds,
					"seed_first_intent":      args.SeedFirstIntent,
					"plan_heartbeat_seconds": args.PlanHeartbeatSeconds,
				}
				if args.CoverageEnabled != nil {
					payload["coverage_enabled"] = *args.CoverageEnabled
				}
				if strings.TrimSpace(args.TaskKind) != "" {
					payload["task_kind"] = args.TaskKind
				}
				if strings.TrimSpace(args.SourceDir) != "" {
					payload["source_dir"] = s.stageMasterTaskSourceDir(ctx, args.SourceDir)
				}
				if len(args.Constraints) > 0 {
					payload["constraints"] = args.Constraints
				}
				if args.Scope != nil {
					payload["scope"] = args.Scope
				}
				if args.DestructiveAllowed != nil {
					payload["destructive_allowed"] = *args.DestructiveAllowed
				}
				if args.ScannersAllowed != nil {
					payload["scanners_allowed"] = *args.ScannersAllowed
				}
				if strings.TrimSpace(args.ReviewPolicy) != "" {
					payload["review_policy"] = args.ReviewPolicy
				}
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodPost, "/api/tasks", nil, nil, payload)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				if status >= 200 && status < 300 {
					s.linkMasterSessionToCreatedTask(ctx, raw)
				}
				return wrapInternalAPIResult(status, raw, truncated, "task")

			case "start":
				taskID := strings.TrimSpace(args.TaskID)
				if taskID == "" {
					return actool.Errorf("task_id is required"), nil
				}
				if s.m != nil {
					t, ok := s.m.Task(taskID)
					if !ok {
						return wrapInternalAPIResult(http.StatusNotFound, []byte(`{"error":"task not found"}`), false, "result")
					}
					resolved := s.resolvedTaskStatus(t)
					bootstrapping := s.isBootstrapping(t.ID)
					lifecycle := t.lifecycleSnapshot()
					switch {
					case bootstrapping || resolved == "running" || resolved == "queued" || (s.engine != nil && s.engine.Started(t.ID) && !lifecycle.Paused && !isTerminalStatus(resolved)):
						return jsonResult(map[string]any{
							"status": http.StatusOK,
							"result": map[string]any{
								"id":             t.ID,
								"started":        true,
								"already_active": true,
								"paused":         false,
								"queued":         resolved == "queued",
								"status":         resolved,
								"bootstrapping":  bootstrapping,
							},
						})
					case isTerminalStatus(resolved):
						return toolErrf("task %s is in terminal status %q and cannot be started", t.ID, resolved), nil
					case lifecycle.Paused:
						status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodPost, "/api/tasks/"+url.PathEscape(t.ID)+"/control", nil, nil, map[string]string{"action": "resume"})
						if err != nil {
							return actool.Errorf(err.Error()), nil
						}
						return wrapInternalAPIResult(status, raw, truncated, "result")
					default:
						queued, err := s.admitTask(t, s.resumeAdmissionMode(t))
						if err != nil {
							return actool.Errorf(err.Error()), nil
						}
						s.m.SetActive(t.ID)
						return jsonResult(map[string]any{
							"status": http.StatusOK,
							"result": map[string]any{
								"id":             t.ID,
								"started":        true,
								"already_active": false,
								"paused":         false,
								"queued":         queued,
								"status":         s.resolvedTaskStatus(t),
								"bootstrapping":  s.isBootstrapping(t.ID),
							},
						})
					}
				}
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodPost, "/api/tasks/"+url.PathEscape(taskID)+"/control", nil, nil, map[string]string{"action": "resume"})
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "result")

			case "resume", "pause", "stop":
				if strings.TrimSpace(args.TaskID) == "" {
					return actool.Errorf("task_id is required"), nil
				}
				ctrl := "resume"
				if act == "pause" || act == "stop" {
					ctrl = "pause"
				}
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodPost, "/api/tasks/"+url.PathEscape(args.TaskID)+"/control", nil, nil, map[string]string{"action": ctrl})
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "result")

			case "delete":
				if strings.TrimSpace(args.TaskID) == "" {
					return actool.Errorf("task_id is required"), nil
				}
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodDelete, "/api/tasks/"+url.PathEscape(args.TaskID), nil, nil, args.DeleteOptions)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "result")

			case "intents", "workers":
				if strings.TrimSpace(args.TaskID) == "" {
					return actool.Errorf("task_id is required"), nil
				}
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodGet, "/api/exploration/intents", map[string]any{"task": args.TaskID}, nil, nil)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "intents")

			case "findings":
				q := map[string]any{}
				if strings.TrimSpace(args.TaskID) != "" {
					q["task"] = args.TaskID
				}
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodGet, "/api/exploration/findings", q, nil, nil)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "findings")

			case "kill_work":
				if args.IntentID <= 0 {
					return actool.Errorf("intent_id is required"), nil
				}
				if s.engine == nil {
					return actool.Errorf("engine is unavailable"), nil
				}
				if err := s.engine.KillWork(args.IntentID); err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return jsonResult(map[string]any{"ok": true, "killed_intent_id": args.IntentID})

			case "steer_worker":
				if args.IntentID <= 0 || strings.TrimSpace(args.Message) == "" {
					return actool.Errorf("intent_id and message are required"), nil
				}
				if s.engine == nil {
					return actool.Errorf("engine is unavailable"), nil
				}
				if err := s.engine.SteerWorkFrom(args.IntentID, "operator", args.Message); err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return jsonResult(map[string]any{"ok": true, "steered_intent_id": args.IntentID})

			default:
				return toolErrf("unsupported action %q", args.Action), nil
			}
		})
}

// ---- 8. manage_chat_queue ----

func (s *Server) resolveMasterQueueRef(ctx context.Context, taskID, convID int64) (chatstate.SessionRef, error) {
	if convID > 0 {
		return chatstate.SessionRef{ConversationID: convID}, nil
	}
	if taskID > 0 {
		if s.m == nil || s.m.pg == nil {
			return chatstate.SessionRef{}, fmt.Errorf("database unavailable")
		}
		pt, err := s.m.pg.GetTask(taskID)
		if err != nil {
			return chatstate.SessionRef{}, err
		}
		if pt == nil {
			return chatstate.SessionRef{}, fmt.Errorf("task %d not found", taskID)
		}
		return chatstate.SessionRef{TaskID: taskID, ExplorationID: pt.ExplorationID}, nil
	}
	return chatstate.SessionRef{}, fmt.Errorf("either task_id or conversation_id is required")
}

func (s *Server) toolMasterManageChatQueue() actool.CoreTool {
	return wrTool("manage_chat_queue",
		"Inspect, enqueue, reorder, cancel, flush, pause, or resume durable chat queue inputs for any task or conversation.\n"+
			"Usage:\n1) Pass action and either task_id or conversation_id.\n2) Example: {\"action\":\"enqueue\",\"conversation_id\":1,\"message\":\"Summarize findings\",\"mode\":\"queue\"}",
		objSchema(map[string]any{
			"action":          map[string]any{"type": "string", "enum": []string{"list", "enqueue", "reorder", "cancel", "flush", "pause", "resume"}, "description": "Action: list | enqueue | reorder | cancel | flush | pause | resume"},
			"task_id":         map[string]any{"type": "integer", "description": "Target task ID (for task main-agent chat queue)"},
			"conversation_id": map[string]any{"type": "integer", "description": "Target conversation ID (for /chat or /master session queue)"},
			"message":         strParam("Prompt message text (for enqueue)"),
			"mode":            map[string]any{"type": "string", "enum": []string{"queue", "send", "steer"}, "description": "Admission mode for enqueue: queue (default), send, or steer"},
			"input_id":        strParam("Input ID to cancel (for cancel)"),
			"input_ids":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Ordered queued input IDs (for reorder)"},
		}, "action"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			if s.m == nil || s.m.pg == nil {
				return actool.Errorf("PostgreSQL database is not connected"), nil
			}
			var args struct {
				Action         string   `json:"action"`
				TaskID         int64    `json:"task_id"`
				ConversationID int64    `json:"conversation_id"`
				Message        string   `json:"message"`
				Mode           string   `json:"mode"`
				InputID        string   `json:"input_id"`
				InputIDs       []string `json:"input_ids"`
			}
			if err := json.Unmarshal(in, &args); err != nil {
				return toolErrf("invalid arguments: %v", err), nil
			}
			ref, err := s.resolveMasterQueueRef(ctx, args.TaskID, args.ConversationID)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			switch strings.ToLower(strings.TrimSpace(args.Action)) {
			case "list":
				st, err := s.m.pg.ChatControlState(ctx, ref)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return jsonResult(st)

			case "enqueue":
				if strings.TrimSpace(args.Message) == "" {
					return actool.Errorf("message is required for enqueue"), nil
				}
				mode := strings.TrimSpace(args.Mode)
				if mode == "" {
					mode = "queue"
				}
				clientID := fmt.Sprintf("master-%d", time.Now().UnixNano())
				adm, err := s.m.pg.AdmitChatInput(ctx, ref, clientID, mode, "", chatstate.Prompt{Text: args.Message})
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				s.dispatchChatGate(ref.GateKey())
				return jsonResult(adm)

			case "reorder":
				if len(args.InputIDs) == 0 {
					return actool.Errorf("input_ids is required for reorder"), nil
				}
				st, err := s.m.pg.ChatControlState(ctx, ref)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				if err := s.m.pg.ReorderChatInputs(ctx, ref, st.Revision, args.InputIDs); err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return jsonResult(map[string]any{"ok": true, "reordered": len(args.InputIDs)})

			case "cancel":
				if strings.TrimSpace(args.InputID) == "" {
					return actool.Errorf("input_id is required for cancel"), nil
				}
				st, err := s.m.pg.ChatControlState(ctx, ref)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				var foundRev int64 = -1
				for _, item := range st.Inputs {
					if item.ID == args.InputID {
						foundRev = item.Revision
						break
					}
				}
				if foundRev < 0 {
					return toolErrf("input_id %q not found in queue", args.InputID), nil
				}
				if err := s.m.pg.CancelChatInput(ctx, ref, args.InputID, foundRev); err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return jsonResult(map[string]any{"ok": true, "cancelled": args.InputID})

			case "flush":
				st, err := s.m.pg.ChatControlState(ctx, ref)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				cancelled := 0
				for _, item := range st.Inputs {
					if item.Status == "queued" {
						if err := s.m.pg.CancelChatInput(ctx, ref, item.ID, item.Revision); err == nil {
							cancelled++
						}
					}
				}
				return jsonResult(map[string]any{"ok": true, "cancelled_count": cancelled})

			case "pause":
				if err := s.m.pg.PauseChatGate(ctx, ref, -1); err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return jsonResult(map[string]any{"ok": true, "paused": true})

			case "resume":
				if err := s.m.pg.ResumeChatGate(ctx, ref, -1); err != nil {
					return actool.Errorf(err.Error()), nil
				}
				s.dispatchChatGate(ref.GateKey())
				return jsonResult(map[string]any{"ok": true, "paused": false})

			default:
				return toolErrf("unsupported action %q", args.Action), nil
			}
		})
}

// ---- 9. manage_agent ----

func (s *Server) toolMasterManageAgent() actool.CoreTool {
	return wrTool("manage_agent",
		"Inspect and configure LatticeOps agents: list, get, update_config (LLM profile, max_turns, run_seconds, interactive_shell, web_search, trigger policy), update_prompt, reset_prompt, update_visibility, update_triggers.\n"+
			"Usage:\n1) Pass action and agent_key (except list); use update_config/update_triggers to tune execution or trigger behavior.\n2) Example: {\"action\":\"update_config\",\"agent_key\":\"worker\",\"max_turns\":40}",
		objSchema(map[string]any{
			"action":               map[string]any{"type": "string", "enum": []string{"list", "get", "update_config", "update_prompt", "reset_prompt", "update_visibility", "update_triggers"}, "description": "Action: list | get | update_config | update_prompt | reset_prompt | update_visibility | update_triggers"},
			"agent_key":            strParam("Agent key (e.g. master, planner, worker, mainagent, auto, pentest, reporter)"),
			"llm_profile_id":       map[string]any{"type": "integer", "description": "LLM profile ID (for update_config; omit or <=0 with clear_llm_profile=true to clear)"},
			"clear_llm_profile":    map[string]any{"type": "boolean", "description": "Clear llm_profile_id binding"},
			"max_turns":            map[string]any{"type": "integer", "description": "Max turns per run (for update_config)"},
			"run_seconds":          map[string]any{"type": "integer", "description": "Max wall-clock seconds (for update_config)"},
			"web_search":           map[string]any{"type": "boolean", "description": "Enable web search (for update_config)"},
			"interactive_shell":    map[string]any{"type": "boolean", "description": "Enable interactive shell tools (for update_config)"},
			"trigger_run_mode":     map[string]any{"type": "string", "enum": []string{"serial", "parallel"}, "description": "Trigger run mode: serial | parallel"},
			"trigger_merge_mode":   map[string]any{"type": "string", "enum": []string{"by_task", "all", "none"}, "description": "Trigger merge mode: by_task | all | none"},
			"trigger_max_parallel": map[string]any{"type": "integer", "description": "Max parallel trigger runs"},
			"template":             strParam("Prompt template text (for update_prompt)"),
			"note":                 strParam("Version note (for update_prompt)"),
			"mcp_ids":              map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Visible MCP server IDs (for update_visibility)"},
			"skills":               map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Visible skill directory names (for update_visibility)"},
		}, "action"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			if s.m == nil || s.m.pg == nil {
				return actool.Errorf("PostgreSQL database is not connected"), nil
			}
			var args struct {
				Action             string   `json:"action"`
				AgentKey           string   `json:"agent_key"`
				LLMProfileID       *int64   `json:"llm_profile_id"`
				ClearLLMProfile    bool     `json:"clear_llm_profile"`
				MaxTurns           *int     `json:"max_turns"`
				RunSeconds         *int     `json:"run_seconds"`
				WebSearch          *bool    `json:"web_search"`
				InteractiveShell   *bool    `json:"interactive_shell"`
				TriggerRunMode     *string  `json:"trigger_run_mode"`
				TriggerMergeMode   *string  `json:"trigger_merge_mode"`
				TriggerMaxParallel *int     `json:"trigger_max_parallel"`
				Template           string   `json:"template"`
				Note               string   `json:"note"`
				MCPIDs             []int64  `json:"mcp_ids"`
				Skills             []string `json:"skills"`
			}
			if err := json.Unmarshal(in, &args); err != nil {
				return toolErrf("invalid arguments: %v", err), nil
			}
			act := strings.ToLower(strings.TrimSpace(args.Action))
			switch act {
			case "list":
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodGet, "/api/agents", nil, nil, nil)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "data")

			case "get":
				if strings.TrimSpace(args.AgentKey) == "" {
					return actool.Errorf("agent_key is required"), nil
				}
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodGet, "/api/agents/"+url.PathEscape(args.AgentKey), nil, nil, nil)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "agent")

			case "update_config", "update_triggers":
				if strings.TrimSpace(args.AgentKey) == "" {
					return actool.Errorf("agent_key is required"), nil
				}
				cur, err := s.m.pg.GetAgentByKey(args.AgentKey)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				if cur == nil {
					return toolErrf("agent %q not found", args.AgentKey), nil
				}
				payload := map[string]any{
					"llm_profile_id":       cur.LLMProfileID,
					"max_turns":            cur.MaxTurns,
					"run_seconds":          cur.RunSecs,
					"web_search":           cur.WebSearch,
					"interactive_shell":    cur.InteractiveShell,
					"trigger_run_mode":     cur.TriggerRunMode,
					"trigger_merge_mode":   cur.TriggerMergeMode,
					"trigger_max_parallel": cur.TriggerMaxParallel,
				}
				if args.ClearLLMProfile {
					payload["llm_profile_id"] = nil
				} else if args.LLMProfileID != nil {
					payload["llm_profile_id"] = *args.LLMProfileID
				}
				if args.MaxTurns != nil {
					payload["max_turns"] = *args.MaxTurns
				}
				if args.RunSeconds != nil {
					payload["run_seconds"] = *args.RunSeconds
				}
				if args.WebSearch != nil {
					payload["web_search"] = *args.WebSearch
				}
				if args.InteractiveShell != nil {
					payload["interactive_shell"] = *args.InteractiveShell
				}
				if args.TriggerRunMode != nil {
					payload["trigger_run_mode"] = *args.TriggerRunMode
				}
				if args.TriggerMergeMode != nil {
					payload["trigger_merge_mode"] = *args.TriggerMergeMode
				}
				if args.TriggerMaxParallel != nil {
					payload["trigger_max_parallel"] = *args.TriggerMaxParallel
				}
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodPut, "/api/agents/"+url.PathEscape(args.AgentKey)+"/config", nil, nil, payload)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "result")

			case "update_prompt":
				if strings.TrimSpace(args.AgentKey) == "" || strings.TrimSpace(args.Template) == "" {
					return actool.Errorf("agent_key and template are required"), nil
				}
				payload := map[string]any{"template": args.Template, "note": args.Note}
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodPut, "/api/agents/"+url.PathEscape(args.AgentKey)+"/prompt", nil, nil, payload)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "result")

			case "reset_prompt":
				if strings.TrimSpace(args.AgentKey) == "" {
					return actool.Errorf("agent_key is required"), nil
				}
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodPost, "/api/agents/"+url.PathEscape(args.AgentKey)+"/prompt/reset", nil, nil, map[string]any{})
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "result")

			case "update_visibility":
				if strings.TrimSpace(args.AgentKey) == "" {
					return actool.Errorf("agent_key is required"), nil
				}
				payload := map[string]any{
					"mcp":   args.MCPIDs,
					"skill": args.Skills,
				}
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodPut, "/api/agents/"+url.PathEscape(args.AgentKey)+"/visibility", nil, nil, payload)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "result")

			default:
				return toolErrf("unsupported action %q", args.Action), nil
			}
		})
}

// ---- 10. manage_settings ----

func (s *Server) toolMasterManageSettings() actool.CoreTool {
	return wrTool("manage_settings",
		"Inspect and update LatticeOps runtime settings (including VPN-only work mode), LLM profiles/pool health, command interception rules, and live VPN status/verification (secrets always masked).\n"+
			"Usage:\n1) Pass action plus patch, profile_id, rule_id+enabled, or probe (for vpn_verify; default false).\n2) Example: {\"action\":\"vpn_status\"} or {\"action\":\"update\",\"patch\":{\"vpn_only_mode\":true,\"vpn_interface\":\"auto\"}}",
		objSchema(map[string]any{
			"action":     map[string]any{"type": "string", "enum": []string{"get", "update", "list_profiles", "activate_profile", "pool_status", "pool_reset", "list_intercept_rules", "toggle_intercept_rule", "vpn_status", "vpn_verify"}, "description": "Action: get | update | list_profiles | activate_profile | pool_status | pool_reset | list_intercept_rules | toggle_intercept_rule | vpn_status | vpn_verify"},
			"patch":      map[string]any{"type": "object", "description": "Settings fields to update (for action=update; includes vpn_only_mode, vpn_interface, vpn_require_egress_gate, vpn_exempt_cidrs)"},
			"profile_id": map[string]any{"type": "integer", "description": "LLM profile ID (for activate_profile / pool_reset)"},
			"rule_id":    map[string]any{"type": "integer", "description": "Intercept rule ID (for toggle_intercept_rule)"},
			"enabled":    map[string]any{"type": "boolean", "description": "Enabled flag (for toggle_intercept_rule)"},
			"probe":      map[string]any{"type": "boolean", "description": "Explicit external connectivity probe for action=vpn_verify (default false; offline check only)"},
		}, "action"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var args struct {
				Action    string         `json:"action"`
				Patch     map[string]any `json:"patch"`
				ProfileID int64          `json:"profile_id"`
				RuleID    int64          `json:"rule_id"`
				Enabled   *bool          `json:"enabled"`
				Probe     bool           `json:"probe"`
			}
			if err := json.Unmarshal(in, &args); err != nil {
				return toolErrf("invalid arguments: %v", err), nil
			}
			act := strings.ToLower(strings.TrimSpace(args.Action))
			switch act {
			case "get":
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodGet, "/api/settings", nil, nil, nil)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "settings")

			case "update":
				if len(args.Patch) == 0 {
					return actool.Errorf("patch object is required for update"), nil
				}
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodPut, "/api/settings", nil, nil, args.Patch)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "settings")

			case "list_profiles":
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodGet, "/api/llm/profiles", nil, nil, nil)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "data")

			case "activate_profile":
				if args.ProfileID <= 0 {
					return actool.Errorf("profile_id is required"), nil
				}
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodPost, "/api/llm/profiles/active", nil, nil, map[string]int64{"id": args.ProfileID})
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "result")

			case "pool_status":
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodGet, "/api/llm/pool", nil, nil, nil)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "pool")

			case "pool_reset":
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodPost, "/api/llm/pool/reset", nil, nil, map[string]int64{"id": args.ProfileID})
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "pool")

			case "list_intercept_rules":
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodGet, "/api/intercept/rules", nil, nil, nil)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "data")

			case "toggle_intercept_rule":
				if args.RuleID <= 0 || args.Enabled == nil {
					return actool.Errorf("rule_id and enabled are required"), nil
				}
				path := fmt.Sprintf("/api/intercept/rules/%d/toggle", args.RuleID)
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodPost, path, nil, nil, map[string]bool{"enabled": *args.Enabled})
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "result")

			case "vpn_status":
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodGet, "/api/vpn/status", nil, nil, nil)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "vpn")

			case "vpn_verify":
				status, _, raw, truncated, err := s.dispatchInternalAPI(ctx, http.MethodPost, "/api/vpn/verify", nil, nil, map[string]bool{"probe": args.Probe})
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return wrapInternalAPIResult(status, raw, truncated, "vpn")

			default:
				return toolErrf("unsupported action %q", args.Action), nil
			}
		})
}

func masterSessionSlugFromCtx(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	sid := strings.TrimSpace(agent.RunInfoFrom(ctx).SessionID)
	if !strings.HasPrefix(sid, "master-") {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(sid, "master-"))
}

func dirHasEntries(abs string) bool {
	ents, err := os.ReadDir(abs)
	return err == nil && len(ents) > 0
}

func copyDirTreeInsideBase(srcDir, dstDir, realBase string) error {
	return filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			if resolved, ok := resolveSymlinkHop(path, realBase); !ok || !isInsideBase(realBase, resolved) {
				return nil
			}
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if !isInsideBase(realBase, target) {
			return nil
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
}

// stageMasterTaskSourceDir normalizes a source_dir supplied by Master Agent.
// If Master Agent unpacked target artifacts inside its own session directory
// (<dataDir>/master/<session_id>/<source_dir>) and passed a relative source_dir
// whose shared destination (<dataDir>/<source_dir>) is missing or empty, it
// copies the staged files into <dataDir>/<source_dir> so workers and the task
// Workspace UI both see the exact files immediately.
func (s *Server) stageMasterTaskSourceDir(ctx context.Context, rawSourceDir string) string {
	trimmed := strings.TrimSpace(rawSourceDir)
	if trimmed == "" || s.m == nil || strings.TrimSpace(s.m.dir) == "" {
		return trimmed
	}
	rel, err := s.resolveTaskSourceDir(trimmed)
	if err != nil || rel == "" {
		return trimmed
	}
	sessionSlug := masterSessionSlugFromCtx(ctx)
	if sessionSlug == "" {
		return rel
	}
	destAbs, okDest := s.wsResolve(rel)
	if !okDest || dirHasEntries(destAbs) {
		return rel
	}
	masterPrefix := "master/" + sessionSlug
	if rel == masterPrefix || strings.HasPrefix(rel, masterPrefix+"/") {
		return rel
	}
	srcAbs, okSrc := s.wsResolve(masterPrefix + "/" + rel)
	if !okSrc || !dirHasEntries(srcAbs) {
		return rel
	}
	_, realBase := s.wsBaseDir()
	if realBase != "" {
		_ = copyDirTreeInsideBase(srcAbs, destAbs, realBase)
	}
	return rel
}

// linkMasterSessionToCreatedTask links the active Master session to a newly
// created task and its workspace root when not already attached, so the Master
// conversation automatically appears under the task's Workspace / Linked Chats.
func (s *Server) linkMasterSessionToCreatedTask(ctx context.Context, raw []byte) {
	if s == nil || s.m == nil || s.m.pg == nil {
		return
	}
	slug := masterSessionSlugFromCtx(ctx)
	sessionID, err := strconv.ParseInt(slug, 10, 64)
	if err != nil || sessionID <= 0 {
		return
	}
	var created struct {
		ID        string `json:"id"`
		SourceDir string `json:"source_dir"`
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		return
	}
	taskID, err := strconv.ParseInt(strings.TrimSpace(created.ID), 10, 64)
	if err != nil || taskID <= 0 {
		return
	}
	conv, err := s.m.pg.GetMasterConversation(sessionID)
	if err != nil || conv == nil {
		return
	}
	setTask := conv.ContextTaskID == nil || *conv.ContextTaskID <= 0
	var taskPtr *int64
	if setTask {
		taskPtr = &taskID
	}
	wsPath := strings.TrimSpace(created.SourceDir)
	if wsPath == "" {
		wsPath = "tasks/" + strconv.FormatInt(taskID, 10)
	}
	setWS := strings.TrimSpace(conv.WorkspacePath) == ""
	if !setTask && !setWS {
		return
	}
	_, _ = s.m.pg.UpdateMasterConversationFullContext(sessionID, setTask, taskPtr, nil, setWS, wsPath)
}
