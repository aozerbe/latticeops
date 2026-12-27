package mcpcodemode

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
)

func testCoreTool(name, desc string, ro bool, schema map[string]any, fn func(context.Context, json.RawMessage) (actool.Result, error)) actool.CoreTool {
	if schema == nil {
		schema = map[string]any{
			"type":       "object",
			"properties": map[string]any{"q": map[string]any{"type": "string"}},
		}
	}
	return actool.Build(actool.Spec{
		Name:        name,
		Description: desc,
		Schema:      schema,
		ReadOnly:    func(json.RawMessage) bool { return ro },
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.AskUser("allow " + name + "?")
		},
		Run: func(ctx context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			return fn(ctx, in)
		},
	})
}

type recordingHooks struct {
	mu        sync.Mutex
	preCalls  []string
	postCalls []string
	postErrs  []bool
	blockTool string
	blockMsg  string
	rewrite   json.RawMessage
}

func (h *recordingHooks) PreToolUse(_ context.Context, name string, _ []byte) (bool, string, []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.preCalls = append(h.preCalls, name)
	if h.blockTool != "" && h.blockTool == name {
		return true, h.blockMsg, nil
	}
	if len(h.rewrite) > 0 {
		out := append([]byte(nil), h.rewrite...)
		return false, "", out
	}
	return false, "", nil
}

func (h *recordingHooks) PostToolUse(_ context.Context, name string, _, _ []byte, isErr bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.postCalls = append(h.postCalls, name)
	h.postErrs = append(h.postErrs, isErr)
}

func (h *recordingHooks) snapshot() (pre, post []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.preCalls...), append([]string(nil), h.postCalls...)
}

func (h *recordingHooks) lastPostErr() (bool, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.postErrs) == 0 {
		return false, false
	}
	return h.postErrs[len(h.postErrs)-1], true
}

func (h *recordingHooks) setBlock(tool, msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.blockTool = tool
	h.blockMsg = msg
}

func (h *recordingHooks) setRewrite(raw json.RawMessage) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rewrite = raw
}

func TestResolveNodeBinarySkipsNode22AndHonorsEnv(t *testing.T) {
	bin, ver, err := ResolveNodeBinary(context.Background())
	if err != nil {
		t.Fatalf("ResolveNodeBinary failed on host: %v", err)
	}
	if !strings.HasPrefix(ver, "v26.") && !strings.HasPrefix(ver, "v27.") && !strings.HasPrefix(ver, "v28.") {
		t.Fatalf("expected node >=26, got %s at %s", ver, bin)
	}

	// Fake older node22 in PATH must be skipped when LATTICEOPS_MCP_NODE_BIN is unset.
	fakeDir := t.TempDir()
	fakeNode22 := filepath.Join(fakeDir, "node")
	if err := os.WriteFile(fakeNode22, []byte("#!/bin/sh\necho v22.23.5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(EnvNodeBin, "")
	resolved, resolvedVer, err := ResolveNodeBinary(context.Background())
	if err != nil {
		t.Fatalf("ResolveNodeBinary with fake v22 in PATH failed: %v", err)
	}
	if resolved == fakeNode22 {
		t.Fatalf("ResolveNodeBinary picked v22 %s instead of >=26", resolved)
	}
	if !strings.HasPrefix(resolvedVer, "v26.") {
		t.Logf("resolved node %s (%s)", resolved, resolvedVer)
	}

	// Explicit LATTICEOPS_MCP_NODE_BIN pointing to <26 must fail closed.
	t.Setenv(EnvNodeBin, fakeNode22)
	if _, _, err := ResolveNodeBinary(context.Background()); err == nil || !strings.Contains(err.Error(), "26") {
		t.Fatalf("expected fail-closed error for <26 explicit env, got %v", err)
	}
}

func TestRenderMCPCodeModeBlock(t *testing.T) {
	if got := RenderMCPCodeModeBlock(nil); got != "" {
		t.Fatalf("expected empty block for no servers, got %q", got)
	}
	unlock := actool.NewUnlockSet()
	unlock.AddPrefix("mcp__browser__")
	unlock.SetPrefixSkillGate("mcp__blackarch-intel__", "blackarch-toolkit")

	servers := []ServerSpec{
		{
			ID:            2,
			Name:          "browser",
			SanitizedName: "browser",
			JSIdent:       "browser",
			Transport:     "stdio",
			DirectVisible: true,
			CachedTools:   make([]ToolSpec, 22),
		},
		{
			ID:            4,
			Name:          "blackarch-intel",
			SanitizedName: "blackarch-intel",
			JSIdent:       "blackarch_intel",
			Transport:     "stdio",
			SkillGated:    true,
			RequiredSkill: "blackarch-toolkit",
			CachedTools:   make([]ToolSpec, 5),
		},
	}

	block := RenderMCPCodeModeBlock(servers, unlock)
	if !strings.Contains(block, "<mcp-code-mode>") || !strings.Contains(block, "</mcp-code-mode>") {
		t.Fatalf("missing <mcp-code-mode> tags:\n%s", block)
	}
	if !strings.Contains(block, "mcp.blackarch_intel") || !strings.Contains(block, "cached_tools: 5") || !strings.Contains(block, `Skill("blackarch-toolkit")`) {
		t.Fatalf("missing blackarch-intel gate info:\n%s", block)
	}
	if !strings.Contains(block, "mcp.browser") || !strings.Contains(block, "cached_tools: 22") {
		t.Fatalf("missing browser server info:\n%s", block)
	}
	if !strings.Contains(block, "mcp_search") || !strings.Contains(block, "mcp_exec") {
		t.Fatalf("missing mcp_search/mcp_exec instructions:\n%s", block)
	}
}

func TestMCPSearchDiscoveryGatingAndLazyAcquire(t *testing.T) {
	unlock := actool.NewUnlockSet()
	unlock.AddPrefix("mcp__alpha__")
	unlock.AddPrefix("mcp__uncached__")
	unlock.SetPrefixSkillGate("mcp__secret-srv__", "secret-skill")

	var lazyCalled atomic.Int32
	rt := NewRuntime(Config{
		Servers: []ServerSpec{
			{
				ID:            1,
				Name:          "alpha",
				SanitizedName: "alpha",
				JSIdent:       "alpha",
				Transport:     "http",
				DirectVisible: true,
				CachedTools: []ToolSpec{
					{
						RawToolName: "ping",
						Description: "Ping endpoint",
						InputSchema: json.RawMessage(`{"type":"object","properties":{"host":{"type":"string"}}}`),
					},
					{
						RawToolName: "blocked_tool",
						Description: "Disallowed tool",
						InputSchema: json.RawMessage(`{"type":"object"}`),
					},
				},
			},
			{
				ID:            2,
				Name:          "secret-srv",
				SanitizedName: "secret-srv",
				JSIdent:       "secret_srv",
				Transport:     "stdio",
				SkillGated:    true,
				RequiredSkill: "secret-skill",
				CachedTools: []ToolSpec{
					{
						RawToolName: "vault_read",
						Description: "Read secret vault",
						InputSchema: json.RawMessage(`{"type":"object","properties":{"key":{"type":"string"}}}`),
					},
				},
			},
			{
				ID:            3,
				Name:          "uncached",
				SanitizedName: "uncached",
				JSIdent:       "uncached",
				Transport:     "stdio",
				DirectVisible: true,
			},
		},
		Unlock: unlock,
		PermissionContext: &permission.Context{
			Mode:       permission.ModeBypass,
			Disallowed: []string{"mcp__alpha__blocked_tool"},
		},
		AcquireTools: func(_ context.Context, srv ServerSpec) ([]LiveTool, error) {
			if srv.ID == 3 {
				lazyCalled.Add(1)
				tl := testCoreTool("mcp__uncached__hello", "Lazy hello tool", true, nil, func(context.Context, json.RawMessage) (actool.Result, error) {
					return actool.Text("world"), nil
				})
				return []LiveTool{{Spec: BuildToolSpec(srv, "hello", tl.Description(), json.RawMessage(`{"type":"object"}`), true), Tool: tl}}, nil
			}
			return nil, nil
		},
	})

	search := rt.SearchTool()

	// Locked server entry appears with unlocked=false and NO schema; disallowed tool filtered out; uncached unlocked server lazily acquired.
	res, err := search.Call(context.Background(), json.RawMessage(`{"query":"*"}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("mcp_search failed: err=%v res=%+v", err, res)
	}
	var parsed SearchResponse
	if err := json.Unmarshal([]byte(res.Flatten()), &parsed); err != nil {
		t.Fatalf("unmarshal search response: %v\nraw=%s", err, res.Flatten())
	}
	if lazyCalled.Load() != 1 {
		t.Fatalf("expected uncached unlocked server to be lazily acquired once, got %d", lazyCalled.Load())
	}
	byCanon := map[string]SearchEntry{}
	for _, e := range parsed.Results {
		byCanon[e.CanonicalName] = e
	}
	if _, hasBlocked := byCanon["mcp__alpha__blocked_tool"]; hasBlocked {
		t.Fatal("disallowed tool must be filtered from mcp_search results")
	}
	if ping, ok := byCanon["mcp__alpha__ping"]; !ok || !ping.Unlocked || len(ping.InputSchema) == 0 {
		t.Fatalf("expected unlocked alpha ping with schema, got %+v", ping)
	}
	if secret, ok := byCanon["mcp__secret-srv__vault_read"]; !ok || secret.Unlocked || secret.RequiredSkill != "secret-skill" || len(secret.InputSchema) > 0 {
		t.Fatalf("locked secret tool should suppress schema and annotate skill, got %+v", secret)
	}

	// Unlock secret-skill -> schema now returned.
	unlock.AddPrefix("mcp__secret-srv__")
	res2, err := search.Call(context.Background(), json.RawMessage(`{"query":"vault","server":"secret-srv"}`), nil)
	if err != nil || res2.IsError {
		t.Fatalf("mcp_search after unlock failed: %v %+v", err, res2)
	}
	var parsed2 SearchResponse
	if err := json.Unmarshal([]byte(res2.Flatten()), &parsed2); err != nil {
		t.Fatal(err)
	}
	if len(parsed2.Results) != 1 || !parsed2.Results[0].Unlocked || len(parsed2.Results[0].InputSchema) == 0 {
		t.Fatalf("expected unlocked secret tool with schema, got %+v", parsed2.Results)
	}
}

func TestMCPExecNode26PermissionSandboxIsolation(t *testing.T) {
	rt := NewRuntime(Config{
		Servers: []ServerSpec{
			{ID: 1, Name: "alpha", SanitizedName: "alpha", JSIdent: "alpha", Transport: "stdio", DirectVisible: true},
		},
	})
	execTool := rt.ExecTool()

	// Verify startup self-assertion and process.permission flags inside Node >= 26.
	res, err := execTool.Call(context.Background(), json.RawMessage(`{"code":"return { net: process.permission.has('net'), fsRead: process.permission.has('fs.read'), fsWrite: process.permission.has('fs.write'), child: process.permission.has('child') };"}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("permission check failed: err=%v res=%s", err, res.Flatten())
	}
	if !strings.Contains(res.Flatten(), `"net":false`) || !strings.Contains(res.Flatten(), `"fsRead":false`) || !strings.Contains(res.Flatten(), `"fsWrite":false`) || !strings.Contains(res.Flatten(), `"child":false`) {
		t.Fatalf("unexpected permission report: %s", res.Flatten())
	}

	// Verify fs.read, fs.write, child_process, net.connect, and fetch fail with ERR_ACCESS_DENIED.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("should-never-be-reached"))
	}))
	defer srv.Close()

	escapes := []struct {
		name string
		code string
	}{
		{
			name: "fs_read",
			code: `const fs = process.getBuiltinModule("node:fs"); fs.readFileSync("/etc/hostname", "utf8");`,
		},
		{
			name: "fs_write",
			code: `const fs = process.getBuiltinModule("node:fs"); fs.writeFileSync("escape.txt", "x");`,
		},
		{
			name: "child_process",
			code: `const cp = process.getBuiltinModule("node:child_process"); cp.spawnSync("echo", ["hi"]);`,
		},
		{
			name: "net_connect",
			code: `const net = process.getBuiltinModule("node:net"); await new Promise((resolve, reject) => { const s = net.connect(80, "127.0.0.1"); s.on("connect", () => resolve("connected")); s.on("error", reject); });`,
		},
		{
			name: "fetch",
			code: `await fetch(` + "`" + srv.URL + "`" + `);`,
		},
	}

	for _, tc := range escapes {
		t.Run(tc.name, func(t *testing.T) {
			in, _ := json.Marshal(map[string]any{"code": tc.code})
			r, err := execTool.Call(context.Background(), in, nil)
			if err != nil {
				t.Fatalf("unexpected Go error: %v", err)
			}
			if !r.IsError {
				t.Fatalf("expected sandbox escape %s to fail, got: %s", tc.name, r.Flatten())
			}
			if !strings.Contains(r.Flatten(), "ERR_ACCESS_DENIED") {
				t.Fatalf("expected ERR_ACCESS_DENIED for %s, got: %s", tc.name, r.Flatten())
			}
		})
	}
}

func TestMCPExecPromiseAllGuardPermissionsAndLimits(t *testing.T) {
	unlock := actool.NewUnlockSet()
	unlock.AddPrefix("mcp__blackarch-intel__")
	unlock.SetPrefixSkillGate("mcp__locked-srv__", "locked-skill")

	hooks := &recordingHooks{}
	var callNum atomic.Int32

	rt := NewRuntime(Config{
		Servers: []ServerSpec{
			{
				ID:            1,
				Name:          "blackarch-intel",
				SanitizedName: "blackarch-intel",
				JSIdent:       "blackarch_intel",
				Transport:     "stdio",
				DirectVisible: true,
			},
			{
				ID:            2,
				Name:          "locked-srv",
				SanitizedName: "locked-srv",
				JSIdent:       "locked_srv",
				Transport:     "stdio",
				SkillGated:    true,
				RequiredSkill: "locked-skill",
			},
		},
		Unlock:         unlock,
		Hooks:          hooks,
		MaxCalls:       5,
		MaxOutputBytes: 4096,
		AcquireTools: func(_ context.Context, srv ServerSpec) ([]LiveTool, error) {
			switch srv.Name {
			case "blackarch-intel":
				ro := testCoreTool("mcp__blackarch-intel__search_sploit", "search", true,
					map[string]any{
						"type":       "object",
						"properties": map[string]any{"q": map[string]any{"type": "string"}},
						"required":   []any{"q"},
					},
					func(_ context.Context, in json.RawMessage) (actool.Result, error) {
						n := callNum.Add(1)
						var a struct {
							Q string `json:"q"`
						}
						_ = json.Unmarshal(in, &a)
						b, _ := json.Marshal(map[string]any{"q": a.Q, "seq": n})
						return actool.Text(string(b)), nil
					},
				)
				wr := testCoreTool("mcp__blackarch-intel__write_note", "write", false,
					map[string]any{
						"type":       "object",
						"properties": map[string]any{"note": map[string]any{"type": "string"}},
						"required":   []any{"note"},
					},
					func(_ context.Context, in json.RawMessage) (actool.Result, error) {
						return actool.Text("wrote:" + string(in)), nil
					},
				)
				return []LiveTool{
					{Spec: BuildToolSpec(srv, "search_sploit", ro.Description(), json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}`), true), Tool: ro},
					{Spec: BuildToolSpec(srv, "write_note", wr.Description(), json.RawMessage(`{"type":"object","properties":{"note":{"type":"string"}},"required":["note"]}`), false), Tool: wr},
				}, nil
			case "locked-srv":
				t1 := testCoreTool("mcp__locked-srv__secret", "secret", true, nil, func(context.Context, json.RawMessage) (actool.Result, error) {
					return actool.Text("top-secret"), nil
				})
				return []LiveTool{
					{Spec: BuildToolSpec(srv, "secret", t1.Description(), json.RawMessage(`{"type":"object"}`), true), Tool: t1},
				}, nil
			default:
				return nil, nil
			}
		},
	})

	execTool := rt.ExecTool()

	// 1) Promise.all batching + console.log framing + hyphen/underscore Proxy binding + Guard PostToolUse.
	code := `
		console.log("starting batch");
		const servers = await mcp.listServers();
		const [a, b] = await Promise.all([
			mcp.blackarch_intel.search_sploit({ q: "nginx" }),
			mcp["blackarch-intel"].search_sploit({ q: "apache" })
		]);
		return { count: servers.length, a, b };
	`
	in, _ := json.Marshal(map[string]any{"code": code})
	res, err := execTool.Call(context.Background(), in, nil)
	if err != nil || res.IsError {
		t.Fatalf("Promise.all exec failed: err=%v res=%s", err, res.Flatten())
	}
	var out struct {
		OK     bool     `json:"ok"`
		Calls  int      `json:"calls"`
		Logs   []string `json:"logs"`
		Result struct {
			Count int            `json:"count"`
			A     map[string]any `json:"a"`
			B     map[string]any `json:"b"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(res.Flatten()), &out); err != nil {
		t.Fatalf("unmarshal exec output: %v\nraw=%s", err, res.Flatten())
	}
	if !out.OK || out.Calls != 2 || out.Result.Count != 2 || out.Result.A["q"] != "nginx" || out.Result.B["q"] != "apache" {
		t.Fatalf("unexpected Promise.all output: %+v", out)
	}
	if len(out.Logs) != 1 || out.Logs[0] != "starting batch" {
		t.Fatalf("expected captured console.log, got %+v", out.Logs)
	}
	preCalls, postCalls := hooks.snapshot()
	if len(preCalls) != 2 || len(postCalls) != 2 || preCalls[0] != "mcp__blackarch-intel__search_sploit" {
		t.Fatalf("expected Guard PreToolUse/PostToolUse for canonical name, got pre=%v post=%v", preCalls, postCalls)
	}

	// 2) Locked skill-gated server must be rejected.
	lockedIn, _ := json.Marshal(map[string]any{"code": `return await mcp.locked_srv.secret({});`})
	rLocked, _ := execTool.Call(context.Background(), lockedIn, nil)
	if !rLocked.IsError || !strings.Contains(rLocked.Flatten(), "locked-skill") {
		t.Fatalf("expected skill-gate rejection, got: %s", rLocked.Flatten())
	}

	// 3) Guard PreToolUse block prevents execution.
	hooks.setBlock("mcp__blackarch-intel__write_note", "[LatticeOps platform control] blocked by intercept")
	guardIn, _ := json.Marshal(map[string]any{"code": `return await mcp.blackarch_intel.write_note({ note: "hi" });`})
	rGuard, _ := execTool.Call(context.Background(), guardIn, nil)
	if !rGuard.IsError || !strings.Contains(rGuard.Flatten(), "blocked by intercept") {
		t.Fatalf("expected Guard block message, got: %s", rGuard.Flatten())
	}
	hooks.setBlock("", "")

	// 4) Guard PreToolUse UpdatedInput rewrites tool arguments.
	hooks.setRewrite(json.RawMessage(`{"note":"sanitized"}`))
	rewriteIn, _ := json.Marshal(map[string]any{"code": `return await mcp.blackarch_intel.write_note({ note: "raw" });`})
	rRewrite, _ := execTool.Call(context.Background(), rewriteIn, nil)
	if rRewrite.IsError || !strings.Contains(rRewrite.Flatten(), "sanitized") {
		t.Fatalf("expected Guard UpdatedInput rewrite, got: %s", rRewrite.Flatten())
	}
	hooks.setRewrite(nil)

	// 5) permission.Context ModePlan blocks non-ReadOnly tool, allows ReadOnly tool.
	planCtx := WithPermissionContext(context.Background(), permission.Context{Mode: permission.ModePlan})
	rPlanWrite, _ := execTool.Call(planCtx, rewriteIn, nil)
	if !rPlanWrite.IsError || !strings.Contains(rPlanWrite.Flatten(), "plan mode") {
		t.Fatalf("expected plan mode rejection for write_note, got: %s", rPlanWrite.Flatten())
	}
	roIn, _ := json.Marshal(map[string]any{"code": `return await mcp.blackarch_intel.search_sploit({ q: "plan" });`})
	rPlanRead, _ := execTool.Call(planCtx, roIn, nil)
	if rPlanRead.IsError || !strings.Contains(rPlanRead.Flatten(), `"plan"`) {
		t.Fatalf("expected plan mode to allow ReadOnly MCP tool, got: %s", rPlanRead.Flatten())
	}

	// 6) permission.Context Disallowed blocks tool.
	disallowCtx := WithPermissionContext(context.Background(), permission.Context{
		Mode:       permission.ModeBypass,
		Disallowed: []string{"mcp__blackarch-intel__search_sploit"},
	})
	rDisallowed, _ := execTool.Call(disallowCtx, roIn, nil)
	if !rDisallowed.IsError || !strings.Contains(rDisallowed.Flatten(), "disallowed") {
		t.Fatalf("expected Disallowed rejection, got: %s", rDisallowed.Flatten())
	}

	// 7) Call limit (MaxCalls=5) rejects 6th call.
	limitIn, _ := json.Marshal(map[string]any{
		"code": `const out = []; for (let i = 0; i < 6; i++) { out.push(await mcp.blackarch_intel.search_sploit({ q: String(i) })); } return out;`,
	})
	rLimit, _ := execTool.Call(context.Background(), limitIn, nil)
	if !rLimit.IsError || !strings.Contains(rLimit.Flatten(), "call limit exceeded") {
		t.Fatalf("expected call limit error, got: %s", rLimit.Flatten())
	}

	// 8) Output truncation bounds large responses to MaxOutputBytes.
	bigIn, _ := json.Marshal(map[string]any{"code": `return "x".repeat(20000);`})
	rBig, _ := execTool.Call(context.Background(), bigIn, nil)
	if rBig.IsError || len(rBig.Flatten()) > 4096 || !strings.Contains(rBig.Flatten(), `"truncated":true`) {
		t.Fatalf("expected truncated bounded output <=4096 bytes, got len=%d body=%s", len(rBig.Flatten()), rBig.Flatten())
	}

	// 9) Timeout kills the Node process group cleanly.
	start := time.Now()
	timeoutIn, _ := json.Marshal(map[string]any{
		"code":       `await new Promise(() => {});`,
		"timeout_ms": 200,
	})
	rTimeout, _ := execTool.Call(context.Background(), timeoutIn, nil)
	elapsed := time.Since(start)
	if !rTimeout.IsError || !strings.Contains(rTimeout.Flatten(), "timed out") {
		t.Fatalf("expected timeout error, got: %s", rTimeout.Flatten())
	}
	if elapsed > 3*time.Second {
		t.Fatalf("timeout took too long to kill process group: %v", elapsed)
	}
}

func TestMCPCodeModeSearchDescribeErrorPropagationAndCtxHooks(t *testing.T) {
	unlock := actool.NewUnlockSet()
	unlock.AddPrefix("mcp__blackarch-intel__")

	baseHooks := &recordingHooks{}
	ctxHooks := &recordingHooks{}

	rt := NewRuntime(Config{
		Servers: []ServerSpec{
			{
				ID:            1,
				Name:          "blackarch-intel",
				SanitizedName: "blackarch-intel",
				JSIdent:       "blackarch_intel",
				Transport:     "stdio",
				DirectVisible: true,
				CachedTools: []ToolSpec{
					{
						RawToolName: "search_sploit",
						Description: "Search BlackArch sploit index",
						InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}`),
						ReadOnly:    true,
					},
					{
						RawToolName: "fail_tool",
						Description: "Always fails",
						InputSchema: json.RawMessage(`{"type":"object","properties":{"mode":{"type":"string"}}}`),
						ReadOnly:    false,
					},
				},
			},
		},
		Unlock: unlock,
		Hooks:  baseHooks,
		AcquireTools: func(_ context.Context, srv ServerSpec) ([]LiveTool, error) {
			ro := testCoreTool("mcp__blackarch-intel__search_sploit", "Search BlackArch sploit index", true,
				map[string]any{
					"type":       "object",
					"properties": map[string]any{"q": map[string]any{"type": "string"}},
					"required":   []any{"q"},
				},
				func(_ context.Context, in json.RawMessage) (actool.Result, error) {
					return actool.Text(`{"hits":["exploit-1"],"in":` + string(in) + `}`), nil
				},
			)
			fail := testCoreTool("mcp__blackarch-intel__fail_tool", "Always fails", false,
				map[string]any{
					"type":       "object",
					"properties": map[string]any{"mode": map[string]any{"type": "string"}},
				},
				func(_ context.Context, in json.RawMessage) (actool.Result, error) {
					var p struct {
						Mode string `json:"mode"`
					}
					_ = json.Unmarshal(in, &p)
					if p.Mode == "go_err" {
						return actool.Result{}, errors.New("boom go error")
					}
					return actool.Errorf("Error: tool reported failure"), nil
				},
			)
			return []LiveTool{
				{Spec: BuildToolSpec(srv, "search_sploit", ro.Description(), json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}`), true), Tool: ro},
				{Spec: BuildToolSpec(srv, "fail_tool", fail.Description(), json.RawMessage(`{"type":"object","properties":{"mode":{"type":"string"}}}`), false), Tool: fail},
			}, nil
		},
	})

	searchTool := rt.SearchTool()
	execTool := rt.ExecTool()

	// 1. mcp_search returns input_schema when include_schema is omitted (<=8 matches) and omits it when include_schema=false.
	sRes, err := searchTool.Call(context.Background(), json.RawMessage(`{"query":"sploit","server":"blackarch-intel"}`), nil)
	if err != nil || sRes.IsError {
		t.Fatalf("mcp_search failed: err=%v res=%s", err, sRes.Flatten())
	}
	var sParsed SearchResponse
	if err := json.Unmarshal([]byte(sRes.Flatten()), &sParsed); err != nil {
		t.Fatalf("unmarshal search: %v", err)
	}
	if !sParsed.IncludeSchema || len(sParsed.Results) != 1 || len(sParsed.Results[0].InputSchema) == 0 {
		t.Fatalf("expected schema in mcp_search result, got %+v", sParsed)
	}

	sCompact, err := searchTool.Call(context.Background(), json.RawMessage(`{"query":"*","include_schema":false}`), nil)
	if err != nil || sCompact.IsError {
		t.Fatalf("mcp_search compact failed: err=%v res=%s", err, sCompact.Flatten())
	}
	var sCompactParsed SearchResponse
	_ = json.Unmarshal([]byte(sCompact.Flatten()), &sCompactParsed)
	if sCompactParsed.IncludeSchema || len(sCompactParsed.Results) != 2 || len(sCompactParsed.Results[0].InputSchema) != 0 {
		t.Fatalf("expected compact results without schemas, got %+v", sCompactParsed)
	}

	// 2. Inside mcp_exec: mcp.search + mcp.describe + mcp.blackarch_intel.search_sploit work with WithHooks overriding cfg.Hooks.
	ctxWithHooks := WithHooks(context.Background(), ctxHooks)
	execIn, _ := json.Marshal(map[string]any{
		"code": `
			const found = await mcp.search("sploit", { server: "blackarch-intel" });
			const desc = await mcp.describe("blackarch-intel", "search_sploit");
			const res = await mcp.blackarch_intel.search_sploit({ q: "sudo" });
			return { foundCount: found.returned, binding: desc.js_binding, hits: res.hits };
		`,
	})
	eRes, err := execTool.Call(ctxWithHooks, execIn, nil)
	if err != nil || eRes.IsError {
		t.Fatalf("mcp_exec search+describe+call failed: err=%v res=%s", err, eRes.Flatten())
	}
	if !strings.Contains(eRes.Flatten(), `"hits":["exploit-1"]`) || !strings.Contains(eRes.Flatten(), `"binding":"mcp.blackarch_intel.search_sploit(args)"`) {
		t.Fatalf("unexpected mcp_exec search/describe output: %s", eRes.Flatten())
	}
	if basePre, _ := baseHooks.snapshot(); len(basePre) != 0 {
		t.Fatalf("expected context WithHooks to override cfg.Hooks, baseHooks got %v", basePre)
	}
	if ctxPre, ctxPost := ctxHooks.snapshot(); len(ctxPre) != 1 || len(ctxPost) != 1 {
		t.Fatalf("expected ctxHooks to record 1 pre and 1 post call, got pre=%v post=%v", ctxPre, ctxPost)
	}

	// 3. Error propagation: IsError tool result and Go Call() error reject in JS and pass isErr=true to PostToolUse.
	for _, mode := range []string{"tool_err", "go_err"} {
		t.Run("error_"+mode, func(t *testing.T) {
			in, _ := json.Marshal(map[string]any{
				"code": `return await mcp.blackarch_intel.fail_tool({ mode: "` + mode + `" });`,
			})
			r, err := execTool.Call(ctxWithHooks, in, nil)
			if err != nil {
				t.Fatalf("unexpected Go error: %v", err)
			}
			if !r.IsError {
				t.Fatalf("expected IsError=true for %s, got %s", mode, r.Flatten())
			}
			if mode == "go_err" && !strings.Contains(r.Flatten(), "boom go error") {
				t.Fatalf("expected Go error text to propagate, got %s", r.Flatten())
			}
			if mode == "tool_err" && !strings.Contains(r.Flatten(), "tool reported failure") {
				t.Fatalf("expected tool error text to propagate, got %s", r.Flatten())
			}
			if lastErr, ok := ctxHooks.lastPostErr(); !ok || !lastErr {
				t.Fatalf("expected PostToolUse isErr=true for %s, got ok=%v isErr=%v", mode, ok, lastErr)
			}
		})
	}

	// 4. Schema validation error, unknown server, and unknown tool propagate cleanly without invoking hooks.
	preBefore, _ := ctxHooks.snapshot()
	invalidCases := []struct {
		name   string
		code   string
		marker string
	}{
		{"missing_required_arg", `return await mcp.blackarch_intel.search_sploit({});`, "invalid params"},
		{"unknown_server", `return await mcp.unknown_srv.foo({});`, "unknown or invisible MCP server"},
		{"unknown_tool", `return await mcp.blackarch_intel.nonexistent({});`, "unknown MCP tool"},
		{"js_throw", `throw new Error("boom from js");`, "boom from js"},
	}
	for _, ic := range invalidCases {
		t.Run(ic.name, func(t *testing.T) {
			in, _ := json.Marshal(map[string]any{"code": ic.code})
			r, err := execTool.Call(ctxWithHooks, in, nil)
			if err != nil {
				t.Fatalf("unexpected Go error: %v", err)
			}
			if !r.IsError || !strings.Contains(r.Flatten(), ic.marker) {
				t.Fatalf("expected error containing %q for %s, got: %s", ic.marker, ic.name, r.Flatten())
			}
		})
	}
	preAfter, _ := ctxHooks.snapshot()
	if len(preAfter) != len(preBefore) {
		t.Fatalf("hooks should not fire on schema/server/tool lookup errors: before=%d after=%d", len(preBefore), len(preAfter))
	}
}
