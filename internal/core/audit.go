package core

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/aijacob/hollr/internal/db"
)

type AuditEntry struct {
	ID         string         `json:"id"`
	ActorType  string         `json:"actor_type"`
	ActorID    string         `json:"actor_id"`
	ActorName  string         `json:"actor_name"`
	Action     string         `json:"action"`
	TargetType string         `json:"target_type"`
	TargetID   string         `json:"target_id"`
	Meta       map[string]any `json:"meta"`
	IP         string         `json:"ip"`
	CreatedAt  int64          `json:"created_at"`
}

// Audit records who did what. Failures are logged, never returned: an audit
// write must not break the action it describes.
func (a *App) Audit(ctx context.Context, actor Actor, action, targetType, targetID string, meta map[string]any) {
	if meta == nil {
		meta = map[string]any{}
	}
	_, err := a.DB.X(ctx, `INSERT INTO audit_logs (id, actor_type, actor_id, actor_name, action, target_type, target_id, meta, ip, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		db.NewID(), actor.Type, actor.ID, actor.Name, action, targetType, targetID, mustJSON(meta), actor.IP, db.Now())
	if err != nil {
		a.Log.Warn("audit write failed", "action", action, "err", err)
	}
}

type AuditFilter struct {
	Action  string
	ActorID string
	Before  int64
	Limit   int
}

func (a *App) ListAudit(ctx context.Context, f AuditFilter) ([]AuditEntry, error) {
	q := `SELECT id, actor_type, actor_id, actor_name, action, target_type, target_id, meta, ip, created_at FROM audit_logs WHERE 1=1`
	var args []any
	if f.Action != "" {
		q += ` AND ` + a.DB.Like("action")
		args = append(args, db.Prefix(f.Action))
	}
	if f.ActorID != "" {
		q += ` AND actor_id = ?`
		args = append(args, f.ActorID)
	}
	if f.Before > 0 {
		q += ` AND created_at < ?`
		args = append(args, f.Before)
	}
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 100
	}
	q += ` ORDER BY created_at DESC LIMIT ?`
	args = append(args, f.Limit)
	rows, err := a.DB.Q(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		var meta string
		if err := rows.Scan(&e.ID, &e.ActorType, &e.ActorID, &e.ActorName, &e.Action, &e.TargetType, &e.TargetID, &meta, &e.IP, &e.CreatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(meta), &e.Meta)
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---- notifications ----

type Notification struct {
	ID             string `json:"id"`
	Kind           string `json:"kind"`
	Title          string `json:"title"`
	Body           string `json:"body"`
	ConversationID string `json:"conversation_id"`
	ReadAt         int64  `json:"read_at"`
	CreatedAt      int64  `json:"created_at"`
}

func (a *App) Notify(ctx context.Context, userID, kind, title, body, convID string) {
	if userID == "" {
		return
	}
	n := Notification{ID: db.NewID(), Kind: kind, Title: title, Body: truncate(body, 200), ConversationID: convID, CreatedAt: db.Now()}
	_, err := a.DB.X(ctx, `INSERT INTO notifications (id, user_id, kind, title, body, conversation_id, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		n.ID, userID, n.Kind, n.Title, n.Body, n.ConversationID, n.CreatedAt)
	if err != nil {
		return
	}
	a.Hub.Publish(Event{Type: "notification", Data: n, UserID: userID})
}

func (a *App) ListNotifications(ctx context.Context, userID string) ([]Notification, int, error) {
	rows, err := a.DB.Q(ctx, `SELECT id, kind, title, body, conversation_id, read_at, created_at FROM notifications
		WHERE user_id = ? ORDER BY created_at DESC LIMIT 50`, userID)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Notification{}
	unread := 0
	for rows.Next() {
		var n Notification
		if err := rows.Scan(&n.ID, &n.Kind, &n.Title, &n.Body, &n.ConversationID, &n.ReadAt, &n.CreatedAt); err != nil {
			return nil, 0, err
		}
		if n.ReadAt == 0 {
			unread++
		}
		out = append(out, n)
	}
	return out, unread, rows.Err()
}

func (a *App) MarkNotificationsRead(ctx context.Context, userID string) error {
	_, err := a.DB.X(ctx, `UPDATE notifications SET read_at = ? WHERE user_id = ? AND read_at = 0`, db.Now(), userID)
	return err
}

// ---- background jobs ----

// Enqueue stores a job; the worker picks it up within a couple of seconds.
// Jobs survive restarts because they live in the database, so no Redis is
// needed.
func (a *App) Enqueue(ctx context.Context, kind string, payload any, delay time.Duration) {
	_, err := a.DB.X(ctx, `INSERT INTO jobs (id, kind, payload, run_at, created_at) VALUES (?, ?, ?, ?, ?)`,
		db.NewID(), kind, mustJSON(payload), time.Now().Add(delay).UnixMilli(), db.Now())
	if err != nil {
		a.Log.Error("enqueue failed", "kind", kind, "err", err)
	}
}

type jobHandler func(ctx context.Context, payload json.RawMessage) error

func (a *App) jobHandlers() map[string]jobHandler {
	return map[string]jobHandler{
		"send_message": a.jobSendMessage,
		"webhook":      a.jobWebhook,
		"ai_reply":     a.jobAIReply,
		"translate":    a.jobTranslate,
		"csat_send":    a.jobCSAT,
		"email_notify": a.jobEmailNotify,
	}
}

// jobTimeout bounds one job; a lease older than jobLease is presumed lost
// (crash, kill) and the job is queued again.
const (
	jobTimeout = 4 * time.Minute
	jobLease   = 10 * time.Minute
)

func (a *App) runJobs(ctx context.Context) {
	handlers := a.jobHandlers()
	for i := 0; i < 25 && ctx.Err() == nil; i++ {
		var id, kind, payload string
		var attempts int
		err := a.DB.Row(ctx, `SELECT id, kind, payload, attempts FROM jobs WHERE status = 'queued' AND run_at <= ? ORDER BY run_at LIMIT 1`, db.Now()).
			Scan(&id, &kind, &payload, &attempts)
		if err != nil {
			return
		}
		// Claim it; another worker (or instance on Postgres) may race us.
		res, err := a.DB.X(ctx, `UPDATE jobs SET status = 'running', attempts = attempts + 1, claimed_at = ? WHERE id = ? AND status = 'queued'`, db.Now(), id)
		if err != nil {
			return
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		jerr := a.runJob(ctx, handlers, kind, json.RawMessage(payload))
		// Bookkeeping must happen even when the job used up its deadline.
		bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		a.finishJob(bctx, id, kind, json.RawMessage(payload), attempts+1, jerr)
		cancel()
	}
}

func (a *App) runJob(ctx context.Context, handlers map[string]jobHandler, kind string, payload json.RawMessage) (err error) {
	h, ok := handlers[kind]
	if !ok {
		return PermanentError{fmt.Sprintf("no handler for job kind %q", kind)}
	}
	defer func() {
		if r := recover(); r != nil {
			a.Log.Error("job panic", "kind", kind, "panic", r)
			err = fmt.Errorf("job panicked: %v", r)
		}
	}()
	// Its own budget, not what's left of the worker pass.
	jctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), jobTimeout)
	defer cancel()
	return h(jctx, payload)
}

func (a *App) finishJob(ctx context.Context, id, kind string, payload json.RawMessage, attempts int, jerr error) {
	if jerr == nil {
		_, _ = a.DB.X(ctx, `DELETE FROM jobs WHERE id = ?`, id)
		return
	}
	a.Log.Warn("job failed", "kind", kind, "attempt", attempts, "err", jerr)
	var perm PermanentError
	if attempts >= 6 || asPermanent(jerr, &perm) {
		_, _ = a.DB.X(ctx, `UPDATE jobs SET status = 'failed', last_error = ? WHERE id = ?`, truncate(jerr.Error(), 500), id)
		a.onJobGaveUp(ctx, kind, payload, jerr)
		return
	}
	backoff := time.Duration(1<<attempts) * 15 * time.Second
	_, _ = a.DB.X(ctx, `UPDATE jobs SET status = 'queued', last_error = ?, run_at = ? WHERE id = ?`,
		truncate(jerr.Error(), 500), time.Now().Add(backoff).UnixMilli(), id)
}

// requeueStaleJobs puts back jobs whose worker vanished mid-run.
func (a *App) requeueStaleJobs(ctx context.Context) {
	_, _ = a.DB.X(ctx, `UPDATE jobs SET status = 'queued', last_error = 'interrupted', run_at = ? WHERE status = 'running' AND claimed_at < ?`,
		db.Now(), time.Now().Add(-jobLease).UnixMilli())
}

func (a *App) onJobGaveUp(ctx context.Context, kind string, payload json.RawMessage, err error) {
	if kind != "send_message" {
		return
	}
	var p struct {
		MessageID string `json:"message_id"`
	}
	_ = json.Unmarshal(payload, &p)
	a.setMessageStatus(ctx, p.MessageID, "failed", truncate(err.Error(), 300))
}
