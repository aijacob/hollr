package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aijacob/hollr/internal/db"
)

type ContactLite struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Email  string `json:"email"`
	Phone  string `json:"phone"`
	Avatar string `json:"avatar"`
}

type Conversation struct {
	ID              string         `json:"id"`
	Number          int64          `json:"number"`
	InboxID         string         `json:"inbox_id"`
	InboxName       string         `json:"inbox_name"`
	Channel         string         `json:"channel"`
	Contact         ContactLite    `json:"contact"`
	Subject         string         `json:"subject"`
	Status          string         `json:"status"`
	Priority        string         `json:"priority"`
	AssigneeID      string         `json:"assignee_id"`
	AssigneeName    string         `json:"assignee_name"`
	TeamID          string         `json:"team_id"`
	TeamName        string         `json:"team_name"`
	Language        string         `json:"language"`
	SnoozedUntil    int64          `json:"snoozed_until"`
	Attributes      map[string]any `json:"attributes"`
	Tags            []string       `json:"tags"`
	AIActive        bool           `json:"ai_active"`
	SLAPolicyID     string         `json:"sla_policy_id"`
	SLAFirstDue     int64          `json:"sla_first_due"`
	SLAResolveDue   int64          `json:"sla_resolve_due"`
	SLABreached     bool           `json:"sla_breached"`
	FirstResponseAt int64          `json:"first_response_at"`
	ResolvedAt      int64          `json:"resolved_at"`
	WaitingSince    int64          `json:"waiting_since"`
	LastMessageAt   int64          `json:"last_message_at"`
	LastPreview     string         `json:"last_preview"`
	Unread          int            `json:"unread"`
	CreatedAt       int64          `json:"created_at"`
	UpdatedAt       int64          `json:"updated_at"`

	ExternalRef string `json:"-"`
}

const convSelect = `SELECT c.id, c.number, c.inbox_id, i.name, i.channel, c.contact_id, ct.name, ct.email, ct.phone, ct.avatar,
	c.subject, c.status, c.priority, COALESCE(c.assignee_id, ''), COALESCE(u.name, ''), COALESCE(c.team_id, ''), COALESCE(t.name, ''),
	c.language, c.snoozed_until, c.attributes, c.ai_active, c.sla_policy_id, c.sla_first_due, c.sla_resolve_due, c.sla_breached,
	c.first_response_at, c.resolved_at, c.waiting_since, c.last_message_at, c.last_preview, c.created_at, c.updated_at, c.external_ref`

const convFrom = ` FROM conversations c
	JOIN inboxes i ON i.id = c.inbox_id
	JOIN contacts ct ON ct.id = c.contact_id
	LEFT JOIN users u ON u.id = c.assignee_id
	LEFT JOIN teams t ON t.id = c.team_id`

func scanConv(sc interface{ Scan(...any) error }, extra ...any) (*Conversation, error) {
	var c Conversation
	var attrs string
	var ai, breached int
	dest := []any{&c.ID, &c.Number, &c.InboxID, &c.InboxName, &c.Channel, &c.Contact.ID, &c.Contact.Name, &c.Contact.Email,
		&c.Contact.Phone, &c.Contact.Avatar, &c.Subject, &c.Status, &c.Priority, &c.AssigneeID, &c.AssigneeName, &c.TeamID, &c.TeamName,
		&c.Language, &c.SnoozedUntil, &attrs, &ai, &c.SLAPolicyID, &c.SLAFirstDue, &c.SLAResolveDue, &breached,
		&c.FirstResponseAt, &c.ResolvedAt, &c.WaitingSince, &c.LastMessageAt, &c.LastPreview, &c.CreatedAt, &c.UpdatedAt, &c.ExternalRef}
	if err := sc.Scan(append(dest, extra...)...); err != nil {
		return nil, err
	}
	c.AIActive, c.SLABreached = ai == 1, breached == 1
	_ = json.Unmarshal([]byte(attrs), &c.Attributes)
	if c.Attributes == nil {
		c.Attributes = map[string]any{}
	}
	c.Tags = []string{}
	return &c, nil
}

func (a *App) loadTags(ctx context.Context, convs ...*Conversation) error {
	if len(convs) == 0 {
		return nil
	}
	byID := map[string]*Conversation{}
	ph := make([]string, 0, len(convs))
	args := make([]any, 0, len(convs))
	for _, c := range convs {
		byID[c.ID] = c
		ph = append(ph, "?")
		args = append(args, c.ID)
	}
	rows, err := a.DB.Q(ctx, `SELECT conversation_id, tag FROM conversation_tags WHERE conversation_id IN (`+strings.Join(ph, ",")+`) ORDER BY tag`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, tag string
		if err := rows.Scan(&id, &tag); err != nil {
			return err
		}
		if c := byID[id]; c != nil {
			c.Tags = append(c.Tags, tag)
		}
	}
	return rows.Err()
}

// getConv loads a conversation without permission checks (internal use).
func (a *App) getConv(ctx context.Context, id string) (*Conversation, error) {
	c, err := scanConv(a.DB.Row(ctx, convSelect+convFrom+` WHERE c.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return c, a.loadTags(ctx, c)
}

// GetConversation loads a conversation the user may see. Numbers ("1042")
// work as well as ids.
func (a *App) GetConversation(ctx context.Context, u *User, idOrNumber string) (*Conversation, error) {
	var c *Conversation
	var err error
	if n, perr := strconv.ParseInt(strings.TrimPrefix(idOrNumber, "#"), 10, 64); perr == nil && len(idOrNumber) < 12 {
		var id string
		if a.DB.Row(ctx, `SELECT id FROM conversations WHERE number = ?`, n).Scan(&id) != nil {
			return nil, ErrNotFound
		}
		idOrNumber = id
	}
	c, err = a.getConv(ctx, idOrNumber)
	if err != nil {
		return nil, err
	}
	if u != nil && !u.CanSeeConversation(c.TeamID, c.AssigneeID) {
		return nil, ErrNotFound
	}
	return c, nil
}

type ConvFilter struct {
	View      string // mine, unassigned, all, team
	TeamID    string
	Status    string // a status, "active" (open+pending), or "" for any
	InboxID   string
	Tag       string
	Priority  string
	Assignee  string
	ContactID string
	Query     string
	Sort      string // newest, oldest, waiting, priority
	Limit     int
	Offset    int
}

// visibility returns the SQL predicate enforcing read permissions.
func visibility(u *User) (string, []any) {
	if u == nil || u.Can("conversations:read_all") {
		return "1=1", nil
	}
	var parts []string
	var args []any
	if u.Can("conversations:read_assigned") {
		parts = append(parts, `c.assignee_id = ?`)
		args = append(args, u.ID)
	}
	if u.Can("conversations:read_team") {
		parts = append(parts, `(c.team_id IS NULL AND c.assignee_id IS NULL)`)
		if len(u.TeamIDs) > 0 {
			ph := strings.TrimSuffix(strings.Repeat("?,", len(u.TeamIDs)), ",")
			parts = append(parts, `c.team_id IN (`+ph+`)`)
			for _, t := range u.TeamIDs {
				args = append(args, t)
			}
		}
	}
	if len(parts) == 0 {
		return "1=0", nil
	}
	return "(" + strings.Join(parts, " OR ") + ")", args
}

func (a *App) ListConversations(ctx context.Context, u *User, f ConvFilter) ([]*Conversation, int, error) {
	vis, args := visibility(u)
	where := ` WHERE ` + vis
	switch f.View {
	case "mine":
		where += ` AND c.assignee_id = ?`
		args = append(args, u.ID)
	case "unassigned":
		where += ` AND c.assignee_id IS NULL`
	case "team":
		where += ` AND c.team_id = ?`
		args = append(args, f.TeamID)
	case "breached":
		where += ` AND c.sla_breached = 1`
	}
	switch f.Status {
	case "":
	case "active":
		where += ` AND c.status IN ` + a.statusesIn(ctx, "open", "pending")
	default:
		where += ` AND c.status = ?`
		args = append(args, f.Status)
	}
	if f.InboxID != "" {
		where += ` AND c.inbox_id = ?`
		args = append(args, f.InboxID)
	}
	if f.Priority != "" {
		where += ` AND c.priority = ?`
		args = append(args, f.Priority)
	}
	if f.Assignee != "" {
		where += ` AND c.assignee_id = ?`
		args = append(args, f.Assignee)
	}
	if f.ContactID != "" {
		where += ` AND c.contact_id = ?`
		args = append(args, f.ContactID)
	}
	if f.Tag != "" {
		where += ` AND EXISTS (SELECT 1 FROM conversation_tags ctg WHERE ctg.conversation_id = c.id AND ctg.tag = ?)`
		args = append(args, f.Tag)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := db.Contains(q)
		lk := a.DB.Like
		cond := `(` + lk("ct.name") + ` OR ` + lk("ct.email") + ` OR ` + lk("ct.phone") + ` OR ` + lk("c.subject") + `
			OR EXISTS (SELECT 1 FROM messages m WHERE m.conversation_id = c.id AND m.kind <> 'activity' AND (` + lk("m.content") + ` OR ` + lk("m.translation") + `))`
		args = append(args, like, like, like, like, like, like)
		if n, err := strconv.ParseInt(strings.TrimPrefix(q, "#"), 10, 64); err == nil {
			cond += ` OR c.number = ?`
			args = append(args, n)
		}
		where += ` AND ` + cond + `)`
	}

	var total int
	if err := a.DB.Row(ctx, `SELECT COUNT(*)`+convFrom+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	order := ` ORDER BY c.last_message_at DESC`
	switch f.Sort {
	case "oldest":
		order = ` ORDER BY c.last_message_at ASC`
	case "waiting":
		order = ` ORDER BY CASE WHEN c.waiting_since = 0 THEN 1 ELSE 0 END, c.waiting_since ASC`
	case "priority":
		order = ` ORDER BY CASE c.priority WHEN 'urgent' THEN 0 WHEN 'high' THEN 1 WHEN 'normal' THEN 2 ELSE 3 END, c.last_message_at DESC`
	case "sla":
		order = ` ORDER BY CASE WHEN c.sla_first_due = 0 AND c.sla_resolve_due = 0 THEN 1 ELSE 0 END, c.sla_first_due ASC`
	}
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 50
	}
	unread := `, (SELECT COUNT(*) FROM messages m WHERE m.conversation_id = c.id AND m.kind = 'incoming' AND m.created_at >
		COALESCE((SELECT p.last_read_at FROM conversation_participants p WHERE p.conversation_id = c.id AND p.user_id = ?), 0))`
	uid := ""
	if u != nil {
		uid = u.ID
	}
	rows, err := a.DB.Q(ctx, convSelect+unread+convFrom+where+order+` LIMIT ? OFFSET ?`, append(append([]any{uid}, args...), f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []*Conversation{}
	for rows.Next() {
		var unread int
		c, err := scanConv(rows, &unread)
		if err != nil {
			return nil, 0, err
		}
		c.Unread = unread
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return out, total, a.loadTags(ctx, out...)
}

// Counts powers the sidebar badges.
func (a *App) ConversationCounts(ctx context.Context, u *User) (map[string]int, error) {
	vis, args := visibility(u)
	active := a.statusesIn(ctx, "open", "pending")
	q := `SELECT
		COALESCE(SUM(CASE WHEN c.assignee_id = ? AND c.status IN ` + active + ` THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN c.assignee_id IS NULL AND c.status IN ` + active + ` THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN c.status IN ` + active + ` THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN c.sla_breached = 1 AND c.status IN ` + active + ` THEN 1 ELSE 0 END),0)
		FROM conversations c WHERE ` + vis
	var mine, unassigned, all, breached int
	if err := a.DB.Row(ctx, q, append([]any{u.ID}, args...)...).Scan(&mine, &unassigned, &all, &breached); err != nil {
		return nil, err
	}
	return map[string]int{"mine": mine, "unassigned": unassigned, "all": all, "breached": breached}, nil
}

// ---- creation and inbound ----

type InboundMessage struct {
	Inbox       *Inbox
	Contact     *Contact
	Content     string
	ContentType string // text or html
	Subject     string
	ExternalID  string // channel message id, used for dedupe and threading
	ThreadRef   string // email: the conversation's root Message-ID
	ReplyTo     []string
	Attachments []string // attachment ids already saved
	Meta        map[string]any
	// Unverified marks a sender identity taken from an unauthenticated
	// header (email Reply-To); such a message always starts a new thread.
	Unverified bool
}

// nextNumber hands out conversation numbers from a counter row. Updating
// the row locks it until the transaction ends, so concurrent creators queue
// instead of colliding on MAX(number)+1.
func (a *App) nextNumber(ctx context.Context, tx *db.Tx) (int64, error) {
	var n int64
	err := tx.Row(ctx, `UPDATE counters SET n = n + 1 WHERE name = 'conversation' RETURNING n`).Scan(&n)
	return n, err
}

func (a *App) createConversation(ctx context.Context, inbox *Inbox, contact *Contact, subject, ref string, status string) (*Conversation, error) {
	id := db.NewID()
	now := db.Now()
	if status == "" {
		status = "open"
	}
	var team any
	if inbox.TeamID != "" {
		team = inbox.TeamID
	}
	lang := contact.Language
	if lang == "" {
		lang = inbox.Language
	}
	var err error
	for attempt := 0; attempt < 4; attempt++ {
		err = a.DB.Tx(ctx, func(tx *db.Tx) error {
			n, err := a.nextNumber(ctx, tx)
			if err != nil {
				return err
			}
			_, err = tx.X(ctx, `INSERT INTO conversations (id, number, inbox_id, contact_id, subject, status, team_id, language, external_ref,
				ai_active, created_at, updated_at, last_message_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				id, n, inbox.ID, contact.ID, truncate(cleanText(subject), 250), status, team, lang, ref, b2i(inbox.AIEnabled && a.AI().Enabled), now, now, now)
			return err
		})
		if err == nil || !isUnique(err) {
			break
		}
	}
	if err != nil {
		return nil, err
	}
	conv, err := a.getConv(ctx, id)
	if err != nil {
		return nil, err
	}
	a.applySLA(ctx, conv, false)
	return a.getConv(ctx, id)
}

// findThread locates the conversation an inbound message belongs to.
func (a *App) findThread(ctx context.Context, in InboundMessage) (*Conversation, error) {
	var id string
	if in.Inbox.Channel == "email" {
		if in.Unverified {
			// The sender is only claimed (Reply-To): start a new thread
			// rather than trust references to an existing one.
			return nil, ErrNotFound
		}
		refs := append([]string{in.ThreadRef}, in.ReplyTo...)
		for _, r := range refs {
			if r == "" {
				continue
			}
			if a.DB.Row(ctx, `SELECT c.id FROM conversations c WHERE c.inbox_id = ? AND c.external_ref = ? LIMIT 1`, in.Inbox.ID, r).Scan(&id) == nil {
				break
			}
			if a.DB.Row(ctx, `SELECT m.conversation_id FROM messages m JOIN conversations c ON c.id = m.conversation_id
				WHERE c.inbox_id = ? AND m.external_id = ? LIMIT 1`, in.Inbox.ID, r).Scan(&id) == nil {
				break
			}
		}
		if id == "" && !in.Unverified {
			// Fallback: "[#1042]" in the subject.
			if i := strings.Index(in.Subject, "[#"); i >= 0 {
				if j := strings.Index(in.Subject[i:], "]"); j > 2 {
					if n, err := strconv.ParseInt(in.Subject[i+2:i+j], 10, 64); err == nil {
						_ = a.DB.Row(ctx, `SELECT id FROM conversations WHERE number = ? AND contact_id = ?`, n, in.Contact.ID).Scan(&id)
					}
				}
			}
		}
		if id == "" {
			return nil, ErrNotFound
		}
		return a.getConv(ctx, id)
	}
	// Chat channels: the contact's most recent conversation in this inbox
	// continues unless it was resolved more than a day ago.
	err := a.DB.Row(ctx, `SELECT id FROM conversations WHERE inbox_id = ? AND contact_id = ?
		AND (status NOT IN `+a.statusesIn(ctx, "resolved")+` OR resolved_at > ?) ORDER BY last_message_at DESC LIMIT 1`,
		in.Inbox.ID, in.Contact.ID, time.Now().Add(-24*time.Hour).UnixMilli()).Scan(&id)
	if err != nil {
		return nil, ErrNotFound
	}
	return a.getConv(ctx, id)
}

// ReceiveMessage is the single entry point for customer messages from every
// channel.
func (a *App) ReceiveMessage(ctx context.Context, in InboundMessage) (*Conversation, *Message, error) {
	if in.Contact.Blocked {
		return nil, nil, Invalid("contact is blocked")
	}
	// One sender's messages are handled one at a time, so concurrent webhook
	// deliveries can't open two conversations or slip past the dedupe.
	defer a.inbound.Lock("conv\x00" + in.Inbox.ID + "\x00" + in.Contact.ID)()
	if in.ExternalID != "" {
		var dup string
		if a.DB.Row(ctx, `SELECT m.id FROM messages m JOIN conversations c ON c.id = m.conversation_id WHERE c.inbox_id = ? AND m.external_id = ? LIMIT 1`,
			in.Inbox.ID, in.ExternalID).Scan(&dup) == nil {
			return nil, nil, nil // already have it (webhook retry)
		}
		// The key also holds across several instances sharing a database.
		res, err := a.DB.X(ctx, `INSERT INTO inbound_seen (inbox_id, external_id, created_at) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`,
			in.Inbox.ID, in.ExternalID, db.Now())
		if err != nil {
			return nil, nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, nil, nil
		}
		conv, msg, err := a.receive(ctx, in)
		if err != nil {
			// Let the channel's retry deliver it again.
			_, _ = a.DB.X(context.WithoutCancel(ctx), `DELETE FROM inbound_seen WHERE inbox_id = ? AND external_id = ?`, in.Inbox.ID, in.ExternalID)
		}
		return conv, msg, err
	}
	return a.receive(ctx, in)
}

func (a *App) receive(ctx context.Context, in InboundMessage) (*Conversation, *Message, error) {
	conv, err := a.findThread(ctx, in)
	created := false
	if errors.Is(err, ErrNotFound) {
		ref := in.ThreadRef
		if ref == "" {
			ref = in.ExternalID
		}
		subject := in.Subject
		if subject == "" {
			subject = truncate(in.Content, 80)
		}
		conv, err = a.createConversation(ctx, in.Inbox, in.Contact, subject, ref, "open")
		created = true
	}
	if err != nil {
		return nil, nil, err
	}
	return a.appendIncoming(ctx, conv, created, in)
}

// appendIncoming records a customer message on a known conversation and runs
// every side effect: reopen, SLA, automations, assignment, AI, translation.
func (a *App) appendIncoming(ctx context.Context, conv *Conversation, created bool, in InboundMessage) (*Conversation, *Message, error) {
	msg, err := a.addMessage(ctx, conv, Message{
		Kind: "incoming", SenderType: "contact", SenderID: in.Contact.ID, Content: in.Content,
		ContentType: in.ContentType, ExternalID: in.ExternalID, Meta: in.Meta,
	}, in.Attachments)
	if err != nil {
		return nil, nil, err
	}

	now := db.Now()
	reopened := false
	cat := a.statusCategory(ctx, conv.Status)
	if cat == "resolved" || cat == "pending" || conv.Status == "snoozed" {
		reopened = cat == "resolved"
		conv.Status = "open"
		conv.SnoozedUntil = 0
	}
	waiting := conv.WaitingSince
	if waiting == 0 {
		waiting = now
	}
	_, err = a.DB.X(ctx, `UPDATE conversations SET status = ?, snoozed_until = ?, waiting_since = ?, last_message_at = ?, last_preview = ?,
		resolved_at = CASE WHEN ? = 1 THEN 0 ELSE resolved_at END, updated_at = ? WHERE id = ?`,
		conv.Status, conv.SnoozedUntil, waiting, now, truncate(previewOf(msg), 140), b2i(reopened), now, conv.ID)
	if err != nil {
		return nil, nil, err
	}
	if reopened {
		a.addActivity(ctx, conv, System, "Reopened by a new message from the customer")
		a.applySLA(ctx, conv, true)
	}
	conv, _ = a.getConv(ctx, conv.ID)

	if created {
		a.emit(ctx, "conversation.created", conv, msg, nil)
		a.autoAssign(ctx, conv)
		conv, _ = a.getConv(ctx, conv.ID)
	}
	a.emit(ctx, "message.created", conv, msg, nil)

	if conv.AssigneeID != "" {
		a.Notify(ctx, conv.AssigneeID, "message", conv.Contact.displayName()+" replied", previewOf(msg), conv.ID)
	}
	a.afterInbound(ctx, conv, msg)
	return conv, msg, nil
}

func (c ContactLite) displayName() string {
	switch {
	case c.Name != "":
		return c.Name
	case c.Email != "":
		return c.Email
	case c.Phone != "":
		return c.Phone
	}
	return "Visitor"
}

// afterInbound kicks off translation and the AI assistant.
func (a *App) afterInbound(ctx context.Context, conv *Conversation, msg *Message) {
	ai := a.AI()
	if ai.Enabled && ai.AutoTranslate && strings.TrimSpace(msg.Content) != "" {
		a.Enqueue(ctx, "translate", map[string]string{"message_id": msg.ID}, 0)
	}
	if conv.AIActive && ai.Enabled && ai.AssistantEnabled {
		a.Enqueue(ctx, "ai_reply", map[string]string{"conversation_id": conv.ID, "message_id": msg.ID}, 0)
	}
}

// StartConversation lets an agent open an outbound conversation (email,
// WhatsApp template-free sessions, Telegram ...).
func (a *App) StartConversation(ctx context.Context, u *User, ip, inboxID, contactID, subject, content string, attachments []string) (*Conversation, error) {
	inbox, err := a.GetInbox(ctx, inboxID)
	if err != nil {
		return nil, err
	}
	contact, err := a.GetContact(ctx, contactID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(content) == "" {
		return nil, Invalid("Write a message")
	}
	if inbox.Channel == "email" && contact.Email == "" {
		return nil, Invalid("This contact has no email address")
	}
	if inbox.Channel == "whatsapp" && a.ContactExternalID(ctx, contactID, "whatsapp") == "" && contact.Phone == "" {
		return nil, Invalid("This contact has no phone number")
	}
	conv, err := a.createConversation(ctx, inbox, contact, subject, "", "pending")
	if err != nil {
		return nil, err
	}
	if _, err := a.DB.X(ctx, `UPDATE conversations SET assignee_id = ? WHERE id = ?`, u.ID, conv.ID); err != nil {
		return nil, err
	}
	conv, _ = a.getConv(ctx, conv.ID)
	a.emit(ctx, "conversation.created", conv, nil, nil)
	if _, err := a.Reply(ctx, u, ip, conv.ID, ReplyInput{Content: content, Attachments: attachments}); err != nil {
		return nil, err
	}
	return a.getConv(ctx, conv.ID)
}

// ---- replies ----

type ReplyInput struct {
	Content     string   `json:"content"`
	ContentType string   `json:"content_type"`
	Private     bool     `json:"private"`
	Attachments []string `json:"attachments"`
	Translate   bool     `json:"translate"` // translate into the customer's language before sending
	Mentions    []string `json:"mentions"`
}

func (a *App) Reply(ctx context.Context, u *User, ip, convID string, in ReplyInput) (*Message, error) {
	conv, err := a.GetConversation(ctx, u, convID)
	if err != nil {
		return nil, err
	}
	if !u.Can("conversations:reply") {
		return nil, ErrForbidden
	}
	if strings.TrimSpace(in.Content) == "" && len(in.Attachments) == 0 {
		return nil, Invalid("Write a message or attach a file")
	}
	senderType := "agent"
	if u.IsBot {
		senderType = "bot"
	}
	m := Message{Kind: "outgoing", SenderType: senderType, SenderID: u.ID, Content: in.Content, ContentType: in.ContentType, Status: "pending"}
	if in.Private {
		m.Kind, m.Status = "note", "sent"
	}
	if !in.Private && in.Translate && conv.Language != "" {
		agentLang := u.Locale
		if agentLang == "" {
			agentLang = "en"
		}
		if !sameLang(agentLang, conv.Language) {
			translated, err := a.Translate(ctx, in.Content, conv.Language)
			if err != nil {
				return nil, Invalid("Translation failed: %s", err.Error())
			}
			// The customer gets the translation; agents still see the original.
			m.Translation, m.TranslationLang = in.Content, agentLang
			m.Content = translated
		}
	}
	msg, err := a.addMessage(ctx, conv, m, in.Attachments)
	if err != nil {
		return nil, err
	}

	if !in.Private {
		now := db.Now()
		first := conv.FirstResponseAt
		if first == 0 && senderType == "agent" {
			first = now
		}
		status := conv.Status
		if a.statusCategory(ctx, status) == "resolved" {
			status = "open"
		}
		assignee := conv.AssigneeID
		if assignee == "" && senderType == "agent" {
			assignee = u.ID
		}
		var asg any
		if assignee != "" {
			asg = assignee
		}
		_, err = a.DB.X(ctx, `UPDATE conversations SET first_response_at = ?, waiting_since = 0, last_message_at = ?, last_preview = ?,
			status = ?, assignee_id = ?, updated_at = ? WHERE id = ?`, first, now, truncate(previewOf(msg), 140), status, asg, now, conv.ID)
		if err != nil {
			return nil, err
		}
		if conv.AssigneeID == "" && assignee == u.ID {
			a.addActivity(ctx, conv, UserActor(u, ip), u.Name+" self-assigned by replying")
		}
		if senderType == "agent" && conv.AIActive {
			// A human stepped in; the assistant stands down.
			_, _ = a.DB.X(ctx, `UPDATE conversations SET ai_active = 0 WHERE id = ?`, conv.ID)
		}
		a.Enqueue(ctx, "send_message", map[string]string{"message_id": msg.ID}, 0)
	} else {
		a.notifyMentions(ctx, u, conv, msg, in.Mentions)
	}
	conv, _ = a.getConv(ctx, conv.ID)
	a.emit(ctx, "message.created", conv, msg, nil)
	return msg, nil
}

func (a *App) notifyMentions(ctx context.Context, u *User, conv *Conversation, msg *Message, mentions []string) {
	for _, id := range mentions {
		if id == u.ID {
			continue
		}
		// Only colleagues who can open the conversation hear about it: the
		// notification carries the note text.
		if !a.notifyIfVisible(ctx, id, conv, "mention", u.Name+" mentioned you in #"+strconv.FormatInt(conv.Number, 10), msg.Content) {
			continue
		}
		_, _ = a.DB.X(ctx, `INSERT INTO conversation_participants (conversation_id, user_id) VALUES (?, ?) ON CONFLICT DO NOTHING`, conv.ID, id)
	}
}

// notifyIfVisible notifies an active user about conv only when they are
// allowed to see it, and reports whether it did.
func (a *App) notifyIfVisible(ctx context.Context, userID string, conv *Conversation, kind, title, body string) bool {
	if userID == "" {
		return false
	}
	t, err := a.GetUser(ctx, userID)
	if err != nil || t.Status != "active" || !t.CanSeeConversation(conv.TeamID, conv.AssigneeID) {
		return false
	}
	a.Notify(ctx, userID, kind, title, body, conv.ID)
	return true
}

// ---- updates ----

type ConvUpdate struct {
	Status       *string        `json:"status"`
	Priority     *string        `json:"priority"`
	AssigneeID   *string        `json:"assignee_id"`
	TeamID       *string        `json:"team_id"`
	Subject      *string        `json:"subject"`
	SnoozedUntil *int64         `json:"snoozed_until"`
	AddTags      []string       `json:"add_tags"`
	RemoveTags   []string       `json:"remove_tags"`
	Attributes   map[string]any `json:"attributes"`
	AIActive     *bool          `json:"ai_active"`
	Language     *string        `json:"language"`
}

var priorities = []string{"low", "normal", "high", "urgent"}

// UpdateConversation applies changes as user (nil means system/automation)
// and records an activity line for each one.
func (a *App) UpdateConversation(ctx context.Context, u *User, actor Actor, id string, up ConvUpdate) (*Conversation, error) {
	conv, err := a.GetConversation(ctx, u, id)
	if err != nil {
		return nil, err
	}
	if u != nil && !u.Can("conversations:update") {
		return nil, ErrForbidden
	}
	before := *conv
	changes := map[string]any{}
	var activities []string
	sets := []string{}
	args := []any{}
	set := func(col string, v any) {
		sets = append(sets, col+" = ?")
		args = append(args, v)
	}

	if up.Status != nil && *up.Status != conv.Status {
		st := strings.TrimSpace(*up.Status)
		cat := a.statusCategory(ctx, st)
		if cat == "" {
			return nil, Invalid("Unknown status %q", st)
		}
		if st == "snoozed" && (up.SnoozedUntil == nil || *up.SnoozedUntil <= db.Now()) {
			return nil, Invalid("Pick when the conversation should wake up")
		}
		set("status", st)
		if cat == "resolved" {
			set("resolved_at", db.Now())
			set("waiting_since", 0)
		} else if a.statusCategory(ctx, conv.Status) == "resolved" {
			set("resolved_at", 0)
		}
		if st != "snoozed" {
			set("snoozed_until", 0)
		}
		changes["status"] = map[string]string{"from": conv.Status, "to": st}
		label := st
		if st == "snoozed" {
			label = "snoozed until " + time.UnixMilli(*up.SnoozedUntil).In(a.Location()).Format("Mon 2 Jan, 15:04")
		}
		activities = append(activities, actor.Name+" marked as "+label)
		conv.Status = st
	}
	if up.SnoozedUntil != nil && conv.Status == "snoozed" {
		set("snoozed_until", *up.SnoozedUntil)
	}
	if up.Priority != nil && *up.Priority != conv.Priority {
		if !slices.Contains(priorities, *up.Priority) {
			return nil, Invalid("Unknown priority")
		}
		set("priority", *up.Priority)
		changes["priority"] = map[string]string{"from": conv.Priority, "to": *up.Priority}
		activities = append(activities, actor.Name+" set priority to "+*up.Priority)
		conv.Priority = *up.Priority
	}
	if up.AssigneeID != nil && *up.AssigneeID != conv.AssigneeID {
		target := *up.AssigneeID
		// Without the assign permission an agent may only claim an unassigned
		// conversation or hand back their own, never take or drop a colleague's.
		if u != nil && !u.Can("conversations:assign") {
			claim := target == u.ID && conv.AssigneeID == ""
			release := target == "" && conv.AssigneeID == u.ID
			if !claim && !release {
				return nil, ErrForbidden
			}
		}
		if target == "" {
			set("assignee_id", nil)
			activities = append(activities, actor.Name+" unassigned the conversation")
		} else {
			assignee, err := a.GetUser(ctx, target)
			if err != nil {
				return nil, Invalid("That agent doesn't exist")
			}
			if assignee.Status != "active" {
				return nil, Invalid("That agent's account is disabled")
			}
			set("assignee_id", target)
			if u != nil && target == u.ID {
				activities = append(activities, actor.Name+" self-assigned")
			} else {
				activities = append(activities, actor.Name+" assigned to "+assignee.Name)
			}
			if u == nil || target != u.ID {
				a.Notify(ctx, target, "assigned", "You were assigned #"+strconv.FormatInt(conv.Number, 10), conv.Subject, conv.ID)
			}
		}
		changes["assignee_id"] = map[string]string{"from": conv.AssigneeID, "to": target}
		conv.AssigneeID = target
	}
	if up.TeamID != nil && *up.TeamID != conv.TeamID {
		if u != nil && !u.Can("conversations:assign") {
			return nil, ErrForbidden
		}
		if *up.TeamID == "" {
			set("team_id", nil)
			activities = append(activities, actor.Name+" removed the team")
		} else {
			var name string
			if a.DB.Row(ctx, `SELECT name FROM teams WHERE id = ?`, *up.TeamID).Scan(&name) != nil {
				return nil, Invalid("That team doesn't exist")
			}
			set("team_id", *up.TeamID)
			activities = append(activities, actor.Name+" moved to team "+name)
		}
		changes["team_id"] = map[string]string{"from": conv.TeamID, "to": *up.TeamID}
		conv.TeamID = *up.TeamID
	}
	if up.Subject != nil {
		set("subject", truncate(*up.Subject, 250))
	}
	if up.Language != nil {
		set("language", *up.Language)
	}
	if up.AIActive != nil && *up.AIActive != conv.AIActive {
		set("ai_active", b2i(*up.AIActive))
		if *up.AIActive {
			activities = append(activities, actor.Name+" handed the conversation to the AI assistant")
		} else {
			activities = append(activities, actor.Name+" took over from the AI assistant")
		}
		changes["ai_active"] = *up.AIActive
	}
	if up.Attributes != nil {
		for k, v := range up.Attributes {
			if v == nil {
				delete(conv.Attributes, k)
			} else {
				conv.Attributes[k] = v
			}
		}
		set("attributes", mustJSON(conv.Attributes))
		changes["attributes"] = up.Attributes
	}
	if len(sets) > 0 {
		set("updated_at", db.Now())
		args = append(args, conv.ID)
		if _, err := a.DB.X(ctx, `UPDATE conversations SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...); err != nil {
			return nil, err
		}
	}
	for _, t := range up.AddTags {
		t = normTag(t)
		if t == "" || slices.Contains(conv.Tags, t) {
			continue
		}
		_, _ = a.DB.X(ctx, `INSERT INTO tags (name, created_at) VALUES (?, ?) ON CONFLICT (name) DO NOTHING`, t, db.Now())
		_, _ = a.DB.X(ctx, `INSERT INTO conversation_tags (conversation_id, tag) VALUES (?, ?) ON CONFLICT DO NOTHING`, conv.ID, t)
		activities = append(activities, actor.Name+" tagged "+t)
		changes["tags_added"] = append(asStrings(changes["tags_added"]), t)
	}
	for _, t := range up.RemoveTags {
		t = normTag(t)
		res, _ := a.DB.X(ctx, `DELETE FROM conversation_tags WHERE conversation_id = ? AND tag = ?`, conv.ID, t)
		if res != nil {
			if n, _ := res.RowsAffected(); n > 0 {
				activities = append(activities, actor.Name+" removed tag "+t)
				changes["tags_removed"] = append(asStrings(changes["tags_removed"]), t)
			}
		}
	}
	for _, act := range activities {
		a.addActivity(ctx, conv, actor, act)
	}
	after, err := a.getConv(ctx, conv.ID)
	if err != nil {
		return nil, err
	}
	if len(changes) > 0 {
		if s, ok := changes["status"]; ok {
			to := s.(map[string]string)["to"]
			if a.statusCategory(ctx, to) == "resolved" && a.statusCategory(ctx, before.Status) != "resolved" {
				a.onResolved(ctx, after)
			}
			if a.statusCategory(ctx, to) != "resolved" && a.statusCategory(ctx, before.Status) == "resolved" {
				a.applySLA(ctx, after, true)
			}
		}
		if _, ok := changes["priority"]; ok {
			a.applySLA(ctx, after, false)
		}
		a.emit(ctx, "conversation.updated", after, nil, changes)
	}
	return after, nil
}

func asStrings(v any) []string {
	s, _ := v.([]string)
	return s
}

func normTag(t string) string {
	return strings.ToLower(strings.Join(strings.Fields(t), "-"))
}

func (a *App) DeleteConversation(ctx context.Context, u *User, ip, id string) error {
	conv, err := a.GetConversation(ctx, u, id)
	if err != nil {
		return err
	}
	if !u.Can("conversations:delete") {
		return ErrForbidden
	}
	files := a.attachmentFiles(ctx, `c.id = ?`, conv.ID)
	if _, err := a.DB.X(ctx, `DELETE FROM conversations WHERE id = ?`, conv.ID); err != nil {
		return err
	}
	a.removeFiles(files)
	a.Audit(ctx, UserActor(u, ip), "conversation.deleted", "conversation", conv.ID, map[string]any{"number": conv.Number})
	a.Hub.Publish(Event{Type: "conversation.deleted", Data: map[string]string{"id": conv.ID}, ConversationID: conv.ID,
		TeamID: conv.TeamID, AssigneeID: conv.AssigneeID, AgentsOnly: true})
	return nil
}

func (a *App) MarkRead(ctx context.Context, u *User, convID string) error {
	_, err := a.DB.X(ctx, `INSERT INTO conversation_participants (conversation_id, user_id, last_read_at) VALUES (?, ?, ?)
		ON CONFLICT (conversation_id, user_id) DO UPDATE SET last_read_at = excluded.last_read_at`, convID, u.ID, db.Now())
	return err
}

// ---- the event pipeline ----

type ctxKey int

const automationDepthKey ctxKey = 1

// emit fans an event out to realtime clients, automations and webhooks.
func (a *App) emit(ctx context.Context, event string, conv *Conversation, msg *Message, changes map[string]any) {
	if conv == nil {
		return
	}
	data := map[string]any{"conversation": conv}
	if msg != nil {
		data["message"] = msg
	}
	if changes != nil {
		data["changes"] = changes
	}
	a.Hub.Publish(Event{Type: event, Data: data, ConversationID: conv.ID, TeamID: conv.TeamID, AssigneeID: conv.AssigneeID,
		Public: publicEvent(conv, msg)})

	depth, _ := ctx.Value(automationDepthKey).(int)
	if depth < 3 {
		a.runAutomations(context.WithValue(ctx, automationDepthKey, depth+1), event, conv, msg, changes)
	}
	a.queueWebhooks(ctx, event, data)
}

// ---- resolution side effects ----

func (a *App) onResolved(ctx context.Context, conv *Conversation) {
	inbox, err := a.GetInbox(ctx, conv.InboxID)
	if err != nil || !inbox.CSATEnabled {
		return
	}
	var sent int
	_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM csat WHERE conversation_id = ? AND created_at > ?`, conv.ID, time.Now().Add(-24*time.Hour).UnixMilli()).Scan(&sent)
	if sent > 0 {
		return
	}
	delay := time.Duration(a.General().CSATDelayMins) * time.Minute
	a.Enqueue(ctx, "csat_send", map[string]string{"conversation_id": conv.ID}, delay)
}

func previewOf(m *Message) string {
	if m == nil {
		return ""
	}
	c := m.Content
	if m.ContentType == "html" {
		c = stripHTML(c)
	}
	c = strings.Join(strings.Fields(c), " ")
	if c == "" && len(m.Attachments) > 0 {
		return "📎 " + m.Attachments[0].Filename
	}
	return c
}

func sameLang(a, b string) bool {
	base := func(s string) string { return strings.ToLower(strings.SplitN(strings.SplitN(s, "-", 2)[0], "_", 2)[0]) }
	return base(a) == base(b)
}

// RunSnoozeWakeups reopens snoozed conversations whose time has come.
func (a *App) wakeSnoozed(ctx context.Context) {
	rows, err := a.DB.Q(ctx, `SELECT id FROM conversations WHERE status = 'snoozed' AND snoozed_until > 0 AND snoozed_until <= ?`, db.Now())
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		open := "open"
		conv, err := a.UpdateConversation(ctx, nil, System, id, ConvUpdate{Status: &open})
		if err == nil && conv.AssigneeID != "" {
			a.Notify(ctx, conv.AssigneeID, "snooze", fmt.Sprintf("#%d is back from snooze", conv.Number), conv.Subject, conv.ID)
		}
	}
}

// autoResolveIdle resolves conversations waiting on the customer for too long.
func (a *App) autoResolveIdle(ctx context.Context) {
	days := a.General().AutoResolveDays
	if days <= 0 {
		return
	}
	cutoff := time.Now().Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
	rows, err := a.DB.Q(ctx, `SELECT id FROM conversations WHERE status IN `+a.statusesIn(ctx, "pending")+` AND last_message_at < ? LIMIT 200`, cutoff)
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	resolved := "resolved"
	for _, id := range ids {
		_, _ = a.UpdateConversation(ctx, nil, Actor{Type: "system", Name: "Auto-resolve"}, id, ConvUpdate{Status: &resolved})
	}
}

func (a *App) runScheduler(ctx context.Context) {
	a.wakeSnoozed(ctx)
	a.checkSLAs(ctx)
	a.autoResolveIdle(ctx)
	_, _ = a.DB.X(ctx, `DELETE FROM sessions WHERE expires_at < ?`, db.Now())
	_, _ = a.DB.X(ctx, `DELETE FROM portal_tokens WHERE expires_at < ?`, db.Now())
	_, _ = a.DB.X(ctx, `DELETE FROM jobs WHERE status = 'failed' AND created_at < ?`, time.Now().Add(-14*24*time.Hour).UnixMilli())
	_, _ = a.DB.X(ctx, `DELETE FROM inbound_seen WHERE created_at < ?`, time.Now().Add(-30*24*time.Hour).UnixMilli())
	a.requeueStaleJobs(ctx)
	a.cleanOrphanAttachments(ctx)
}
