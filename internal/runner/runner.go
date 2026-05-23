package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/joebrosnihan/mobile-agents/internal/store"
)

var (
	ErrNoQueue       = errors.New("no queued message")
	ErrTurnInFlight  = errors.New("turn already in flight")
	ErrSessionUnknown = errors.New("unknown session")
)

const (
	interruptStop    = "interrupt"
	interruptDoItNow = "do_it_now"
)

type Runner struct {
	db       *store.DB
	claude   string // path to claude binary
	sessions sync.Map // sessionID -> *sessionState
}

type sessionState struct {
	mu            sync.Mutex
	cmd           *exec.Cmd // current running subprocess; nil if idle
	interruptedBy string    // "" | "interrupt" | "do_it_now"
}

func New(db *store.DB, claudePath string) *Runner {
	return &Runner{db: db, claude: claudePath}
}

func (r *Runner) state(sessionID string) *sessionState {
	v, _ := r.sessions.LoadOrStore(sessionID, &sessionState{})
	return v.(*sessionState)
}

// IsBusy returns true if a turn is currently running for the session.
func (r *Runner) IsBusy(sessionID string) bool {
	st := r.state(sessionID)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.cmd != nil
}

// SendOrQueue implements `send`. If idle and queue empty, starts a turn;
// otherwise appends to the queue. Returns whether a turn was started.
func (r *Runner) SendOrQueue(ctx context.Context, sessionID, text string) (started bool, err error) {
	st := r.state(sessionID)
	st.mu.Lock()
	defer st.mu.Unlock()

	sess, err := r.db.GetSession(ctx, sessionID)
	if err != nil {
		return false, err
	}

	if st.cmd != nil || sess.QueuedMessage != "" {
		newQueue := text
		if sess.QueuedMessage != "" {
			newQueue = sess.QueuedMessage + "\n\n" + text
		}
		if err := r.db.SetQueuedMessage(ctx, sessionID, &newQueue); err != nil {
			return false, err
		}
		return false, nil
	}

	return true, r.startTurnLocked(ctx, sess, text, st)
}

// Interrupt sends SIGTERM to the running subprocess. No-op if not running.
// The queued message (if any) is NOT promoted.
func (r *Runner) Interrupt(ctx context.Context, sessionID string) error {
	st := r.state(sessionID)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.cmd == nil {
		return nil
	}
	st.interruptedBy = interruptStop
	return r.signalLocked(st)
}

// CancelQueue clears the queued message (if any). No-op if empty.
func (r *Runner) CancelQueue(ctx context.Context, sessionID string) error {
	st := r.state(sessionID)
	st.mu.Lock()
	defer st.mu.Unlock()
	return r.db.SetQueuedMessage(ctx, sessionID, nil)
}

// DoItNow: atomic interrupt + promote. If no queued message, returns ErrNoQueue.
// If no turn running, starts the queued turn immediately.
func (r *Runner) DoItNow(ctx context.Context, sessionID string) error {
	st := r.state(sessionID)
	st.mu.Lock()
	defer st.mu.Unlock()

	sess, err := r.db.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	if sess.QueuedMessage == "" {
		return ErrNoQueue
	}

	if st.cmd != nil {
		// Interrupt current turn; the turn loop will see interruptedBy and auto-promote.
		st.interruptedBy = interruptDoItNow
		return r.signalLocked(st)
	}

	// No turn running — promote queue immediately.
	text := sess.QueuedMessage
	if err := r.db.SetQueuedMessage(ctx, sessionID, nil); err != nil {
		return err
	}
	return r.startTurnLocked(ctx, sess, text, st)
}

// startTurnLocked spawns the subprocess and starts the supervising goroutine.
// Caller must hold st.mu.
func (r *Runner) startTurnLocked(ctx context.Context, sess *store.Session, text string, st *sessionState) error {
	cmd, err := r.spawnClaude(sess, text)
	if err != nil {
		return err
	}
	st.cmd = cmd
	st.interruptedBy = ""
	if err := r.db.SetAgentStatus(ctx, sess.ID, store.StatusBusy); err != nil {
		log.Printf("set status busy: %v", err)
	}
	if _, err := r.db.AppendEvent(ctx, sess.ID, store.KindUserMessage, map[string]string{"text": text}); err != nil {
		log.Printf("append user_message: %v", err)
	}
	if _, err := r.db.AppendEvent(ctx, sess.ID, store.KindTurnStarted, struct{}{}); err != nil {
		log.Printf("append turn_started: %v", err)
	}
	go r.turnLoop(sess.ID, cmd)
	return nil
}

func (r *Runner) signalLocked(st *sessionState) error {
	if st.cmd == nil || st.cmd.Process == nil {
		return nil
	}
	if err := st.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		log.Printf("SIGTERM: %v", err)
	}
	// Hard kill fallback after grace period, in a goroutine so we don't block.
	cmd := st.cmd
	go func() {
		time.Sleep(2 * time.Second)
		_ = cmd.Process.Signal(syscall.SIGKILL)
	}()
	return nil
}

func (r *Runner) spawnClaude(sess *store.Session, text string) (*exec.Cmd, error) {
	args := []string{"-p", "--dangerously-skip-permissions", "--output-format", "json"}
	if sess.FirstTurnDone {
		args = append(args, "--resume", sess.ClaudeSessionID)
	} else {
		args = append(args, "--session-id", sess.ClaudeSessionID)
	}
	args = append(args, text)
	cmd := exec.Command(r.claude, args...)
	cmd.Dir = sess.WorkingDir
	cmd.Stdout = &bytes.Buffer{}
	cmd.Stderr = &bytes.Buffer{}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

type claudeResult struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	Result    string `json:"result"`
	IsError   bool   `json:"is_error"`
	SessionID string `json:"session_id"`
}

// turnLoop waits for the subprocess to finish, records events, then if the
// queue is non-empty and the turn wasn't a "Stop" interrupt, auto-promotes.
func (r *Runner) turnLoop(sessionID string, cmd *exec.Cmd) {
	ctx := context.Background()
	for {
		stdout := cmd.Stdout.(*bytes.Buffer)
		stderr := cmd.Stderr.(*bytes.Buffer)
		waitErr := cmd.Wait()

		st := r.state(sessionID)
		st.mu.Lock()
		interruptedBy := st.interruptedBy
		st.interruptedBy = ""
		st.cmd = nil

		// Record turn outcome.
		var endStatus string
		var endErr string
		if interruptedBy != "" {
			endStatus = "interrupted"
		} else if waitErr != nil {
			endStatus = "error"
			endErr = waitErr.Error()
			if stderr.Len() > 0 {
				endErr += ": " + stderr.String()
			}
		} else {
			endStatus = "completed"
		}

		// Parse JSON output if we got any.
		if stdout.Len() > 0 {
			var res claudeResult
			if err := json.Unmarshal(stdout.Bytes(), &res); err == nil {
				if res.IsError && endStatus == "completed" {
					endStatus = "error"
					endErr = res.Result
				} else if res.Result != "" {
					_, _ = r.db.AppendEvent(ctx, sessionID, store.KindAssistantTurn, map[string]string{"text": res.Result})
				}
			} else {
				// Fall back to raw text.
				_, _ = r.db.AppendEvent(ctx, sessionID, store.KindAssistantTurn, map[string]string{"text": stdout.String()})
			}
		}

		endPayload := map[string]string{"status": endStatus}
		if endErr != "" {
			endPayload["error"] = endErr
		}
		_, _ = r.db.AppendEvent(ctx, sessionID, store.KindTurnEnded, endPayload)

		// Mark first turn done so subsequent calls use --resume.
		if endStatus == "completed" {
			_ = r.db.MarkFirstTurnDone(ctx, sessionID)
		}

		// Decide whether to auto-promote.
		sess, sessErr := r.db.GetSession(ctx, sessionID)
		shouldPromote := interruptedBy != interruptStop && sessErr == nil && sess.QueuedMessage != ""

		if !shouldPromote {
			_ = r.db.SetAgentStatus(ctx, sessionID, store.StatusIdle)
			st.mu.Unlock()
			return
		}

		// Promote: clear queue, spawn next turn.
		text := sess.QueuedMessage
		_ = r.db.SetQueuedMessage(ctx, sessionID, nil)
		nextCmd, err := r.spawnClaude(sess, text)
		if err != nil {
			log.Printf("auto-promote spawn failed: %v", err)
			_, _ = r.db.AppendEvent(ctx, sessionID, store.KindTurnEnded, map[string]string{
				"status": "error", "error": "auto-promote spawn: " + err.Error(),
			})
			_ = r.db.SetAgentStatus(ctx, sessionID, store.StatusIdle)
			st.mu.Unlock()
			return
		}
		st.cmd = nextCmd
		_, _ = r.db.AppendEvent(ctx, sessionID, store.KindUserMessage, map[string]string{"text": text})
		_, _ = r.db.AppendEvent(ctx, sessionID, store.KindTurnStarted, struct{}{})
		st.mu.Unlock()

		cmd = nextCmd
		// Loop continues into next cmd.Wait().
	}
}

// SyntheticRequestID generates an ID for auto-promoted turns (no client action).
func SyntheticRequestID() string {
	return "auto-" + uuid.NewString()
}
