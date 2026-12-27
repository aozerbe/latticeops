package mcpcodemode

import (
	"context"
	"encoding/json"
	"strings"
	"sync"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
)

const (
	SearchToolName = "mcp_search"
	ExecToolName   = "mcp_exec"

	DefaultMaxCalls       = 32
	DefaultMaxOutputBytes = 128 * 1024
	DefaultTimeoutMS      = 30000
	MaxTimeoutMS          = 120000
	DefaultMaxHeapMB      = 128
)

// ToolHooks mirrors harness.HookRunner's pre/post tool hooks so Guard
// interception (applyIntercept / HandleAsk / Log) runs on every inner MCP call
// with canonical tool name mcp__<server>__<tool>.
type ToolHooks interface {
	PreToolUse(ctx context.Context, name string, input []byte) (block bool, message string, updated []byte)
	PostToolUse(ctx context.Context, name string, input, result []byte, isErr bool)
}

// ServerSpec describes one enabled MCP server visible to the active agent.
type ServerSpec struct {
	ID            int64      `json:"id"`
	Name          string     `json:"name"`
	SanitizedName string     `json:"sanitized_name"`
	JSIdent       string     `json:"js_ident"`
	Transport     string     `json:"transport"`
	DirectVisible bool       `json:"direct_visible"`
	SkillGated    bool       `json:"skill_gated"`
	RequiredSkill string     `json:"required_skill,omitempty"`
	CachedTools   []ToolSpec `json:"-"`
}

// ToolSpec describes a cached or discovered MCP tool for progressive discovery.
type ToolSpec struct {
	ServerName      string          `json:"server"`
	SanitizedServer string          `json:"sanitized_server,omitempty"`
	JSServer        string          `json:"js_server,omitempty"`
	RawToolName     string          `json:"tool"`
	JSTool          string          `json:"js_tool,omitempty"`
	CanonicalName   string          `json:"canonical_name"`
	JSBinding       string          `json:"js_binding"`
	Description     string          `json:"description"`
	InputSchema     json.RawMessage `json:"input_schema,omitempty"`
	ReadOnly        bool            `json:"read_only,omitempty"`
}

// LiveTool pairs a resolved ToolSpec with the executable CoreTool returned by
// mcpPool.acquire / connectMCP (wrapped with call serialization, VPN, and panic guard).
type LiveTool struct {
	Spec ToolSpec
	Tool actool.CoreTool
}

// Config configures an MCP Code Mode runtime for one agent session/run.
type Config struct {
	Servers           []ServerSpec
	Unlock            *actool.UnlockSet
	Hooks             ToolHooks
	PermissionContext *permission.Context
	CanUseTool        permission.CanUseTool
	AcquireTools      func(ctx context.Context, srv ServerSpec) ([]LiveTool, error)
	MaxCalls          int
	MaxOutputBytes    int
	MaxHeapMB         int
	NodeBin           string // optional explicit override for testing
}

// Runtime manages progressive discovery and sandboxed execution for a session's
// visible enabled MCP servers.
type Runtime struct {
	cfg Config

	mu                sync.Mutex
	toolSpecsByServer map[int64][]ToolSpec
	liveByServer      map[int64][]LiveTool
}

// NewRuntime creates a Runtime from cfg, normalizing defaults and indexing
// server identifiers and cached tools.
func NewRuntime(cfg Config) *Runtime {
	if cfg.MaxCalls <= 0 {
		cfg.MaxCalls = DefaultMaxCalls
	}
	if cfg.MaxOutputBytes <= 0 {
		cfg.MaxOutputBytes = DefaultMaxOutputBytes
	}
	if cfg.MaxHeapMB <= 0 {
		cfg.MaxHeapMB = DefaultMaxHeapMB
	}
	servers := make([]ServerSpec, 0, len(cfg.Servers))
	usedJS := map[string]bool{
		"listServers": true,
		"search":      true,
		"describe":    true,
		"call":        true,
		"then":        true,
		"catch":       true,
		"finally":     true,
		"toJSON":      true,
		"constructor": true,
		"prototype":   true,
		"__proto__":   true,
	}
	specCache := make(map[int64][]ToolSpec, len(cfg.Servers))
	for _, s := range cfg.Servers {
		if s.SanitizedName == "" {
			s.SanitizedName = SanitizeMCPToken(s.Name)
		}
		if s.JSIdent == "" {
			base := SanitizeJSIdent(s.Name)
			cand := base
			if usedJS[cand] {
				cand = base + "_srv"
				for usedJS[cand] {
					cand += "_"
				}
			}
			s.JSIdent = cand
		}
		usedJS[s.JSIdent] = true
		normalizedTools := make([]ToolSpec, 0, len(s.CachedTools))
		for _, t := range s.CachedTools {
			normalizedTools = append(normalizedTools, BuildToolSpec(s, t.RawToolName, t.Description, t.InputSchema, t.ReadOnly))
		}
		s.CachedTools = normalizedTools
		specCache[s.ID] = normalizedTools
		servers = append(servers, s)
	}
	cfg.Servers = servers
	return &Runtime{
		cfg:               cfg,
		toolSpecsByServer: specCache,
		liveByServer:      map[int64][]LiveTool{},
	}
}

// SanitizeMCPToken normalizes a server or tool token to [a-zA-Z0-9_-].
func SanitizeMCPToken(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		return "mcp"
	}
	return out
}

// SanitizeJSIdent converts an arbitrary MCP server or tool name into a valid
// JavaScript property identifier ([a-zA-Z0-9_$], non-digit start).
func SanitizeJSIdent(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '$' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		return "_mcp"
	}
	if out[0] >= '0' && out[0] <= '9' {
		return "_" + out
	}
	return out
}

// ExtractShortToolName strips an existing "mcp__<server>__" prefix if present.
func ExtractShortToolName(serverName, sanitizedServer, rawName string) string {
	if p := "mcp__" + serverName + "__"; serverName != "" && strings.HasPrefix(rawName, p) {
		return strings.TrimPrefix(rawName, p)
	}
	if p := "mcp__" + sanitizedServer + "__"; sanitizedServer != "" && strings.HasPrefix(rawName, p) {
		return strings.TrimPrefix(rawName, p)
	}
	return rawName
}

// CanonicalToolName returns "mcp__<sanitizedServer>__<sanitizedTool>".
func CanonicalToolName(serverName, sanitizedServer, rawName string) string {
	if sanitizedServer == "" {
		sanitizedServer = SanitizeMCPToken(serverName)
	}
	short := ExtractShortToolName(serverName, sanitizedServer, rawName)
	return "mcp__" + sanitizedServer + "__" + SanitizeMCPToken(short)
}

// BuildToolSpec constructs a normalized ToolSpec for srv.
func BuildToolSpec(srv ServerSpec, rawName, description string, schema json.RawMessage, readOnly bool) ToolSpec {
	sanitizedServer := srv.SanitizedName
	if sanitizedServer == "" {
		sanitizedServer = SanitizeMCPToken(srv.Name)
	}
	jsServer := srv.JSIdent
	if jsServer == "" {
		jsServer = SanitizeJSIdent(srv.Name)
	}
	short := ExtractShortToolName(srv.Name, sanitizedServer, rawName)
	jsTool := SanitizeJSIdent(short)
	canonical := "mcp__" + sanitizedServer + "__" + SanitizeMCPToken(short)
	if len(schema) == 0 {
		schema = json.RawMessage(`{}`)
	}
	return ToolSpec{
		ServerName:      srv.Name,
		SanitizedServer: sanitizedServer,
		JSServer:        jsServer,
		RawToolName:     short,
		JSTool:          jsTool,
		CanonicalName:   canonical,
		JSBinding:       "mcp." + jsServer + "." + jsTool + "(args)",
		Description:     description,
		InputSchema:     schema,
		ReadOnly:        readOnly,
	}
}

type permCtxKey struct{}
type canUseKey struct{}
type hooksCtxKey struct{}

// WithPermissionContext attaches a permission.Context to ctx for mcp_search / mcp_exec.
func WithPermissionContext(ctx context.Context, pc permission.Context) context.Context {
	return context.WithValue(ctx, permCtxKey{}, pc)
}

// PermissionContextFrom retrieves a permission.Context from ctx if set.
func PermissionContextFrom(ctx context.Context) (permission.Context, bool) {
	if ctx == nil {
		return permission.Context{}, false
	}
	pc, ok := ctx.Value(permCtxKey{}).(permission.Context)
	return pc, ok
}

// WithCanUseTool attaches an interactive permission callback to ctx.
func WithCanUseTool(ctx context.Context, fn permission.CanUseTool) context.Context {
	return context.WithValue(ctx, canUseKey{}, fn)
}

// CanUseToolFrom retrieves the interactive permission callback from ctx if set.
func CanUseToolFrom(ctx context.Context) permission.CanUseTool {
	if ctx == nil {
		return nil
	}
	fn, _ := ctx.Value(canUseKey{}).(permission.CanUseTool)
	return fn
}

// WithHooks attaches ToolHooks (e.g. Guard.Hooks()) to ctx.
func WithHooks(ctx context.Context, h ToolHooks) context.Context {
	return context.WithValue(ctx, hooksCtxKey{}, h)
}

// HooksFrom retrieves ToolHooks from ctx if set.
func HooksFrom(ctx context.Context) ToolHooks {
	if ctx == nil {
		return nil
	}
	h, _ := ctx.Value(hooksCtxKey{}).(ToolHooks)
	return h
}
