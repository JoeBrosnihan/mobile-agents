package store

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaSQL string

type DB struct {
	sql *sql.DB
}

func Open(path string) (*DB, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schemaSQL); err != nil {
		db.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}
	return &DB{sql: db}, nil
}

func (d *DB) Close() error { return d.sql.Close() }

type Session struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	WorkingDir      string `json:"working_dir"`
	ClaudeSessionID string `json:"claude_session_id"`
	AgentStatus     string `json:"agent_status"`
	QueuedMessage   string `json:"queued_message,omitempty"`
	FirstTurnDone   bool   `json:"first_turn_done"`
	CreatedAt       int64  `json:"created_at"`
	LastActivityAt  int64  `json:"last_activity_at"`
}

type Event struct {
	ID        int64           `json:"id"`
	SessionID string          `json:"session_id"`
	Kind      string          `json:"kind"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt int64           `json:"created_at"`
}

const (
	StatusIdle = "idle"
	StatusBusy = "busy"
)

const (
	KindUserMessage  = "user_message"
	KindAssistantTurn = "assistant_turn"
	KindTurnStarted  = "turn_started"
	KindTurnEnded    = "turn_ended"
)

const (
	ActionSend        = "send"
	ActionInterrupt   = "interrupt"
	ActionCancelQueue = "cancel_queue"
	ActionDoItNow     = "do_it_now"
)

const (
	ActionStatusReceived   = "received"
	ActionStatusInProgress = "in_progress"
	ActionStatusDone       = "done"
	ActionStatusError      = "error"
)

func (d *DB) CreateSession(ctx context.Context, s *Session) error {
	now := time.Now().UnixMilli()
	s.CreatedAt = now
	s.LastActivityAt = now
	s.AgentStatus = StatusIdle
	_, err := d.sql.ExecContext(ctx, `
		INSERT INTO sessions (id, name, working_dir, claude_session_id, agent_status, queued_message, first_turn_done, created_at, last_activity_at)
		VALUES (?, ?, ?, ?, ?, NULL, 0, ?, ?)`,
		s.ID, s.Name, s.WorkingDir, s.ClaudeSessionID, s.AgentStatus, s.CreatedAt, s.LastActivityAt)
	return err
}

func (d *DB) GetSession(ctx context.Context, id string) (*Session, error) {
	var s Session
	var queued sql.NullString
	var firstTurnDone int
	err := d.sql.QueryRowContext(ctx, `
		SELECT id, name, working_dir, claude_session_id, agent_status, queued_message, first_turn_done, created_at, last_activity_at
		FROM sessions WHERE id = ?`, id).
		Scan(&s.ID, &s.Name, &s.WorkingDir, &s.ClaudeSessionID, &s.AgentStatus, &queued, &firstTurnDone, &s.CreatedAt, &s.LastActivityAt)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if queued.Valid {
		s.QueuedMessage = queued.String
	}
	s.FirstTurnDone = firstTurnDone != 0
	return &s, nil
}

func (d *DB) ListSessions(ctx context.Context) ([]Session, error) {
	rows, err := d.sql.QueryContext(ctx, `
		SELECT id, name, working_dir, claude_session_id, agent_status, queued_message, first_turn_done, created_at, last_activity_at
		FROM sessions ORDER BY last_activity_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		var s Session
		var queued sql.NullString
		var firstTurnDone int
		if err := rows.Scan(&s.ID, &s.Name, &s.WorkingDir, &s.ClaudeSessionID, &s.AgentStatus, &queued, &firstTurnDone, &s.CreatedAt, &s.LastActivityAt); err != nil {
			return nil, err
		}
		if queued.Valid {
			s.QueuedMessage = queued.String
		}
		s.FirstTurnDone = firstTurnDone != 0
		out = append(out, s)
	}
	return out, rows.Err()
}

func (d *DB) MarkFirstTurnDone(ctx context.Context, sessionID string) error {
	_, err := d.sql.ExecContext(ctx, `UPDATE sessions SET first_turn_done = 1 WHERE id = ?`, sessionID)
	return err
}

func (d *DB) SetAgentStatus(ctx context.Context, sessionID, status string) error {
	_, err := d.sql.ExecContext(ctx, `
		UPDATE sessions SET agent_status = ?, last_activity_at = ? WHERE id = ?`,
		status, time.Now().UnixMilli(), sessionID)
	return err
}

func (d *DB) SetQueuedMessage(ctx context.Context, sessionID string, text *string) error {
	if text == nil {
		_, err := d.sql.ExecContext(ctx, `UPDATE sessions SET queued_message = NULL WHERE id = ?`, sessionID)
		return err
	}
	_, err := d.sql.ExecContext(ctx, `UPDATE sessions SET queued_message = ? WHERE id = ?`, *text, sessionID)
	return err
}

func (d *DB) AppendEvent(ctx context.Context, sessionID, kind string, payload any) (int64, error) {
	b, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	now := time.Now().UnixMilli()
	res, err := d.sql.ExecContext(ctx, `
		INSERT INTO events (session_id, kind, payload, created_at) VALUES (?, ?, ?, ?)`,
		sessionID, kind, string(b), now)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	_, _ = d.sql.ExecContext(ctx, `UPDATE sessions SET last_activity_at = ? WHERE id = ?`, now, sessionID)
	return id, nil
}

func (d *DB) EventsSince(ctx context.Context, sessionID string, since int64, limit int) ([]Event, bool, error) {
	rows, err := d.sql.QueryContext(ctx, `
		SELECT id, session_id, kind, payload, created_at
		FROM events WHERE session_id = ? AND id > ?
		ORDER BY id ASC LIMIT ?`,
		sessionID, since, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var payload string
		if err := rows.Scan(&e.ID, &e.SessionID, &e.Kind, &payload, &e.CreatedAt); err != nil {
			return nil, false, err
		}
		e.Payload = json.RawMessage(payload)
		out = append(out, e)
	}
	hasMore := false
	if len(out) > limit {
		out = out[:limit]
		hasMore = true
	}
	return out, hasMore, rows.Err()
}

type Action struct {
	RequestID   string          `json:"request_id"`
	SessionID   string          `json:"session_id"`
	Kind        string          `json:"kind"`
	Payload     json.RawMessage `json:"payload"`
	Status      string          `json:"status"`
	Result      json.RawMessage `json:"result,omitempty"`
	CreatedAt   int64           `json:"created_at"`
	CompletedAt *int64          `json:"completed_at,omitempty"`
}

var ErrNotFound = errors.New("not found")
var ErrDuplicateAction = errors.New("duplicate action")

// InsertAction inserts a new action row. If a row with the same request_id
// already exists, returns the existing row and ErrDuplicateAction.
func (d *DB) InsertAction(ctx context.Context, a *Action) (*Action, error) {
	a.CreatedAt = time.Now().UnixMilli()
	a.Status = ActionStatusReceived
	_, err := d.sql.ExecContext(ctx, `
		INSERT INTO actions (request_id, session_id, kind, payload, status, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		a.RequestID, a.SessionID, a.Kind, string(a.Payload), a.Status, a.CreatedAt)
	if err != nil {
		existing, getErr := d.GetAction(ctx, a.RequestID)
		if getErr == nil {
			return existing, ErrDuplicateAction
		}
		return nil, err
	}
	return a, nil
}

func (d *DB) GetAction(ctx context.Context, requestID string) (*Action, error) {
	var a Action
	var payload string
	var result sql.NullString
	var completedAt sql.NullInt64
	err := d.sql.QueryRowContext(ctx, `
		SELECT request_id, session_id, kind, payload, status, result, created_at, completed_at
		FROM actions WHERE request_id = ?`, requestID).
		Scan(&a.RequestID, &a.SessionID, &a.Kind, &payload, &a.Status, &result, &a.CreatedAt, &completedAt)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	a.Payload = json.RawMessage(payload)
	if result.Valid {
		a.Result = json.RawMessage(result.String)
	}
	if completedAt.Valid {
		a.CompletedAt = &completedAt.Int64
	}
	return &a, nil
}

func (d *DB) UpdateActionStatus(ctx context.Context, requestID, status string, result any) error {
	var resultStr sql.NullString
	if result != nil {
		b, err := json.Marshal(result)
		if err != nil {
			return err
		}
		resultStr = sql.NullString{String: string(b), Valid: true}
	}
	var completedAt sql.NullInt64
	if status == ActionStatusDone || status == ActionStatusError {
		completedAt = sql.NullInt64{Int64: time.Now().UnixMilli(), Valid: true}
	}
	_, err := d.sql.ExecContext(ctx, `
		UPDATE actions SET status = ?, result = ?, completed_at = ? WHERE request_id = ?`,
		status, resultStr, completedAt, requestID)
	return err
}

// MarkInflightActionsCrashed marks any actions still 'received' or 'in_progress'
// as 'error' with a crash reason. Called on server startup.
func (d *DB) MarkInflightActionsCrashed(ctx context.Context) error {
	rows, err := d.sql.QueryContext(ctx, `
		SELECT request_id, session_id FROM actions
		WHERE status IN ('received', 'in_progress')`)
	if err != nil {
		return err
	}
	type orphan struct{ ReqID, SessionID string }
	var orphans []orphan
	for rows.Next() {
		var o orphan
		if err := rows.Scan(&o.ReqID, &o.SessionID); err != nil {
			rows.Close()
			return err
		}
		orphans = append(orphans, o)
	}
	rows.Close()
	for _, o := range orphans {
		_, _ = d.AppendEvent(ctx, o.SessionID, KindTurnEnded, map[string]string{
			"status": "crashed",
			"error":  "server restarted while turn was in progress",
		})
		_ = d.UpdateActionStatus(ctx, o.ReqID, ActionStatusError, map[string]string{"error": "server restarted"})
		_ = d.SetAgentStatus(ctx, o.SessionID, StatusIdle)
	}
	return nil
}
