package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/locale"
	"github.com/google/uuid"
)

const maxWorkerMessageBytes = 64 << 10

func validWorkerMessageRequestID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' || r == ':' {
			continue
		}
		return false
	}
	return true
}

// sendWorkerMessage continues a paused Worker intent with a human-authored message.
// The message is injected as the next turn's input through the same
// resume-from-transcript path the worker uses on a normal resume (ExecuteWithMessage),
// so this reuses the existing pause/resume machinery rather than a bespoke protocol.
// The run happens in a dedicated goroutine outside the worker pool (runDetachedIntent),
// so the message is picked up immediately even when every pool slot is busy — the same
// way the main-agent chat handler starts its run directly. In-memory only: a process
// restart re-runs the intent from its transcript without the message, which is
// acceptable for this rare interrupt-then-continue action.
func (s *Server) sendWorkerMessage(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	if !s.engine.beginTaskOperation(t.ID) {
		writeErr(w, http.StatusConflict, locale.Text(responseLanguage(w), "Task is being deleted; messages cannot be sent to workers"))
		return
	}
	defer s.engine.decInflight(t.ID)

	iid, err := strconv.ParseInt(r.PathValue("iid"), 10, 64)
	if err != nil || iid <= 0 {
		writeErr(w, http.StatusBadRequest, "bad intent id")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxWorkerMessageBytes)
	var req struct {
		Message   string `json:"message"`
		RequestID string `json:"request_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, locale.Text(responseLanguage(w), "Request body is too large"))
			return
		}
		writeErr(w, http.StatusBadRequest, locale.Text(responseLanguage(w), "bad json: ")+err.Error())
		return
	}
	message := strings.TrimSpace(req.Message)
	requestID := strings.TrimSpace(req.RequestID)
	if message == "" {
		writeErr(w, http.StatusBadRequest, locale.Text(responseLanguage(w), "Message cannot be empty"))
		return
	}
	if len([]rune(message)) > 4000 {
		writeErr(w, http.StatusBadRequest, locale.Text(responseLanguage(w), "Message cannot exceed 4000 characters"))
		return
	}
	if !validWorkerMessageRequestID(requestID) {
		writeErr(w, http.StatusBadRequest, locale.Text(responseLanguage(w), "request_id must be 1-128 letters, digits, hyphens, underscores, dots, or colons"))
		return
	}

	// Reject non-runnable task lifecycles up front so the caller gets a clear reason
	// instead of a silent no-op. The intent itself must be paused: the UI flow is
	// interrupt (pause) first, then send.
	if s.engine.IsDeleting(t.ID) {
		writeErr(w, http.StatusConflict, locale.Text(responseLanguage(w), "Task is being deleted; messages cannot be sent to workers"))
		return
	}
	lifecycle := t.lifecycleSnapshot()
	switch {
	case lifecycle.Paused || s.engine.IsPaused(t.ID):
		writeErr(w, http.StatusConflict, locale.Text(responseLanguage(w), "Task is paused; resume it before messaging a worker"))
		return
	case lifecycle.Queued:
		writeErr(w, http.StatusConflict, locale.Text(responseLanguage(w), "Queued tasks cannot receive worker messages"))
		return
	case isTerminalStatus(lifecycle.Status):
		writeErr(w, http.StatusConflict, locale.Text(responseLanguage(w), "Terminal tasks cannot receive worker messages"))
		return
	case s.engine.isSettling(t.ID):
		writeErr(w, http.StatusConflict, locale.Text(responseLanguage(w), "Task is settling; worker messages cannot be sent"))
		return
	}

	node, err := t.Store.GetNode(iid)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if node == nil {
		if inherited, sourceErr := t.Store.GetNodeWithSources(iid); sourceErr == nil && inherited != nil && inherited.Inherited {
			writeErr(w, http.StatusConflict, locale.Text(responseLanguage(w), "Inherited intents are read-only and cannot receive worker messages"))
			return
		}
		writeErr(w, http.StatusNotFound, "intent not found")
		return
	}
	if node.Kind != db.KindIntent {
		writeErr(w, http.StatusConflict, "node is not an intent")
		return
	}
	if node.State != "paused" {
		writeErr(w, http.StatusConflict, locale.Text(responseLanguage(w), "Only paused workers can receive messages; pause the worker first"))
		return
	}
	agentMessage, ok := s.prepareChatMentionMessage(w, message)
	if !ok {
		return
	}

	// runDetachedIntent transitions paused->running, emits the user turn and starts a
	// dedicated run. Root the run at s.ctx so a disconnected browser cannot strand it
	// while task pause/delete/shutdown still stop it.
	if err := s.engine.runDetachedIntent(s.ctx, t, iid, requestID, message, agentMessage); err != nil {
		switch {
		case errors.Is(err, db.ErrIntentStateConflict):
			writeError(w, http.StatusConflict, err)
		default:
			writeError(w, http.StatusInternalServerError, err)
		}
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"id":         iid,
		"state":      "running",
		"accepted":   true,
		"request_id": requestID,
	})
}

// steerWorker queues a live operator steering instruction for a currently running
// worker intent without interrupting or pausing its execution.
func (s *Server) steerWorker(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	if !s.engine.beginTaskOperation(t.ID) {
		writeErr(w, http.StatusConflict, locale.Text(responseLanguage(w), "Task is being deleted; steering cannot be sent to workers"))
		return
	}
	defer s.engine.decInflight(t.ID)

	iid, err := strconv.ParseInt(r.PathValue("iid"), 10, 64)
	if err != nil || iid <= 0 {
		writeErr(w, http.StatusBadRequest, "bad intent id")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxWorkerMessageBytes)
	var req struct {
		Message   string `json:"message"`
		RequestID string `json:"request_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, locale.Text(responseLanguage(w), "Request body is too large"))
			return
		}
		writeErr(w, http.StatusBadRequest, locale.Text(responseLanguage(w), "bad json: ")+err.Error())
		return
	}
	message := strings.TrimSpace(req.Message)
	if message == "" {
		writeErr(w, http.StatusBadRequest, locale.Text(responseLanguage(w), "Message cannot be empty"))
		return
	}
	if len([]rune(message)) > 4000 {
		writeErr(w, http.StatusBadRequest, locale.Text(responseLanguage(w), "Message cannot exceed 4000 characters"))
		return
	}
	requestID := strings.TrimSpace(req.RequestID)
	if requestID == "" {
		requestID = "worker-steer-" + uuid.NewString()
	} else if !validWorkerMessageRequestID(requestID) {
		writeErr(w, http.StatusBadRequest, locale.Text(responseLanguage(w), "request_id must be 1-128 letters, digits, hyphens, underscores, dots, or colons"))
		return
	}

	if s.engine.IsDeleting(t.ID) {
		writeErr(w, http.StatusConflict, locale.Text(responseLanguage(w), "Task is being deleted; steering cannot be sent to workers"))
		return
	}
	lifecycle := t.lifecycleSnapshot()
	switch {
	case lifecycle.Paused || s.engine.IsPaused(t.ID):
		writeErr(w, http.StatusConflict, locale.Text(responseLanguage(w), "Task is paused; resume it before steering a worker"))
		return
	case lifecycle.Queued:
		writeErr(w, http.StatusConflict, locale.Text(responseLanguage(w), "Queued tasks cannot receive worker steering"))
		return
	case isTerminalStatus(lifecycle.Status):
		writeErr(w, http.StatusConflict, locale.Text(responseLanguage(w), "Terminal tasks cannot receive worker steering"))
		return
	case s.engine.isSettling(t.ID):
		writeErr(w, http.StatusConflict, locale.Text(responseLanguage(w), "Task is settling; worker steering cannot be sent"))
		return
	}

	node, err := t.Store.GetNode(iid)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if node == nil {
		if inherited, sourceErr := t.Store.GetNodeWithSources(iid); sourceErr == nil && inherited != nil && inherited.Inherited {
			writeErr(w, http.StatusConflict, locale.Text(responseLanguage(w), "Inherited intents are read-only and cannot receive worker steering"))
			return
		}
		writeErr(w, http.StatusNotFound, "intent not found")
		return
	}
	if node.Kind != db.KindIntent {
		writeErr(w, http.StatusConflict, "node is not an intent")
		return
	}
	if node.State != "running" {
		if node.State == "paused" {
			writeErr(w, http.StatusConflict, locale.Text(responseLanguage(w), "Worker is paused; send a message directly to resume it"))
			return
		}
		writeErr(w, http.StatusConflict, fmt.Sprintf("Worker is no longer running (state: %s)", node.State))
		return
	}
	agentMessage, ok := s.prepareChatMentionMessage(w, message)
	if !ok {
		return
	}

	// Queue the steer into the live worker BEFORE emitting the visible transcript
	// activity so a concurrent worker exit returns 409 with zero orphan bubble.
	deduped, err := s.engine.SteerWorkWithRequest(iid, "operator", agentMessage, requestID)
	if err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	if !deduped {
		uid := iid
		s.engine.emitActivity(t, db.Activity{
			NodeID:  &uid,
			Worker:  "user",
			Kind:    "steer",
			Summary: message,
			Detail:  message,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"id":         iid,
		"state":      "running",
		"accepted":   true,
		"mode":       "steer",
		"request_id": requestID,
	})
}
