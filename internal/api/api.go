package api

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/joebrosnihan/mobile-agents/internal/runner"
	"github.com/joebrosnihan/mobile-agents/internal/store"
)

type Server struct {
	db     *store.DB
	runner *runner.Runner
}

func NewServer(db *store.DB, r *runner.Runner) *Server {
	return &Server{db: db, runner: r}
}

func (s *Server) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sessions", s.handleListSessions)
	mux.HandleFunc("POST /api/sessions", s.handleCreateSession)
	mux.HandleFunc("GET /api/sessions/{id}", s.handleGetSession)
	mux.HandleFunc("GET /api/sessions/{id}/events", s.handleGetEvents)
	mux.HandleFunc("POST /api/sessions/{id}/actions", s.handlePostAction)
}

// -------- Handlers --------

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	sessions, err := s.db.ListSessions(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if sessions == nil {
		sessions = []store.Session{}
	}
	// Augment with live busy state from runner.
	out := make([]sessionSummary, 0, len(sessions))
	for _, sess := range sessions {
		out = append(out, sessionSummary{
			ID:             sess.ID,
			Name:           sess.Name,
			WorkingDir:     sess.WorkingDir,
			AgentBusy:      s.runner.IsBusy(sess.ID) || sess.AgentStatus == store.StatusBusy,
			QueuedMessage:  sess.QueuedMessage,
			LastActivityAt: sess.LastActivityAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

type sessionSummary struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	WorkingDir     string `json:"working_dir"`
	AgentBusy      bool   `json:"agent_busy"`
	QueuedMessage  string `json:"queued_message,omitempty"`
	LastActivityAt int64  `json:"last_activity_at"`
}

type createSessionReq struct {
	Name          string `json:"name"`
	WorkingDir    string `json:"working_dir"`
	InitialPrompt string `json:"initial_prompt,omitempty"`
}

func (s *Server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	var req createSessionReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if req.Name == "" || req.WorkingDir == "" {
		writeErr(w, http.StatusBadRequest, "name and working_dir required")
		return
	}
	sess := &store.Session{
		ID:              uuid.NewString(),
		Name:            req.Name,
		WorkingDir:      req.WorkingDir,
		ClaudeSessionID: uuid.NewString(),
	}
	if err := s.db.CreateSession(r.Context(), sess); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if req.InitialPrompt != "" {
		if _, err := s.runner.SendOrQueue(r.Context(), sess.ID, req.InitialPrompt); err != nil {
			log.Printf("initial send: %v", err)
		}
	}
	writeJSON(w, http.StatusCreated, sess)
}

func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sess, err := s.db.GetSession(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "session not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

const (
	defaultEventLimit = 200
	maxEventLimit     = 1000
	pollHintBusyMs    = 1500
	pollHintIdleMs    = 15000
)

func (s *Server) handleGetEvents(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	q := r.URL.Query()
	since, _ := strconv.ParseInt(q.Get("since"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = defaultEventLimit
	}
	if limit > maxEventLimit {
		limit = maxEventLimit
	}

	sess, err := s.db.GetSession(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "session not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	events, hasMore, err := s.db.EventsSince(r.Context(), id, since, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if events == nil {
		events = []store.Event{}
	}

	cursor := since
	if len(events) > 0 {
		cursor = events[len(events)-1].ID
	}

	busy := s.runner.IsBusy(id) || sess.AgentStatus == store.StatusBusy
	hint := pollHintIdleMs
	if busy {
		hint = pollHintBusyMs
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"events": events,
		"cursor": cursor,
		"state": map[string]any{
			"agent_busy":        busy,
			"queued_message":    sess.QueuedMessage,
			"next_poll_hint_ms": hint,
			"has_more":          hasMore,
		},
	})
}

type postActionReq struct {
	RequestID string          `json:"request_id"`
	Kind      string          `json:"kind"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

type sendPayload struct {
	Text string `json:"text"`
}

func (s *Server) handlePostAction(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	var req postActionReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if req.RequestID == "" || req.Kind == "" {
		writeErr(w, http.StatusBadRequest, "request_id and kind required")
		return
	}

	// Idempotency: try to insert; if duplicate, return existing state.
	action := &store.Action{
		RequestID: req.RequestID,
		SessionID: sessionID,
		Kind:      req.Kind,
		Payload:   req.Payload,
	}
	stored, err := s.db.InsertAction(r.Context(), action)
	if err != nil && !errors.Is(err, store.ErrDuplicateAction) {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if errors.Is(err, store.ErrDuplicateAction) {
		// Return the stored action's status.
		writeJSON(w, http.StatusOK, map[string]any{
			"request_id": stored.RequestID,
			"status":     stored.Status,
			"duplicate":  true,
		})
		return
	}

	// Dispatch by kind.
	var actErr error
	switch req.Kind {
	case store.ActionSend:
		var p sendPayload
		if err := json.Unmarshal(req.Payload, &p); err != nil || p.Text == "" {
			actErr = errors.New("payload.text required")
			break
		}
		_, actErr = s.runner.SendOrQueue(r.Context(), sessionID, p.Text)
	case store.ActionInterrupt:
		actErr = s.runner.Interrupt(r.Context(), sessionID)
	case store.ActionCancelQueue:
		actErr = s.runner.CancelQueue(r.Context(), sessionID)
	case store.ActionDoItNow:
		actErr = s.runner.DoItNow(r.Context(), sessionID)
	default:
		actErr = errors.New("unknown action kind")
	}

	if actErr != nil {
		_ = s.db.UpdateActionStatus(r.Context(), req.RequestID, store.ActionStatusError, map[string]string{"error": actErr.Error()})
		if errors.Is(actErr, runner.ErrNoQueue) {
			writeErr(w, http.StatusConflict, actErr.Error())
			return
		}
		writeErr(w, http.StatusBadRequest, actErr.Error())
		return
	}
	_ = s.db.UpdateActionStatus(r.Context(), req.RequestID, store.ActionStatusDone, nil)
	writeJSON(w, http.StatusOK, map[string]any{
		"request_id": req.RequestID,
		"status":     store.ActionStatusDone,
	})
}

// -------- helpers --------

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// GzipMiddleware compresses responses when the client accepts gzip.
func GzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		gz := gzip.NewWriter(w)
		defer gz.Close()
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Del("Content-Length")
		next.ServeHTTP(&gzipResponseWriter{ResponseWriter: w, Writer: gz}, r)
	})
}

type gzipResponseWriter struct {
	http.ResponseWriter
	io.Writer
}

func (g *gzipResponseWriter) Write(b []byte) (int, error) { return g.Writer.Write(b) }
