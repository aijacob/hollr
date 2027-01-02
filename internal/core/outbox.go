package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/aijacob/hollr/internal/db"
)

// A message, the conversation update that goes with it and the job that acts
// on it are written in one transaction, so a crash or a failed write can't
// leave one without the others.

type execFunc func(ctx context.Context, q string, args ...any) (sql.Result, error)

// errDuplicate rolls back an inbound message that is already stored.
var errDuplicate = errors.New("already received")

// insertMessage fills in m's defaults and writes it with its attachments.
func insertMessage(ctx context.Context, tx *db.Tx, m *Message, attachmentIDs []string) error {
	m.ID = db.NewID()
	m.CreatedAt = db.Now()
	if m.ContentType == "" {
		m.ContentType = "text"
	}
	if m.Status == "" {
		m.Status = "sent"
	}
	if m.Meta == nil {
		m.Meta = map[string]any{}
	}
	m.Content, m.Translation = cleanText(m.Content), cleanText(m.Translation)
	if m.ContentType == "html" {
		m.Content = sanitizeHTML(m.Content)
	}
	_, err := tx.X(ctx, `INSERT INTO messages (id, conversation_id, kind, sender_type, sender_id, content, content_type, translation,
		translation_lang, status, external_id, meta, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.ConversationID, m.Kind, m.SenderType, m.SenderID, m.Content, m.ContentType, m.Translation, m.TranslationLang,
		m.Status, m.ExternalID, mustJSON(m.Meta), m.CreatedAt)
	if err != nil {
		return err
	}
	for _, aid := range attachmentIDs {
		if _, err := tx.X(ctx, `UPDATE attachments SET message_id = ? WHERE id = ? AND message_id IS NULL`, m.ID, aid); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) addMessage(ctx context.Context, conv *Conversation, m Message, attachmentIDs []string) (*Message, error) {
	m.ConversationID = conv.ID
	if err := a.DB.Tx(ctx, func(tx *db.Tx) error { return insertMessage(ctx, tx, &m, attachmentIDs) }); err != nil {
		return nil, err
	}
	return a.GetMessage(ctx, m.ID)
}

// storeOutgoing writes a customer-visible message, runs update (the
// conversation changes that belong to it) and queues its delivery.
func (a *App) storeOutgoing(ctx context.Context, conv *Conversation, m Message, attachmentIDs []string, update func(tx *db.Tx, m *Message) error) (*Message, error) {
	m.ConversationID, m.Kind, m.Status = conv.ID, "outgoing", "pending"
	err := a.DB.Tx(ctx, func(tx *db.Tx) error {
		if err := insertMessage(ctx, tx, &m, attachmentIDs); err != nil {
			return err
		}
		if update != nil {
			if err := update(tx, &m); err != nil {
				return err
			}
		}
		return insertJob(ctx, tx.X, "send_message", sendKey(m.ID), map[string]string{"message_id": m.ID}, 0)
	})
	if err != nil {
		return nil, err
	}
	a.wake("send_message")
	return a.GetMessage(ctx, m.ID)
}

// inboundEffects is the payload of the job that follows a stored customer
// message. It is written together with the message and normally runs right
// away; if the process dies first, a worker picks it up.
type inboundEffects struct {
	ConversationID string `json:"conversation_id"`
	MessageID      string `json:"message_id"`
	Created        bool   `json:"created"`
	Reopened       bool   `json:"reopened"`
}

// storeIncoming records a customer message on conv, or on a new conversation
// when conv is nil, together with everything that must not get lost.
func (a *App) storeIncoming(ctx context.Context, conv *Conversation, in InboundMessage) (*Conversation, *Message, error) {
	now := db.Now()
	eff := inboundEffects{Created: conv == nil}
	status, waiting, snoozed := "open", now, int64(0)
	if conv != nil {
		status, snoozed = conv.Status, conv.SnoozedUntil
		cat := a.statusCategory(ctx, conv.Status)
		if cat == "resolved" || cat == "pending" || conv.Status == "snoozed" {
			eff.Reopened = cat == "resolved"
			status, snoozed = "open", 0
		}
	}
	aiActive := in.Inbox.AIEnabled && a.AI().Enabled && !in.NoAI
	jobID := db.NewID()
	m := Message{Kind: "incoming", SenderType: "contact", SenderID: in.Contact.ID, Content: in.Content, ContentType: in.ContentType,
		ExternalID: in.ExternalID, Meta: in.Meta}
	var err error
	for attempt := 0; attempt < 4; attempt++ {
		err = a.DB.Tx(ctx, func(tx *db.Tx) error {
			if in.ExternalID != "" {
				// The key also holds across several instances sharing a database.
				res, err := tx.X(ctx, `INSERT INTO inbound_seen (inbox_id, external_id, created_at) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`,
					in.Inbox.ID, in.ExternalID, now)
				if err != nil {
					return err
				}
				if n, _ := res.RowsAffected(); n == 0 {
					return errDuplicate
				}
			}
			if conv != nil {
				m.ConversationID = conv.ID
			} else {
				id, err := a.insertConversation(ctx, tx, in.Inbox, in.Contact, in.Subject, in.ThreadRef, "open", aiActive)
				if err != nil {
					return err
				}
				m.ConversationID = id
			}
			if err := insertMessage(ctx, tx, &m, in.Attachments); err != nil {
				return err
			}
			preview := previewOf(&m)
			if preview == "" && len(in.Attachments) > 0 {
				var name string
				if tx.Row(ctx, `SELECT filename FROM attachments WHERE id = ?`, in.Attachments[0]).Scan(&name) == nil {
					preview = "📎 " + name
				}
			}
			if _, err := tx.X(ctx, `UPDATE conversations SET status = ?, snoozed_until = ?, waiting_since = CASE WHEN waiting_since = 0 THEN ? ELSE waiting_since END,
				last_message_at = ?, last_preview = ?, resolved_at = CASE WHEN ? = 1 THEN 0 ELSE resolved_at END, updated_at = ? WHERE id = ?`,
				status, snoozed, waiting, now, truncate(preview, 140), b2i(eff.Reopened), now, m.ConversationID); err != nil {
				return err
			}
			if eff.Reopened {
				if err := closeResolutions(ctx, tx.X, m.ConversationID, now); err != nil {
					return err
				}
			}
			eff.ConversationID, eff.MessageID = m.ConversationID, m.ID
			_, err := tx.X(ctx, `INSERT INTO jobs (id, kind, payload, status, attempts, run_at, claimed_at, created_at) VALUES (?, 'inbound_effects', ?, 'running', 1, ?, ?, ?)`,
				jobID, mustJSON(eff), now, now, now)
			return err
		})
		if err == nil || !isUnique(err) {
			break
		}
	}
	if err != nil {
		return nil, nil, err
	}
	c, msg, err := a.inboundEffects(ctx, eff)
	if err != nil {
		// The message is safe; a worker finishes the rest.
		a.Log.Warn("inbound follow-up will be retried", "conversation", eff.ConversationID, "err", err)
		_, _ = a.DB.X(context.WithoutCancel(ctx), `UPDATE jobs SET status = 'queued', run_at = ? WHERE id = ?`, time.Now().Add(15*time.Second).UnixMilli(), jobID)
		msg, _ = a.GetMessage(ctx, eff.MessageID)
		c, _ = a.getConv(ctx, eff.ConversationID)
		return c, msg, nil
	}
	_, _ = a.DB.X(context.WithoutCancel(ctx), `DELETE FROM jobs WHERE id = ?`, jobID)
	return c, msg, nil
}

// inboundEffects runs what follows a customer message: SLA, automations,
// assignment, notifications, webhooks, AI and translation.
func (a *App) inboundEffects(ctx context.Context, p inboundEffects) (*Conversation, *Message, error) {
	conv, err := a.getConv(ctx, p.ConversationID)
	if err != nil {
		return nil, nil, err
	}
	msg, err := a.GetMessage(ctx, p.MessageID)
	if err != nil {
		return nil, nil, err
	}
	if p.Reopened {
		a.addActivity(ctx, conv, System, "Reopened by a new message from the customer")
	}
	if p.Created || p.Reopened {
		a.applySLA(ctx, conv, p.Reopened)
		if conv, err = a.getConv(ctx, conv.ID); err != nil {
			return nil, nil, err
		}
	}
	if p.Created {
		a.emit(ctx, "conversation.created", conv, msg, nil)
		a.autoAssign(ctx, conv)
		if conv, err = a.getConv(ctx, conv.ID); err != nil {
			return nil, nil, err
		}
	}
	a.emit(ctx, "message.created", conv, msg, nil)
	if conv.AssigneeID != "" {
		a.Notify(ctx, conv.AssigneeID, "message", conv.Contact.displayName()+" replied", previewOf(msg), conv.ID)
	}
	a.afterInbound(ctx, conv, msg)
	return conv, msg, nil
}

func (a *App) jobInboundEffects(ctx context.Context, payload json.RawMessage) error {
	var p inboundEffects
	if err := json.Unmarshal(payload, &p); err != nil {
		return PermanentError{err.Error()}
	}
	_, _, err := a.inboundEffects(ctx, p)
	if errors.Is(err, ErrNotFound) {
		return nil // deleted meanwhile
	}
	return err
}

// ---- resolution history ----

// A conversation can be resolved, reopened and resolved again. Each time is
// kept, so reopening doesn't erase work from the reports.

func openResolution(ctx context.Context, exec execFunc, convID, agentID string, at int64) error {
	_, err := exec(ctx, `INSERT INTO resolutions (id, conversation_id, agent_id, resolved_at) VALUES (?, ?, ?, ?)`, db.NewID(), convID, agentID, at)
	return err
}

func closeResolutions(ctx context.Context, exec execFunc, convID string, at int64) error {
	_, err := exec(ctx, `UPDATE resolutions SET reopened_at = ? WHERE conversation_id = ? AND reopened_at = 0`, at, convID)
	return err
}
