package mcpcodemode

import (
	"bufio"
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"context"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
)

//go:embed runner.js
var runnerJS string

// ExecParams configures one sandboxed mcp_exec invocation.
type ExecParams struct {
	Code      string `json:"code"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
}

// NewExecTool builds the mcp_exec CoreTool from cfg.
func NewExecTool(cfg Config) actool.CoreTool {
	return NewRuntime(cfg).ExecTool()
}

// ExecTool returns the mcp_exec CoreTool backed by this Runtime.
func (r *Runtime) ExecTool() actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: ExecToolName,
		Description: "Execute async JavaScript in an isolated Node >= 26 `--permission` sandbox with zero network/filesystem/child permissions, bridged to visible MCP servers.\n" +
			"Available bindings: `await mcp.<server>.<tool>(args)`, `await mcp.call(server, tool, args)`, `await mcp.search(query, opts)`, `await mcp.describe(server, tool)`, `await mcp.listServers()`, and `Promise.all(...)`.\n" +
			"Tool calls resolve to parsed JSON (when valid JSON) or string text, and reject on error.\n" +
			"Usage:\n" +
			"1) Discover tool schemas via mcp_search first, then pass async JS code to mcp_exec.\n" +
			"2) Example: {\"code\":\"const res = await mcp.blackarch_intel.blackarch_searchsploit({query:'nginx'}); return res;\"}",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"code": map[string]any{
					"type":        "string",
					"description": "Async JavaScript body using `mcp.<server>.<tool>(args)` / `mcp.call(...)` / `Promise.all(...)`.",
				},
				"timeout_ms": map[string]any{
					"type":        "integer",
					"minimum":     100,
					"maximum":     MaxTimeoutMS,
					"description": "Execution timeout in milliseconds (default 30000, max 120000).",
				},
			},
			"required": []any{"code"},
		},
		Permissions: func(_ context.Context, _ json.RawMessage, pc permission.Context) permission.Decision {
			if matchDisallowed(pc.Disallowed, ExecToolName) {
				return permission.Denied("denied: tool '" + ExecToolName + "' is disallowed by policy")
			}
			return permission.Allowed()
		},
		Run: func(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
			var args ExecParams
			if err := json.Unmarshal(in, &args); err != nil {
				return actool.Errorf(fmt.Sprintf("Error: invalid arguments: %v", err)), nil
			}
			if strings.TrimSpace(args.Code) == "" {
				return actool.Errorf("Error: code is required"), nil
			}
			timeoutMS := args.TimeoutMS
			if timeoutMS <= 0 {
				timeoutMS = DefaultTimeoutMS
			}
			if timeoutMS < 100 {
				timeoutMS = 100
			}
			if timeoutMS > MaxTimeoutMS {
				timeoutMS = MaxTimeoutMS
			}
			return r.execSandbox(ctx, args.Code, timeoutMS, tc)
		},
	})
}

type nodeFrame struct {
	Type     string          `json:"type"`
	ID       int             `json:"id,omitempty"`
	Op       string          `json:"op,omitempty"`
	Params   json.RawMessage `json:"params,omitempty"`
	Level    string          `json:"level,omitempty"`
	Text     string          `json:"text,omitempty"`
	OK       bool            `json:"ok,omitempty"`
	HasValue bool            `json:"has_value,omitempty"`
	Value    json.RawMessage `json:"value,omitempty"`
	Error    *struct {
		Code    string `json:"code"`
		Name    string `json:"name"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type limitedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.limit - b.buf.Len()
	if rem <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > rem {
		_, _ = b.buf.Write(p[:rem])
		b.truncated = true
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (r *Runtime) execSandbox(ctx context.Context, code string, timeoutMS int, tc *actool.ToolContext) (actool.Result, error) {
	nodeBin := strings.TrimSpace(r.cfg.NodeBin)
	if nodeBin == "" {
		var err error
		nodeBin, _, err = ResolveNodeBinary(ctx)
		if err != nil {
			return actool.Errorf("Error: " + err.Error()), nil
		}
	} else {
		ver, major, err := probeNodeVersion(ctx, nodeBin)
		if err != nil {
			return actool.Errorf(fmt.Sprintf("Error: node binary %q failed version probe: %v", nodeBin, err)), nil
		}
		if major < MinNodeMajor {
			return actool.Errorf(fmt.Sprintf("Error: node binary %q is %s (major %d < %d required for --permission sandbox)", nodeBin, ver, major, MinNodeMajor)), nil
		}
	}

	tmpDir, err := os.MkdirTemp("", "latticeops-mcpexec-*")
	if err != nil {
		return actool.Errorf(fmt.Sprintf("Error: create sandbox dir: %v", err)), nil
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		return actool.Errorf(fmt.Sprintf("Error: chmod sandbox dir: %v", err)), nil
	}

	execCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMS)*time.Millisecond)
	defer cancel()

	cmd := exec.Command(
		nodeBin,
		"--permission",
		"--no-addons",
		fmt.Sprintf("--max-old-space-size=%d", r.cfg.MaxHeapMB),
		"-e", runnerJS,
	)
	cmd.Dir = tmpDir
	cmd.Env = sandboxEnv(tmpDir)
	setSandboxSysProcAttr(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return actool.Errorf(fmt.Sprintf("Error: sandbox stdin pipe: %v", err)), nil
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return actool.Errorf(fmt.Sprintf("Error: sandbox stdout pipe: %v", err)), nil
	}
	stderrBuf := &limitedBuffer{limit: 16 * 1024}
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return actool.Errorf(fmt.Sprintf("Error: start sandbox node: %v", err)), nil
	}

	var killMu sync.Mutex
	exited := false
	killGroup := func() {
		killMu.Lock()
		defer killMu.Unlock()
		if !exited {
			killSandboxProcessGroup(cmd)
		}
	}

	watchDone := make(chan struct{})
	go func() {
		select {
		case <-execCtx.Done():
			killGroup()
		case <-watchDone:
		}
	}()

	var stdinMu sync.Mutex
	stdinClosed := false
	writeFrame := func(v any) error {
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		raw = append(raw, '\n')
		stdinMu.Lock()
		defer stdinMu.Unlock()
		if stdinClosed {
			return os.ErrClosed
		}
		_, err = stdin.Write(raw)
		return err
	}
	closeStdin := func() {
		stdinMu.Lock()
		defer stdinMu.Unlock()
		if !stdinClosed {
			stdinClosed = true
			_ = stdin.Close()
		}
	}

	if err := writeFrame(map[string]any{
		"type": "init",
		"code": code,
	}); err != nil {
		killGroup()
		closeStdin()
		_ = cmd.Wait()
		killMu.Lock()
		exited = true
		killMu.Unlock()
		close(watchDone)
		return actool.Errorf(fmt.Sprintf("Error: write sandbox init payload: %v", err)), nil
	}

	var (
		logs          []string
		logBytes      int
		logsTruncated bool
		doneFrame     *nodeFrame
		callCount     atomic.Int32
		rpcWG         sync.WaitGroup
	)

	reader := bufio.NewReaderSize(stdout, 64*1024)
	for {
		line, readErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var f nodeFrame
			if uerr := json.Unmarshal(trimmed, &f); uerr == nil {
				switch f.Type {
				case "log":
					entry := f.Text
					if f.Level != "" && f.Level != "log" && f.Level != "stdout" {
						entry = "[" + f.Level + "] " + entry
					}
					if logBytes+len(entry) <= r.cfg.MaxOutputBytes {
						logs = append(logs, entry)
						logBytes += len(entry)
					} else {
						if !logsTruncated && logBytes < r.cfg.MaxOutputBytes {
							rem := r.cfg.MaxOutputBytes - logBytes
							if rem > 0 && rem < len(entry) {
								logs = append(logs, entry[:rem])
								logBytes += rem
							}
						}
						logsTruncated = true
					}
				case "rpc_req":
					req := f
					rpcWG.Add(1)
					go func() {
						defer rpcWG.Done()
						res, herr := r.handleRPC(execCtx, tc, &callCount, req)
						resp := map[string]any{
							"type": "rpc_resp",
							"id":   req.ID,
							"ok":   herr == nil,
						}
						if herr != nil {
							resp["error"] = herr.Error()
						} else {
							resp["result"] = res
						}
						_ = writeFrame(resp)
					}()
				case "done":
					copyFrame := f
					doneFrame = &copyFrame
				}
			}
		}
		if doneFrame != nil {
			break
		}
		if readErr != nil {
			break
		}
	}

	closeStdin()
	rpcWG.Wait()
	waitErr := cmd.Wait()
	killMu.Lock()
	exited = true
	killMu.Unlock()
	close(watchDone)

	if execCtx.Err() != nil && (doneFrame == nil || errors.Is(execCtx.Err(), context.DeadlineExceeded) || errors.Is(execCtx.Err(), context.Canceled)) {
		msg := fmt.Sprintf("Error: mcp_exec timed out after %dms", timeoutMS)
		if errors.Is(execCtx.Err(), context.Canceled) && ctx.Err() != nil {
			msg = "Error: mcp_exec canceled"
		}
		if len(logs) > 0 {
			msg += "\nLogs:\n" + strings.Join(logs, "\n")
		}
		return actool.Errorf(actool.CaptureOnce(tc, truncateString(msg, r.cfg.MaxOutputBytes))), nil
	}

	if doneFrame == nil {
		detail := strings.TrimSpace(stderrBuf.String())
		if detail == "" && waitErr != nil {
			detail = waitErr.Error()
		}
		if detail == "" {
			detail = "sandbox exited without a result frame"
		}
		return actool.Errorf("Error: mcp_exec sandbox failure: " + actool.CaptureOnce(tc, truncateString(detail, r.cfg.MaxOutputBytes))), nil
	}

	if !doneFrame.OK {
		errMsg := "JavaScript execution failed"
		if doneFrame.Error != nil {
			if doneFrame.Error.Code != "" {
				errMsg = fmt.Sprintf("%s: %s", doneFrame.Error.Code, doneFrame.Error.Message)
			} else if doneFrame.Error.Message != "" {
				errMsg = doneFrame.Error.Message
			}
			if doneFrame.Error.Name != "" && !strings.Contains(errMsg, doneFrame.Error.Name) && doneFrame.Error.Code == "" {
				errMsg = doneFrame.Error.Name + ": " + errMsg
			}
		}
		if len(logs) > 0 {
			errMsg += "\nLogs:\n" + strings.Join(logs, "\n")
		}
		return actool.Errorf("Error: " + actool.CaptureOnce(tc, truncateString(errMsg, r.cfg.MaxOutputBytes))), nil
	}

	outMap := map[string]any{
		"ok":    true,
		"calls": callCount.Load(),
	}
	if doneFrame.HasValue {
		if len(doneFrame.Value) > 0 {
			outMap["result"] = json.RawMessage(doneFrame.Value)
		} else {
			outMap["result"] = nil
		}
	}
	if len(logs) > 0 {
		outMap["logs"] = logs
	}
	if logsTruncated {
		outMap["logs_truncated"] = true
	}

	rawOut, err := json.Marshal(outMap)
	if err != nil {
		return actool.Errorf(fmt.Sprintf("Error: marshal mcp_exec result: %v", err)), nil
	}
	truncatedOut, wasTruncated := clampOutputJSON(rawOut, r.cfg.MaxOutputBytes, callCount.Load(), logs, logsTruncated)
	if wasTruncated {
		rawOut = truncatedOut
	}
	return actool.Text(actool.CaptureOnce(tc, string(rawOut))), nil
}

func (r *Runtime) handleRPC(ctx context.Context, tc *actool.ToolContext, callCount *atomic.Int32, req nodeFrame) (any, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	switch req.Op {
	case "list-servers":
		return r.ListServers(), nil
	case "search":
		var params SearchParams
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &params); err != nil {
				return nil, fmt.Errorf("invalid search params: %w", err)
			}
		}
		if strings.TrimSpace(params.Query) == "" {
			params.Query = "*"
		}
		return r.Search(ctx, params)
	case "describe":
		var params struct {
			Server string `json:"server"`
			Tool   string `json:"tool"`
		}
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &params); err != nil {
				return nil, fmt.Errorf("invalid describe params: %w", err)
			}
		}
		return r.Describe(ctx, params.Server, params.Tool)
	case "call":
		n := callCount.Add(1)
		if int(n) > r.cfg.MaxCalls {
			return nil, fmt.Errorf("mcp_exec call limit exceeded (max %d calls per invocation)", r.cfg.MaxCalls)
		}
		var params struct {
			Server string          `json:"server"`
			Tool   string          `json:"tool"`
			Args   json.RawMessage `json:"args"`
		}
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &params); err != nil {
				return nil, fmt.Errorf("invalid call params: %w", err)
			}
		}
		return r.dispatchCall(ctx, tc, params.Server, params.Tool, params.Args)
	default:
		return nil, fmt.Errorf("unknown RPC operation %q", req.Op)
	}
}

func (r *Runtime) dispatchCall(ctx context.Context, tc *actool.ToolContext, server, toolName string, rawArgs json.RawMessage) (any, error) {
	srv, ok := r.findServer(server)
	if !ok {
		return nil, fmt.Errorf("unknown or invisible MCP server %q", server)
	}

	// Fast skill-gate check at server prefix level before touching live MCP connection.
	prefix := "mcp__" + srv.SanitizedName + "__"
	if r.cfg.Unlock != nil {
		if unlocked, reqSkill := r.serverUnlockStatus(srv); !unlocked {
			if reqSkill != "" {
				return nil, fmt.Errorf("MCP server %q is locked — load skill %q via Skill first", srv.Name, reqSkill)
			}
			return nil, fmt.Errorf("MCP server %q is locked — load its providing skill via Skill first", srv.Name)
		}
	}

	liveTools, err := r.ensureLiveTools(ctx, srv)
	if err != nil {
		return nil, err
	}
	var target *LiveTool
	for i := range liveTools {
		if matchToolName(liveTools[i].Spec, toolName) {
			target = &liveTools[i]
			break
		}
	}
	if target == nil {
		return nil, fmt.Errorf("unknown MCP tool %q on server %q", toolName, srv.Name)
	}

	canonicalName := target.Spec.CanonicalName
	if r.cfg.Unlock != nil && !r.cfg.Unlock.Allowed(canonicalName) {
		sk := r.cfg.Unlock.SkillGate(canonicalName)
		if sk == "" {
			sk = r.cfg.Unlock.SkillGate(prefix)
		}
		if sk == "" {
			sk = srv.RequiredSkill
		}
		if sk != "" {
			return nil, fmt.Errorf("tool %s is locked — load skill %q via Skill first", canonicalName, sk)
		}
		return nil, fmt.Errorf("tool %s is locked — load its providing skill via Skill first", canonicalName)
	}

	argsJSON := bytes.TrimSpace(rawArgs)
	if len(argsJSON) == 0 || bytes.Equal(argsJSON, []byte("null")) {
		argsJSON = json.RawMessage(`{}`)
	}

	if err := actool.ValidateInput(target.Tool.InputSchema(), argsJSON); err != nil {
		return nil, fmt.Errorf("invalid params for %s: %w", canonicalName, err)
	}

	pc := r.resolvePermissionContext(ctx, tc)
	if matchDisallowed(pc.Disallowed, canonicalName) {
		return nil, fmt.Errorf("denied: tool '%s' is disallowed by policy", canonicalName)
	}
	canUse := r.resolveCanUseTool(ctx)
	dec := permission.Evaluate(ctx, permission.Request{
		ToolName:     canonicalName,
		Input:        argsJSON,
		IsReadOnly:   target.Tool.IsReadOnly(argsJSON),
		ToolDecision: target.Tool.CheckPermissions(ctx, argsJSON, pc),
		Ctx:          pc,
		Ask:          canUse,
	})
	if dec.Behavior != permission.Allow {
		msg := dec.Message
		if msg == "" {
			msg = "denied"
		}
		return nil, fmt.Errorf("tool call was not permitted: %s", msg)
	}
	if len(dec.UpdatedInput) > 0 {
		argsJSON = dec.UpdatedInput
	}

	hooks := r.resolveHooks(ctx)
	if hooks != nil {
		if block, msg, updated := hooks.PreToolUse(ctx, canonicalName, argsJSON); block {
			if msg == "" {
				msg = "blocked by guard"
			}
			return nil, fmt.Errorf("blocked by hook: %s", msg)
		} else if len(updated) > 0 {
			argsJSON = updated
		}
	}

	res, callErr := target.Tool.Call(ctx, argsJSON, tc)
	if callErr != nil {
		res = actool.Errorf("Error: " + callErr.Error())
	}
	text := res.Flatten()
	text = actool.CaptureOnce(tc, text)

	if hooks != nil {
		rawRes, _ := json.Marshal(text)
		hooks.PostToolUse(ctx, canonicalName, argsJSON, rawRes, res.IsError)
	}

	if res.IsError {
		if strings.TrimSpace(text) == "" {
			text = fmt.Sprintf("MCP tool %s returned an error", canonicalName)
		}
		return nil, errors.New(text)
	}

	return map[string]any{
		"text": text,
	}, nil
}

func (r *Runtime) resolvePermissionContext(ctx context.Context, tc *actool.ToolContext) permission.Context {
	var pc permission.Context
	if ctxPC, ok := PermissionContextFrom(ctx); ok {
		pc = ctxPC
	} else if r.cfg.PermissionContext != nil {
		pc = *r.cfg.PermissionContext
	}
	if pc.Mode == "" {
		pc.Mode = permission.ModeBypass
	}
	if pc.WorkingDir == "" && tc != nil {
		pc.WorkingDir = tc.WorkingDir
	}
	return pc
}

func (r *Runtime) resolveCanUseTool(ctx context.Context) permission.CanUseTool {
	if fn := CanUseToolFrom(ctx); fn != nil {
		return fn
	}
	return r.cfg.CanUseTool
}

func (r *Runtime) resolveHooks(ctx context.Context) ToolHooks {
	if h := HooksFrom(ctx); h != nil {
		return h
	}
	return r.cfg.Hooks
}

func truncateString(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const marker = "\n...[output truncated]"
	if maxBytes <= len(marker) {
		return s[:maxBytes]
	}
	return s[:maxBytes-len(marker)] + marker
}

func clampOutputJSON(raw []byte, maxBytes int, calls int32, logs []string, logsTruncated bool) ([]byte, bool) {
	if maxBytes <= 0 || len(raw) <= maxBytes {
		return raw, false
	}
	previewLimit := maxBytes / 2
	if previewLimit > 4096 {
		previewLimit = 4096
	}
	preview := string(raw)
	if len(preview) > previewLimit {
		preview = preview[:previewLimit]
	}
	compact := map[string]any{
		"ok":             true,
		"calls":          calls,
		"truncated":      true,
		"original_bytes": len(raw),
		"preview":        preview,
	}
	if len(logs) > 0 && !logsTruncated {
		compact["logs_count"] = len(logs)
	}
	out, err := json.Marshal(compact)
	if err != nil {
		return []byte(truncateString(string(raw), maxBytes)), true
	}
	if len(out) > maxBytes {
		return []byte(truncateString(string(out), maxBytes)), true
	}
	return out, true
}
