package mcp

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMergeEnvDeduplicatesOverrides(t *testing.T) {
	base := []string{"PATH=/usr/bin", "FOO=old", "BAR=keep"}
	merged := mergeEnv(base, map[string]string{
		"FOO": "new",
		"BAZ": "added",
	})
	vals := make(map[string]string)
	for _, entry := range merged {
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			vals[k] = v
		}
	}
	if vals["FOO"] != "new" || vals["BAR"] != "keep" || vals["BAZ"] != "added" {
		t.Fatalf("unexpected merged env: %v", merged)
	}
	fooCount := 0
	for _, entry := range merged {
		if strings.HasPrefix(entry, "FOO=") {
			fooCount++
		}
	}
	if fooCount != 1 {
		t.Fatalf("expected exactly one FOO entry, got %d in %v", fooCount, merged)
	}
}

func TestStdioCallCleansPendingOnCancel(t *testing.T) {
	cReader, _ := io.Pipe()
	sReader, cWriter := io.Pipe()
	go func() {
		// Read initialize request only, reply, then stall forever on subsequent calls.
		dec := json.NewDecoder(sReader)
		var req map[string]any
		_ = dec.Decode(&req)
		_, _ = io.Copy(io.Discard, sReader)
	}()

	// Pre-populate conn directly by answering init via another pipe pair.
	initCR, initSW := io.Pipe()
	initSR, initCW := io.Pipe()
	go func() {
		dec := json.NewDecoder(initSR)
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		_ = dec.Decode(&req)
		_, _ = io.WriteString(initSW, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05","capabilities":{}}}`+"\n")
		_, _ = io.Copy(io.Discard, initSR)
	}()

	client, err := newClientWithConn(context.Background(), "stall", initCR, initCW, nil)
	if err != nil {
		t.Fatalf("init failed: %v", err)
	}
	defer func() { _ = client.Close() }()

	callCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = client.conn.call(callCtx, "tools/list", nil)
	if err == nil {
		t.Fatal("expected timeout error")
	}

	client.conn.mu.Lock()
	pendingLen := len(client.conn.pending)
	client.conn.mu.Unlock()
	if pendingLen != 0 {
		t.Fatalf("expected pending map cleanup after cancelled call, got %d", pendingLen)
	}
	_ = cReader.Close()
	_ = cWriter.Close()
}

func TestStdioPaginationAndMultiBlockAndEmptyArgs(t *testing.T) {
	cReader, sWriter := io.Pipe()
	sReader, cWriter := io.Pipe()

	var sawEmptyObjArgs bool
	go func() {
		dec := json.NewDecoder(sReader)
		enc := json.NewEncoder(sWriter)
		for {
			var req struct {
				ID     any            `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if err := dec.Decode(&req); err != nil {
				return
			}
			switch req.Method {
			case "initialize":
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": "2024-11-05"}})
			case "tools/list":
				cursor, _ := req.Params["cursor"].(string)
				if cursor == "" {
					_ = enc.Encode(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"result": map[string]any{
							"tools":      []map[string]any{{"name": "t1", "description": "first"}},
							"nextCursor": "next-1",
						},
					})
				} else {
					_ = enc.Encode(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"result": map[string]any{
							"tools": []map[string]any{{"name": "t2", "description": "second"}},
						},
					})
				}
			case "tools/call":
				args, ok := req.Params["arguments"].(map[string]any)
				sawEmptyObjArgs = ok && args != nil && len(args) == 0
				_ = enc.Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"content": []map[string]any{
							{"type": "text", "text": "alpha"},
							{"type": "image", "mimeType": "image/png", "data": "QUJD"},
							{"type": "resource", "resource": map[string]any{"uri": "file:///r", "text": "omega"}},
						},
					},
				})
			}
		}
	}()

	ctx := context.Background()
	client, err := newClientWithConn(ctx, "pag", cReader, cWriter, nil)
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	defer func() { _ = client.Close() }()

	tools, err := client.Tools(ctx)
	if err != nil {
		t.Fatalf("Tools: %v", err)
	}
	if len(tools) != 2 || tools[0].Name() != "mcp__pag__t1" || tools[1].Name() != "mcp__pag__t2" {
		t.Fatalf("unexpected tools: %+v", tools)
	}

	res, err := tools[0].Call(ctx, nil, nil)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if !sawEmptyObjArgs {
		t.Fatal("expected empty input to be sent as {} arguments object")
	}
	flat := res.Flatten()
	if !strings.Contains(flat, "alpha") || !strings.Contains(flat, "[image image/png") || !strings.Contains(flat, "[resource file:///r]") || !strings.Contains(flat, "omega") {
		t.Fatalf("unexpected multi-block flatten: %q", flat)
	}
}

func TestNewStdioClientCapturesStderrOnFailure(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fail-mcp.sh")
	body := "#!/bin/sh\necho 'fatal boom from stderr' >&2\nexit 1\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := NewStdioClient(context.Background(), "failing", script, nil)
	if err == nil {
		t.Fatal("expected NewStdioClient to fail when subprocess exits before initialize")
	}
	if !strings.Contains(err.Error(), "fatal boom from stderr") {
		t.Fatalf("expected stderr tail in error, got: %v", err)
	}
}
