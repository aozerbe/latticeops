package mcphttp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNewHTTPTransportPreservesDefaultsAndTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`)
		default:
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{"tools":[]}}`)
		}
	}))
	defer srv.Close()

	c, err := New(context.Background(), "tls_srv", srv.URL, nil, true)
	if err != nil {
		t.Fatalf("New with insecure TLS failed: %v", err)
	}
	defer func() { _ = c.Close() }()

	tr, ok := c.http.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", c.http.Transport)
	}
	if tr.DialContext == nil {
		t.Fatal("expected cloned default transport to preserve DialContext")
	}
	if tr.Proxy == nil {
		t.Fatal("expected cloned default transport to preserve Proxy")
	}
	if tr.TLSClientConfig == nil || !tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatalf("expected InsecureSkipVerify=true, got %+v", tr.TLSClientConfig)
	}
}

func TestStreamableHTTPPaginationAndSessionRecovery(t *testing.T) {
	var initCount atomic.Int32
	var expiredOnce atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.Unmarshal(body, &req)

		switch req.Method {
		case "initialize":
			n := initCount.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", map[int32]string{1: "sess-1", 2: "sess-2"}[n])
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			w.Header().Set("Content-Type", "application/json")
			cursor, _ := req.Params["cursor"].(string)
			switch cursor {
			case "":
				_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"t1","description":"first"}],"nextCursor":"p2"}}`)
			case "p2":
				_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":3,"result":{"tools":[{"name":"t2","description":"second"}]}}`)
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		case "tools/call":
			sid := r.Header.Get("Mcp-Session-Id")
			if sid == "sess-1" && !expiredOnce.Swap(true) {
				http.Error(w, "session expired", http.StatusNotFound)
				return
			}
			if sid != "sess-2" {
				http.Error(w, "unexpected session "+sid, http.StatusBadRequest)
				return
			}
			args, _ := req.Params["arguments"].(map[string]any)
			if args == nil {
				http.Error(w, "expected non-nil arguments object", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":4,"result":{"content":[{"type":"text","text":"line1"},{"type":"image","mimeType":"image/png","data":"AAAA"},{"type":"resource","resource":{"uri":"file:///tmp/out.txt","text":"line3"}}]}}`)
		default:
			http.Error(w, "unknown method", http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	c, err := New(ctx, "my.srv", srv.URL, nil, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = c.Close() }()

	tools, err := c.Tools(ctx)
	if err != nil {
		t.Fatalf("Tools: %v", err)
	}
	if len(tools) != 2 || tools[0].Name() != "mcp__my.srv__t1" || tools[1].Name() != "mcp__my.srv__t2" {
		t.Fatalf("unexpected paginated tools: %+v", tools)
	}

	out, err := c.Call(ctx, "t1", nil)
	if err != nil {
		t.Fatalf("Call with nil args and expired session recovery failed: %v", err)
	}
	if initCount.Load() != 2 {
		t.Fatalf("expected 2 initializations (initial + recovery), got %d", initCount.Load())
	}
	if !strings.Contains(out, "line1") || !strings.Contains(out, "[image image/png") || !strings.Contains(out, "[resource file:///tmp/out.txt]") || !strings.Contains(out, "line3") {
		t.Fatalf("unexpected formatted multi-block output: %q", out)
	}
}

func TestSSENonEndpointEventsIgnoredAndEndpointResolved(t *testing.T) {
	msgCh := make(chan string, 1)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/sse":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			_, _ = io.WriteString(w, "event: ping\ndata: keepalive\n\n")
			flusher.Flush()
			_, _ = io.WriteString(w, "event: endpoint\ndata: /message?session=abc\n\n")
			flusher.Flush()
			for msg := range msgCh {
				_, _ = io.WriteString(w, "event: message\ndata: "+msg+"\n\n")
				flusher.Flush()
			}
		case r.Method == http.MethodPost && r.URL.Path == "/message":
			var req struct {
				ID     any    `json:"id"`
				Method string `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.WriteHeader(http.StatusAccepted)
			if req.Method == "initialize" {
				msgCh <- `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05","capabilities":{}}}`
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer func() {
		close(msgCh)
		srv.Close()
	}()

	c, err := NewSSE(context.Background(), "sse_srv", srv.URL+"/sse", nil, false)
	if err != nil {
		t.Fatalf("NewSSE failed when ping preceded endpoint: %v", err)
	}
	_ = c.Close()
}
