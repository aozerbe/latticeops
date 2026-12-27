package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"strings"
	"time"

	"github.com/Autumn-27/norma/mcp"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/locale"
	"github.com/aozerbe/latticeops/mcphttp"
)

// validateMCPServer verifies required fields for an MCP server configuration.
func validateMCPServer(m *db.MCPServer) error {
	if m == nil {
		return fmt.Errorf("mcp server config is required")
	}
	if strings.TrimSpace(m.Name) == "" {
		return fmt.Errorf("name is required")
	}
	switch strings.TrimSpace(m.Transport) {
	case "stdio":
		if strings.TrimSpace(m.Command) == "" {
			return fmt.Errorf("stdio transport requires a command")
		}
	case "http", "sse":
		rawURL := strings.TrimSpace(m.URL)
		if rawURL == "" {
			return fmt.Errorf("%s transport requires a URL", m.Transport)
		}
		u, err := url.Parse(rawURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
			return fmt.Errorf("url must be a valid http:// or https:// URL")
		}
	default:
		return fmt.Errorf("transport must be stdio, http, or sse")
	}
	return nil
}

// mcpClient is the shared surface of a connected MCP server (stdio, Streamable HTTP,
// or legacy SSE),
// so tools/list and cleanup are handled uniformly regardless of transport.
type mcpClient interface {
	Tools(context.Context) ([]actool.CoreTool, error)
	Close() error
}

// connectMCP dials one MCP server per its transport. Callers must Close the client.
func connectMCP(ctx context.Context, m *db.MCPServer) (mcpClient, error) {
	switch m.Transport {
	case "stdio":
		if m.Command == "" {
			return nil, locale.Errorf("stdio transport requires a command")
		}
		return mcp.NewStdioClient(ctx, m.Name, m.Command, jsonStrMap(m.Env), jsonStrSlice(m.Args)...)
	case "http":
		if m.URL == "" {
			return nil, locale.Errorf("HTTP transport requires a URL")
		}
		// env map doubles as HTTP headers (e.g. Authorization).
		return mcphttp.New(ctx, m.Name, m.URL, jsonStrMap(m.Env), m.Insecure)
	case "sse":
		if m.URL == "" {
			return nil, locale.Errorf("SSE transport requires a URL")
		}
		return mcphttp.NewSSE(ctx, m.Name, m.URL, jsonStrMap(m.Env), m.Insecure)
	default:
		return nil, locale.Errorf("Unknown transport %q", m.Transport)
	}
}

// discoverAndCacheMCP connects to one MCP, lists its tools, and persists the tool
// names to mcp_tools_cache so the UI shows them without a live connection.
func (s *Server) discoverAndCacheMCP(ctx context.Context, m *db.MCPServer) error {
	start := time.Now()
	cl, err := connectMCP(ctx, m)
	if err != nil {
		s.mcpPool().RecordDiag(m.ID, err, time.Since(start))
		return err
	}
	defer cl.Close()
	ts, err := cl.Tools(ctx)
	if err != nil {
		s.mcpPool().RecordDiag(m.ID, err, time.Since(start))
		return err
	}
	tools := make([]db.MCPTool, 0, len(ts))
	for _, t := range ts {
		var schemaJSON json.RawMessage
		if s := t.InputSchema(); len(s) > 0 {
			if raw, merr := json.Marshal(s); merr == nil {
				schemaJSON = raw
			}
		}
		if len(schemaJSON) == 0 {
			schemaJSON = json.RawMessage(`{}`)
		}
		tools = append(tools, db.MCPTool{
			Name:        t.Name(),
			Description: t.Description(),
			Schema:      schemaJSON,
		})
	}
	if err := s.m.pg.SaveMCPTools(m.ID, tools); err != nil {
		s.mcpPool().RecordDiag(m.ID, err, time.Since(start))
		return err
	}
	s.mcpPool().RecordDiag(m.ID, nil, time.Since(start))
	log.Printf(locale.Text(locale.ServerDefault(), "[mcp] %s discovered and cached %d tools"), m.Name, len(tools))
	return nil
}

// discoverEmptyMCPsOnStartup fills the tool cache for any enabled MCP that has none
// yet (notably the seeded browser MCP on first run). Runs sequentially in one
// goroutine so we never spawn many stdio servers (npx) at once, and never blocks
// startup. Best-effort: a failure leaves the cache empty to retry next start.
func (s *Server) discoverEmptyMCPsOnStartup() {
	servers, err := s.m.pg.ListMCP()
	if err != nil {
		log.Printf(locale.Text(locale.ServerDefault(), "[mcp] Startup discovery: could not load server list: %v"), err)
		return
	}
	for _, m := range servers {
		if !m.Enabled || len(m.Tools) > 0 {
			continue
		}
		ctx, cancel := context.WithTimeout(s.ctx, 90*time.Second)
		if err := s.discoverAndCacheMCP(ctx, m); err != nil {
			log.Printf(locale.Text(locale.ServerDefault(), "[mcp] Startup discovery failed for %s: %v"), m.Name, err)
		}
		cancel()
	}
}
