package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aozerbe/latticeops/locale"
)

// Task is a row in the task registry (1:1 with an exploration).
type Task struct {
	ID            int64      `json:"id"`
	Name          string     `json:"name"` // Optional task name; empty means unnamed.
	CategoryID    *int64     `json:"category_id,omitempty"`
	CategoryName  string     `json:"category_name,omitempty"`
	Pinned        bool       `json:"pinned"`
	PinnedAt      *time.Time `json:"pinned_at,omitempty"`
	Description   string     `json:"description"`
	Goal          string     `json:"goal"`
	ExplorationID int64      `json:"exploration_id"`
	Status        string     `json:"status"`
	Paused        bool       `json:"paused"`
	Queued        bool       `json:"queued"`
	QueuedAt      *time.Time `json:"queued_at,omitempty"`
	QueueMode     string     `json:"queue_mode,omitempty"`
	LLMProfileID  *int64     `json:"llm_profile_id,omitempty"`
	// Task-level ordered LLM chain. LLMProfileID remains the compatibility alias
	// for ActiveLLMProfileID while older API clients still send one profile id.
	LLMProfileIDs      []int64             `json:"llm_profile_ids,omitempty"`
	ActiveLLMProfileID *int64              `json:"active_llm_profile_id,omitempty"`
	OpenRouterOverride *OpenRouterOverride `json:"openrouter_override,omitempty"`
	LLMChainRevision   int64               `json:"-"`
	LLMFailoverState   string     `json:"llm_failover_state,omitempty"`
	LLMFailoverReason  string     `json:"llm_failover_reason,omitempty"`
	SourceTaskIDs      []int64    `json:"source_task_ids,omitempty"`
	CompanyIDs         []int64    `json:"company_ids,omitempty"`
	ParentRef          string     `json:"parent_ref,omitempty"` // Parent task ID from orchestration spawn; nil means top-level.
	CreatedAt          time.Time  `json:"created_at"`
	CompletedAt        *time.Time `json:"completed_at,omitempty"` // Time of entering done/failed/timeout; nil for nonterminal tasks.
	// Task-level timeout; see the task-timeout and settlement design.
	TimeoutSeconds int        `json:"timeout_seconds"`        // 0 means unlimited.
	FirstRunAt     *time.Time `json:"first_run_at,omitempty"` // First actual start time, distinct from created_at; nil means never started.
	DeadlineAt     *time.Time `json:"deadline_at,omitempty"`  // first_run_at + timeout_seconds; nil means unlimited or not started.
	// Planner heartbeat in seconds: trigger after this interval from the last plan end/task start if nothing else triggers.
	// Minimum/default=300 (5min); CreateTask raises lower values to 300. See docs/planner-trigger-impl-plan.md.
	PlanHeartbeatSeconds int `json:"plan_heartbeat_seconds"`
	// CoverageEnabled controls asset coverage (default true). When false, do not compute/display coverage,
	// auto-accumulate task_scope(source=auto), expose add_task_scope/list_untested_assets to agents,
	// or inject the coverage block into the situation (scope remains). Company links
	// (task_scope kind=company) are independent and never affected. See db/task_scope.go.
	CoverageEnabled bool   `json:"coverage_enabled"`
	TaskKind        string `json:"task_kind"`
	SourceDir       string `json:"source_dir"`
}

const (
	TaskKindPentest            = "pentest"
	TaskKindReverseEngineering = "reverse_engineering"
	TaskKindSourceAudit        = "source_audit"
	TaskKindGeneral            = "general"
)

// TaskDeleteResult reports optional related-data cleanup performed in the same
// transaction as the task/exploration delete.
type TaskDeleteResult struct {
	AssetsDeleted     int64
	AssetsDetached    int64
	FindingsDeleted   int64
	LLMRecordsDeleted int64
}

// TaskDeletePreparation is produced inside the PostgreSQL deletion transaction
// after asset and anchor writers have been excluded. Prepare callbacks may use
// TrafficHosts to stage an external traffic deletion before PostgreSQL commits.
type TaskDeletePreparation struct {
	ExplorationID int64
	TrafficHosts  []string
}

// IsTerminal reports whether a task status is a terminal (finished) state.
// Single source of truth replacing scattered hardcoded done/failed checks.
func IsTerminal(status string) bool {
	return status == "done" || status == "failed" || status == "timeout"
}

// CreateTask creates an exploration + task in one transaction and returns the task.
// timeoutSeconds is the task-level wall-clock budget (0 = unlimited); deadline_at is
// stamped later at first real run (see engine), not here.
// MinPlanHeartbeatSeconds is the planner heartbeat minimum and default: 10 minutes.
// Raise lower values, including omitted zero, negatives, and misconfigured small values, to 10 minutes to protect the planner.
const MinPlanHeartbeatSeconds = 600

// MaxTaskSourceCount bounds the amount of live inherited context one task can
// pull into every planner/main-agent prompt. Inheritance is intentionally direct
// only; keeping the fan-in bounded also prevents a single create request from
// multiplying graph and asset-context queries without limit.
const MaxTaskSourceCount = 8

// MaxTaskCompanyCount bounds the number of company asset scopes attached to a
// task. Company scopes are prompt context, and their currently attributed
// assets are snapshotted into the task at creation time.
const MaxTaskCompanyCount = 32

const taskCompanyAssetSource = "company"

var (
	ErrTaskCompanyIDsInvalid = locale.NewError("invalid task company ids")
	ErrTaskCompanyNotFound   = locale.NewError("task company not found")
	ErrTaskKindInvalid       = errors.New("invalid task_kind")
	ErrSourceDirInvalid      = errors.New("invalid source_dir")
	ErrConstraintInvalid     = errors.New("invalid task constraint")
	ErrTaskScopeInvalid      = errors.New("invalid task scope")
)

// NormalizeTaskKind validates and defaults a task_kind value.
func NormalizeTaskKind(kind string) (string, error) {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		return TaskKindPentest, nil
	}
	switch k {
	case TaskKindPentest, TaskKindReverseEngineering, TaskKindSourceAudit, TaskKindGeneral:
		return k, nil
	default:
		return "", fmt.Errorf("%w: %q (must be pentest, reverse_engineering, source_audit, or general)", ErrTaskKindInvalid, kind)
	}
}

// NormalizeTaskSourceDir validates a workspace-relative source_dir path.
func NormalizeTaskSourceDir(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.Contains(trimmed, "\\") || strings.ContainsRune(trimmed, 0) {
		return "", fmt.Errorf("%w: invalid path characters", ErrSourceDirInvalid)
	}
	if strings.HasPrefix(trimmed, "/") || filepath.IsAbs(trimmed) {
		return "", fmt.Errorf("%w: source_dir must be workspace-relative", ErrSourceDirInvalid)
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: path traversal is not allowed", ErrSourceDirInvalid)
		}
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." {
		return "", nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("%w: path traversal is not allowed", ErrSourceDirInvalid)
	}
	return cleaned, nil
}

// TaskConstraintInput represents an initial operator constraint passed at task creation.
// Both "kind" and "type" are accepted as polarity aliases ("allow" | "deny").
// Plain JSON strings (defaulting to kind="deny") and objects using "summary" as
// an alias for "text" are also accepted.
type TaskConstraintInput struct {
	Kind    string `json:"kind"`
	Type    string `json:"type"`
	Text    string `json:"text"`
	Summary string `json:"summary"`
}

func (c *TaskConstraintInput) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if strings.HasPrefix(trimmed, "\"") {
		var raw string
		if err := json.Unmarshal(data, &raw); err != nil {
			return err
		}
		c.Kind = "deny"
		c.Text = raw
		return nil
	}
	type alias TaskConstraintInput
	var obj alias
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	*c = TaskConstraintInput(obj)
	if strings.TrimSpace(c.Text) == "" && strings.TrimSpace(c.Summary) != "" {
		c.Text = c.Summary
	}
	return nil
}

// TaskScopeInput represents an initial task scope entry passed at task creation.
// It accepts either a plain string (domain, IP, CIDR, URL, or keyword) or a structured object.
type TaskScopeInput struct {
	Kind      string `json:"kind"`
	Value     string `json:"value"`
	Domain    string `json:"domain"`
	Net       string `json:"net"`
	CompanyID *int64 `json:"company_id,omitempty"`
	Reason    string `json:"reason"`
	Raw       string `json:"-"`
}

func (s *TaskScopeInput) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if strings.HasPrefix(trimmed, "\"") {
		var raw string
		if err := json.Unmarshal(data, &raw); err != nil {
			return err
		}
		s.Raw = raw
		s.Value = raw
		return nil
	}
	type alias TaskScopeInput
	var obj alias
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	*s = TaskScopeInput(obj)
	return nil
}

// NormalizeTaskCompanyIDs validates IDs and removes duplicates while retaining
// the user's first-seen order.
func NormalizeTaskCompanyIDs(ids []int64) ([]int64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	seen := make(map[int64]struct{}, min(len(ids), MaxTaskCompanyCount))
	normalized := make([]int64, 0, min(len(ids), MaxTaskCompanyCount))
	for _, id := range ids {
		if id <= 0 {
			return nil, locale.Errorf("%w: company id must be positive", ErrTaskCompanyIDsInvalid)
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		normalized = append(normalized, id)
		if len(normalized) > MaxTaskCompanyCount {
			return nil, locale.Errorf("%w: got more than %d unique companies", ErrTaskCompanyIDsInvalid, MaxTaskCompanyCount)
		}
	}
	return normalized, nil
}

func normalizeHeartbeat(sec int) int {
	if sec < MinPlanHeartbeatSeconds {
		return MinPlanHeartbeatSeconds
	}
	return sec
}

func (d *DB) CreateTask(description, goal string, llmProfileID *int64, timeoutSeconds, planHeartbeatSeconds int) (*Task, error) {
	var ids []int64
	if llmProfileID != nil {
		ids = []int64{*llmProfileID}
	}
	return d.CreateTaskWithOptions(description, goal, TaskCreateOptions{
		LLMProfileIDs: ids, TimeoutSeconds: timeoutSeconds, PlanHeartbeatSeconds: planHeartbeatSeconds,
	})
}

// TaskCreateOptions contains the task data that must be committed atomically
// with the task/exploration row.
type TaskCreateOptions struct {
	// Language is persisted atomically in the existing settings table; empty preserves legacy callers.
	Language             locale.Lang
	Name                 string // Optional task name; empty means unnamed.
	CategoryID           *int64
	SourceTaskIDs        []int64
	CompanyIDs           []int64
	LLMProfileIDs        []int64
	OpenRouterOverride   *OpenRouterOverride
	TimeoutSeconds       int
	PlanHeartbeatSeconds int
	// CoverageEnabled controls asset coverage; nil defaults to true so callers unaware of the switch
	// (orchestration spawn and old APIs) preserve prior behavior. Web task creation may explicitly disable it.
	CoverageEnabled *bool
	// InterceptRules are task-level asset rules inserted into task_intercept_rules in the task-creation transaction.
	InterceptRules []TaskInterceptRuleInput
	TaskKind       string
	SourceDir      string
	Constraints    []TaskConstraintInput
	Scope          []TaskScopeInput
	// Optional policy flags mapped into initial operator task_constraints rows.
	DestructiveAllowed *bool
	ScannersAllowed    *bool
	ReviewPolicy       string
}

// CreateTaskWithOptions creates an exploration, task, direct source relations,
// and the ordered task LLM chain in one transaction.
func (d *DB) CreateTaskWithOptions(description, goal string, opts TaskCreateOptions) (*Task, error) {
	if opts.Language != "" && !locale.Supported(opts.Language) {
		return nil, locale.Errorf("language must be one of %s", locale.SupportedLanguageNames())
	}
	taskKind, err := NormalizeTaskKind(opts.TaskKind)
	if err != nil {
		return nil, err
	}
	sourceDir, err := NormalizeTaskSourceDir(opts.SourceDir)
	if err != nil {
		return nil, err
	}
	resolvedConstraints, err := buildInitialTaskConstraints(opts.Constraints, opts.DestructiveAllowed, opts.ScannersAllowed, opts.ReviewPolicy)
	if err != nil {
		return nil, err
	}
	if len(opts.SourceTaskIDs) > MaxTaskSourceCount {
		return nil, locale.Errorf("too many source tasks: got %d, maximum is %d", len(opts.SourceTaskIDs), MaxTaskSourceCount)
	}
	companyIDs, err := NormalizeTaskCompanyIDs(opts.CompanyIDs)
	if err != nil {
		return nil, err
	}
	opts.CompanyIDs = companyIDs
	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var expID int64
	if err := tx.QueryRow(`INSERT INTO explorations(description, goal) VALUES ($1,$2) RETURNING id`, description, goal).Scan(&expID); err != nil {
		return nil, err
	}
	// origin fact: the exploration graph's root, a KindFact node (state='origin')
	// holding the original task description. Goals/intents/findings descend from
	// it, and the seeded target asset is anchored to it as lineage (the asset graph
	// is global and shared, not isolated per task). Being a fact (not a special 'begin' kind) lets every
	// intent uniformly connect to a fact node, including the first ones.
	originPayload, _ := json.Marshal(map[string]any{
		"summary":     locale.Text(opts.Language, "Task starting point: ") + description + locale.Text(opts.Language, "; objective: ") + goal,
		"description": description,
		"goal":        goal,
		"task_kind":   taskKind,
		"source_dir":  sourceDir,
	})
	if _, err := tx.Exec(`
INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin)
VALUES ($1, 'fact', $2, 0, 'origin', 'system')`, expID, string(originPayload)); err != nil {
		return nil, err
	}
	if opts.TimeoutSeconds < 0 {
		opts.TimeoutSeconds = 0
	}
	opts.PlanHeartbeatSeconds = normalizeHeartbeat(opts.PlanHeartbeatSeconds)
	coverageEnabled := taskKind == TaskKindPentest
	if opts.CoverageEnabled != nil {
		coverageEnabled = *opts.CoverageEnabled
	}
	var categoryName string
	if opts.CategoryID != nil {
		if *opts.CategoryID <= 0 {
			return nil, locale.Errorf("%w: category id must be positive", ErrTaskCategoryInvalid)
		}
		if err := tx.QueryRow(`SELECT name FROM task_categories WHERE id=$1`, *opts.CategoryID).Scan(&categoryName); err != nil {
			if err == sql.ErrNoRows {
				return nil, ErrTaskCategoryNotFound
			}
			return nil, err
		}
	}
	var active *int64
	if len(opts.LLMProfileIDs) > 0 {
		id := opts.LLMProfileIDs[0]
		active = &id
	}
	normOv := opts.OpenRouterOverride.Normalized()
	var ovArg any
	if rawOv := EncodeOpenRouterOverride(normOv); len(rawOv) > 0 {
		ovArg = string(rawOv)
	}
	t := &Task{
		Name: opts.Name, CategoryID: opts.CategoryID, CategoryName: categoryName,
		Description: description, Goal: goal, ExplorationID: expID,
		LLMProfileID: active, ActiveLLMProfileID: active,
		LLMProfileIDs:      append([]int64(nil), opts.LLMProfileIDs...),
		OpenRouterOverride: normOv,
		SourceTaskIDs:      append([]int64(nil), opts.SourceTaskIDs...),
		CompanyIDs:         append([]int64(nil), opts.CompanyIDs...),
		TimeoutSeconds:     opts.TimeoutSeconds, PlanHeartbeatSeconds: opts.PlanHeartbeatSeconds,
		CoverageEnabled: coverageEnabled,
		TaskKind:        taskKind,
		SourceDir:       sourceDir,
	}
	if err := tx.QueryRow(`
INSERT INTO tasks(name, category_id, description, goal, exploration_id, llm_profile_id, active_llm_profile_id, openrouter_override, timeout_seconds, plan_heartbeat_seconds, coverage_enabled, task_kind, source_dir)
VALUES ($1,$2,$3,$4,$5,$6,$6,$7::jsonb,$8,$9,$10,$11,$12)
RETURNING id, status, paused, created_at`, opts.Name, opts.CategoryID, description, goal, expID, active, ovArg, opts.TimeoutSeconds, opts.PlanHeartbeatSeconds, coverageEnabled, taskKind, sourceDir).Scan(&t.ID, &t.Status, &t.Paused, &t.CreatedAt); err != nil {
		return nil, err
	}
	if opts.Language != "" {
		if _, err := tx.Exec(`INSERT INTO settings(key,value) VALUES ($1,$2)`, "task_language."+strconv.FormatInt(t.ID, 10), string(opts.Language)); err != nil {
			return nil, locale.Errorf("persist task language: %w", err)
		}
	}
	if err := insertTaskRelations(tx, t.ID, opts.SourceTaskIDs); err != nil {
		return nil, err
	}
	if err := insertTaskCompanies(tx, t.ID, opts.CompanyIDs, opts.Language); err != nil {
		return nil, err
	}
	if err := insertTaskLLMProfiles(tx, t.ID, opts.LLMProfileIDs); err != nil {
		return nil, err
	}
	if err := insertTaskInterceptRules(tx, t.ID, opts.InterceptRules); err != nil {
		return nil, err
	}
	if err := insertTaskConstraints(tx, expID, resolvedConstraints); err != nil {
		return nil, err
	}
	if err := d.insertInitialTaskScopes(tx, t.ID, opts.Language, opts.Scope); err != nil {
		return nil, err
	}
	if len(opts.LLMProfileIDs) == 0 {
		t.LLMFailoverState = "default"
	} else {
		t.LLMFailoverState = "ready"
	}
	return t, tx.Commit()
}

func buildInitialTaskConstraints(inputs []TaskConstraintInput, destructiveAllowed, scannersAllowed *bool, reviewPolicy string) ([]Constraint, error) {
	out := make([]Constraint, 0, len(inputs)+3)
	for _, in := range inputs {
		kind := strings.ToLower(strings.TrimSpace(in.Kind))
		if kind == "" {
			kind = strings.ToLower(strings.TrimSpace(in.Type))
		}
		text := strings.TrimSpace(in.Text)
		if text == "" {
			text = strings.TrimSpace(in.Summary)
		}
		if kind != "allow" && kind != "deny" {
			return nil, fmt.Errorf("%w: constraint kind/type must be allow or deny (got %q)", ErrConstraintInvalid, kind)
		}
		if text == "" {
			return nil, fmt.Errorf("%w: constraint text is required", ErrConstraintInvalid)
		}
		out = append(out, Constraint{Kind: kind, Text: text, Origin: "operator"})
	}
	if destructiveAllowed != nil {
		if *destructiveAllowed {
			out = append(out, Constraint{Kind: "allow", Text: "Destructive testing actions are allowed within task scope", Origin: "operator"})
		} else {
			out = append(out, Constraint{Kind: "deny", Text: "Destructive testing or state-mutating actions are disallowed", Origin: "operator"})
		}
	}
	if scannersAllowed != nil {
		if *scannersAllowed {
			out = append(out, Constraint{Kind: "allow", Text: "Automated scanners and active enumeration tools are allowed within task scope", Origin: "operator"})
		} else {
			out = append(out, Constraint{Kind: "deny", Text: "Automated bulk scanners are disallowed; prefer targeted manual verification", Origin: "operator"})
		}
	}
	if rp := strings.TrimSpace(reviewPolicy); rp != "" {
		switch strings.ToLower(rp) {
		case "manual", "ask", "require_review", "strict", "human":
			out = append(out, Constraint{Kind: "deny", Text: "Do not execute high-impact or exploit actions without operator review (review_policy=" + rp + ")", Origin: "operator"})
		default:
			out = append(out, Constraint{Kind: "allow", Text: "Review policy: " + rp, Origin: "operator"})
		}
	}
	return out, nil
}

func insertTaskConstraints(tx *sql.Tx, expID int64, constraints []Constraint) error {
	for _, c := range constraints {
		origin := c.Origin
		if origin == "" {
			origin = "operator"
		}
		if _, err := tx.Exec(`
INSERT INTO task_constraints(exploration_id, kind, text, origin)
VALUES ($1,$2,$3,$4)`, expID, c.Kind, c.Text, origin); err != nil {
			return err
		}
	}
	return nil
}

func parseScopeEntry(in TaskScopeInput) (kind, value, reason string, err error) {
	reason = strings.TrimSpace(in.Reason)
	if reason == "" {
		reason = "Scope defined at task creation"
	}
	kind = strings.ToLower(strings.TrimSpace(in.Kind))
	value = strings.TrimSpace(in.Value)
	if value == "" {
		value = strings.TrimSpace(in.Domain)
	}
	if value == "" {
		value = strings.TrimSpace(in.Net)
	}
	if value == "" && in.CompanyID != nil && *in.CompanyID > 0 {
		value = strconv.FormatInt(*in.CompanyID, 10)
		if kind == "" {
			kind = "company"
		}
	}
	if kind != "" {
		if value == "" {
			return "", "", "", fmt.Errorf("%w: value is required for scope kind %q", ErrTaskScopeInvalid, kind)
		}
		return kind, value, reason, nil
	}
	raw := strings.TrimSpace(in.Raw)
	if raw == "" {
		raw = value
	}
	if raw == "" {
		return "", "", "", fmt.Errorf("%w: empty scope entry", ErrTaskScopeInvalid)
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		if u, uerr := url.Parse(raw); uerr == nil && u.Hostname() != "" {
			host := strings.TrimSpace(u.Hostname())
			if net.ParseIP(host) != nil {
				return "ip", host, reason, nil
			}
			d := DomainKey(host)
			if d != "" {
				if root, _ := RootDomain(d); root != "" && root == d {
					return "root_domain", d, reason, nil
				}
				return "subdomain", d, reason, nil
			}
		}
	}
	if strings.Contains(raw, "/") {
		if _, _, cerr := net.ParseCIDR(raw); cerr == nil {
			return "cidr", raw, reason, nil
		}
	}
	if host := stripHostPort(raw); net.ParseIP(host) != nil {
		return "ip", host, reason, nil
	}
	if d := DomainKey(stripHostPort(raw)); d != "" && strings.Contains(d, ".") {
		if root, _ := RootDomain(d); root != "" && root == d {
			return "root_domain", d, reason, nil
		}
		return "subdomain", d, reason, nil
	}
	return "keyword", raw, reason, nil
}

func (d *DB) insertInitialTaskScopes(tx *sql.Tx, taskID int64, lang locale.Lang, entries []TaskScopeInput) error {
	if len(entries) == 0 {
		return nil
	}
	if lang == "" {
		lang = locale.ServerDefault()
	}
	as := &AssetStore{db: d, company: d.Companies(), tx: tx}
	for _, entry := range entries {
		kind, value, reason, err := parseScopeEntry(entry)
		if err != nil {
			return err
		}
		if _, err := as.AddAgentScopeForLanguage(lang, taskID, kind, value, reason, "manual"); err != nil {
			return fmt.Errorf("%w: %v", ErrTaskScopeInvalid, err)
		}
	}
	return nil
}

// TaskWorkspaceMeta holds task_kind and source_dir for efficient DTO enrichment.
type TaskWorkspaceMeta struct {
	TaskKind  string
	SourceDir string
}

// TaskWorkspaceMetaAll returns task_kind and source_dir for all live tasks.
func (d *DB) TaskWorkspaceMetaAll() (map[int64]TaskWorkspaceMeta, error) {
	rows, err := d.Query(`SELECT id, COALESCE(NULLIF(task_kind,''),'pentest'), COALESCE(source_dir,'') FROM tasks WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]TaskWorkspaceMeta{}
	for rows.Next() {
		var id int64
		var meta TaskWorkspaceMeta
		if err := rows.Scan(&id, &meta.TaskKind, &meta.SourceDir); err != nil {
			return nil, err
		}
		out[id] = meta
	}
	return out, rows.Err()
}

func insertTaskCompanies(tx *sql.Tx, taskID int64, companyIDs []int64, lang locale.Lang) error {
	if len(companyIDs) == 0 {
		return nil
	}
	// Company scope edits rebuild assets.company_id. Serialize the creation-time
	// snapshot with those edits so the task sees one committed attribution state.
	if err := lockCompanyScopeMutation(tx); err != nil {
		return err
	}
	var inserted int
	err := tx.QueryRow(`
WITH requested(company_id, position) AS (
    SELECT company_id, position
    FROM unnest($2::bigint[]) WITH ORDINALITY AS requested(company_id, position)
), inserted AS (
    INSERT INTO task_scope(task_id, kind, company_id, source, reason)
    SELECT $1, 'company', companies.id, 'manual', $3
    FROM requested
    JOIN companies ON companies.id=requested.company_id
    ORDER BY requested.position
    RETURNING company_id
)
SELECT count(*) FROM inserted`, taskID, companyIDs, locale.Text(lang, "Company linked at task creation")).Scan(&inserted)
	if err != nil {
		return err
	}
	if inserted != len(companyIDs) {
		return locale.Errorf("%w: one or more companies do not exist", ErrTaskCompanyNotFound)
	}

	// Updating task_ids fires sync_task_asset_links, which first creates generic
	// source rows. The provenance upsert must therefore run afterwards so the
	// company name and creation-time reason remain visible to operators.
	if _, err := tx.Exec(`
UPDATE assets
SET task_ids=CASE
    WHEN $1=ANY(task_ids) THEN task_ids
    ELSE array_append(task_ids, $1)
END
WHERE company_id=ANY($2::bigint[])`, taskID, companyIDs); err != nil {
		return err
	}
	if _, err := tx.Exec(`
INSERT INTO task_asset_links(task_id, asset_id, source, source_summary)
SELECT $1, asset.id, $3, $4 || company.name
FROM assets asset
JOIN companies company ON company.id=asset.company_id
WHERE asset.company_id=ANY($2::bigint[])
  AND $1=ANY(asset.task_ids)
ON CONFLICT (task_id, asset_id) DO UPDATE
SET source=EXCLUDED.source,
    source_summary=EXCLUDED.source_summary,
    source_node_id=NULL`, taskID, companyIDs, taskCompanyAssetSource, locale.Text(lang, "Company linked at task creation: ")); err != nil {
		return err
	}
	return nil
}

func insertTaskRelations(tx *sql.Tx, taskID int64, sourceIDs []int64) error {
	seen := map[int64]bool{}
	for _, sourceID := range sourceIDs {
		if sourceID <= 0 || sourceID == taskID || seen[sourceID] {
			return locale.Errorf("invalid or duplicate source task id %d", sourceID)
		}
		seen[sourceID] = true
		res, err := tx.Exec(`INSERT INTO task_relations(task_id, source_task_id)
SELECT $1, id FROM tasks WHERE id=$2 AND deleted_at IS NULL`, taskID, sourceID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return locale.Errorf("source task %d not found", sourceID)
		}
	}
	return nil
}

func insertTaskLLMProfiles(tx *sql.Tx, taskID int64, profileIDs []int64) error {
	seen := map[int64]bool{}
	for position, profileID := range profileIDs {
		if profileID <= 0 || seen[profileID] {
			return locale.Errorf("invalid or duplicate LLM profile id %d", profileID)
		}
		seen[profileID] = true
		if _, err := tx.Exec(`INSERT INTO task_llm_profiles(task_id, profile_id, position) VALUES ($1,$2,$3)`, taskID, profileID, position); err != nil {
			return err
		}
	}
	return nil
}

const taskCols = `id, COALESCE(name,''), category_id,
COALESCE((SELECT category.name FROM task_categories category WHERE category.id=tasks.category_id),''),
description, goal, exploration_id, status, paused, queued, queued_at, COALESCE(queue_mode,''), llm_profile_id, active_llm_profile_id, COALESCE(openrouter_override,'null'::jsonb), COALESCE(parent_ref,''), pinned_at, created_at, completed_at, COALESCE(timeout_seconds,0), COALESCE(plan_heartbeat_seconds,300), COALESCE(coverage_enabled,true), COALESCE(NULLIF(task_kind,''),'pentest'), COALESCE(source_dir,''), first_run_at, deadline_at`

func scanTask(sc interface{ Scan(...any) error }) (*Task, error) {
	var t Task
	var rawOverride []byte
	if err := sc.Scan(&t.ID, &t.Name, &t.CategoryID, &t.CategoryName, &t.Description, &t.Goal, &t.ExplorationID, &t.Status, &t.Paused, &t.Queued, &t.QueuedAt, &t.QueueMode, &t.LLMProfileID, &t.ActiveLLMProfileID, &rawOverride, &t.ParentRef, &t.PinnedAt, &t.CreatedAt, &t.CompletedAt, &t.TimeoutSeconds, &t.PlanHeartbeatSeconds, &t.CoverageEnabled, &t.TaskKind, &t.SourceDir, &t.FirstRunAt, &t.DeadlineAt); err != nil {
		return nil, err
	}
	t.OpenRouterOverride = DecodeOpenRouterOverride(rawOverride)
	t.Pinned = t.PinnedAt != nil
	return &t, nil
}

// SetTaskOpenRouterOverride saves (or clears when nil/empty) a task's OpenRouter override.
func (d *DB) SetTaskOpenRouterOverride(taskID int64, ov *OpenRouterOverride) error {
	raw := EncodeOpenRouterOverride(ov)
	var arg any
	if len(raw) > 0 {
		arg = string(raw)
	}
	res, err := d.Exec(`UPDATE tasks SET openrouter_override=$2::jsonb, llm_chain_revision=llm_chain_revision+1 WHERE id=$1 AND deleted_at IS NULL`, taskID, arg)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return locale.Errorf("task %d not found", taskID)
	}
	return nil
}

// TaskOpenRouterOverrides returns all non-null task-level OpenRouter overrides keyed by task ID.
func (d *DB) TaskOpenRouterOverrides() (map[int64]*OpenRouterOverride, error) {
	rows, err := d.Query(`SELECT id, openrouter_override FROM tasks WHERE deleted_at IS NULL AND openrouter_override IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]*OpenRouterOverride{}
	for rows.Next() {
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if ov := DecodeOpenRouterOverride(raw); ov != nil {
			out[id] = ov
		}
	}
	return out, rows.Err()
}

// SetParentRef records a task's parent task ID from orchestration agent spawn_task.
func (d *DB) SetParentRef(id int64, parentRef string) error {
	_, err := d.Exec(`UPDATE tasks SET parent_ref=NULLIF($2,'') WHERE id=$1`, id, parentRef)
	return err
}

// ListTasks returns alive tasks with pinned tasks first, then newest ids.
func (d *DB) ListTasks() ([]*Task, error) {
	// BIGSERIAL IDs give stable unique order even for tasks created simultaneously.
	rows, err := d.Query(`SELECT ` + taskCols + ` FROM tasks WHERE deleted_at IS NULL
ORDER BY (pinned_at IS NOT NULL) DESC, pinned_at DESC NULLS LAST, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := d.hydrateTasksContext(out); err != nil {
		return nil, err
	}
	return out, nil
}

// TaskPatch updates task list metadata without changing execution state.
type TaskPatch struct {
	Name   *string
	Pinned *bool
}

// UpdateTask applies a partial task name/pin mutation and returns the updated row.
// Re-pinning an already pinned task preserves its original position.
func (d *DB) UpdateTask(id int64, patch TaskPatch) (*Task, error) {
	task, err := scanTask(d.QueryRow(`UPDATE tasks SET
	name = CASE WHEN $2::boolean THEN $3 ELSE name END,
	pinned_at = CASE
		WHEN $4::boolean IS NULL THEN pinned_at
		WHEN $4::boolean THEN COALESCE(pinned_at, now())
		ELSE NULL
	END
WHERE id=$1 AND deleted_at IS NULL
RETURNING `+taskCols, id, patch.Name != nil, patch.Name, patch.Pinned))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return task, nil
}

// GetTask returns one alive task (nil if not found/deleted).
func (d *DB) GetTask(id int64) (*Task, error) {
	t, err := scanTask(d.QueryRow(`SELECT `+taskCols+` FROM tasks WHERE id=$1 AND deleted_at IS NULL`, id))
	if err != nil {
		if err.Error() == "sql: no rows in result set" {
			return nil, nil
		}
		return nil, err
	}
	if err := d.hydrateTaskContext(t); err != nil {
		return nil, err
	}
	return t, nil
}

// SetPaused persists a task's paused flag.
func (d *DB) SetPaused(id int64, paused bool) error {
	_, err := d.Exec(`UPDATE tasks SET paused=$1 WHERE id=$2`, paused, id)
	return err
}

// Enqueue places a task at the tail of the persistent admission queue. Repeating
// the operation while it is already queued keeps its original FIFO position.
func (d *DB) Enqueue(id int64, mode string) error {
	if mode != "bootstrap" && mode != "resume" {
		return locale.Errorf("invalid queue mode %q", mode)
	}
	_, err := d.Exec(`UPDATE tasks
SET queued=true,
    queued_at=CASE WHEN queued THEN COALESCE(queued_at, now()) ELSE now() END,
    queue_mode=CASE
        WHEN queue_mode='bootstrap' OR $2='bootstrap' THEN 'bootstrap'
        ELSE 'resume'
    END
WHERE id=$1`, id, mode)
	return err
}

// Dequeue removes the concurrency hold. clearMode is false when a user pauses a
// queued task, preserving whether its next admission must bootstrap or resume.
func (d *DB) Dequeue(id int64, clearMode bool) error {
	_, err := d.Exec(`UPDATE tasks
SET queued=false,
    queued_at=NULL,
    queue_mode=CASE WHEN $2 THEN '' ELSE queue_mode END
WHERE id=$1`, id, clearMode)
	return err
}

// SetQueued is the compatibility helper used by older callers and tests. New
// scheduling code should use Enqueue/Dequeue so FIFO metadata is explicit.
func (d *DB) SetQueued(id int64, queued bool) error {
	if queued {
		return d.Enqueue(id, "bootstrap")
	}
	return d.Dequeue(id, true)
}

// SetStatus updates a task's lifecycle status and keeps explorations.status
// synchronized ('done'->'achieved', 'failed'/'timeout'->'failed', others->'open').
// Entering a terminal state (done/failed/timeout) stamps completed_at once
// (COALESCE keeps the first stamp stable); moving back to a non-terminal state
// clears it, so a re-run has no stale finish time.
func (d *DB) SetStatus(id int64, status string) error {
	_, err := d.Exec(`
WITH updated AS (
	UPDATE tasks
	   SET status = $1,
	       completed_at = CASE WHEN $1 IN ('done','failed','timeout') THEN COALESCE(completed_at, now()) ELSE NULL END
	 WHERE id = $2
	RETURNING exploration_id
)
UPDATE explorations e
   SET status = CASE
       WHEN $1 = 'done' THEN 'achieved'
       WHEN $1 IN ('failed','timeout') THEN 'failed'
       ELSE 'open'
   END
  FROM updated u
 WHERE e.id = u.exploration_id`, status, id)
	return err
}

// SetTerminalStatusGuarded sets a terminal status only when the task is NOT already
// terminal, so a completed↔timeout race resolves to the first writer (won=true),
// and synchronizes explorations.status atomically. Returns won=false (no error)
// when another terminal status already stuck — the caller then leaves it alone.
// Non-terminal transitions / re-run still use SetStatus.
func (d *DB) SetTerminalStatusGuarded(id int64, status string) (won bool, err error) {
	res, err := d.Exec(`
WITH updated AS (
	UPDATE tasks
	   SET status = $1,
	       completed_at = COALESCE(completed_at, now())
	 WHERE id = $2 AND status NOT IN ('done','failed','timeout')
	RETURNING exploration_id
)
UPDATE explorations e
   SET status = CASE
       WHEN $1 = 'done' THEN 'achieved'
       WHEN $1 IN ('failed','timeout') THEN 'failed'
       ELSE 'open'
   END
  FROM updated u
 WHERE e.id = u.exploration_id`, status, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// StampFirstRun records a task's first-real-run moment and computes its absolute
// deadline (= now + timeoutSeconds). Idempotent: only stamps when first_run_at is
// still NULL, so restarts / re-entries keep the original clock. timeoutSeconds<=0
// leaves deadline_at NULL (unlimited). Returns the resulting deadline (nil = unlimited/unchanged).
func (d *DB) StampFirstRun(id int64, timeoutSeconds int) (*time.Time, error) {
	var deadline *time.Time
	err := d.QueryRow(`
UPDATE tasks
   SET first_run_at = COALESCE(first_run_at, now()),
       deadline_at  = CASE
           WHEN first_run_at IS NOT NULL THEN deadline_at            -- Already stamped: preserve
           WHEN $2 > 0 THEN now() + make_interval(secs => $2)
           ELSE NULL END
 WHERE id = $1
 RETURNING deadline_at`, id, timeoutSeconds).Scan(&deadline)
	return deadline, err
}

// DeleteTask preserves the historical behavior: remove the task and its
// exploration subgraph while retaining global assets.
func (d *DB) DeleteTask(id int64) error {
	_, err := d.DeleteTaskCascade(id, false, false)
	return err
}

// DeleteTaskCascade hard-deletes a task and its exploration subgraph
// (nodes/edges/activity via ON DELETE CASCADE). Optional standalone findings and
// assets owned only by this task are deleted in the same transaction; shared
// assets are retained and only have this task id detached. deleteLLMRecords is
// optional to preserve callers of the original two-option API.
func (d *DB) DeleteTaskCascade(id int64, deleteAssets, deleteFindings bool, deleteLLMRecords ...bool) (TaskDeleteResult, error) {
	deleteRecords := len(deleteLLMRecords) > 0 && deleteLLMRecords[0]
	return d.DeleteTaskCascadePrepared(id, deleteAssets, deleteFindings, deleteRecords, nil)
}

// DeleteTaskCascadePrepared coordinates reversible external deletion with the
// PostgreSQL cascade. When prepare is non-nil, host ownership is resolved and
// prepare is invoked inside this transaction while asset and anchor writers are
// excluded. The locks remain held through commit, closing the window where a
// host could become shared after its traffic had already been staged.
//
// prepare must only stage reversible work. Any returned error or later database
// error rolls PostgreSQL back; the caller remains responsible for rolling back
// external work that its callback staged successfully.
func (d *DB) DeleteTaskCascadePrepared(
	id int64,
	deleteAssets, deleteFindings, deleteLLMRecords bool,
	prepare func(TaskDeletePreparation) error,
) (TaskDeleteResult, error) {
	var result TaskDeleteResult
	tx, err := d.Begin()
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	var expID int64
	if err := tx.QueryRow(`SELECT exploration_id FROM tasks WHERE id=$1 FOR UPDATE`, id).Scan(&expID); err != nil {
		if err == sql.ErrNoRows {
			return result, nil // already gone
		}
		return result, err
	}

	// SHARE ROW EXCLUSIVE conflicts with every INSERT/UPDATE/DELETE on these
	// tables and with another coordinated deletion. Taking both in one fixed order
	// prevents phantoms (a distinct asset row for the same host) as well as new
	// ownership/anchor references until the deletion transaction commits.
	if deleteAssets || prepare != nil {
		if _, err := tx.Exec(`LOCK TABLE assets, exploration_anchors IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return result, err
		}
	}
	if prepare != nil {
		hosts, err := hostsForTaskDeletion(tx, id, expID)
		if err != nil {
			return result, err
		}
		if err := prepare(TaskDeletePreparation{
			ExplorationID: expID,
			TrafficHosts:  hosts,
		}); err != nil {
			return result, err
		}
	}
	if deleteAssets {
		// Ownership is the union of explicit task_ids and this exploration's anchors.
		// An asset is deletable only when no other live task references it through
		// either mechanism. This covers legacy anchor-only seeds without destroying
		// evidence anchored by another task.
		res, err := tx.Exec(`
WITH candidate_assets AS (
  SELECT id FROM assets WHERE $1 = ANY(task_ids)
  UNION
  SELECT ea.asset_id
  FROM exploration_anchors ea
  JOIN exploration_nodes n ON n.id=ea.node_id
  WHERE n.exploration_id=$2
),
deletable AS (
  SELECT a.id
  FROM assets a
  JOIN candidate_assets c ON c.id=a.id
  WHERE NOT EXISTS (
    SELECT 1 FROM tasks t
    WHERE t.id<>$1 AND t.deleted_at IS NULL AND t.id=ANY(a.task_ids)
  ) AND NOT EXISTS (
    SELECT 1
    FROM exploration_anchors ea
    JOIN exploration_nodes n ON n.id=ea.node_id
    JOIN tasks t ON t.exploration_id=n.exploration_id
    WHERE ea.asset_id=a.id AND t.id<>$1 AND t.deleted_at IS NULL
  )
)
DELETE FROM assets a USING deletable d WHERE a.id=d.id`, id, expID)
		if err != nil {
			return result, err
		}
		result.AssetsDeleted, _ = res.RowsAffected()

		res, err = tx.Exec(`UPDATE assets SET task_ids = array_remove(task_ids, $1) WHERE $1 = ANY(task_ids)`, id)
		if err != nil {
			return result, err
		}
		result.AssetsDetached, _ = res.RowsAffected()
	}
	if deleteFindings {
		res, err := tx.Exec(`DELETE FROM findings WHERE task_id = $1`, id)
		if err != nil {
			return result, err
		}
		result.FindingsDeleted, _ = res.RowsAffected()
	}
	if deleteLLMRecords {
		res, err := tx.Exec(`DELETE FROM llm_records WHERE COALESCE(task_id,'')=$1`, strconv.FormatInt(id, 10))
		if err != nil {
			return result, err
		}
		result.LLMRecordsDeleted, _ = res.RowsAffected()
	}
	// llm_usage (the token metering ledger) is intentionally NOT deleted with the
	// task — it is kept as historical accounting even after the task is gone.
	if _, err := tx.Exec(`DELETE FROM settings WHERE key=$1`, "task_language."+strconv.FormatInt(id, 10)); err != nil {
		return TaskDeleteResult{}, err
	}
	if _, err := tx.Exec(`DELETE FROM tasks WHERE id=$1`, id); err != nil {
		return result, err
	}
	if _, err := tx.Exec(`DELETE FROM explorations WHERE id=$1`, expID); err != nil {
		return result, err
	}
	return result, tx.Commit()
}
