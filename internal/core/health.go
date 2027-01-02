package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"sync"
	"time"

	"github.com/aijacob/hollr/internal/db"
)

// ---- channel health ----

// InboxHealth is what an admin needs to tell "nobody wrote" from "the
// channel is set up wrong".
type InboxHealth struct {
	LastWebhookAt  int64  `json:"last_webhook_at"`  // last webhook that was accepted
	LastProblem    string `json:"last_problem"`     // bad_signature, bad_verify_token, other_account
	LastProblemAt  int64  `json:"last_problem_at"`  //
	ProblemDetail  string `json:"problem_detail"`   //
	LastSendOKAt   int64  `json:"last_send_ok_at"`  //
	LastSendError  string `json:"last_send_error"`  //
	LastSendErrAt  int64  `json:"last_send_err_at"` //
	LastPollOKAt   int64  `json:"last_poll_ok_at"`
	LastPollError  string `json:"last_poll_error"`
	LastPollErrAt  int64  `json:"last_poll_err_at"`
	UnknownMailVia string `json:"unknown_mail_via"` // authserv-id seen on mail that couldn't be verified
}

// throttle lets one event per key through each interval and counts the rest.
type throttle struct {
	mu   sync.Mutex
	seen map[string]*throttled
}

type throttled struct {
	at      time.Time
	skipped int
}

func (t *throttle) allow(key string, every time.Duration) (ok bool, skipped int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.seen == nil {
		t.seen = map[string]*throttled{}
	}
	if len(t.seen) > 5000 {
		for k, v := range t.seen {
			if time.Since(v.at) > every {
				delete(t.seen, k)
			}
		}
	}
	e := t.seen[key]
	if e == nil {
		t.seen[key] = &throttled{at: time.Now()}
		return true, 0
	}
	if time.Since(e.at) < every {
		e.skipped++
		return false, 0
	}
	skipped, e.skipped, e.at = e.skipped, 0, time.Now()
	return true, skipped
}

func (a *App) Health(ctx context.Context, inboxID string) InboxHealth {
	var h InboxHealth
	var raw string
	if a.DB.Row(ctx, `SELECT data FROM inbox_health WHERE inbox_id = ?`, inboxID).Scan(&raw) == nil {
		_ = json.Unmarshal([]byte(raw), &h)
	}
	return h
}

func (a *App) updateHealth(ctx context.Context, inboxID string, change func(h *InboxHealth)) {
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	ctx = context.WithoutCancel(ctx)
	h := a.Health(ctx, inboxID)
	change(&h)
	_, _ = a.DB.X(ctx, `INSERT INTO inbox_health (inbox_id, data, updated_at) VALUES (?, ?, ?)
		ON CONFLICT (inbox_id) DO UPDATE SET data = excluded.data, updated_at = excluded.updated_at`, inboxID, mustJSON(h), db.Now())
}

// noteWebhook records an accepted webhook. Busy channels write at most once
// every 20 seconds.
func (a *App) noteWebhook(ctx context.Context, inboxID string) {
	if ok, _ := a.noted.allow("hook:"+inboxID, 20*time.Second); ok {
		a.updateHealth(ctx, inboxID, func(h *InboxHealth) { h.LastWebhookAt = db.Now() })
	}
}

// webhookProblem logs a refused webhook and shows it on the inbox. Anyone
// can send bad requests, so both are limited to one a minute per inbox.
func (a *App) webhookProblem(ctx context.Context, inboxID, channel, problem, detail string, args ...any) {
	ok, skipped := a.noted.allow("problem:"+inboxID+":"+problem, time.Minute)
	if !ok {
		return
	}
	a.Log.Warn("webhook refused", append([]any{"reason", problem, "channel", channel, "inbox", inboxID, "detail", detail, "similar_since_last", skipped}, args...)...)
	if inboxID != "" {
		a.updateHealth(ctx, inboxID, func(h *InboxHealth) { h.LastProblem, h.ProblemDetail, h.LastProblemAt = problem, detail, db.Now() })
	}
}

func (a *App) noteSend(ctx context.Context, inboxID string, err error) {
	if err == nil {
		if ok, _ := a.noted.allow("send:"+inboxID, 20*time.Second); ok {
			a.updateHealth(ctx, inboxID, func(h *InboxHealth) { h.LastSendOKAt = db.Now() })
		}
		return
	}
	a.updateHealth(ctx, inboxID, func(h *InboxHealth) { h.LastSendError, h.LastSendErrAt = truncate(err.Error(), 300), db.Now() })
}

func (a *App) notePoll(ctx context.Context, inboxID string, err error) {
	a.updateHealth(ctx, inboxID, func(h *InboxHealth) {
		if err == nil {
			h.LastPollOKAt = db.Now()
		} else {
			h.LastPollError, h.LastPollErrAt = truncate(err.Error(), 300), db.Now()
		}
	})
}

// scrubURL drops the request address from an HTTP client error. Provider
// addresses can carry tokens, and errors end up in logs and on messages.
func scrubURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
