package db

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// ConvTokenSummary is one conversation's token total (sum of its kind='result'
// rows) with its profile + created_at, used to merge conversation usage into the
// dashboard's per-profile / daily token stats (which otherwise cover only tasks).
type ConvTokenSummary struct {
	LLMProfileID     *int64 `json:"llm_profile_id"`
	CreatedAt        string `json:"created_at"`
	InputTokens      int    `json:"input_tokens"`
	OutputTokens     int    `json:"output_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
}

// ConversationTokenSummaries returns one row per conversation with its summed
// result-row token usage (0 for conversations with no completed run yet).
func (d *DB) ConversationTokenSummaries() ([]ConvTokenSummary, error) {
	rows, err := d.Query(`
SELECT c.llm_profile_id, c.created_at::text,
       COALESCE(sum(ca.input_tokens),0), COALESCE(sum(ca.output_tokens),0),
       COALESCE(sum(ca.cache_read_tokens),0), COALESCE(sum(ca.cache_write_tokens),0)
FROM conversations c
LEFT JOIN conversation_activities ca ON ca.conversation_id = c.id AND ca.kind = 'result'
GROUP BY c.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConvTokenSummary{}
	for rows.Next() {
		var s ConvTokenSummary
		var pid sql.NullInt64
		if err := rows.Scan(&pid, &s.CreatedAt, &s.InputTokens, &s.OutputTokens, &s.CacheReadTokens, &s.CacheWriteTokens); err != nil {
			return nil, err
		}
		if pid.Valid {
			v := pid.Int64
			s.LLMProfileID = &v
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Conversation is one ChatGPT-style chat thread bound to an agent key. It lives
// independent of the pentest exploration graph — see schema.sql §I.
type Conversation struct {
	ID            int64      `json:"id"`
	AgentKey      string     `json:"agent_key"`
	Title         string     `json:"title"`
	Kind          string     `json:"kind"`
	LLMProfileID  *int64     `json:"llm_profile_id,omitempty"`
	ContextTaskID *int64     `json:"context_task_id,omitempty"`
	WorkspacePath string     `json:"workspace_path,omitempty"`
	ActiveRunID   string     `json:"active_run_id,omitempty"`
	RunStatus     string     `json:"run_status,omitempty"`
	Pinned        bool       `json:"pinned"`
	PinnedAt      *time.Time `json:"pinned_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// MasterSession is the API-ready summary/metadata view of a Master Agent session.
type MasterSession struct {
	ID                 int64     `json:"id"`
	Title              string    `json:"title"`
	AgentKey           string    `json:"agent_key"`
	Kind               string    `json:"kind"`
	LLMProfileID       *int64    `json:"llm_profile_id,omitempty"`
	ContextTaskID      *int64    `json:"context_task_id,omitempty"`
	WorkspacePath      string    `json:"workspace_path,omitempty"`
	ActiveRunID        string    `json:"active_run_id"`
	RunStatus          string    `json:"run_status"`
	Status             string    `json:"status"`
	Running            bool      `json:"running"`
	MessageCount       int       `json:"message_count"`
	LastMessagePreview string    `json:"last_message_preview,omitempty"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// ConversationPatch updates only the fields whose pointers are non-nil.
type ConversationPatch struct {
	Title  *string
	Pinned *bool
}

const convCols = `id, agent_key, title, kind, llm_profile_id, context_task_id, COALESCE(workspace_path,''), active_run_id, run_status, pinned_at, created_at, updated_at`

func scanConv(row interface{ Scan(...any) error }) (Conversation, error) {
	var c Conversation
	var ctxTask sql.NullInt64
	var pinnedAt sql.NullTime
	err := row.Scan(&c.ID, &c.AgentKey, &c.Title, &c.Kind, &c.LLMProfileID, &ctxTask, &c.WorkspacePath, &c.ActiveRunID, &c.RunStatus, &pinnedAt, &c.CreatedAt, &c.UpdatedAt)
	if ctxTask.Valid {
		v := ctxTask.Int64
		c.ContextTaskID = &v
	}
	if pinnedAt.Valid {
		c.Pinned = true
		c.PinnedAt = &pinnedAt.Time
	}
	return c, err
}

// CreateConversation opens a new chat thread for agentKey with an initial title.
// llmProfileID may be nil to use the globally active profile.
func (d *DB) CreateConversation(agentKey, title string, llmProfileID *int64) (*Conversation, error) {
	return d.CreateConversationWithContext(agentKey, title, llmProfileID, nil, "")
}

// CreateConversationWithContext opens a new chat thread with optional context_task_id and workspace_path.
func (d *DB) CreateConversationWithContext(agentKey, title string, llmProfileID, contextTaskID *int64, workspacePath string) (*Conversation, error) {
	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Insert the child without a profile first. The new row is exclusively owned
	// by this transaction before it takes a profile lock, matching DeleteProfile's
	// child-row -> profile-row protocol.
	c, err := scanConv(tx.QueryRow(`
INSERT INTO conversations(agent_key, title, llm_profile_id, context_task_id, workspace_path) VALUES ($1, $2, NULL, $3, $4)
RETURNING `+convCols, agentKey, title, contextTaskID, strings.TrimSpace(workspacePath)))
	if err != nil {
		return nil, err
	}
	if err := lockLLMProfileForReference(tx, llmProfileID); err != nil {
		return nil, err
	}
	if llmProfileID != nil {
		c, err = scanConv(tx.QueryRow(`UPDATE conversations SET llm_profile_id=$2
WHERE id=$1 RETURNING `+convCols, c.ID, llmProfileID))
		if err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &c, nil
}

// UpdateConversationProfile sets (or clears) the LLM profile override for a conversation.
func (d *DB) UpdateConversationProfile(id int64, llmProfileID *int64) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var lockedID int64
	if err := tx.QueryRow(`SELECT id FROM conversations WHERE id=$1 FOR UPDATE`, id).Scan(&lockedID); err != nil {
		if err == sql.ErrNoRows {
			// Preserve the previous UPDATE semantics: an unknown id is a no-op.
			return tx.Commit()
		}
		return err
	}
	if err := lockLLMProfileForReference(tx, llmProfileID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE conversations SET llm_profile_id=$2 WHERE id=$1`, id, llmProfileID); err != nil {
		return err
	}
	return tx.Commit()
}

// ListConversations returns all chat threads (excluding master sessions), most-recently-updated first.
func (d *DB) ListConversations() ([]*Conversation, error) {
	rows, err := d.Query(`SELECT ` + convCols + ` FROM conversations WHERE NOT preparing AND kind = 'chat'
ORDER BY (pinned_at IS NOT NULL) DESC, pinned_at DESC NULLS LAST, updated_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Conversation{}
	for rows.Next() {
		c, err := scanConv(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, &c)
	}
	return out, rows.Err()
}

// GetConversation returns one thread (nil, nil if absent).
func (d *DB) GetConversation(id int64) (*Conversation, error) {
	c, err := scanConv(d.QueryRow(`SELECT `+convCols+` FROM conversations WHERE id=$1 AND NOT preparing`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// ConversationExploration lazily creates a durable finding graph without starting a task.
// Locking the conversation row makes concurrent tool calls share the same graph.
func (d *DB) ConversationExploration(ctx context.Context, id int64) (*ExplorationStore, string, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	var expID sql.NullInt64
	var agentKey, title string
	if err := tx.QueryRowContext(ctx, `SELECT exploration_id, agent_key, title FROM conversations WHERE id=$1 FOR UPDATE`, id).Scan(&expID, &agentKey, &title); err != nil {
		return nil, "", err
	}
	if !expID.Valid {
		if err := tx.QueryRowContext(ctx, `INSERT INTO explorations(description,goal) VALUES($1,$1) RETURNING id`, title).Scan(&expID.Int64); err != nil {
			return nil, "", err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE conversations SET exploration_id=$2 WHERE id=$1`, id, expID.Int64); err != nil {
			return nil, "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, "", err
	}
	return d.Exploration(expID.Int64), agentKey, nil
}

// UpdateConversation applies a partial title/pin mutation and returns the updated
// row. Pinning an already-pinned conversation preserves its original pin order.
func (d *DB) UpdateConversation(id int64, patch ConversationPatch) (*Conversation, error) {
	c, err := scanConv(d.QueryRow(`UPDATE conversations SET
	title = CASE WHEN $2::boolean THEN $3 ELSE title END,
	pinned_at = CASE
		WHEN $4::boolean IS NULL THEN pinned_at
		WHEN $4::boolean THEN COALESCE(pinned_at, now())
		ELSE NULL
	END
WHERE id=$1
RETURNING `+convCols, id, patch.Title != nil, patch.Title, patch.Pinned))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// RenameConversation sets a thread's title. Kept for automatic first-message
// titles and compatibility with existing callers.
func (d *DB) RenameConversation(id int64, title string) error {
	_, err := d.UpdateConversation(id, ConversationPatch{Title: &title})
	return err
}

// TouchConversation bumps updated_at so the thread floats to the top of the list.
func (d *DB) TouchConversation(id int64) error {
	_, err := d.Exec(`UPDATE conversations SET updated_at=now() WHERE id=$1`, id)
	return err
}

// DeleteConversation removes a thread; its activities cascade via FK.
func (d *DB) DeleteConversation(id int64) error {
	_, err := d.Exec(`DELETE FROM conversations WHERE id=$1 AND NOT preparing`, id)
	return err
}

// DeleteConversations removes existing threads in one statement and returns the
// ids that were actually present. Child activities and trigger runs cascade.
func (d *DB) DeleteConversations(ids []int64) ([]int64, error) {
	if len(ids) == 0 {
		return []int64{}, nil
	}
	rows, err := d.Query(`DELETE FROM conversations WHERE id=ANY($1::bigint[]) RETURNING id`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	deleted := make([]int64, 0, len(ids))
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		deleted = append(deleted, id)
	}
	return deleted, rows.Err()
}

// AppendConvActivity records one step of a conversation (human message or an agent
// execution step) and returns its id. Mirrors ExplorationStore.AppendActivity but
// keyed by conversation_id. Reuses the Activity struct (NodeID is ignored here).
func (d *DB) AppendConvActivity(convID int64, a Activity) (int64, error) {
	var id int64
	err := d.QueryRow(`
INSERT INTO conversation_activities(conversation_id, worker, kind, tool, tool_use_id, is_error, summary, detail, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,turn_id,run_id,active_attempt,history_mutable)
VALUES ($1,NULLIF($2,''),NULLIF($3,''),NULLIF($4,''),NULLIF($5,''),$6,NULLIF($7,''),NULLIF($8,''),$9,$10,$11,$12,NULLIF($13,''),NULLIF($14,''),$15,$16)
RETURNING id`, convID, utf8Clean(a.Worker), utf8Clean(a.Kind), utf8Clean(a.Tool), utf8Clean(a.ToolUseID), a.IsError,
		utf8Clean(a.Summary), utf8Clean(a.Detail), a.InputTokens, a.OutputTokens, a.CacheReadTokens, a.CacheWriteTokens, a.TurnID, a.RunID, a.ActiveAttempt, a.HistoryMutable).Scan(&id)
	return id, err
}

// ConvActivityList returns a conversation's steps after sinceID (exclusive) with
// the summary-only column set (detail is lazy-loaded via ConvActivityDetail).
func (d *DB) ConvActivityList(convID, sinceID int64, limit int) ([]Activity, int64, error) {
	if limit <= 0 {
		limit = 500
	}
	const cols = `id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''), COALESCE(tool_use_id,''), is_error, COALESCE(summary,''), created_at, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,COALESCE(turn_id,''),COALESCE(run_id,''),active_attempt,history_mutable`
	rows, err := d.Query(`SELECT `+cols+`
FROM conversation_activities WHERE conversation_id=$1 AND active_attempt IS DISTINCT FROM false AND id>$2 ORDER BY id LIMIT $3`, convID, sinceID, limit)
	if err != nil {
		return nil, sinceID, err
	}
	defer rows.Close()
	out := []Activity{}
	cursor := sinceID
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.Worker, &a.Kind, &a.Tool, &a.ToolUseID, &a.IsError, &a.Summary, &a.CreatedAt,
			&a.InputTokens, &a.OutputTokens, &a.CacheReadTokens, &a.CacheWriteTokens, &a.TurnID, &a.RunID, &a.ActiveAttempt, &a.HistoryMutable); err != nil {
			return nil, sinceID, err
		}
		if a.ID > cursor {
			cursor = a.ID
		}
		out = append(out, a)
	}
	return out, cursor, rows.Err()
}

// ConvActivityPage returns one page for reverse (newest-first) pagination: up to
// `limit` steps ending before id `before` (exclusive; before<=0 = the latest
// page), returned in ASCENDING id order. hasMore reports whether still-older steps
// exist before the returned window, so the client can stop loading earlier history
// on scroll-up. Summary-only columns (detail is lazy-loaded via ConvActivityDetail).
func (d *DB) ConvActivityPage(convID, before int64, limit int) ([]Activity, bool, error) {
	if limit <= 0 {
		limit = 200
	}
	const cols = `id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''), COALESCE(tool_use_id,''), is_error, COALESCE(summary,''), created_at, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,COALESCE(turn_id,''),COALESCE(run_id,''),active_attempt,history_mutable`
	// fetch one extra row to detect whether older history remains before this window.
	rows, err := d.Query(`SELECT `+cols+`
FROM conversation_activities
WHERE conversation_id=$1 AND active_attempt IS DISTINCT FROM false AND ($2 <= 0 OR id < $2)
ORDER BY id DESC LIMIT $3`, convID, before, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	desc := []Activity{}
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.Worker, &a.Kind, &a.Tool, &a.ToolUseID, &a.IsError, &a.Summary, &a.CreatedAt,
			&a.InputTokens, &a.OutputTokens, &a.CacheReadTokens, &a.CacheWriteTokens, &a.TurnID, &a.RunID, &a.ActiveAttempt, &a.HistoryMutable); err != nil {
			return nil, false, err
		}
		desc = append(desc, a)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(desc) > limit
	if hasMore {
		desc = desc[:limit]
	}
	// reverse the newest-first window into ascending id order for display.
	out := make([]Activity, len(desc))
	for i, a := range desc {
		out[len(desc)-1-i] = a
	}
	return out, hasMore, nil
}

// ConvActivityDetail lazily returns the full detail blob for one step.
func (d *DB) ConvActivityDetail(convID, id int64) (string, error) {
	var s sql.NullString
	err := d.QueryRow(`SELECT detail FROM conversation_activities WHERE id=$1 AND conversation_id=$2`, id, convID).Scan(&s)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return s.String, err
}

// ConvActivityFullList returns ordered conversation steps including full detail payloads
// for Master Agent session hydration.
func (d *DB) ConvActivityFullList(convID int64, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 500
	}
	const cols = `id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''), COALESCE(tool_use_id,''), is_error, COALESCE(summary,''), COALESCE(detail,''), created_at, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, COALESCE(turn_id,''), COALESCE(run_id,''), active_attempt, history_mutable`
	rows, err := d.Query(`SELECT `+cols+`
FROM conversation_activities WHERE conversation_id=$1 AND active_attempt IS DISTINCT FROM false ORDER BY id ASC LIMIT $2`, convID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Activity{}
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.Worker, &a.Kind, &a.Tool, &a.ToolUseID, &a.IsError, &a.Summary, &a.Detail, &a.CreatedAt,
			&a.InputTokens, &a.OutputTokens, &a.CacheReadTokens, &a.CacheWriteTokens, &a.TurnID, &a.RunID, &a.ActiveAttempt, &a.HistoryMutable); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CreateMasterConversation creates a new Master Agent session (kind='master') isolated from /chat.
func (d *DB) CreateMasterConversation(title string, llmProfileID *int64, contextTaskID *int64) (*Conversation, error) {
	return d.CreateMasterConversationWithWorkspace(title, llmProfileID, contextTaskID, "")
}

// CreateMasterConversationWithWorkspace creates a Master Agent session with optional workspace_path binding.
func (d *DB) CreateMasterConversationWithWorkspace(title string, llmProfileID *int64, contextTaskID *int64, workspacePath string) (*Conversation, error) {
	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	c, err := scanConv(tx.QueryRow(`
INSERT INTO conversations(agent_key, title, kind, llm_profile_id, context_task_id, workspace_path, active_run_id, run_status)
VALUES ('master', $1, 'master', NULL, $2, $3, '', 'idle')
RETURNING `+convCols, title, contextTaskID, strings.TrimSpace(workspacePath)))
	if err != nil {
		return nil, err
	}
	if err := lockLLMProfileForReference(tx, llmProfileID); err != nil {
		return nil, err
	}
	if llmProfileID != nil {
		c, err = scanConv(tx.QueryRow(`UPDATE conversations SET llm_profile_id=$2 WHERE id=$1 RETURNING `+convCols, c.ID, llmProfileID))
		if err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &c, nil
}

// ListMasterConversations returns all Master Agent sessions (kind='master') with message counts and previews.
func (d *DB) ListMasterConversations() ([]MasterSession, error) {
	rows, err := d.Query(`
SELECT c.id, c.title, c.agent_key, c.kind, c.llm_profile_id, c.context_task_id, COALESCE(c.workspace_path,''),
       c.active_run_id, c.run_status, c.created_at, c.updated_at,
       COALESCE((SELECT count(*) FROM conversation_activities ca WHERE ca.conversation_id = c.id AND ca.kind IN ('user','text','result')), 0),
       COALESCE((SELECT COALESCE(NULLIF(ca.summary,''), ca.detail, '') FROM conversation_activities ca WHERE ca.conversation_id = c.id AND ca.kind IN ('user','text','result') ORDER BY ca.id DESC LIMIT 1), '')
FROM conversations c
WHERE NOT c.preparing AND c.kind = 'master'
ORDER BY c.updated_at DESC, c.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MasterSession{}
	for rows.Next() {
		var s MasterSession
		var ctxTask sql.NullInt64
		if err := rows.Scan(&s.ID, &s.Title, &s.AgentKey, &s.Kind, &s.LLMProfileID, &ctxTask, &s.WorkspacePath,
			&s.ActiveRunID, &s.RunStatus, &s.CreatedAt, &s.UpdatedAt,
			&s.MessageCount, &s.LastMessagePreview); err != nil {
			return nil, err
		}
		if ctxTask.Valid {
			v := ctxTask.Int64
			s.ContextTaskID = &v
		}
		s.Status = s.RunStatus
		s.Running = s.RunStatus == "running" || s.RunStatus == "streaming" || s.RunStatus == "executing"
		out = append(out, s)
	}
	return out, rows.Err()
}

// ListConversationsByContext returns non-preparing chat and master conversations attached
// to the given context_task_id or workspace_path (exact or hierarchical prefix match).
func (d *DB) ListConversationsByContext(taskIDs []int64, workspacePath string) ([]*Conversation, error) {
	ws := strings.Trim(strings.TrimSpace(workspacePath), "/")
	if len(taskIDs) == 0 && ws == "" {
		return []*Conversation{}, nil
	}
	rows, err := d.Query(`SELECT `+convCols+` FROM conversations
WHERE NOT preparing AND (
	(cardinality($1::bigint[]) > 0 AND context_task_id = ANY($1::bigint[]))
	OR ($2 <> '' AND workspace_path <> '' AND (
		workspace_path = $2
		OR workspace_path LIKE $2 || '/%'
		OR $2 LIKE workspace_path || '/%'
	))
)
ORDER BY updated_at DESC, id DESC LIMIT 50`, taskIDs, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Conversation{}
	for rows.Next() {
		c, err := scanConv(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, &c)
	}
	return out, rows.Err()
}

// GetMasterConversation returns a single Master Agent session by ID (nil, nil if absent or not kind='master').
func (d *DB) GetMasterConversation(id int64) (*Conversation, error) {
	c, err := scanConv(d.QueryRow(`SELECT `+convCols+` FROM conversations WHERE id=$1 AND NOT preparing AND kind = 'master'`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// UpdateMasterConversationContext updates optional title and/or context_task_id on a Master session.
func (d *DB) UpdateMasterConversationContext(id int64, setTask bool, contextTaskID *int64, title *string) (*Conversation, error) {
	return d.UpdateMasterConversationFullContext(id, setTask, contextTaskID, title, false, "")
}

// UpdateMasterConversationFullContext updates optional title, context_task_id, and/or workspace_path on a Master session.
func (d *DB) UpdateMasterConversationFullContext(id int64, setTask bool, contextTaskID *int64, title *string, setWorkspace bool, workspacePath string) (*Conversation, error) {
	c, err := scanConv(d.QueryRow(`
UPDATE conversations SET
	context_task_id = CASE WHEN $2::boolean THEN $3 ELSE context_task_id END,
	title = CASE WHEN $4::boolean THEN $5 ELSE title END,
	workspace_path = CASE WHEN $6::boolean THEN $7 ELSE workspace_path END
WHERE id=$1 AND kind = 'master'
RETURNING `+convCols, id, setTask, contextTaskID, title != nil, title, setWorkspace, strings.TrimSpace(workspacePath)))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// SetMasterRunState updates active_run_id and run_status for a Master session.
func (d *DB) SetMasterRunState(id int64, activeRunID, runStatus string) error {
	_, err := d.Exec(`UPDATE conversations SET active_run_id=$2, run_status=$3, updated_at=now() WHERE id=$1 AND kind = 'master'`, id, activeRunID, runStatus)
	return err
}

// DeleteMasterConversation removes a Master session (cascading conversation_activities).
func (d *DB) DeleteMasterConversation(id int64) error {
	_, err := d.Exec(`DELETE FROM conversations WHERE id=$1 AND NOT preparing AND kind = 'master'`, id)
	return err
}

// RecoverMasterRuns marks interrupted running/streaming Master Agent sessions as
// interrupted on startup and appends a clean system activity entry.
func (d *DB) RecoverMasterRuns(ctx context.Context) ([]int64, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
UPDATE conversations
SET run_status = 'interrupted', active_run_id = ''
WHERE kind = 'master' AND (run_status IN ('running', 'streaming', 'executing') OR active_run_id <> '')
RETURNING id`)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO conversation_activities(conversation_id, worker, kind, is_error, summary, detail)
VALUES ($1, 'system', 'text', false, 'Run interrupted by server restart', 'Run interrupted by server restart')`, id); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ids, nil
}
