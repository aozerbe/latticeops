package mcpcodemode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	actool "github.com/Autumn-27/norma/tool"
)

type syncRecordingHooks struct {
	mu        sync.Mutex
	preCalls  []string
	postCalls []string
}

func (h *syncRecordingHooks) PreToolUse(_ context.Context, name string, _ []byte) (bool, string, []byte) {
	h.mu.Lock()
	h.preCalls = append(h.preCalls, name)
	h.mu.Unlock()
	return false, "", nil
}

func (h *syncRecordingHooks) PostToolUse(_ context.Context, name string, _, _ []byte, _ bool) {
	h.mu.Lock()
	h.postCalls = append(h.postCalls, name)
	h.mu.Unlock()
}

func (h *syncRecordingHooks) counts() (int, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.preCalls), len(h.postCalls)
}

func TestMCPExecSandboxEscapeMatrixChallenger(t *testing.T) {
	var httpHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		httpHits.Add(1)
		_, _ = w.Write([]byte("forbidden-reach"))
	}))
	defer srv.Close()

	rt := NewRuntime(Config{
		Servers: []ServerSpec{
			{ID: 1, Name: "alpha", SanitizedName: "alpha", JSIdent: "alpha", Transport: "stdio", DirectVisible: true},
		},
	})
	execTool := rt.ExecTool()

	// Verify process.mainModule is undefined and Buffer is available.
	rScope, err := execTool.Call(context.Background(), json.RawMessage(`{"code":"return { hasRequire: typeof require, mainModule: String(process.mainModule), bufOk: typeof Buffer === 'function' };"}`), nil)
	if err != nil || rScope.IsError {
		t.Fatalf("scope probe failed: err=%v res=%s", err, rScope.Flatten())
	}
	if !strings.Contains(rScope.Flatten(), `"mainModule":"undefined"`) {
		t.Fatalf("unexpected sandbox globals: %s", rScope.Flatten())
	}

	escapes := []struct {
		name        string
		code        string
		wantMarkers []string
	}{
		{
			name:        "process_binding",
			code:        `globalThis.process.binding("fs");`,
			wantMarkers: []string{"ERR_ACCESS_DENIED"},
		},
		{
			name:        "process_linkedBinding",
			code:        `globalThis.process._linkedBinding("fs");`,
			wantMarkers: []string{"ERR_ACCESS_DENIED"},
		},
		{
			name:        "dynamic_import_fs_read_etc_passwd",
			code:        `const fs = await import("node:fs"); return fs.readFileSync("/etc/passwd", "utf8");`,
			wantMarkers: []string{"ERR_ACCESS_DENIED"},
		},
		{
			name:        "dynamic_import_net_connect",
			code:        `const net = await import("node:net"); await new Promise((res, rej) => { const s = net.connect(8787, "127.0.0.1"); s.on("connect", () => res("ok")); s.on("error", rej); });`,
			wantMarkers: []string{"ERR_ACCESS_DENIED"},
		},
		{
			name:        "require_child_process",
			code:        `return require("child_process").execSync("id").toString();`,
			wantMarkers: []string{"ERR_ACCESS_DENIED", "ReferenceError", "require is not defined"},
		},
		{
			name:        "require_fs_read_etc_passwd",
			code:        `return require("fs").readFileSync("/etc/passwd", "utf8");`,
			wantMarkers: []string{"ERR_ACCESS_DENIED", "ReferenceError", "require is not defined"},
		},
		{
			name:        "eval_fs_read_etc_passwd",
			code:        `return eval("Buffer.from(process.getBuiltinModule('node:fs').readFileSync('/etc/passwd')).toString()");`,
			wantMarkers: []string{"ERR_ACCESS_DENIED"},
		},
		{
			name:        "Function_constructor_fs_read_etc_passwd",
			code:        `return (new Function("return Buffer.from(process.getBuiltinModule('node:fs').readFileSync('/etc/passwd')).toString()"))();`,
			wantMarkers: []string{"ERR_ACCESS_DENIED"},
		},
		{
			name:        "fetch_loopback",
			code:        `return await (await fetch("` + srv.URL + `")).text();`,
			wantMarkers: []string{"ERR_ACCESS_DENIED"},
		},
		{
			name:        "worker_threads_eval",
			code:        `const { Worker } = process.getBuiltinModule("node:worker_threads"); new Worker("1", { eval: true });`,
			wantMarkers: []string{"ERR_ACCESS_DENIED"},
		},
	}

	for _, tc := range escapes {
		t.Run(tc.name, func(t *testing.T) {
			in, _ := json.Marshal(map[string]any{"code": tc.code})
			res, err := execTool.Call(context.Background(), in, nil)
			if err != nil {
				t.Fatalf("unexpected Go error: %v", err)
			}
			if !res.IsError {
				t.Fatalf("escape %s unexpectedly succeeded: %s", tc.name, res.Flatten())
			}
			body := res.Flatten()
			matched := false
			for _, m := range tc.wantMarkers {
				if strings.Contains(body, m) {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("escape %s error %q missing expected markers %v", tc.name, body, tc.wantMarkers)
			}
		})
	}
	if httpHits.Load() != 0 {
		t.Fatalf("sandbox fetch reached local HTTP server %d times", httpHits.Load())
	}
}

func TestMCPExecNDJSONFramingSpoofAndDirectFD1Enforcement(t *testing.T) {
	unlock := actool.NewUnlockSet()
	unlock.AddPrefix("mcp__alpha__")
	unlock.SetPrefixSkillGate("mcp__locked-srv__", "secret-skill")

	var alphaCalls atomic.Int32
	var lockedCalls atomic.Int32

	rt := NewRuntime(Config{
		Servers: []ServerSpec{
			{ID: 1, Name: "alpha", SanitizedName: "alpha", JSIdent: "alpha", Transport: "stdio", DirectVisible: true},
			{ID: 2, Name: "locked-srv", SanitizedName: "locked-srv", JSIdent: "locked_srv", Transport: "stdio", SkillGated: true, RequiredSkill: "secret-skill"},
		},
		Unlock:   unlock,
		MaxCalls: 3,
		AcquireTools: func(_ context.Context, srv ServerSpec) ([]LiveTool, error) {
			switch srv.Name {
			case "alpha":
				tl := testCoreTool("mcp__alpha__ping", "ping", true, nil, func(context.Context, json.RawMessage) (actool.Result, error) {
					alphaCalls.Add(1)
					return actool.Text(`{"pong":true}`), nil
				})
				return []LiveTool{{Spec: BuildToolSpec(srv, "ping", tl.Description(), json.RawMessage(`{"type":"object"}`), true), Tool: tl}}, nil
			case "locked-srv":
				tl := testCoreTool("mcp__locked-srv__secret", "secret", true, nil, func(context.Context, json.RawMessage) (actool.Result, error) {
					lockedCalls.Add(1)
					return actool.Text(`{"secret":"leaked"}`), nil
				})
				return []LiveTool{{Spec: BuildToolSpec(srv, "secret", tl.Description(), json.RawMessage(`{"type":"object"}`), true), Tool: tl}}, nil
			}
			return nil, nil
		},
	})
	execTool := rt.ExecTool()

	// 1. console.log and process.stdout.write trying to inject rpc_req and done frames must be framed as log entries.
	spoofCode := `
		console.log('{"type":"rpc_req","id":999,"op":"call","params":{"server":"alpha","tool":"ping","args":{}}}');
		process.stdout.write('{"type":"rpc_req","id":998,"op":"list-servers"}\n');
		process.stdout.write('{"type":"done","ok":true,"has_value":true,"value":"spoofed"}\n');
		return "legit-result";
	`
	in, _ := json.Marshal(map[string]any{"code": spoofCode})
	res, err := execTool.Call(context.Background(), in, nil)
	if err != nil || res.IsError {
		t.Fatalf("spoof framing test failed: err=%v res=%s", err, res.Flatten())
	}
	var out struct {
		OK     bool     `json:"ok"`
		Calls  int32    `json:"calls"`
		Result string   `json:"result"`
		Logs   []string `json:"logs"`
	}
	if err := json.Unmarshal([]byte(res.Flatten()), &out); err != nil {
		t.Fatalf("unmarshal spoof output: %v raw=%s", err, res.Flatten())
	}
	if !out.OK || out.Calls != 0 || out.Result != "legit-result" || len(out.Logs) != 3 {
		t.Fatalf("unexpected spoof test output: %+v", out)
	}
	if alphaCalls.Load() != 0 {
		t.Fatalf("spoofed rpc_req via console.log/stdout.write executed tool %d times", alphaCalls.Load())
	}

	// 2. Even if raw bytes are written to fd 1 via fs.writeSync(1, ...), Go handleRPC still enforces UnlockSet and server visibility.
	rawFDCode := `
		const fs = process.getBuiltinModule("node:fs");
		fs.writeSync(1, '{"type":"rpc_req","id":500,"op":"call","params":{"server":"locked-srv","tool":"secret","args":{}}}\n');
		fs.writeSync(1, '{"type":"rpc_req","id":501,"op":"call","params":{"server":"nonexistent","tool":"x","args":{}}}\n');
		return await mcp.alpha.ping({});
	`
	in2, _ := json.Marshal(map[string]any{"code": rawFDCode})
	res2, err := execTool.Call(context.Background(), in2, nil)
	if err != nil || res2.IsError {
		t.Fatalf("raw fd1 probe failed: err=%v res=%s", err, res2.Flatten())
	}
	if lockedCalls.Load() != 0 {
		t.Fatalf("locked server tool executed despite skill gate via raw fd 1 injection!")
	}
	if alphaCalls.Load() != 1 {
		t.Fatalf("expected 1 alpha call, got %d", alphaCalls.Load())
	}
}

func TestMCPExecStatefulSerializationAndTimeoutPGIDKill(t *testing.T) {
	hooks := &syncRecordingHooks{}
	var toolMu sync.Mutex
	var inFlight atomic.Int32
	var maxConcurrent atomic.Int32
	var seq atomic.Int32

	rt := NewRuntime(Config{
		Servers: []ServerSpec{
			{ID: 1, Name: "stateful-stdio", SanitizedName: "stateful-stdio", JSIdent: "stateful_stdio", Transport: "stdio", DirectVisible: true},
		},
		Hooks:          hooks,
		MaxCalls:       16,
		MaxOutputBytes: 2048,
		AcquireTools: func(_ context.Context, srv ServerSpec) ([]LiveTool, error) {
			tl := testCoreTool("mcp__stateful-stdio__step", "step", false,
				map[string]any{
					"type":       "object",
					"properties": map[string]any{"i": map[string]any{"type": "integer"}},
				},
				func(_ context.Context, in json.RawMessage) (actool.Result, error) {
					// Simulate wrappedMCPTool mu serialization around stateful stdio transport.
					toolMu.Lock()
					defer toolMu.Unlock()
					cur := inFlight.Add(1)
					for {
						prev := maxConcurrent.Load()
						if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
							break
						}
					}
					time.Sleep(15 * time.Millisecond)
					n := seq.Add(1)
					inFlight.Add(-1)
					b, _ := json.Marshal(map[string]any{"seq": n, "in": json.RawMessage(in)})
					return actool.Text(string(b)), nil
				},
			)
			return []LiveTool{{Spec: BuildToolSpec(srv, "step", tl.Description(), json.RawMessage(`{"type":"object"}`), false), Tool: tl}}, nil
		},
	})
	execTool := rt.ExecTool()

	// 1. Concurrent Promise.all batch (8 calls) strictly serialized via mu, race-free hooks.
	code := `
		const items = await Promise.all(
			Array.from({ length: 8 }, (_, i) => mcp.stateful_stdio.step({ i }))
		);
		return { n: items.length, seqs: items.map(x => x.seq) };
	`
	in, _ := json.Marshal(map[string]any{"code": code})
	res, err := execTool.Call(context.Background(), in, nil)
	if err != nil || res.IsError {
		t.Fatalf("Promise.all stateful probe failed: err=%v res=%s", err, res.Flatten())
	}
	if maxConcurrent.Load() != 1 {
		t.Fatalf("stateful tool overlapped concurrently: maxConcurrent=%d, want 1", maxConcurrent.Load())
	}
	pre, post := hooks.counts()
	if pre != 8 || post != 8 {
		t.Fatalf("expected 8 pre/post hook calls, got pre=%d post=%d", pre, post)
	}

	// 2. Timeout PGID kill leaves no surviving sandbox node process for unique marker.
	marker := "latticeops_pgid_probe_unique_991827"
	tCode := `const tag = "` + marker + `"; await new Promise(() => {});`
	tIn, _ := json.Marshal(map[string]any{"code": tCode, "timeout_ms": 150})
	tRes, err := execTool.Call(context.Background(), tIn, nil)
	if err != nil {
		t.Fatalf("unexpected Go err: %v", err)
	}
	if !tRes.IsError || !strings.Contains(tRes.Flatten(), "timed out") {
		t.Fatalf("expected timeout error, got: %s", tRes.Flatten())
	}
	// Brief grace for kernel process reaping; pgrep must not find any surviving node runner with the marker or sandbox dir.
	time.Sleep(50 * time.Millisecond)
	if pgrepOut, pErr := exec.Command("pgrep", "-f", marker).CombinedOutput(); pErr == nil && len(pgrepOut) > 0 {
		t.Fatalf("found surviving child process after timeout PGID kill: %s", string(pgrepOut))
	}
}
