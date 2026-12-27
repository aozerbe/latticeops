package server

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode"
)

// APIEndpointSpec describes one LatticeOps HTTP/SSE/WebSocket route for the
// embedded Master Agent API catalog and /api/master/capabilities.
type APIEndpointSpec struct {
	Method          string `json:"method"`
	Path            string `json:"path"`
	Category        string `json:"category"`
	Auth            bool   `json:"auth"`
	Summary         string `json:"summary"`
	Description     string `json:"description,omitempty"`
	QuerySchema     any    `json:"query_schema,omitempty"`
	BodySchema      any    `json:"body_schema,omitempty"`
	ResponseSummary string `json:"response_summary,omitempty"`
	Mutating        bool   `json:"mutating"`
	ExamplePayload  any    `json:"example_payload,omitempty"`
}

func ep(method, path, category string, mutating bool, summary string, opts ...func(*APIEndpointSpec)) APIEndpointSpec {
	s := APIEndpointSpec{
		Method:   method,
		Path:     path,
		Category: category,
		Auth:     !strings.HasPrefix(path, "/api/auth/") && path != "/api/health",
		Summary:  summary,
		Mutating: mutating,
	}
	if path == "/api/auth/change-password" {
		s.Auth = true
	}
	for _, fn := range opts {
		fn(&s)
	}
	return s
}

func withBody(schema any, example ...any) func(*APIEndpointSpec) {
	return func(s *APIEndpointSpec) {
		s.BodySchema = schema
		if len(example) > 0 {
			s.ExamplePayload = example[0]
		}
	}
}

func withQuery(schema any) func(*APIEndpointSpec) {
	return func(s *APIEndpointSpec) {
		s.QuerySchema = schema
	}
}

func withResp(summary string) func(*APIEndpointSpec) {
	return func(s *APIEndpointSpec) {
		s.ResponseSummary = summary
	}
}

func withDesc(desc string) func(*APIEndpointSpec) {
	return func(s *APIEndpointSpec) {
		s.Description = desc
	}
}

// MasterAPICatalog documents every REST, SSE, and WebSocket route registered in
// server/server.go (verified by TestMasterCatalogMatchesServerRoutes).
var MasterAPICatalog = []APIEndpointSpec{
	// ---- Auth & Health ----
	ep("GET", "/api/auth/status", "auth", false, "Check whether the operator password is initialized", withResp(`{"initialized": bool}`)),
	ep("POST", "/api/auth/init", "auth", true, "Initialize operator password on first setup", withBody(map[string]any{"password": "string (min 8 chars)"}), withResp(`{"token": "jwt"}`)),
	ep("POST", "/api/auth/login", "auth", false, "Authenticate operator credentials and issue JWT", withBody(map[string]any{"username": "string", "password": "string"}), withResp(`{"token": "jwt"}`)),
	ep("POST", "/api/auth/change-password", "auth", true, "Change the authenticated operator password", withBody(map[string]any{"old_password": "string", "new_password": "string"}), withResp(`{"ok": true}`)),
	ep("GET", "/api/health", "system", false, "Service liveness and build version", withResp(`{"ok": true, "service": "latticeops", "version": string}`)),
	ep("GET", "/api/stats", "system", false, "Global engine mode, traffic/asset counts, and optional ?task=<id> summary", withQuery(map[string]any{"task": "optional task ID or active"}), withResp(`{"engine_mode": string, "llm_configured": bool, "traffic": int, "assets": int, "active_task": object}`)),

	// ---- Logs & Updates ----
	ep("GET", "/api/logs", "logs", false, "Read recent in-memory backend log lines", withQuery(map[string]any{"since": "int seq", "limit": "int (default 500)"}), withResp(`{"items": []LogLine, "cursor": int}`)),
	ep("GET", "/api/logs/history", "logs", false, "Paginate persisted PostgreSQL server_logs before db_id", withQuery(map[string]any{"before": "int db_id", "limit": "int (max 500)"}), withResp(`{"items": []LogLine, "has_more": bool}`)),
	ep("GET", "/api/logs/stream", "logs", false, "SSE stream of live backend log lines", withQuery(map[string]any{"since": "int seq", "token": "jwt"}), withResp("text/event-stream of LogLine JSON frames")),
	ep("GET", "/api/update/check", "system", false, "Check GitHub releases for available LatticeOps updates", withQuery(map[string]any{"force": "1 to bypass cache"}), withResp(`UpdateCheck JSON`)),
	ep("POST", "/api/update/apply", "system", true, "Start background self-update download/stage", withResp(`202 {"ok": bool, "target": string}`)),
	ep("POST", "/api/update/rollback", "system", true, "Rollback staged/applied self-update", withResp(`{"ok": bool}`)),
	ep("GET", "/api/update/stream", "system", false, "SSE stream of self-update progress", withResp("text/event-stream of UpdateProgress frames")),

	// ---- Master Agent (/master) ----
	ep("GET", "/api/master/capabilities", "master", false, "Inspect Master Agent metadata, bound LLM profile, effective resolved LLM, tools, and full API catalog", withResp(`{"agent": object, "llm_profile_id": int|null, "llm_profile_name": string, "model": string, "openrouter_override": OpenRouterOverride|null, "effective_llm": EffectiveLLM, "tools": []string, "catalog": []APIEndpointSpec}`)),
	ep("GET", "/api/master/sessions", "master", false, "List Master Agent sessions (isolated from /chat)", withResp(`{"sessions": []MasterSession}`)),
	ep("POST", "/api/master/sessions", "master", true, "Create a new Master Agent session", withBody(map[string]any{"title": "optional string", "model_profile_id": "optional int64", "llm_profile_id": "optional int64", "context_task_id": "optional int64"}, map[string]any{"title": "Ops Audit", "context_task_id": 9}), withResp(`201 MasterSession`)),
	ep("GET", "/api/master/sessions/{id}", "master", false, "Get Master session metadata, full ordered activities, and run status", withResp(`{"session": MasterSession, "activities": []Activity, "running": bool, "active_run_id": string, "run_status": string}`)),
	ep("DELETE", "/api/master/sessions/{id}", "master", true, "Cancel any active run and delete a Master Agent session", withResp(`{"deleted": true, "ok": true}`)),
	ep("POST", "/api/master/sessions/{id}/messages", "master", true, "Submit an operator prompt to a Master Agent session", withBody(map[string]any{"content": "string", "context_task_id": "optional int64", "async": "optional bool (default true)"}, map[string]any{"content": "List active tasks and inspect logs", "async": true}), withResp(`{"run_id": string, "message_id": int64, "status": string}`)),
	ep("POST", "/api/master/sessions/{id}/stop", "master", true, "Stop the currently running Master Agent turn cleanly", withResp(`{"ok": true, "status": string}`)),
	ep("GET", "/api/master/sessions/{id}/events", "master", false, "SSE stream for Master Agent deltas, tool calls, and state changes (supports ?token= and Last-Event-ID)", withQuery(map[string]any{"since": "optional event id", "token": "optional jwt"}), withResp("text/event-stream of MasterStreamEvent frames")),
	ep("GET", "/api/master/sessions/{id}/ws", "master", false, "Bidirectional WebSocket stream for Master Agent sessions (supports ?token= and loopback Origin checks)", withQuery(map[string]any{"token": "jwt"}), withResp("WebSocket JSON frames (send/stop/ping <-> session_state/assistant_delta/tool_start/tool_result/assistant_done/error/ping)")),

	// ---- Tasks, Categories, Templates & Archives ----
	ep("GET", "/api/tasks", "tasks", false, "List all tasks with resolved status, metrics, findings, and token totals", withResp(`{"tasks": []Task, "active": string}`)),
	ep("POST", "/api/tasks", "tasks", true, "Create a task and asynchronously bootstrap Round 0 goals before starting exploration", withBody(map[string]any{"name": "optional string", "category_id": "optional int64", "description": "string", "goal": "string", "task_kind": "pentest|reverse_engineering|source_audit|general", "source_dir": "optional workspace-relative directory", "constraints": "optional []{kind|type: allow|deny, text: string}", "scope": "optional []string|[]TaskScopeInput", "destructive_allowed": "optional bool", "scanners_allowed": "optional bool", "review_policy": "optional string", "llm_profile_ids": "[]int64", "source_task_ids": "[]string", "company_ids": "[]int64", "timeout_seconds": "int", "seed_first_intent": "bool", "plan_heartbeat_seconds": "int", "coverage_enabled": "bool", "intercept_rules": "[]AssetInterceptRuleInput"}, map[string]any{"name": "local-audit", "task_kind": "pentest", "description": "Audit local service http://127.0.0.1:8080", "goal": "Identify security issues on local lab", "seed_first_intent": false}), withResp(`201 Task (status: running with bootstrapping=true/phase=initializing_goals, or queued)`)),
	ep("GET", "/api/tasks/{id}", "tasks", false, "Get single task details and live status", withResp(`Task JSON`)),
	ep("PATCH", "/api/tasks/{id}", "tasks", true, "Update task name and/or pinned state", withBody(map[string]any{"name": "optional string", "pinned": "optional bool"}), withResp(`Task JSON`)),
	ep("DELETE", "/api/tasks/{id}", "tasks", true, "Delete a task with optional cascade flags", withBody(map[string]any{"delete_assets": "bool", "delete_traffic": "bool", "delete_files": "bool", "delete_findings": "bool", "delete_llm_records": "bool"}), withResp(`DeleteTaskResult JSON`)),
	ep("PATCH", "/api/tasks/{id}/category", "tasks", true, "Assign or clear a task's category", withBody(map[string]any{"category_id": "int64|null"}), withResp(`Task JSON`)),
	ep("POST", "/api/tasks/category/batch", "tasks", true, "Batch update task categories", withBody(map[string]any{"task_ids": "[]string", "category_id": "int64|null"}), withResp(`{"items": []BatchCategoryItem, "category": TaskCategory|null}`)),
	ep("POST", "/api/tasks/{id}/control", "tasks", true, "Pause or resume a task's planner/workers", withBody(map[string]any{"action": "pause|resume"}, map[string]any{"action": "pause"}), withResp(`{"id": string, "paused": bool, "queued": bool, "status": string}`)),
	ep("POST", "/api/tasks/control/batch", "tasks", true, "Batch pause or resume tasks", withBody(map[string]any{"task_ids": "[]string", "action": "pause|resume"}), withResp(`{"items": []BatchControlItem}`)),
	ep("PUT", "/api/tasks/{id}/llm", "tasks", true, "Update task LLM failover profile chain, active profile, and optional OpenRouter override", withBody(map[string]any{"llm_profile_ids": "optional []int64", "active_llm_profile_id": "optional int64|null", "openrouter_override": "optional OpenRouterOverride|null"}), withResp(`{"id": string, "llm_profile_ids": []int64, "active_llm_profile_id": int64|null, "openrouter_override": OpenRouterOverride|null, "llm_failover_state": string}`)),
	ep("GET", "/api/tasks/{id}/llm/resolution", "tasks", false, "Inspect effective LLM resolution (including OpenRouter overrides) for mainagent, planner, and worker on a task", withResp(`{"mainagent": TaskLLMResolution, "planner": TaskLLMResolution, "worker": TaskLLMResolution}`)),
	ep("POST", "/api/active", "tasks", true, "Set the active task and serialize non-queued/non-paused/non-terminal admission through Round 0 bootstrap", withBody(map[string]any{"id": "string"}), withResp(`{"active": string}`)),

	ep("GET", "/api/task-categories", "tasks", false, "List task categories", withResp(`{"categories": []TaskCategory}`)),
	ep("POST", "/api/task-categories", "tasks", true, "Create a task category", withBody(map[string]any{"name": "string"}), withResp(`TaskCategory JSON`)),
	ep("PATCH", "/api/task-categories/{id}", "tasks", true, "Rename a task category", withBody(map[string]any{"name": "string"}), withResp(`TaskCategory JSON`)),
	ep("DELETE", "/api/task-categories/{id}", "tasks", true, "Delete a task category", withResp(`{"deleted": int64}`)),

	ep("GET", "/api/task-templates", "tasks", false, "List reusable task templates", withResp(`{"templates": []TaskTemplate}`)),
	ep("POST", "/api/task-templates", "tasks", true, "Create a task template", withBody(map[string]any{"name": "string", "description": "string", "goal": "string", "category_id": "int64|null", "intercept_rules": "[]AssetInterceptRuleInput"}), withResp(`TaskTemplate JSON`)),
	ep("PATCH", "/api/task-templates/{id}", "tasks", true, "Update a task template", withBody(map[string]any{"name": "optional string", "description": "optional string", "goal": "optional string", "category_id": "int64|null", "intercept_rules": "optional []AssetInterceptRuleInput"}), withResp(`TaskTemplate JSON`)),
	ep("DELETE", "/api/task-templates/{id}", "tasks", true, "Delete a task template", withResp(`{"deleted": int64}`)),

	ep("GET", "/api/tasks/{id}/intercept-rules", "tasks", false, "List task-specific asset intercept rules", withResp(`{"rules": []AssetInterceptRule}`)),
	ep("POST", "/api/tasks/{id}/intercept-rules", "tasks", true, "Create a task-specific asset intercept rule", withBody(map[string]any{"kind": "string", "pattern": "string", "action": "allow|deny", "note": "string", "enabled": "bool"}), withResp(`AssetInterceptRule JSON`)),
	ep("PUT", "/api/tasks/{id}/intercept-rules/{rid}", "tasks", true, "Update a task-specific asset intercept rule", withBody(map[string]any{"kind": "string", "pattern": "string", "action": "allow|deny", "note": "string", "enabled": "bool"}), withResp(`AssetInterceptRule JSON`)),
	ep("DELETE", "/api/tasks/{id}/intercept-rules/{rid}", "tasks", true, "Delete a task-specific asset intercept rule", withResp(`{"deleted": bool}`)),
	ep("POST", "/api/tasks/{id}/intercept-rules/{rid}/toggle", "tasks", true, "Enable or disable a task-specific asset intercept rule", withBody(map[string]any{"enabled": "bool"}), withResp(`{"ok": bool, "enabled": bool}`)),

	ep("GET", "/api/task-archives", "archives", false, "List cold task archives", withQuery(map[string]any{"page": "int", "size": "int", "q": "string", "state": "string"}), withResp(`TaskArchivePage JSON`)),
	ep("GET", "/api/task-archives/{id}", "archives", false, "Get single task archive status and metadata", withResp(`TaskArchive JSON`)),
	ep("POST", "/api/tasks/{id}/archive", "archives", true, "Queue archiving of a task", withResp(`TaskArchive JSON`)),
	ep("POST", "/api/tasks/archive/batch", "archives", true, "Batch queue task archiving", withBody(map[string]any{"task_ids": "[]string"}), withResp(`{"items": []ArchiveBatchItem}`)),
	ep("POST", "/api/task-archives/{id}/restore", "archives", true, "Queue restore of a cold task archive", withResp(`TaskArchive JSON`)),
	ep("POST", "/api/task-archives/restore/batch", "archives", true, "Batch restore task archives", withBody(map[string]any{"archive_ids": "[]int64"}), withResp(`{"items": []ArchiveBatchItem}`)),
	ep("DELETE", "/api/task-archives/{id}", "archives", true, "Queue deletion of a task archive", withResp(`TaskArchive JSON`)),
	ep("POST", "/api/task-archives/delete/batch", "archives", true, "Batch delete task archives", withBody(map[string]any{"archive_ids": "[]int64"}), withResp(`{"items": []ArchiveBatchItem}`)),

	// ---- Task Coverage, Scope, Goals, Constraints & Intents ----
	ep("GET", "/api/tasks/{id}/coverage", "tasks", false, "Get asset coverage summary for a task", withResp(`{"enabled": bool, "scope_rows": int, "denominator": int, "tested": int, "pct": number|null, "by_type": []object}`)),
	ep("GET", "/api/tasks/{id}/coverage-graph", "tasks", false, "Get force-directed asset coverage graph for a task", withResp(`{"nodes": []CoverageGraphNode, "edges": []CoverageGraphEdge}`)),
	ep("GET", "/api/tasks/{id}/asset-refs", "tasks", false, "Get intents/facts/findings linked to an asset in a task", withQuery(map[string]any{"asset_id": "int64"}), withResp(`CoverageAssetRefs JSON`)),
	ep("POST", "/api/tasks/{id}/assets", "tasks", true, "Attach asset IDs or register scopes on a task", withBody(map[string]any{"asset_ids": "[]int64", "source_summary": "string", "scope": "[]CompanyScopeRule"}), withResp(`TaskAssetMutation | TaskAssetScopeMutation`)),
	ep("DELETE", "/api/tasks/{id}/assets/{assetID}", "tasks", true, "Detach an asset from a task", withResp(`{"detached": int}`)),
	ep("GET", "/api/tasks/{id}/intent-assets", "tasks", false, "List assets bound to intents in a task", withResp(`{"assets": []IntentAsset}`)),
	ep("GET", "/api/tasks/{id}/scope", "tasks", false, "List task scope rows", withResp(`{"scope": []TaskScopeRow}`)),
	ep("POST", "/api/tasks/{id}/scope", "tasks", true, "Add a task scope entry", withBody(map[string]any{"kind": "company|root_domain|subdomain|ip|cidr|icp|keyword", "value": "string", "reason": "optional string"}), withResp(`TaskScopeRow JSON`)),
	ep("DELETE", "/api/tasks/{id}/scope/{sid}", "tasks", true, "Delete a task scope entry", withResp(`{"ok": bool}`)),
	ep("GET", "/api/tasks/{id}/goals", "tasks", false, "List goals for a task", withResp(`{"goals": []TaskGoal}`)),
	ep("POST", "/api/tasks/{id}/goals", "tasks", true, "Add a goal manually to a task", withBody(map[string]any{"text": "string", "vulnclass": "optional string"}), withResp(`TaskGoal JSON`)),
	ep("PATCH", "/api/tasks/{id}/goals/{gid}", "tasks", true, "Edit an existing task goal", withBody(map[string]any{"text": "string", "vulnclass": "optional string"}), withResp(`TaskGoal JSON`)),
	ep("DELETE", "/api/tasks/{id}/goals/{gid}", "tasks", true, "Delete a task goal", withResp(`{"ok": bool}`)),
	ep("GET", "/api/tasks/{id}/constraints", "tasks", false, "List operational allow/deny constraints on a task", withResp(`{"constraints": []TaskConstraint}`)),
	ep("POST", "/api/tasks/{id}/constraints", "tasks", true, "Add an operational constraint to a task", withBody(map[string]any{"text": "string", "kind": "allow|deny"}), withResp(`TaskConstraint JSON`)),
	ep("PATCH", "/api/tasks/{id}/constraints/{cid}", "tasks", true, "Edit a task constraint", withBody(map[string]any{"text": "string", "kind": "allow|deny"}), withResp(`TaskConstraint JSON`)),
	ep("DELETE", "/api/tasks/{id}/constraints/{cid}", "tasks", true, "Delete a task constraint", withResp(`{"ok": bool}`)),
	ep("POST", "/api/tasks/{id}/intents/{iid}/control", "tasks", true, "Pause, resume, or cancel a worker intent", withBody(map[string]any{"action": "pause|resume|cancel", "reason": "optional string", "mode": "soft|hard"}), withResp(`{"id": int64, "state": string}`)),
	ep("POST", "/api/tasks/{id}/intents/{iid}/messages", "tasks", true, "Send a user message to a running/stopped worker intent", withBody(map[string]any{"message": "string", "request_id": "string"}), withResp(`{"id": int64, "state": "running", "accepted": true, "request_id": string}`)),
	ep("POST", "/api/tasks/{id}/intents/{iid}/steer", "tasks", true, "Live-steer a running worker intent", withBody(map[string]any{"message": "string", "request_id": "string"}), withResp(`{"id": int64, "state": "running", "accepted": true, "mode": "steer", "request_id": string}`)),
	ep("POST", "/api/tasks/{id}/intents/{iid}/rerun", "tasks", true, "Reopen one blocked/exhausted/stopped intent", withResp(`{"id": string, "reopened": int64, "queued": bool}`)),
	ep("POST", "/api/tasks/{id}/intents/rerun-blocked", "tasks", true, "Reopen all blocked intents in a task", withResp(`{"id": string, "reopened": int, "queued": bool}`)),

	// ---- Workspace File Manager ----
	ep("GET", "/api/workspace/list", "workspace", false, "List files and directories under dataDir workspace", withQuery(map[string]any{"path": "relative path"}), withResp(`WorkspaceListing JSON`)),
	ep("GET", "/api/workspace/read", "workspace", false, "Read a file from the workspace", withQuery(map[string]any{"path": "relative path"}), withResp(`WorkspaceFile JSON`)),
	ep("GET", "/api/workspace/context", "workspace", false, "Get linked tasks, conversations, and file stats for a workspace path", withQuery(map[string]any{"path": "relative path"}), withResp(`WorkspaceContext JSON`)),
	ep("POST", "/api/workspace/write", "workspace", true, "Write text content to a workspace file", withBody(map[string]any{"path": "string", "content": "string"}), withResp(`{"ok": true, "path": string}`)),
	ep("POST", "/api/workspace/mkdir", "workspace", true, "Create a directory in the workspace", withBody(map[string]any{"path": "string"}), withResp(`{"ok": true, "path": string}`)),
	ep("DELETE", "/api/workspace/delete", "workspace", true, "Delete a workspace file or directory", withQuery(map[string]any{"path": "relative path"}), withResp(`{"ok": true}`)),
	ep("GET", "/api/workspace/download", "workspace", false, "Download a raw file from the workspace", withQuery(map[string]any{"path": "relative path"}), withResp("application/octet-stream file download")),
	ep("POST", "/api/workspace/upload", "workspace", true, "Upload multipart files to a workspace directory", withQuery(map[string]any{"path": "target relative directory"}), withResp(`{"uploaded": int}`)),
	ep("GET", "/api/tasks/{id}/workspace", "workspace", false, "List workspace files, linked conversations, and stats for a specific task", withResp(`TaskWorkspace JSON`)),

	// ---- Global LLM ----
	ep("GET", "/api/llm", "llm", false, "Get active global LLM configuration (API key redacted)", withResp(`{"configured": bool, "provider": string, "model": string, "base_url": string, "key_set": bool}`)),
	ep("POST", "/api/llm", "llm", true, "Configure active global LLM endpoint and credentials", withBody(map[string]any{"provider": "string", "model": "string", "base_url": "string", "api_key": "string", "proxy": "string"}), withResp(`LLM config JSON`)),
	ep("POST", "/api/llm/test", "llm", false, "Run a minimal live connection test against an LLM configuration (supports OpenRouter routing/models/transforms/reasoning)", withBody(map[string]any{"provider": "string", "model": "string", "base_url": "string", "api_key": "string", "profile_id": "optional int64", "provider_routing": "optional ProviderRouting", "provider_models": "optional []string", "transforms": "optional []string", "reasoning_max_tokens": "optional int", "reasoning_exclude": "optional bool"}), withResp(`{"ok": bool, "latency_ms": int, "model": string, "reply": string, "error": string}`)),

	// ---- Assets & Companies ----
	ep("GET", "/api/assets", "assets", false, "List or DSL-search global/task assets", withQuery(map[string]any{"type": "string", "dsl": "string", "task_id": "string", "limit": "int", "offset": "int"}), withResp(`{"count": int, "total": int, "assets": []Asset}`)),
	ep("GET", "/api/assets/counts", "assets", false, "Get asset counts grouped by type", withQuery(map[string]any{"task_id": "optional task ID"}), withResp(`map[string]int`)),
	ep("GET", "/api/assets/export", "assets", false, "Export assets in CSV or JSON format", withQuery(map[string]any{"format": "csv|json", "scope": "all|filtered|selected", "ids": "comma ids"}), withResp("file download")),
	ep("POST", "/api/assets", "assets", true, "Insert or upsert assets", withBody(map[string]any{"assets": "[]Asset input"}), withResp(`insert result JSON`)),
	ep("DELETE", "/api/assets", "assets", true, "Delete assets by ID list", withBody(map[string]any{"ids": "[]int64"}), withResp(`{"deleted": int}`)),
	ep("GET", "/api/companies", "assets", false, "List companies and their scope rules", withResp(`[]Company`)),
	ep("POST", "/api/companies", "assets", true, "Create a company with asset scope rules", withBody(map[string]any{"name": "string", "scope": "[]CompanyScopeRule"}), withResp(`{"id": int64, "created": bool}`)),
	ep("GET", "/api/companies/{id}", "assets", false, "Get a company by ID", withResp(`Company JSON`)),
	ep("DELETE", "/api/companies/{id}", "assets", true, "Delete a company (optionally deleting owned assets)", withBody(map[string]any{"delete_assets": "bool"}), withResp(`{"deleted": int64, "assets_deleted": int}`)),
	ep("POST", "/api/companies/{id}/scope", "assets", true, "Add or replace company scope rules", withBody(map[string]any{"scope": "[]CompanyScopeRule", "reason": "string", "reset": "bool"}), withResp(`CompanyScopeMutation JSON`)),
	ep("POST", "/api/companies/reattribute", "assets", true, "Reattribute existing assets against company scopes", withResp(`reattribute counts JSON`)),

	// ---- Exploration, Findings, Traffic & Tokens ----
	ep("GET", "/api/exploration/frontier", "exploration", false, "List frontier nodes for a task", withQuery(map[string]any{"task": "task ID"}), withResp(`[]TaskNode`)),
	ep("GET", "/api/exploration/findings", "exploration", false, "List/filter findings across tasks or for one task", withQuery(map[string]any{"task": "task ID", "task_id": "task ID", "severity": "string", "status": "string", "vulnclass": "string", "q": "string", "page": "int", "limit": "int"}), withResp(`[]Finding or FindingsPage`)),
	ep("GET", "/api/exploration/findings/groups", "exploration", false, "List findings grouped by task", withResp(`FindingGroupsPage JSON`)),
	ep("GET", "/api/exploration/findings/asset-tree", "exploration", false, "Get hierarchical asset tree with finding counts", withResp(`FindingAssetTree JSON`)),
	ep("GET", "/api/exploration/findings/stats", "exploration", false, "Get aggregate finding severity/type stats", withResp(`FindingStats JSON`)),
	ep("GET", "/api/exploration/findings/export", "exploration", false, "Export findings in Markdown/CSV/JSON", withQuery(map[string]any{"format": "md-single|md-zip|csv|json", "scope": "all|filtered|selected"}), withResp("file download")),
	ep("GET", "/api/exploration/findings/{id}/traffic", "exploration", false, "List bound HTTP traffic evidence for a finding", withQuery(map[string]any{"context_task": "optional task ID"}), withResp(`FindingTraffic JSON`)),
	ep("POST", "/api/exploration/findings/{id}/traffic", "exploration", true, "Bind HTTP traffic evidence to a finding", withBody(map[string]any{"traffic_refs": "[]TrafficEvidenceRef"}), withResp(`FindingTraffic JSON`)),
	ep("PATCH", "/api/exploration/findings/{id}/traffic/{binding_id}", "exploration", true, "Edit a finding traffic binding's role or note", withBody(map[string]any{"version": "int", "role": "string", "note": "string"}), withResp(`FindingTraffic JSON`)),
	ep("DELETE", "/api/exploration/findings/{id}/traffic/{binding_id}", "exploration", true, "Remove a traffic binding from a finding", withBody(map[string]any{"version": "int"}), withResp(`FindingTraffic JSON`)),
	ep("PUT", "/api/exploration/findings/{id}/traffic/order", "exploration", true, "Reorder finding traffic bindings", withBody(map[string]any{"binding_ids": "[]string", "version": "int"}), withResp(`FindingTraffic JSON`)),
	ep("GET", "/api/exploration/findings/{id}/traffic/{binding_id}", "exploration", false, "Get full detail of one finding traffic binding", withResp(`FindingTrafficDetail JSON`)),
	ep("GET", "/api/exploration/findings/{id}/traffic/{binding_id}/body", "exploration", false, "Preview or download request/response body of a traffic binding", withQuery(map[string]any{"side": "request|response", "offset": "int", "download": "1"}), withResp(`EvidenceBodyPreview or binary download`)),
	ep("GET", "/api/exploration/findings/{id}", "exploration", false, "Get detailed finding record including Markdown report", withQuery(map[string]any{"context_task": "optional task ID"}), withResp(`Finding JSON`)),
	ep("GET", "/api/exploration/findings/{id}/lineage", "exploration", false, "Get exploration graph lineage leading to a finding", withResp(`{"nodes": []TaskNode, "edges": []Edge}`)),
	ep("POST", "/api/exploration/findings/{id}/deepen", "exploration", true, "Spawn a follow-up deepening intent from a finding", withBody(map[string]any{"description": "string"}), withResp(`FindingDeepenResponse JSON`)),
	ep("GET", "/api/exploration/findings/{id}/retests", "exploration", false, "List manual retests for a finding", withResp(`{"retests": []FindingRetest}`)),
	ep("GET", "/api/exploration/findings/retests/active", "exploration", false, "List currently pending/running finding retests", withResp(`{"retests": []ActiveFindingRetest}`)),
	ep("POST", "/api/exploration/findings/{id}/retests", "exploration", true, "Start an independent retest conversation for a finding", withBody(map[string]any{"notes": "optional string"}), withResp(`{"retest": FindingRetest, "created": bool}`)),
	ep("PATCH", "/api/exploration/findings/{id}", "exploration", true, "Update finding status, severity, name, or vulnclass", withBody(map[string]any{"status": "string", "severity": "string", "name": "string", "vulnclass": "string"}), withResp(`Finding JSON`)),
	ep("DELETE", "/api/exploration/findings/{id}", "exploration", true, "Delete a finding record and source node", withResp(`{"deleted": bool, "id": int64}`)),
	ep("GET", "/api/exploration/intents", "exploration", false, "List worker intents for a task (supports ?before= pagination)", withQuery(map[string]any{"task": "task ID", "before": "int64", "limit": "int", "page": "1"}), withResp(`[]TaskNode or {"items": []TaskNode, "has_more": bool}`)),
	ep("GET", "/api/exploration/graph", "exploration", false, "Get full exploration nodes and edges for a task", withQuery(map[string]any{"task": "task ID"}), withResp(`{"nodes": []TaskNode, "edges": []Edge}`)),
	ep("GET", "/api/exploration/nodes", "exploration", false, "Paginated exploration nodes with refs and anchored assets", withQuery(map[string]any{"task": "task ID", "page": "int", "size": "int", "kind": "csv", "state": "csv", "q": "string", "order": "asc|desc"}), withResp(`ExplorationNodePage JSON`)),
	ep("GET", "/api/exploration/activity", "exploration", false, "Incremental task activity steps after ?since=cursor", withQuery(map[string]any{"task": "task ID", "intent": "intent ID", "since": "int64", "limit": "int"}), withResp(`{"items": []Activity, "cursor": int64}`)),
	ep("GET", "/api/exploration/activity/history", "exploration", false, "Reverse-paginated session activity history", withQuery(map[string]any{"task": "task ID", "session": "main|plan|intent:<id>", "before": "int64", "limit": "int"}), withResp(`{"items": []Activity, "snapshot_cursor": int64, "earliest_cursor": int64, "has_more": bool}`)),
	ep("GET", "/api/exploration/main-sessions", "exploration", false, "List main-agent conversation segments for a task", withQuery(map[string]any{"task": "task ID"}), withResp(`{"sessions": []MainSession}`)),
	ep("POST", "/api/exploration/main-session/new", "exploration", true, "Create a new main-agent conversation segment for a task", withBody(map[string]any{"task": "task ID"}), withResp(`{"seq": int}`)),
	ep("GET", "/api/exploration/activity/stream", "exploration", false, "SSE stream of live task exploration activity", withQuery(map[string]any{"task": "task ID", "intent": "optional intent ID", "since": "int64", "token": "jwt"}), withResp("text/event-stream of Activity JSON frames")),
	ep("GET", "/api/exploration/activity/{seq}", "exploration", false, "Lazy-load full detail text for an activity step", withQuery(map[string]any{"task": "task ID"}), withResp(`{"detail": string}`)),
	ep("GET", "/api/exploration/tokens", "tokens", false, "Get per-worker/session token usage for a task", withQuery(map[string]any{"task": "task ID"}), withResp(`{"workers": []TokenUsage, "sessions": []SessionTokenUsage, "total": TokenTotal}`)),
	ep("GET", "/api/tokens/daily", "tokens", false, "Get daily token aggregation buckets", withQuery(map[string]any{"days": "int"}), withResp(`[]DailyTokenBucket`)),
	ep("GET", "/api/tokens/conversations", "tokens", false, "Get per-conversation token usage summaries", withResp(`[]ConvTokenSummary`)),
	ep("GET", "/api/tokens/usage", "tokens", false, "Get global llm_usage per-profile and daily token stats", withQuery(map[string]any{"days": "int"}), withResp(`UsageStats JSON`)),

	// ---- Audit, Traffic, Commands & LLM Records ----
	ep("GET", "/api/audit", "audit", false, "Get task audit events", withQuery(map[string]any{"task": "task ID"}), withResp(`[]Audit`)),
	ep("POST", "/api/gc", "system", true, "Run garbage collection / pruning on historical records", withResp(`GC result JSON`)),
	ep("GET", "/api/traffic", "traffic", false, "List recorded proxy HTTP traffic", withQuery(map[string]any{"task": "string", "host": "string", "q": "string", "limit": "int", "offset": "int"}), withResp(`TrafficResp JSON`)),
	ep("GET", "/api/traffic/hosts", "traffic", false, "List observed proxy hosts and request counts", withResp(`[]TrafficHost`)),
	ep("DELETE", "/api/traffic", "traffic", true, "Delete selected recorded traffic entries", withResp(`delete result JSON`)),
	ep("DELETE", "/api/traffic/hosts", "traffic", true, "Delete recorded traffic by host", withResp(`delete result JSON`)),
	ep("DELETE", "/api/traffic/all", "traffic", true, "Delete all recorded proxy traffic", withResp(`delete result JSON`)),
	ep("GET", "/api/traffic/exchange", "traffic", false, "Get full HTTP request/response exchange detail", withQuery(map[string]any{"id": "traffic id"}), withResp(`TrafficDetail JSON`)),
	ep("GET", "/api/traffic/blob", "traffic", false, "Download raw traffic body blob by hash", withQuery(map[string]any{"hash": "sha256"}), withResp("application/octet-stream")),
	ep("GET", "/api/commands", "audit", false, "List tool execution history across tasks/sessions", withQuery(map[string]any{"task": "string", "q": "string", "page": "int", "size": "int"}), withResp(`{"commands": []CommandRecord, "total": int}`)),
	ep("GET", "/api/commands/stats", "audit", false, "Aggregate tool call counts", withQuery(map[string]any{"task": "string", "q": "string"}), withResp(`{"stats": []ToolStat}`)),
	ep("GET", "/api/llm/records", "llm", false, "List recorded raw LLM call records", withQuery(map[string]any{"model": "string", "session": "string", "task": "string", "page": "int", "size": "int"}), withResp(`{"records": []LLMRecordItem, "total": int}`)),
	ep("DELETE", "/api/llm/records", "llm", true, "Delete LLM records for a task", withQuery(map[string]any{"task": "task ID"}), withResp(`{"deleted": int}`)),
	ep("GET", "/api/llm/records/tasks", "llm", false, "List tasks with recorded LLM calls", withResp(`{"tasks": []LLMTask}`)),
	ep("GET", "/api/llm/records/by-model", "llm", false, "Aggregate task token usage grouped by model", withQuery(map[string]any{"task": "task ID"}), withResp(`{"models": []ModelTokenStat}`)),
	ep("GET", "/api/llm/records/{id}", "llm", false, "Inspect a single full LLM request/response record", withResp(`LLMRecordDetail JSON`)),

	// ---- Settings & Notifications ----
	ep("GET", "/api/settings", "settings", false, "Read global LatticeOps runtime settings (secrets masked)", withResp(`Settings JSON`)),
	ep("PUT", "/api/settings", "settings", true, "Update global LatticeOps runtime settings including VPN-only work mode", withBody(map[string]any{"traffic_capture": "bool", "workers": "int", "task_concurrency_enabled": "bool", "task_concurrency_limit": "int", "llm_max_concurrent": "int", "local_llm_only": "bool", "llm_pool_enabled": "bool", "llm_pool_bind_fallback": "bool", "constraints_inject_planner": "bool", "constraints_inject_worker": "bool", "noa_compaction": "bool", "notify_enabled": "bool", "vpn_only_mode": "bool", "vpn_interface": "string (auto or iface name)", "vpn_require_egress_gate": "bool", "vpn_exempt_cidrs": "[]string (CIDRs)"}), withResp(`Settings JSON`)),
	ep("GET", "/api/vpn/status", "settings", false, "Inspect live VPN tunnel interfaces, OS egress gate status, and VPN-only mode readiness", withResp(`VPNStatus JSON`)),
	ep("POST", "/api/vpn/verify", "settings", false, "Verify VPN tunnel and egress gate readiness locally (pass {\"probe\": true} for explicit external connectivity probe)", withBody(map[string]any{"probe": "optional bool (default false)"}), withResp(`VPNVerifyResult JSON`)),
	ep("POST", "/api/settings/web-search/test", "settings", false, "Test configured web search backend", withResp(`{"ok": bool, "error": string}`)),
	ep("POST", "/api/settings/python/detect", "settings", true, "Detect and persist Python interpreter path for custom tools", withResp(`{"python_interpreter": string}`)),
	ep("GET", "/api/notify/meta", "notifications", false, "Get supported notification channel kinds and metadata", withResp(`NotificationMeta JSON`)),
	ep("GET", "/api/notify/channels", "notifications", false, "List finding notification channels", withResp(`{"channels": []NotificationChannel}`)),
	ep("POST", "/api/notify/channels", "notifications", true, "Create a finding notification channel", withBody(map[string]any{"name": "string", "kind": "string", "enabled": "bool", "config": "object", "filter": "NotificationFilter"}), withResp(`NotificationChannel JSON`)),
	ep("PATCH", "/api/notify/channels/{id}", "notifications", true, "Update a finding notification channel", withResp(`NotificationChannel JSON`)),
	ep("DELETE", "/api/notify/channels/{id}", "notifications", true, "Delete a finding notification channel", withResp(`{"deleted": int64}`)),
	ep("POST", "/api/notify/channels/{id}/test", "notifications", false, "Send a test notification through a channel", withResp(`{"ok": bool}`)),
	ep("GET", "/api/notify/deliveries", "notifications", false, "List finding notification delivery attempts", withResp(`{"deliveries": []NotificationDelivery}`)),
	ep("POST", "/api/notify/deliveries/{id}/retry", "notifications", true, "Retry a failed notification delivery", withResp(`{"ok": bool}`)),
	ep("GET", "/api/report", "exploration", false, "Generate/fetch Markdown summary report for a task", withQuery(map[string]any{"task": "task ID"}), withResp(`Markdown report JSON`)),

	// ---- Chat, Conversations, Side Questions & Chat Controls ----
	ep("GET", "/api/chat/mentions", "chat", false, "Search mentionable tasks/findings/assets for chat composers", withQuery(map[string]any{"q": "string"}), withResp(`{"items": []MentionItem}`)),
	ep("ANY", "/api/conversations/{id}/controls", "chat", true, "Durable chat control endpoint for a conversation (read state, admit/steer/queue)", withResp(`ChatControlState or ChatAdmission JSON`)),
	ep("ANY", "/api/conversations/{id}/controls/{rest...}", "chat", true, "Durable chat control sub-routes (inputs, pause, resume, context, compact, history)", withResp(`ChatControl JSON`)),
	ep("ANY", "/api/tasks/{id}/chat/controls", "chat", true, "Durable chat control endpoint for task main-agent sessions", withResp(`ChatControlState or ChatAdmission JSON`)),
	ep("ANY", "/api/tasks/{id}/chat/controls/{rest...}", "chat", true, "Durable chat control sub-routes for task main-agent sessions", withResp(`ChatControl JSON`)),
	ep("POST", "/api/chat", "chat", true, "Send a message to a task's main agent", withBody(map[string]any{"task": "string", "message": "string", "attachments": "[]ChatAttachment"}), withResp(`202 accepted`)),
	ep("POST", "/api/chat/upload", "chat", true, "Upload attachment files for task or conversation chat", withResp(`{"attachments": []ChatAttachment}`)),
	ep("GET", "/api/tasks/{id}/chat/status", "chat", false, "Check whether a task's main-agent chat is busy", withResp(`{"running": bool}`)),
	ep("POST", "/api/tasks/{id}/chat/stop", "chat", true, "Stop a running task main-agent chat turn", withResp(`{"status": "stopping"}`)),

	ep("GET", "/api/conversations", "chat", false, "List /chat conversations (kind='chat', excludes /master)", withResp(`{"conversations": []Conversation}`)),
	ep("POST", "/api/conversations", "chat", true, "Create a new /chat conversation bound to an agent_key", withBody(map[string]any{"agent_key": "string", "title": "optional string", "llm_profile_id": "optional int64"}), withResp(`Conversation JSON`)),
	ep("POST", "/api/conversations/delete/batch", "chat", true, "Batch delete /chat conversations", withBody(map[string]any{"ids": "[]int64"}), withResp(`{"items": []conversationDeleteItem}`)),
	ep("PATCH", "/api/conversations/{id}", "chat", true, "Rename or pin/unpin a conversation", withBody(map[string]any{"title": "optional string", "pinned": "optional bool"}), withResp(`Conversation JSON`)),
	ep("PATCH", "/api/conversations/{id}/profile", "chat", true, "Set or clear a conversation's LLM profile override", withBody(map[string]any{"llm_profile_id": "int64|null"}), withResp(`{"ok": true}`)),
	ep("DELETE", "/api/conversations/{id}", "chat", true, "Drain active run and delete a conversation", withResp(`{"deleted": int64}`)),
	ep("GET", "/api/conversations/{id}/messages", "chat", false, "Fetch incremental (?since=) or reverse-paged (?before=) conversation steps", withResp(`{"items": []Activity, "cursor": int64, "running": bool, "hasMore": bool}`)),
	ep("POST", "/api/conversations/{id}/messages", "chat", true, "Send a prompt to a conversation", withBody(map[string]any{"message": "string", "attachments": "[]ChatAttachment"}), withResp(`202 accepted`)),
	ep("POST", "/api/conversations/{id}/stop", "chat", true, "Stop a running conversation turn", withResp(`{"status": "stopping"}`)),
	ep("GET", "/api/conversations/{id}/messages/{seq}", "chat", false, "Get full detail text for one conversation activity step", withResp(`{"detail": string}`)),
	ep("GET", "/api/conversations/{id}/context", "chat", false, "Get conversation context budget and effective resolved LLM metadata", withResp(`ContextView & effective_llm JSON`)),

	ep("GET", "/api/conversations/{id}/side-questions", "side_questions", false, "List side-question (/btw) history and context snapshot for a conversation", withResp(`{"items": []Exchange, "current": Exchange|null, "snapshot": object}`)),
	ep("POST", "/api/conversations/{id}/side-questions", "side_questions", true, "Ask a side-question (/btw) on a conversation", withBody(map[string]any{"question": "string", "client_request_id": "string"}), withResp(`202 Exchange`)),
	ep("DELETE", "/api/conversations/{id}/side-questions", "side_questions", true, "Clear side-question history for a conversation", withResp(`{"cleared": true}`)),
	ep("GET", "/api/tasks/{id}/chat/side-questions", "side_questions", false, "List side-question (/btw) history for task main-agent chat", withResp(`{"items": []Exchange, "current": Exchange|null, "snapshot": object}`)),
	ep("POST", "/api/tasks/{id}/chat/side-questions", "side_questions", true, "Ask a side-question (/btw) on task main-agent chat", withBody(map[string]any{"question": "string", "client_request_id": "string"}), withResp(`202 Exchange`)),
	ep("DELETE", "/api/tasks/{id}/chat/side-questions", "side_questions", true, "Clear side-question history for task main-agent chat", withResp(`{"cleared": true}`)),
	ep("GET", "/api/tasks/{id}/intents/{iid}/side-questions", "side_questions", false, "List side-question (/btw) history for a worker intent", withResp(`{"items": []Exchange, "current": Exchange|null, "snapshot": object}`)),
	ep("POST", "/api/tasks/{id}/intents/{iid}/side-questions", "side_questions", true, "Ask a side-question (/btw) on a worker intent", withBody(map[string]any{"question": "string", "client_request_id": "string"}), withResp(`202 Exchange`)),
	ep("DELETE", "/api/tasks/{id}/intents/{iid}/side-questions", "side_questions", true, "Clear side-question history for a worker intent", withResp(`{"cleared": true}`)),
	ep("GET", "/api/side-questions/{requestID}/events", "side_questions", false, "SSE stream for side-question answer snapshots", withResp("text/event-stream")),
	ep("POST", "/api/side-questions/{requestID}/cancel", "side_questions", true, "Cancel an in-flight side-question request", withResp(`{"cancelled": true}`)),

	// ---- Agents, Prompts, Triggers & Visibility ----
	ep("GET", "/api/agents", "agents", false, "List all built-in and custom agents with binding counts", withResp(`{"agents": []Agent}`)),
	ep("POST", "/api/agents", "agents", true, "Create a custom conversational agent", withBody(map[string]any{"key": "string", "name": "string", "description": "string"}), withResp(`Agent JSON`)),
	ep("GET", "/api/agents/{key}", "agents", false, "Get full agent detail including current prompt and bindings", withResp(`AgentDetail JSON`)),
	ep("PATCH", "/api/agents/{key}", "agents", true, "Update custom agent name/description", withBody(map[string]any{"name": "string", "description": "string"}), withResp(`{"ok": true}`)),
	ep("DELETE", "/api/agents/{key}", "agents", true, "Delete a custom agent", withResp(`{"deleted": string}`)),
	ep("PUT", "/api/agents/{key}/config", "agents", true, "Update agent LLM profile, OpenRouter override, max_turns, run_seconds, web_search, interactive_shell, and trigger policy", withBody(map[string]any{"llm_profile_id": "int64|null", "openrouter_override": "optional OpenRouterOverride|null", "max_turns": "int", "run_seconds": "int", "web_search": "bool", "interactive_shell": "bool", "trigger_run_mode": "serial|parallel", "trigger_merge_mode": "by_task|all|none", "trigger_max_parallel": "int"}), withResp(`{"ok": true, "openrouter_override": OpenRouterOverride|null}`)),
	ep("PUT", "/api/agents/{key}/prompt", "agents", true, "Save a new version of an agent's system prompt", withBody(map[string]any{"template": "string", "note": "string"}), withResp(`{"version": int}`)),
	ep("POST", "/api/agents/{key}/prompt/reset", "agents", true, "Reset a built-in agent's prompt to its code default", withResp(`{"version": int}`)),
	ep("PUT", "/api/agents/{key}/wrapup", "agents", true, "Configure an agent's settlement wrap-up prompt and turn budget", withBody(map[string]any{"prompt": "string", "max_turns": "optional int"}), withResp(`{"ok": true}`)),
	ep("POST", "/api/agents/{key}/wrapup/reset", "agents", true, "Reset an agent's settlement wrap-up prompt to default", withResp(`{"ok": true}`)),
	ep("PUT", "/api/agents/{key}/wrapup/task-timeout", "agents", true, "Configure task-timeout wrap-up prompt and turns", withBody(map[string]any{"prompt": "string", "max_turns": "optional int"}), withResp(`{"ok": true}`)),
	ep("POST", "/api/agents/{key}/wrapup/task-timeout/reset", "agents", true, "Reset task-timeout wrap-up prompt to default", withResp(`{"ok": true}`)),
	ep("GET", "/api/agents/{key}/triggers", "agents", false, "List scheduled/event triggers for an agent", withResp(`{"triggers": []AgentTrigger}`)),
	ep("POST", "/api/agents/{key}/triggers", "agents", true, "Create a trigger for an agent", withBody(map[string]any{"enabled": "bool", "interval_sec": "int", "on_finding": "bool", "on_goal_met": "bool", "on_task_timeout": "bool", "on_tool_call": "bool", "on_task_create": "bool"}), withResp(`AgentTrigger JSON`)),
	ep("PATCH", "/api/triggers/{id}", "agents", true, "Update an existing trigger", withResp(`AgentTrigger JSON`)),
	ep("DELETE", "/api/triggers/{id}", "agents", true, "Delete a trigger", withResp(`{"deleted": int64}`)),
	ep("GET", "/api/agents/{key}/prompts", "agents", false, "List prompt version history for an agent", withResp(`{"versions": []PromptVersion}`)),
	ep("GET", "/api/agents/{key}/variables", "agents", false, "List allowed template variables for an agent", withResp(`{"variables": []PromptVar}`)),
	ep("POST", "/api/agents/{key}/prompt/preview", "agents", false, "Render a prompt template with sample variables", withBody(map[string]any{"template": "string", "sample": "map[string]string"}), withResp(`{"rendered": string, "error": string}`)),
	ep("GET", "/api/agents/{key}/visibility", "agents", false, "Get MCP and skill visibility for an agent", withResp(`{"mcp": []int64, "skill": []string}`)),
	ep("PUT", "/api/agents/{key}/visibility", "agents", true, "Set MCP and skill visibility for an agent", withBody(map[string]any{"mcp": "[]int64", "skill": "[]string"}), withResp(`{"ok": true}`)),

	// ---- Tools, MCP, Skills, Sync & Visibility ----
	ep("GET", "/api/tools", "tools", false, "List built-in and custom tools with schemas, bindings, and call counts", withResp(`{"tools": []Tool}`)),
	ep("PUT", "/api/tools/{key}", "tools", true, "Update a tool's description, schema defaults, bindings, and enabled state", withBody(map[string]any{"description": "string", "schema": "object", "agents": "[]string", "enabled": "bool"}), withResp(`{"ok": true}`)),
	ep("POST", "/api/tools/custom", "tools", true, "Create a custom shell/command/script/http tool", withBody(map[string]any{"key": "string", "description": "string", "kind": "shell|command|script|http", "exec": "object", "schema": "object", "agents": "[]string", "deferred": "bool", "enabled": "bool"}), withResp(`Tool JSON`)),
	ep("POST", "/api/tools/custom/test", "tools", false, "Execute a dry-run test of a custom tool", withResp(`test output JSON`)),
	ep("PUT", "/api/tools/custom/{key}", "tools", true, "Update an existing custom tool", withResp(`Tool JSON`)),
	ep("DELETE", "/api/tools/custom/{key}", "tools", true, "Delete a custom tool", withResp(`{"deleted": string}`)),
	ep("POST", "/api/tools/{key}/reset", "tools", true, "Reset a built-in tool to code defaults", withResp(`{"ok": true}`)),
	ep("GET", "/api/tools/host/status", "tools", false, "Get BlackArch/host tool discovery index status", withResp(`HostToolsStatus JSON`)),
	ep("POST", "/api/tools/host/refresh", "tools", true, "Refresh host tool discovery index", withResp(`HostToolsStatus JSON`)),

	ep("GET", "/api/mcp", "mcp", false, "List configured MCP servers", withResp(`{"servers": []MCPServer}`)),
	ep("POST", "/api/mcp", "mcp", true, "Create or update an MCP server", withBody(map[string]any{"id": "optional int64", "name": "string", "transport": "stdio|http|sse", "command": "string", "args": "[]string", "env": "object", "url": "string", "enabled": "bool", "insecure": "bool"}), withResp(`{"id": int64}`)),
	ep("DELETE", "/api/mcp/{id}", "mcp", true, "Delete an MCP server", withResp(`{"deleted": int64}`)),
	ep("GET", "/api/mcp/{id}/tools", "mcp", false, "List cached tools for an MCP server", withResp(`{"tools": []MCPTool}`)),
	ep("POST", "/api/mcp/{id}/refresh", "mcp", true, "Re-discover tools from an MCP server", withResp(`{"tools": []MCPTool}`)),

	ep("GET", "/api/sync/scopesentry/status", "sync", false, "Get ScopeSentry datasource configuration status", withResp(`status JSON`)),
	ep("POST", "/api/sync/scopesentry/datasource", "sync", true, "Configure ScopeSentry datasource connection", withResp(`{"ok": true}`)),
	ep("GET", "/api/sync/scopesentry/projects", "sync", false, "List projects from ScopeSentry", withResp(`[]SSProject`)),
	ep("GET", "/api/sync/scopesentry/tasks", "sync", false, "List tasks from ScopeSentry", withResp(`[]SSTask`)),
	ep("POST", "/api/sync/scopesentry/sync", "sync", true, "Run ScopeSentry asset synchronization", withResp(`sync result JSON`)),

	ep("GET", "/api/skills", "skills", false, "List filesystem skills in skillDir", withResp(`{"skills": []SkillItem}`)),
	ep("POST", "/api/skills", "skills", true, "Create a new skill directory with SKILL.md", withBody(map[string]any{"name": "string", "description": "string", "instructions": "string"}), withResp(`SkillItem JSON`)),
	ep("POST", "/api/skills/upload", "skills", true, "Upload a zipped skill archive", withResp(`SkillItem JSON`)),
	ep("DELETE", "/api/skills/{name}", "skills", true, "Delete a skill directory", withResp(`{"deleted": string}`)),
	ep("GET", "/api/skills/missing", "skills", false, "List missing skill names requested by agents", withResp(`{"missing": []MissingSkill}`)),
	ep("GET", "/api/skills/{name}/usage", "skills", false, "List recent usage records for one skill", withResp(`{"calls": []SkillCall}`)),
	ep("PUT", "/api/skills/{name}/meta", "skills", true, "Update skill metadata", withResp(`{"ok": true}`)),
	ep("POST", "/api/skills/{name}/dirs", "skills", true, "Create a subdirectory inside a skill", withResp(`{"ok": true}`)),
	ep("GET", "/api/skills/{name}/files", "skills", false, "List files inside a skill directory", withResp(`{"files": []string}`)),
	ep("GET", "/api/skills/{name}/files/{file...}", "skills", false, "Read a file inside a skill directory", withResp(`{"content": string}`)),
	ep("PUT", "/api/skills/{name}/files/{file...}", "skills", true, "Write a file inside a skill directory", withBody(map[string]any{"content": "string"}), withResp(`{"ok": true}`)),
	ep("DELETE", "/api/skills/{name}/files/{file...}", "skills", true, "Delete a file inside a skill directory", withResp(`{"ok": true}`)),
	ep("GET", "/api/visibility/{kind}/{id}", "visibility", false, "Get agent visibility list for an MCP resource", withResp(`{"agents": []string}`)),
	ep("POST", "/api/visibility/toggle", "visibility", true, "Toggle agent visibility for an MCP resource", withResp(`{"ok": true}`)),
	ep("GET", "/api/visibility/skill/{name}", "visibility", false, "Get agent visibility list for a skill", withResp(`{"agents": []string}`)),
	ep("POST", "/api/visibility/skill/toggle", "visibility", true, "Toggle agent visibility for a skill", withResp(`{"ok": true}`)),

	// ---- LLM Profiles & Pool ----
	ep("GET", "/api/llm/profiles", "llm", false, "List all configured LLM profiles (API keys masked)", withResp(`{"profiles": []LLMProfile}`)),
	ep("POST", "/api/llm/profiles", "llm", true, "Create or update an LLM profile", withBody(map[string]any{"id": "optional int64", "name": "string", "format": "openai|openai-responses|anthropic|ollama|opencode-sdk", "model": "string", "base_url": "string", "api_key": "string", "pool_priority": "int", "provider_routing": "optional ProviderRouting", "provider_models": "optional []string", "transforms": "optional []string", "reasoning_max_tokens": "optional int", "reasoning_exclude": "optional bool"}), withResp(`LLMProfile JSON`)),
	ep("DELETE", "/api/llm/profiles/{id}", "llm", true, "Delete a non-active LLM profile", withResp(`{"deleted": int64}`)),
	ep("POST", "/api/llm/profiles/active", "llm", true, "Set the globally active LLM profile and optionally unbind conflicting agent pins", withBody(map[string]any{"id": "int64", "unbind_agents": "optional bool", "unbind_agent_keys": "optional []string"}), withResp(`{"ok": true, "unbound_agents": int64}`)),
	ep("GET", "/api/llm/retry-policy", "llm", false, "Get global LLM retry and circuit-breaker policy", withResp(`LLMRetryPolicy JSON`)),
	ep("POST", "/api/llm/retry-policy", "llm", true, "Update global LLM retry and circuit-breaker policy", withBody(map[string]any{"stream_attempts": "int", "stream_interval_ms": "int"}), withResp(`LLMRetryPolicy JSON`)),
	ep("GET", "/api/llm/pool", "llm", false, "Inspect LLM failover pool order and circuit-breaker health", withResp(`LLMPoolStatus JSON`)),
	ep("POST", "/api/llm/pool/reset", "llm", true, "Reset circuit-breaker state for one or all LLM profiles", withBody(map[string]any{"id": "0 for all, or int64"}), withResp(`LLMPoolStatus JSON`)),
	ep("POST", "/api/llm/models", "llm", false, "Fetch available model IDs from a provider endpoint (includes rich metadata for Ollama and OpenRouter)", withBody(map[string]any{"provider": "string", "base_url": "string", "api_key": "string", "profile_id": "optional int64"}), withResp(`{"ok": bool, "models": []string, "model_details": []LLMModelDetail}`)),
	ep("POST", "/api/llm/openrouter/key-info", "llm", false, "Validate an OpenRouter API key and inspect credits, usage, rate limit, and tier metadata", withBody(map[string]any{"api_key": "string", "base_url": "optional string", "proxy": "optional string", "profile_id": "optional int64"}), withResp(`{"ok": bool, "label": string, "usage": float, "usage_daily": float, "usage_weekly": float, "usage_monthly": float, "limit": float, "limit_remaining": float, "rate_limit": object, "credits": object, "is_free_tier": bool, "is_provisioning_key": bool}`)),
	ep("POST", "/api/llm/openrouter/endpoints", "llm", false, "List live OpenRouter upstream providers hosting a model sorted cheapest first", withBody(map[string]any{"model": "author/slug", "api_key": "optional string", "base_url": "optional string", "proxy": "optional string", "profile_id": "optional int64"}), withResp(`{"ok": bool, "model": string, "endpoints": []OpenRouterEndpoint}`)),

	// ---- Intercept Rules, Approvals & Judge ----
	ep("GET", "/api/intercept/rules", "intercept", false, "List global command/tool interception rules", withResp(`{"rules": []InterceptRule}`)),
	ep("POST", "/api/intercept/rules", "intercept", true, "Create a global command/tool interception rule", withBody(map[string]any{"name": "string", "enabled": "bool", "priority": "int", "match_target": "tool_name|tool_input", "match_type": "string|regex", "pattern": "string", "action": "allow|deny|ask", "message": "string"}), withResp(`InterceptRule JSON`)),
	ep("PUT", "/api/intercept/rules/{id}", "intercept", true, "Update a global interception rule", withResp(`InterceptRule JSON`)),
	ep("DELETE", "/api/intercept/rules/{id}", "intercept", true, "Delete a global interception rule", withResp(`{"deleted": bool}`)),
	ep("POST", "/api/intercept/rules/{id}/toggle", "intercept", true, "Enable or disable a global interception rule", withBody(map[string]any{"enabled": "bool"}), withResp(`{"ok": bool, "enabled": bool}`)),
	ep("GET", "/api/asset-intercept/rules", "intercept", false, "List global asset interception rules", withResp(`{"rules": []AssetInterceptRule}`)),
	ep("POST", "/api/asset-intercept/rules", "intercept", true, "Create a global asset interception rule", withResp(`AssetInterceptRule JSON`)),
	ep("PUT", "/api/asset-intercept/rules/{id}", "intercept", true, "Update a global asset interception rule", withResp(`AssetInterceptRule JSON`)),
	ep("DELETE", "/api/asset-intercept/rules/{id}", "intercept", true, "Delete a global asset interception rule", withResp(`{"deleted": bool}`)),
	ep("POST", "/api/asset-intercept/rules/{id}/toggle", "intercept", true, "Toggle a global asset interception rule", withBody(map[string]any{"enabled": "bool"}), withResp(`{"ok": bool, "enabled": bool}`)),
	ep("GET", "/api/intercept/pending", "intercept", false, "List pending tool approval requests", withResp(`{"items": []InterceptPending}`)),
	ep("GET", "/api/intercept/pending/{id}", "intercept", false, "Get one pending tool approval request", withResp(`InterceptPending JSON`)),
	ep("POST", "/api/intercept/pending/{id}/decide", "intercept", true, "Approve or deny a pending tool interception request", withBody(map[string]any{"decision": "allow|deny", "reason": "optional string"}), withResp(`{"ok": bool}`)),
	ep("GET", "/api/intercept/history", "intercept", false, "Paginated history of intercepted tool executions", withResp(`{"items": []InterceptApprovalRow, "total": int}`)),
	ep("GET", "/api/intercept/export", "intercept", false, "Export interception approval history", withQuery(map[string]any{"format": "csv|json"}), withResp("file download")),
	ep("GET", "/api/intercept/history/{id}", "intercept", false, "Get detail of one intercepted tool approval", withResp(`InterceptDetail JSON`)),
	ep("GET", "/api/intercept/history/{id}/execution", "intercept", false, "Get original execution trace associated with an approval", withResp(`InterceptExecution JSON`)),
	ep("GET", "/api/intercept/task/{taskID}", "intercept", false, "List interception items for one task", withResp(`{"items": []InterceptApprovalRow}`)),
	ep("GET", "/api/intercept/tool-config", "intercept", false, "Get global tool names subject to interception", withResp(`{"enabled_tools": []string}`)),
	ep("PUT", "/api/intercept/tool-config", "intercept", true, "Set global tool names subject to interception", withBody(map[string]any{"enabled_tools": "[]string"}), withResp(`{"ok": true}`)),
	ep("GET", "/api/intercept/judge", "intercept", false, "Get LLM fallback judge configuration for interception", withResp(`JudgeConfig JSON`)),
	ep("PUT", "/api/intercept/judge", "intercept", true, "Update LLM fallback judge configuration for interception", withBody(map[string]any{"enabled": "bool", "llm_profile_id": "int64|null"}), withResp(`{"ok": true}`)),
	ep("GET", "/api/intercept/judge/usage", "intercept", false, "Get daily token usage for the interception judge", withQuery(map[string]any{"days": "int"}), withResp(`JudgeUsage JSON`)),
}

func tokenizeCatalogQuery(q string) []string {
	parts := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(q)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	seen := make(map[string]bool, len(parts))
	tokens := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		tokens = append(tokens, p)
	}
	return tokens
}

func catalogHaystack(spec APIEndpointSpec) string {
	var b strings.Builder
	b.WriteString(spec.Method)
	b.WriteByte(' ')
	b.WriteString(spec.Path)
	b.WriteByte(' ')
	b.WriteString(spec.Category)
	b.WriteByte(' ')
	b.WriteString(spec.Summary)
	if spec.Description != "" {
		b.WriteByte(' ')
		b.WriteString(spec.Description)
	}
	if spec.QuerySchema != nil {
		if raw, err := json.Marshal(spec.QuerySchema); err == nil {
			b.WriteByte(' ')
			b.Write(raw)
		}
	}
	if spec.BodySchema != nil {
		if raw, err := json.Marshal(spec.BodySchema); err == nil {
			b.WriteByte(' ')
			b.Write(raw)
		}
	}
	if spec.ResponseSummary != "" {
		b.WriteByte(' ')
		b.WriteString(spec.ResponseSummary)
	}
	return strings.ToLower(b.String())
}

// FilterAPICatalog filters MasterAPICatalog by optional category, method, and multi-token keyword query.
func FilterAPICatalog(category, method, query string) []APIEndpointSpec {
	cat := strings.ToLower(strings.TrimSpace(category))
	meth := strings.ToUpper(strings.TrimSpace(method))
	q := strings.ToLower(strings.TrimSpace(query))
	tokens := tokenizeCatalogQuery(q)

	type scoredSpec struct {
		spec      APIEndpointSpec
		idx       int
		matched   int
		exactSub  bool
	}
	allMatched := make([]scoredSpec, 0, len(MasterAPICatalog))
	partial := make([]scoredSpec, 0)
	unfiltered := make([]APIEndpointSpec, 0, len(MasterAPICatalog))

	for idx, spec := range MasterAPICatalog {
		if cat != "" && strings.ToLower(spec.Category) != cat {
			continue
		}
		if meth != "" && strings.ToUpper(spec.Method) != meth {
			continue
		}
		if q == "" {
			unfiltered = append(unfiltered, spec)
			continue
		}
		hay := catalogHaystack(spec)
		if len(tokens) == 0 {
			if strings.Contains(hay, q) {
				unfiltered = append(unfiltered, spec)
			}
			continue
		}
		matched := 0
		for _, tok := range tokens {
			if strings.Contains(hay, tok) {
				matched++
			}
		}
		if matched == 0 {
			continue
		}
		item := scoredSpec{
			spec:     spec,
			idx:      idx,
			matched:  matched,
			exactSub: strings.Contains(hay, q),
		}
		if matched == len(tokens) {
			allMatched = append(allMatched, item)
		} else {
			partial = append(partial, item)
		}
	}

	if q == "" || len(tokens) == 0 {
		return unfiltered
	}
	chosen := allMatched
	if len(chosen) == 0 {
		chosen = partial
	}
	sort.SliceStable(chosen, func(i, j int) bool {
		if chosen[i].matched != chosen[j].matched {
			return chosen[i].matched > chosen[j].matched
		}
		if chosen[i].exactSub != chosen[j].exactSub {
			return chosen[i].exactSub
		}
		return chosen[i].idx < chosen[j].idx
	})
	out := make([]APIEndpointSpec, len(chosen))
	for i, item := range chosen {
		out[i] = item.spec
	}
	return out
}
