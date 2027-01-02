package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aijacob/hollr/internal/db"
)

// ---- background jobs ----

// Jobs live in the database, so they survive restarts and no Redis is
// needed. Each lane has its own workers: a slow AI model or a receiver that
// hangs never holds up customer messages or agents' replies.
type jobLane struct {
	name    string
	workers int
	kinds   []string
}

var jobLanes = []jobLane{
	{"inbound", 1, []string{"inbound_effects", "meta_event", "meta_echo", "fetch_media"}},
	{"send", 1, []string{"send_message", "csat_send"}},
	{"ai", 3, []string{"ai_reply", "translate"}},
	{"other", 2, nil}, // everything else: webhooks, system email, receipts
}

func laneOf(kind string) string {
	for _, l := range jobLanes {
		if slices.Contains(l.kinds, kind) {
			return l.name
		}
	}
	return "other"
}

// sqlKinds is the condition selecting a lane's jobs. Kinds are constants.
func (l jobLane) sqlKinds() string {
	if l.kinds != nil {
		return "kind IN ('" + strings.Join(l.kinds, "','") + "')"
	}
	var all []string
	for _, o := range jobLanes {
		all = append(all, o.kinds...)
	}
	return "kind NOT IN ('" + strings.Join(all, "','") + "')"
}

// Enqueue stores a job; a worker picks it up at once, or after delay. The
// error is returned so callers that must not lose the job can react.
func (a *App) Enqueue(ctx context.Context, kind string, payload any, delay time.Duration) error {
	return a.enqueueKeyed(ctx, kind, "", payload, delay)
}

// enqueueKeyed is Enqueue with a unique key: while a job with that key
// exists, another one isn't added.
func (a *App) enqueueKeyed(ctx context.Context, kind, key string, payload any, delay time.Duration) error {
	err := insertJob(ctx, a.DB.X, kind, key, payload, delay)
	if err != nil {
		a.Log.Error("enqueue failed", "kind", kind, "err", err)
		return err
	}
	a.wake(kind)
	return nil
}

// insertJob writes a job with exec, which is the database or an open
// transaction (wake the lane after it commits).
func insertJob(ctx context.Context, exec execFunc, kind, key string, payload any, delay time.Duration) error {
	var k any
	if key != "" {
		k = key
	}
	_, err := exec(ctx, `INSERT INTO jobs (id, kind, job_key, payload, run_at, created_at) VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (job_key) DO NOTHING`,
		db.NewID(), kind, k, mustJSON(payload), time.Now().Add(delay).UnixMilli(), db.Now())
	return err
}

func sendKey(messageID string) string { return "send:" + messageID }

func (a *App) wake(kind string) {
	select {
	case a.wakeups[laneOf(kind)] <- struct{}{}:
	default: // already due to run
	}
}

type jobHandler func(ctx context.Context, payload json.RawMessage) error

func (a *App) jobHandlers() map[string]jobHandler {
	return map[string]jobHandler{
		"send_message":    a.jobSendMessage,
		"webhook":         a.jobWebhook,
		"ai_reply":        a.jobAIReply,
		"translate":       a.jobTranslate,
		"csat_send":       a.jobCSAT,
		"email_notify":    a.jobEmailNotify,
		"inbound_effects": a.jobInboundEffects,
		"meta_event":      a.jobMetaEvent,
		"meta_echo":       a.jobMetaEcho,
		"fetch_media":     a.jobFetchMedia,
		"widget_email":    a.jobWidgetEmail,
		"wa_read":         a.jobWhatsAppRead,
	}
}

const (
	jobTimeout  = 4 * time.Minute
	jobAttempts = 6
	// A lease older than jobLease is presumed lost (crash, kill) and the job
	// is queued again. Inbound side effects normally finish in seconds.
	jobLease    = 10 * time.Minute
	effectLease = 90 * time.Second
)

const jobAttemptKey ctxKey = 2

// lastAttempt reports whether the running job won't be tried again.
func lastAttempt(ctx context.Context) bool {
	n, ok := ctx.Value(jobAttemptKey).(int)
	return ok && n >= jobAttempts
}

// runJobs runs one pass over every lane.
func (a *App) runJobs(ctx context.Context) {
	for _, l := range jobLanes {
		a.runLane(ctx, l)
	}
}

func (a *App) runLane(ctx context.Context, lane jobLane) {
	handlers := a.jobHandlers()
	where := lane.sqlKinds()
	for i := 0; i < 50 && ctx.Err() == nil && !a.stopping(); i++ {
		var id, kind, payload string
		var attempts int
		err := a.DB.Row(ctx, `SELECT id, kind, payload, attempts FROM jobs WHERE status = 'queued' AND run_at <= ? AND `+where+` ORDER BY run_at, id LIMIT 1`, db.Now()).
			Scan(&id, &kind, &payload, &attempts)
		if err != nil {
			return
		}
		// Claim it; another worker may race us.
		res, err := a.DB.X(ctx, `UPDATE jobs SET status = 'running', attempts = attempts + 1, claimed_at = ? WHERE id = ? AND status = 'queued'`, db.Now(), id)
		if err != nil {
			return
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		jerr := a.runJob(handlers, kind, json.RawMessage(payload), attempts+1)
		// Bookkeeping must happen even when the job used up its deadline.
		bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		a.finishJob(bctx, id, kind, json.RawMessage(payload), attempts+1, jerr)
		cancel()
	}
}

func (a *App) runJob(handlers map[string]jobHandler, kind string, payload json.RawMessage, attempt int) (err error) {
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
	// Its own budget, not what's left of the worker pass. It only ends early
	// when a shutdown has run out of patience.
	jctx, cancel := context.WithTimeout(context.WithValue(a.workCtx, jobAttemptKey, attempt), jobTimeout)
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
	if attempts >= jobAttempts || asPermanent(jerr, &perm) {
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
	if _, err := a.DB.X(ctx, `UPDATE jobs SET status = 'queued', last_error = 'interrupted', run_at = ? WHERE status = 'running'
		AND (claimed_at < ? OR (kind = 'inbound_effects' AND claimed_at < ?))`,
		db.Now(), time.Now().Add(-jobLease).UnixMilli(), time.Now().Add(-effectLease).UnixMilli()); err != nil && ctx.Err() == nil {
		a.Log.Error("putting interrupted jobs back", "err", err)
	}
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

// repairUnsent looks after outgoing messages that are waiting but have no
// job to send them. Recent ones get a job; older ones are marked failed, so
// an agent decides instead of a customer receiving something days late.
func (a *App) repairUnsent(ctx context.Context) {
	rows, err := a.DB.Q(ctx, `SELECT m.id, m.created_at FROM messages m WHERE m.kind = 'outgoing' AND m.status = 'pending' AND m.created_at < ?
		AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.job_key = 'send:' || m.id) LIMIT 200`, time.Now().Add(-2*time.Minute).UnixMilli())
	if err != nil {
		return
	}
	type item struct {
		id string
		at int64
	}
	var items []item
	for rows.Next() {
		var it item
		if rows.Scan(&it.id, &it.at) == nil {
			items = append(items, it)
		}
	}
	rows.Close()
	for _, it := range items {
		if time.Since(time.UnixMilli(it.at)) < time.Hour {
			_ = a.enqueueKeyed(ctx, "send_message", sendKey(it.id), map[string]string{"message_id": it.id}, 0)
			continue
		}
		a.setMessageStatus(ctx, it.id, "failed", "This message was never handed to the channel")
	}
}

// ---- errors that decide whether a job is retried ----

// PermanentError marks failures that retrying won't fix (bad recipient,
// 24h WhatsApp window closed ...).
type PermanentError struct{ Msg string }

func (e PermanentError) Error() string { return e.Msg }

func asPermanent(err error, out *PermanentError) bool {
	return errors.As(err, out)
}

// UnknownOutcomeError means a message was handed to the provider but its
// answer never arrived. It may or may not have been delivered, so Hollr
// doesn't send it again on its own.
type UnknownOutcomeError struct{ Cause string }

func (e UnknownOutcomeError) Error() string {
	return "the provider didn't confirm this message: " + e.Cause
}

func asUnknownOutcome(err error) bool {
	var u UnknownOutcomeError
	return errors.As(err, &u)
}
