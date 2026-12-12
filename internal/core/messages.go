package core

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/aijacob/hollr/internal/db"
)

type Message struct {
	ID              string         `json:"id"`
	ConversationID  string         `json:"conversation_id"`
	Kind            string         `json:"kind"`        // incoming, outgoing, note, activity
	SenderType      string         `json:"sender_type"` // contact, agent, bot, system
	SenderID        string         `json:"sender_id"`
	SenderName      string         `json:"sender_name"`
	SenderAvatar    string         `json:"sender_avatar"`
	Content         string         `json:"content"`
	ContentType     string         `json:"content_type"`
	Translation     string         `json:"translation"`
	TranslationLang string         `json:"translation_lang"`
	Status          string         `json:"status"`
	ExternalID      string         `json:"external_id"`
	Meta            map[string]any `json:"meta"`
	Attachments     []Attachment   `json:"attachments"`
	CreatedAt       int64          `json:"created_at"`
}

type Attachment struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
	Mime     string `json:"mime"`
	Size     int64  `json:"size"`
	URL      string `json:"url"`

	path string
}

const MaxUpload = 25 << 20

func (a *App) addMessage(ctx context.Context, conv *Conversation, m Message, attachmentIDs []string) (*Message, error) {
	m.ID = db.NewID()
	m.ConversationID = conv.ID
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
	if m.ContentType == "html" {
		m.Content = sanitizeHTML(m.Content)
	}
	err := a.DB.Tx(ctx, func(tx *db.Tx) error {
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
	})
	if err != nil {
		return nil, err
	}
	return a.GetMessage(ctx, m.ID)
}

// addActivity writes a system line ("Sara assigned to Omar") into the thread.
func (a *App) addActivity(ctx context.Context, conv *Conversation, actor Actor, text string) {
	m, err := a.addMessage(ctx, conv, Message{Kind: "activity", SenderType: actor.Type, SenderID: actor.ID, Content: text}, nil)
	if err == nil {
		a.Hub.Publish(Event{Type: "message.created", Data: map[string]any{"conversation": conv, "message": m},
			ConversationID: conv.ID, TeamID: conv.TeamID, AssigneeID: conv.AssigneeID, AgentsOnly: true})
	}
}

const msgSelect = `SELECT m.id, m.conversation_id, m.kind, m.sender_type, m.sender_id,
	COALESCE(u.name, ct.name, ''), COALESCE(u.avatar, ct.avatar, ''),
	m.content, m.content_type, m.translation, m.translation_lang, m.status, m.external_id, m.meta, m.created_at
	FROM messages m
	LEFT JOIN users u ON u.id = m.sender_id AND m.sender_type IN ('agent','bot','user')
	LEFT JOIN contacts ct ON ct.id = m.sender_id AND m.sender_type = 'contact'`

func scanMsg(sc interface{ Scan(...any) error }) (*Message, error) {
	var m Message
	var meta string
	if err := sc.Scan(&m.ID, &m.ConversationID, &m.Kind, &m.SenderType, &m.SenderID, &m.SenderName, &m.SenderAvatar,
		&m.Content, &m.ContentType, &m.Translation, &m.TranslationLang, &m.Status, &m.ExternalID, &meta, &m.CreatedAt); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(meta), &m.Meta)
	if m.Meta == nil {
		m.Meta = map[string]any{}
	}
	m.Attachments = []Attachment{}
	return &m, nil
}

func (a *App) GetMessage(ctx context.Context, id string) (*Message, error) {
	m, err := scanMsg(a.DB.Row(ctx, msgSelect+` WHERE m.id = ?`, id))
	if err != nil {
		return nil, ErrNotFound
	}
	return m, a.loadAttachments(ctx, m)
}

// ListMessages returns a conversation's thread. includePrivate=false hides
// notes and activity (used for the widget and portal).
func (a *App) ListMessages(ctx context.Context, convID string, includePrivate bool, before int64, limit int) ([]*Message, error) {
	q := msgSelect + ` WHERE m.conversation_id = ?`
	args := []any{convID}
	if !includePrivate {
		q += ` AND m.kind IN ('incoming','outgoing')`
	}
	if before > 0 {
		q += ` AND m.created_at < ?`
		args = append(args, before)
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	q += ` ORDER BY m.created_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := a.DB.Q(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Message
	for rows.Next() {
		m, err := scanMsg(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Oldest first for display.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	if out == nil {
		out = []*Message{}
	}
	return out, a.loadAttachments(ctx, out...)
}

func (a *App) loadAttachments(ctx context.Context, msgs ...*Message) error {
	if len(msgs) == 0 {
		return nil
	}
	byID := map[string]*Message{}
	ph := make([]string, 0, len(msgs))
	args := make([]any, 0, len(msgs))
	for _, m := range msgs {
		byID[m.ID] = m
		ph = append(ph, "?")
		args = append(args, m.ID)
	}
	rows, err := a.DB.Q(ctx, `SELECT id, message_id, filename, mime, size, path FROM attachments WHERE message_id IN (`+strings.Join(ph, ",")+`) ORDER BY created_at`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var at Attachment
		var mid string
		if err := rows.Scan(&at.ID, &mid, &at.Filename, &at.Mime, &at.Size, &at.path); err != nil {
			return err
		}
		at.URL = "/files/" + at.ID + "/" + urlSafeName(at.Filename) + "?t=" + a.Sign("file", at.ID)
		if m := byID[mid]; m != nil {
			m.Attachments = append(m.Attachments, at)
		}
	}
	return rows.Err()
}

func (a *App) setMessageStatus(ctx context.Context, id, status, errText string) {
	if id == "" {
		return
	}
	q := `UPDATE messages SET status = ? WHERE id = ?`
	args := []any{status, id}
	if errText != "" {
		m, err := a.GetMessage(ctx, id)
		if err == nil {
			m.Meta["error"] = errText
			q = `UPDATE messages SET status = ?, meta = ? WHERE id = ?`
			args = []any{status, mustJSON(m.Meta), id}
		}
	}
	if _, err := a.DB.X(ctx, q, args...); err != nil {
		return
	}
	if m, err := a.GetMessage(ctx, id); err == nil {
		if conv, err := a.getConv(ctx, m.ConversationID); err == nil {
			a.Hub.Publish(Event{Type: "message.updated", Data: map[string]any{"message": m}, ConversationID: conv.ID,
				TeamID: conv.TeamID, AssigneeID: conv.AssigneeID})
		}
	}
}

// MarkDelivered updates outgoing messages from channel receipts.
func (a *App) MarkDelivered(ctx context.Context, externalID, status string) {
	var id string
	if a.DB.Row(ctx, `SELECT id FROM messages WHERE external_id = ? AND kind = 'outgoing' LIMIT 1`, externalID).Scan(&id) == nil {
		a.setMessageStatus(ctx, id, status, "")
	}
}

// ---- attachments ----

var unsafeName = regexp.MustCompile(`[^\p{L}\p{N}._-]+`)

func urlSafeName(n string) string {
	n = unsafeName.ReplaceAllString(n, "-")
	if n == "" {
		n = "file"
	}
	return truncate(n, 80)
}

// SaveAttachment stores bytes on disk and returns an unlinked attachment
// that a message can claim.
func (a *App) SaveAttachment(ctx context.Context, filename, mimeType string, r io.Reader) (*Attachment, error) {
	filename = filepath.Base(strings.TrimSpace(filename))
	if filename == "" || filename == "." || filename == "/" {
		filename = "file"
	}
	id := db.NewID()
	dir := filepath.Join(a.Cfg.DataDir, "uploads", time.Now().Format("2006/01"))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	rel := filepath.Join(time.Now().Format("2006/01"), id+"-"+urlSafeName(filename))
	f, err := os.OpenFile(filepath.Join(a.Cfg.DataDir, "uploads", rel), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o640)
	if err != nil {
		return nil, err
	}
	head := make([]byte, 512)
	n, _ := io.ReadFull(r, head)
	head = head[:n]
	if mimeType == "" || mimeType == "application/octet-stream" {
		mimeType = http.DetectContentType(head)
		if ext := mime.TypeByExtension(filepath.Ext(filename)); ext != "" && strings.HasPrefix(mimeType, "application/octet") {
			mimeType = ext
		}
	}
	size, err := io.Copy(f, io.MultiReader(strings.NewReader(string(head)), io.LimitReader(r, MaxUpload)))
	cerr := f.Close()
	if err == nil {
		err = cerr
	}
	if err == nil && size > MaxUpload {
		err = Invalid("Files can be at most 25 MB")
	}
	if err != nil {
		_ = os.Remove(filepath.Join(a.Cfg.DataDir, "uploads", rel))
		return nil, err
	}
	_, err = a.DB.X(ctx, `INSERT INTO attachments (id, filename, mime, size, path, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		id, filename, mimeType, size, rel, db.Now())
	if err != nil {
		return nil, err
	}
	return &Attachment{ID: id, Filename: filename, Mime: mimeType, Size: size, path: rel,
		URL: "/files/" + id + "/" + urlSafeName(filename) + "?t=" + a.Sign("file", id)}, nil
}

// OpenAttachment returns the file for a signed download link.
func (a *App) OpenAttachment(ctx context.Context, id, token string) (*Attachment, *os.File, error) {
	if token != a.Sign("file", id) {
		return nil, nil, ErrNotFound
	}
	var at Attachment
	if err := a.DB.Row(ctx, `SELECT id, filename, mime, size, path FROM attachments WHERE id = ?`, id).
		Scan(&at.ID, &at.Filename, &at.Mime, &at.Size, &at.path); err != nil {
		return nil, nil, ErrNotFound
	}
	f, err := os.Open(filepath.Join(a.Cfg.DataDir, "uploads", filepath.Clean("/"+at.path)))
	if err != nil {
		return nil, nil, ErrNotFound
	}
	return &at, f, nil
}

func (a *App) readAttachment(at Attachment) ([]byte, error) {
	return os.ReadFile(filepath.Join(a.Cfg.DataDir, "uploads", filepath.Clean("/"+at.path)))
}

func (a *App) cleanOrphanAttachments(ctx context.Context) {
	cutoff := time.Now().Add(-24 * time.Hour).UnixMilli()
	rows, err := a.DB.Q(ctx, `SELECT id, path FROM attachments WHERE message_id IS NULL AND created_at < ? LIMIT 500`, cutoff)
	if err != nil {
		return
	}
	type item struct{ id, path string }
	var items []item
	for rows.Next() {
		var it item
		if rows.Scan(&it.id, &it.path) == nil {
			items = append(items, it)
		}
	}
	rows.Close()
	for _, it := range items {
		_ = os.Remove(filepath.Join(a.Cfg.DataDir, "uploads", filepath.Clean("/"+it.path)))
		_, _ = a.DB.X(ctx, `DELETE FROM attachments WHERE id = ?`, it.id)
	}
}

// ---- delivery ----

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
	if msg.Status == "sent" || msg.Status == "delivered" || msg.Status == "read" {
		return nil
	}
	conv, err := a.getConv(ctx, msg.ConversationID)
	if err != nil {
		return nil
	}
	inbox, err := a.GetInbox(ctx, conv.InboxID)
	if err != nil {
		return nil
	}
	contact, err := a.GetContact(ctx, conv.Contact.ID)
	if err != nil {
		return nil
	}
	ch, ok := a.channels[inbox.Channel]
	if !ok {
		a.setMessageStatus(ctx, msg.ID, "failed", "no channel driver for "+inbox.Channel)
		return nil
	}
	extID, err := ch.Send(ctx, inbox, conv, contact, msg)
	if err != nil {
		var perm PermanentError
		if asPermanent(err, &perm) {
			a.setMessageStatus(ctx, msg.ID, "failed", perm.Error())
			return nil
		}
		return err
	}
	if extID != "" {
		_, _ = a.DB.X(ctx, `UPDATE messages SET external_id = ? WHERE id = ?`, extID, msg.ID)
		if conv.ExternalRef == "" {
			_, _ = a.DB.X(ctx, `UPDATE conversations SET external_ref = ? WHERE id = ?`, extID, conv.ID)
		}
	}
	a.setMessageStatus(ctx, msg.ID, "sent", "")
	return nil
}

// PermanentError marks failures that retrying won't fix (bad recipient,
// 24h WhatsApp window closed ...).
type PermanentError struct{ Msg string }

func (e PermanentError) Error() string { return e.Msg }

func asPermanent(err error, out *PermanentError) bool {
	if p, ok := err.(PermanentError); ok {
		*out = p
		return true
	}
	return false
}

// ---- HTML helpers ----

var (
	tagRe        = regexp.MustCompile(`(?s)<[^>]*>`)
	scriptRe     = regexp.MustCompile(`(?is)<(script|style|iframe|object|embed|form|input|button|textarea|select|meta|link|base)[^>]*>.*?</(script|style|iframe|object|embed|form|textarea|select)>|<(script|style|iframe|object|embed|form|input|button|textarea|select|meta|link|base)[^>]*/?>`)
	eventAttrRe  = regexp.MustCompile(`(?i)\s+on[a-z]+\s*=\s*("[^"]*"|'[^']*'|[^\s>]+)`)
	jsURLRe      = regexp.MustCompile(`(?i)(href|src|action|xlink:href)\s*=\s*("\s*(javascript|vbscript|data):[^"]*"|'\s*(javascript|vbscript|data):[^']*'|(javascript|vbscript|data):[^\s>]+)`)
	styleAttrRe  = regexp.MustCompile(`(?i)\s+style\s*=\s*("[^"]*expression[^"]*"|'[^']*expression[^']*')`)
	blockBreakRe = regexp.MustCompile(`(?i)<\s*(br|/p|/div|/li|/tr|/h[1-6])\s*/?>`)
)

// sanitizeHTML strips active content from email HTML. The agent UI also
// renders HTML inside a sandboxed iframe with no script permission, so this
// is a second layer, not the only one.
func sanitizeHTML(s string) string {
	s = scriptRe.ReplaceAllString(s, "")
	s = eventAttrRe.ReplaceAllString(s, "")
	s = jsURLRe.ReplaceAllString(s, `$1="#"`)
	s = styleAttrRe.ReplaceAllString(s, "")
	return s
}

func stripHTML(s string) string {
	s = scriptRe.ReplaceAllString(s, "")
	s = blockBreakRe.ReplaceAllString(s, "\n")
	s = tagRe.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	lines := strings.Split(s, "\n")
	out := lines[:0]
	blank := 0
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" {
			blank++
			if blank > 1 {
				continue
			}
		} else {
			blank = 0
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// textToHTML renders plain text replies as simple HTML for email.
func textToHTML(s string) string {
	paras := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n\n")
	var b strings.Builder
	for _, p := range paras {
		if strings.TrimSpace(p) == "" {
			continue
		}
		b.WriteString("<p>")
		b.WriteString(strings.ReplaceAll(html.EscapeString(p), "\n", "<br>"))
		b.WriteString("</p>")
	}
	return b.String()
}

func humanSize(n int64) string {
	switch {
	case n > 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(1<<20))
	case n > 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d B", n)
}
