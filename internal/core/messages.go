package core

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/aijacob/hollr/internal/db"
	xhtml "golang.org/x/net/html"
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
	if m.SenderName == "" {
		switch m.Meta["origin"] { // written in Meta's own apps, not in Hollr
		case "messenger":
			m.SenderName = "Facebook Page"
		case "instagram":
			m.SenderName = "Instagram"
		}
	}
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
	out := []*Message{}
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
			var pub any
			if pm := PublicMessage(m); pm != nil {
				pub = map[string]any{"message": pm}
			}
			a.Hub.Publish(Event{Type: "message.updated", Data: map[string]any{"message": m}, ConversationID: conv.ID,
				TeamID: conv.TeamID, AssigneeID: conv.AssigneeID, Public: pub})
		}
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
	mimeType = normalizeMime(mimeType)
	if mimeType == "" || mimeType == "application/octet-stream" {
		mimeType = normalizeMime(http.DetectContentType(head))
		if ext := normalizeMime(mime.TypeByExtension(filepath.Ext(filename))); ext != "" && mimeType == "application/octet-stream" {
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

// normalizeMime reduces a client-supplied content type to its bare,
// lower-case media type ("image/SVG+xml; charset=x" becomes "image/svg+xml").
func normalizeMime(ct string) string {
	if ct == "" {
		return ""
	}
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return "application/octet-stream"
	}
	return strings.ToLower(mt)
}

// InlineSafe reports whether a stored attachment type may be shown in the
// browser rather than downloaded. Scriptable types (HTML, SVG, XML) never are.
func InlineSafe(ct string) bool {
	switch normalizeMime(ct) {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/avif", "image/bmp", "application/pdf":
		return true
	}
	mt := normalizeMime(ct)
	return strings.HasPrefix(mt, "audio/") || strings.HasPrefix(mt, "video/")
}

// OpenAttachment returns the file for a signed download link.
func (a *App) OpenAttachment(ctx context.Context, id, token string) (*Attachment, *os.File, error) {
	if subtle.ConstantTimeCompare([]byte(token), []byte(a.Sign("file", id))) != 1 {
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

// attachmentFiles lists the stored files of messages in conversations
// matching where (a condition on c), so they can be removed from disk after
// the rows go away through ON DELETE CASCADE.
func (a *App) attachmentFiles(ctx context.Context, where string, args ...any) []string {
	rows, err := a.DB.Q(ctx, `SELECT at.path FROM attachments at JOIN messages m ON m.id = at.message_id
		JOIN conversations c ON c.id = m.conversation_id WHERE `+where, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if rows.Scan(&p) == nil {
			out = append(out, p)
		}
	}
	return out
}

func (a *App) removeFiles(paths []string) {
	for _, p := range paths {
		_ = os.Remove(filepath.Join(a.Cfg.DataDir, "uploads", filepath.Clean("/"+p)))
	}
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

// cleanText makes text from outside storable everywhere: Postgres rejects
// NUL bytes and invalid UTF-8 (a mislabelled email charset), which would
// otherwise fail the insert again on every retry.
func cleanText(s string) string {
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "")
	}
	return strings.ToValidUTF8(s, "\uFFFD")
}

// ---- HTML helpers ----

var (
	tagRe        = regexp.MustCompile(`(?s)<[^>]*>`)
	scriptRe     = regexp.MustCompile(`(?is)<(script|style|iframe|object|embed|form|input|button|textarea|select|meta|link|base)[^>]*>.*?</(script|style|iframe|object|embed|form|textarea|select)>|<(script|style|iframe|object|embed|form|input|button|textarea|select|meta|link|base)[^>]*/?>`)
	blockBreakRe = regexp.MustCompile(`(?i)<\s*(br|/p|/div|/li|/tr|/h[1-6])\s*/?>`)
)

// sanitizeHTML keeps the formatting of email HTML and drops everything
// active. It re-serialises a parsed token stream against an allowlist, so
// split or nested tags and entity-encoded URLs can't smuggle script through.
// The agent UI also renders HTML in a sandboxed iframe with no script
// permission, so this is a second layer, not the only one.
func sanitizeHTML(s string) string {
	z := xhtml.NewTokenizer(strings.NewReader(s))
	var b strings.Builder
	skip := 0 // depth inside an element whose content is dropped
	for {
		tt := z.Next()
		if tt == xhtml.ErrorToken {
			return b.String()
		}
		tok := z.Token()
		name := tok.Data
		switch tt {
		case xhtml.TextToken:
			if skip == 0 {
				b.WriteString(xhtml.EscapeString(tok.Data))
			}
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			if dropContent[name] {
				if tt == xhtml.StartTagToken && !voidTags[name] {
					skip++
				}
				continue
			}
			if skip > 0 || !allowedTags[name] {
				continue
			}
			b.WriteByte('<')
			b.WriteString(name)
			for _, at := range tok.Attr {
				k := strings.ToLower(at.Key)
				if at.Namespace != "" || !allowedAttrs[k] {
					continue
				}
				v := at.Val
				if urlAttrs[k] && !safeURL(v, k == "src") {
					continue
				}
				if k == "style" && !safeStyle(v) {
					continue
				}
				b.WriteByte(' ')
				b.WriteString(k)
				b.WriteString(`="`)
				b.WriteString(xhtml.EscapeString(v))
				b.WriteByte('"')
			}
			if tt == xhtml.SelfClosingTagToken {
				b.WriteString(" /")
			}
			b.WriteByte('>')
		case xhtml.EndTagToken:
			if dropContent[name] {
				if skip > 0 {
					skip--
				}
				continue
			}
			if skip > 0 || !allowedTags[name] || voidTags[name] {
				continue
			}
			b.WriteString("</" + name + ">")
		}
		// Comments and doctypes are dropped.
	}
}

func wordSet(words string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}

var (
	allowedTags = wordSet(`a abbr address b bdi bdo big blockquote br caption center cite code col colgroup dd del div dl dt em
		font h1 h2 h3 h4 h5 h6 hr i img ins kbd li ol p pre q s small span strike strong sub sup table tbody td tfoot th
		thead tr tt u ul wbr`)
	voidTags    = wordSet(`br col hr img wbr input meta link base`)
	dropContent = wordSet(`script style iframe frame frameset object embed applet form input button textarea select option
		meta link base head title svg math template noscript xml video audio canvas portal`)
	allowedAttrs = wordSet(`href src alt title width height align valign colspan rowspan border cellpadding cellspacing
		bgcolor color face size dir lang style class start type cite datetime`)
	urlAttrs = wordSet(`href src cite`)
)

// safeURL allows web, mail and phone links, inline images and cid: parts.
func safeURL(v string, image bool) bool {
	v = strings.TrimSpace(v)
	u, err := url.Parse(v)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "", "http", "https", "mailto", "tel", "cid":
		// A scheme hidden behind control characters parses as a path.
		return !strings.ContainsAny(v, "\x00\t\n\r") && !strings.Contains(strings.ToLower(v), "script:")
	case "data":
		return image && strings.HasPrefix(strings.ToLower(u.Opaque), "image/") && !strings.HasPrefix(strings.ToLower(u.Opaque), "image/svg")
	}
	return false
}

func safeStyle(v string) bool {
	l := strings.ToLower(v)
	return !strings.Contains(l, "expression") && !strings.Contains(l, "url(") && !strings.Contains(l, "javascript:") &&
		!strings.Contains(l, "behavior") && !strings.Contains(l, "@import") && !strings.Contains(l, "\\")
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
