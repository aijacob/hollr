package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf16"

	"github.com/aijacob/hollr/internal/db"
)

// ---- sending, part by part ----

// A message can go out as several provider messages (each attachment, then
// the text, long text in pieces). Every part has a row that is written
// before the request and completed after it. That makes retries safe: parts
// already sent are skipped, and a part whose request was interrupted is
// reported as unconfirmed rather than sent twice.
type sendParts struct {
	a      *App
	msg    *Message
	rows   map[int]partRow
	legacy int // parts sent by versions that kept progress in meta
	last   string
}

type partRow struct{ ext, status string }

func (a *App) partsOf(ctx context.Context, msg *Message) (*sendParts, error) {
	p := &sendParts{a: a, msg: msg, rows: map[int]partRow{}}
	if n, ok := msg.Meta["parts_sent"].(float64); ok {
		p.legacy = int(n)
		p.last, _ = msg.Meta["parts_last_id"].(string)
	}
	rows, err := a.DB.Q(ctx, `SELECT part, external_id, status FROM message_parts WHERE message_id = ? ORDER BY part`, msg.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n int
		var r partRow
		if err := rows.Scan(&n, &r.ext, &r.status); err != nil {
			return nil, err
		}
		p.rows[n] = r
	}
	return p, rows.Err()
}

// do sends part i once. send returns the provider's id for it.
func (p *sendParts) do(ctx context.Context, i int, send func() (string, error)) error {
	if i < p.legacy {
		return nil
	}
	if r, ok := p.rows[i]; ok {
		if r.status == "sending" {
			return UnknownOutcomeError{"Hollr stopped while sending it"}
		}
		p.last = r.ext
		return nil
	}
	res, err := p.a.DB.X(ctx, `INSERT INTO message_parts (message_id, part, status, updated_at) VALUES (?, ?, 'sending', ?) ON CONFLICT DO NOTHING`,
		p.msg.ID, i, db.Now())
	if err != nil {
		return err // nothing was sent yet
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return UnknownOutcomeError{"another worker is already sending it"}
	}
	ext, err := send()
	// The outcome has to be recorded even if the job's time is up.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	if err != nil {
		if !asUnknownOutcome(err) {
			_, _ = p.a.DB.X(sctx, `DELETE FROM message_parts WHERE message_id = ? AND part = ?`, p.msg.ID, i)
		}
		return err
	}
	p.last, p.rows[i] = ext, partRow{ext, "sent"}
	for try := 0; try < 3; try++ {
		if _, err = p.a.DB.X(sctx, `UPDATE message_parts SET status = 'sent', external_id = ?, updated_at = ? WHERE message_id = ? AND part = ? AND status = 'sending'`,
			ext, db.Now(), p.msg.ID, i); err == nil {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	// Sent, but not recorded. The row still says "sending", so a retry
	// reports the part as unconfirmed instead of repeating it.
	p.a.Log.Error("recording a sent message failed", "message", p.msg.ID, "part", i, "err", err)
	return nil
}

// partTag travels with a message to the provider and comes back in its
// receipts, which settles parts whose answer was lost.
func partTag(messageID string, part int) string { return fmt.Sprintf("hollr:%s:%d", messageID, part) }

// settlePart completes an unconfirmed part from a receipt carrying its tag
// and sends whatever is still missing. It reports whether tag was ours.
func (a *App) settlePart(ctx context.Context, tag, externalID string) bool {
	rest, ok := strings.CutPrefix(tag, "hollr:")
	if !ok {
		return false
	}
	id, num, ok := strings.Cut(rest, ":")
	var part int
	if _, err := fmt.Sscanf(num, "%d", &part); !ok || err != nil {
		return false
	}
	res, err := a.DB.X(ctx, `UPDATE message_parts SET status = 'sent', external_id = ?, updated_at = ? WHERE message_id = ? AND part = ? AND status = 'sending'`,
		externalID, db.Now(), id, part)
	if err != nil {
		return true
	}
	if n, _ := res.RowsAffected(); n == 1 {
		// Only resume a message that was given up on; otherwise its own send
		// job is still running and finishes the bookkeeping itself.
		var status string
		if a.DB.Row(ctx, `SELECT status FROM messages WHERE id = ?`, id).Scan(&status) == nil && status == "unknown" {
			_ = a.requeueMessage(ctx, id)
		}
	}
	return true
}

func (a *App) requeueMessage(ctx context.Context, id string) error {
	err := a.DB.Tx(ctx, func(tx *db.Tx) error {
		if _, err := tx.X(ctx, `UPDATE messages SET status = 'pending' WHERE id = ?`, id); err != nil {
			return err
		}
		return requeueSend(ctx, tx, id)
	})
	if err == nil {
		a.wake("send_message")
	}
	return err
}

func requeueSend(ctx context.Context, tx *db.Tx, id string) error {
	if _, err := tx.X(ctx, `DELETE FROM jobs WHERE job_key = ? AND status <> 'running'`, sendKey(id)); err != nil {
		return err
	}
	return insertJob(ctx, tx.X, "send_message", sendKey(id), map[string]string{"message_id": id}, 0)
}

// RetryMessage sends a failed or unconfirmed message again at an agent's
// request. Parts that are known to have arrived are not repeated.
func (a *App) RetryMessage(ctx context.Context, u *User, ip, id string) (*Message, error) {
	m, err := a.GetMessage(ctx, id)
	if err != nil {
		return nil, err
	}
	conv, err := a.GetConversation(ctx, u, m.ConversationID)
	if err != nil {
		return nil, err
	}
	if !u.Can("conversations:reply") {
		return nil, ErrForbidden
	}
	if m.Kind != "outgoing" || (m.Status != "failed" && m.Status != "unknown") {
		return nil, Invalid("Only a message that wasn't delivered can be sent again")
	}
	delete(m.Meta, "error")
	err = a.DB.Tx(ctx, func(tx *db.Tx) error {
		// Only the first of two quick clicks gets past this.
		res, err := tx.X(ctx, `UPDATE messages SET status = 'pending', meta = ? WHERE id = ? AND status IN ('failed', 'unknown')`, mustJSON(m.Meta), id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return Invalid("Only a message that wasn't delivered can be sent again")
		}
		// A part the provider accepted and later reported as failed is new work.
		if _, err := tx.X(ctx, `DELETE FROM message_parts WHERE message_id = ? AND status IN ('sending', 'failed')`, id); err != nil {
			return err
		}
		return requeueSend(ctx, tx, id)
	})
	if err != nil {
		return nil, err
	}
	a.wake("send_message")
	a.Audit(ctx, UserActor(u, ip), "message.resent", "conversation", conv.ID, map[string]any{"message": id})
	a.setMessageStatus(ctx, id, "pending", "")
	return a.GetMessage(ctx, id)
}

// ---- receipts ----

var receiptRank = map[string]int{"pending": 0, "failed": 0, "unknown": 0, "stored": 0, "sent": 1, "delivered": 2, "read": 3}

// MarkDelivered applies a channel receipt ("delivered" or "read"). A message
// sent in several parts counts as delivered once every part is.
func (a *App) MarkDelivered(ctx context.Context, externalID, status string) {
	if externalID == "" {
		return
	}
	var id string
	var part int
	if a.DB.Row(ctx, `SELECT message_id, part FROM message_parts WHERE external_id = ? LIMIT 1`, externalID).Scan(&id, &part) == nil {
		var cur string
		_ = a.DB.Row(ctx, `SELECT status FROM message_parts WHERE message_id = ? AND part = ?`, id, part).Scan(&cur)
		if receiptRank[status] > receiptRank[cur] {
			_, _ = a.DB.X(ctx, `UPDATE message_parts SET status = ?, updated_at = ? WHERE message_id = ? AND part = ?`, status, db.Now(), id, part)
		}
		a.raiseStatus(ctx, id, a.partsStatus(ctx, id))
		return
	}
	if a.DB.Row(ctx, `SELECT id FROM messages WHERE external_id = ? AND kind = 'outgoing' LIMIT 1`, externalID).Scan(&id) == nil {
		a.raiseStatus(ctx, id, status)
	}
}

// partsStatus is the status every part of a message has reached.
func (a *App) partsStatus(ctx context.Context, id string) string {
	rows, err := a.DB.Q(ctx, `SELECT status FROM message_parts WHERE message_id = ?`, id)
	if err != nil {
		return "sent"
	}
	defer rows.Close()
	low := "read"
	n := 0
	for rows.Next() {
		var s string
		if rows.Scan(&s) == nil {
			n++
			if receiptRank[s] < receiptRank[low] {
				low = s
			}
		}
	}
	if n == 0 || receiptRank[low] == 0 {
		return "sent"
	}
	return low
}

// raiseStatus moves a message's status forward. Receipts can arrive out of
// order; a late "delivered" never undoes "read".
func (a *App) raiseStatus(ctx context.Context, id, status string) {
	var cur string
	if a.DB.Row(ctx, `SELECT status FROM messages WHERE id = ?`, id).Scan(&cur) != nil || receiptRank[status] <= receiptRank[cur] {
		return
	}
	// "pending" with parts still to go stays pending until its job is done.
	if cur == "pending" {
		var jobs int
		_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM jobs WHERE job_key = ? AND status IN ('queued', 'running')`, sendKey(id)).Scan(&jobs)
		if jobs > 0 {
			return
		}
	}
	a.setMessageStatus(ctx, id, status, "")
}

// MarkFailed records that the provider accepted a message but couldn't
// deliver it.
func (a *App) MarkFailed(ctx context.Context, externalID, reason string) {
	if externalID == "" {
		return
	}
	var id string
	if a.DB.Row(ctx, `SELECT message_id FROM message_parts WHERE external_id = ? LIMIT 1`, externalID).Scan(&id) == nil {
		_, _ = a.DB.X(ctx, `UPDATE message_parts SET status = 'failed', updated_at = ? WHERE external_id = ?`, db.Now(), externalID)
	} else if a.DB.Row(ctx, `SELECT id FROM messages WHERE external_id = ? AND kind = 'outgoing' LIMIT 1`, externalID).Scan(&id) != nil {
		return
	}
	a.setMessageStatus(ctx, id, "failed", reason)
}

// MarkReadBefore applies a receipt that covers everything sent to a contact
// through an inbox up to a moment in time, which is how Messenger reports.
func (a *App) MarkReadBefore(ctx context.Context, inboxID, contactID string, until int64, status string) {
	rows, err := a.DB.Q(ctx, `SELECT m.id, m.status FROM messages m JOIN conversations c ON c.id = m.conversation_id
		WHERE c.inbox_id = ? AND c.contact_id = ? AND m.kind = 'outgoing' AND m.status IN ('sent', 'delivered') AND m.created_at <= ?
		ORDER BY m.created_at DESC LIMIT 200`, inboxID, contactID, until)
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id, cur string
		if rows.Scan(&id, &cur) == nil && receiptRank[status] > receiptRank[cur] {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		_, _ = a.DB.X(ctx, `UPDATE message_parts SET status = ?, updated_at = ? WHERE message_id = ? AND status <> 'failed'`, status, db.Now(), id)
		a.setMessageStatus(ctx, id, status, "")
	}
}

// ---- the send job ----

// jobSendMessage hands an outgoing message to its channel.
func (a *App) jobSendMessage(ctx context.Context, payload json.RawMessage) error {
	var p struct {
		MessageID string `json:"message_id"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return nil
	}
	msg, err := a.GetMessage(ctx, p.MessageID)
	if err != nil {
		return nil // deleted meanwhile
	}
	if msg.Status != "pending" {
		return nil
	}
	conv, err := a.getConv(ctx, msg.ConversationID)
	if err != nil {
		return err
	}
	inbox, err := a.GetInbox(ctx, conv.InboxID)
	if err != nil {
		return err
	}
	contact, err := a.GetContact(ctx, conv.Contact.ID)
	if err != nil {
		return err
	}
	ch, ok := a.channels[inbox.Channel]
	if !ok {
		a.setMessageStatus(ctx, msg.ID, "failed", "no channel driver for "+inbox.Channel)
		return nil
	}
	extID, err := ch.Send(ctx, inbox, conv, contact, msg)
	// From here on the outcome is recorded even if the deadline has passed.
	ctx = context.WithoutCancel(ctx)
	if err != nil {
		a.noteSend(ctx, inbox.ID, err)
		var perm PermanentError
		if asPermanent(err, &perm) {
			a.setMessageStatus(ctx, msg.ID, "failed", perm.Error())
			return nil
		}
		if asUnknownOutcome(err) {
			a.Log.Warn("message not confirmed by the provider", "message", msg.ID, "channel", inbox.Channel, "err", err)
			a.setMessageStatus(ctx, msg.ID, "unknown", "Not confirmed by the channel. It may have arrived, so check before sending it again.")
			return nil
		}
		return err
	}
	a.noteSend(ctx, inbox.ID, nil)
	if extID != "" {
		_, _ = a.DB.X(ctx, `UPDATE messages SET external_id = ? WHERE id = ?`, extID, msg.ID)
		if conv.ExternalRef == "" {
			_, _ = a.DB.X(ctx, `UPDATE conversations SET external_ref = ? WHERE id = ? AND external_ref = ''`, extID, conv.ID)
		}
	}
	status := a.partsStatus(ctx, msg.ID) // a receipt may have come in already
	if s, ok := msg.Meta["delivery"].(string); ok && s != "" {
		status = s
	}
	a.setMessageStatus(ctx, msg.ID, status, "")
	return nil
}

// ---- provider requests that send something ----

// doSend performs a request that can't safely be repeated. If the
// connection fails after the request went out, the error says the outcome
// is unknown; before that it is an ordinary, retryable error.
func (a *App) doSend(req *http.Request) (*http.Response, error) {
	var wrote atomic.Bool
	trace := &httptrace.ClientTrace{WroteHeaders: func() { wrote.Store(true) }}
	resp, err := a.HTTP.Do(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	if err != nil && wrote.Load() {
		return nil, UnknownOutcomeError{scrubURL(err).Error()}
	}
	if err != nil {
		return nil, scrubURL(err)
	}
	return resp, nil
}

// readAnswer reads a provider's reply. Losing it after a send means the
// outcome is unknown.
func readAnswer(resp *http.Response, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, UnknownOutcomeError{err.Error()}
	}
	return b, nil
}

// ---- long text ----

func runeLen(r rune) int  { return 1 }
func byteLen(r rune) int  { return len(string(r)) }
func utf16Len(r rune) int { return len(utf16.Encode([]rune{r})) }
func isBreak(r rune) bool { return r == ' ' || r == '\n' || r == '\t' }

// splitText cuts text into pieces of at most max units, preferably at a
// paragraph, line or word boundary, so channels with a length limit get the
// whole message instead of a truncated one.
func splitText(s string, max int, size func(rune) int) []string {
	s = strings.TrimSpace(s)
	var out []string
	rs := []rune(s)
	for len(rs) > 0 {
		used, end := 0, 0
		for end < len(rs) {
			n := size(rs[end])
			if used+n > max {
				break
			}
			used += n
			end++
		}
		if end < len(rs) {
			cut := 0
			for _, sep := range []string{"\n\n", "\n", " "} {
				if i := strings.LastIndex(string(rs[:end]), sep); i > 0 {
					if n := len([]rune(string(rs[:end])[:i])); n > end/2 {
						cut = n
						break
					}
				}
			}
			if cut > 0 {
				end = cut
			}
			if end == 0 {
				end = 1
			}
		}
		if piece := strings.TrimSpace(string(rs[:end])); piece != "" {
			out = append(out, piece)
		}
		for end < len(rs) && isBreak(rs[end]) {
			end++
		}
		rs = rs[end:]
	}
	return out
}
