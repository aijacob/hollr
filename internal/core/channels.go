package core

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Channel delivers outgoing messages for one kind of inbox.
type Channel interface {
	Send(ctx context.Context, inbox *Inbox, conv *Conversation, contact *Contact, msg *Message) (externalID string, err error)
}

// WebhookChannel handles inbound HTTP callbacks from a provider.
type WebhookChannel interface {
	Webhook(ctx context.Context, inbox *Inbox, w http.ResponseWriter, r *http.Request)
}

// PollingChannel fetches new messages on a timer (IMAP, Telegram polling).
type PollingChannel interface {
	Poll(ctx context.Context, inbox *Inbox) error
}

func (a *App) registerChannels() {
	meta := &metaChannel{a: a}
	a.channels = map[string]Channel{
		"livechat":  &liveChatChannel{a: a},
		"email":     &emailChannel{a: a},
		"whatsapp":  &whatsAppChannel{a: a},
		"messenger": meta,
		"instagram": meta,
		"telegram":  &telegramChannel{a: a},
		"api":       &apiChannel{a: a},
	}
}

// HandleWebhook routes /webhooks/{channel}/{inbox} to the right driver.
func (a *App) HandleWebhook(w http.ResponseWriter, r *http.Request, channel, inboxID string) {
	inbox, err := a.GetInbox(r.Context(), inboxID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		http.Error(w, "try again", http.StatusServiceUnavailable)
		return
	}
	if err != nil || inbox.Channel != channel || !inbox.Enabled {
		reason := "no such inbox"
		if err == nil && !inbox.Enabled {
			reason = "the inbox is turned off"
		}
		if ok, skipped := a.noted.allow("hook404", time.Minute); ok {
			a.Log.Warn("webhook refused", "reason", reason, "channel", channel, "inbox", truncate(inboxID, 40), "similar_since_last", skipped)
		}
		http.NotFound(w, r)
		return
	}
	ch, ok := a.channels[channel].(WebhookChannel)
	if !ok {
		http.NotFound(w, r)
		return
	}
	ch.Webhook(r.Context(), inbox, w, r)
}

// runPollers checks every polled inbox (IMAP), several at once so one slow
// mail server doesn't hold up the others.
func (a *App) runPollers(ctx context.Context) {
	a.pollInboxes(ctx, 8, func(in *Inbox) bool { return in.Channel != "telegram" })
}

// runTelegramPollers long-polls each bot in polling mode: the request stays
// open until a message arrives, so replies don't wait for a timer.
func (a *App) runTelegramPollers(context.Context) {
	a.pollInboxes(a.quitCtx, 50, func(in *Inbox) bool { return in.Channel == "telegram" })
}

func (a *App) pollInboxes(ctx context.Context, parallel int, want func(*Inbox) bool) {
	inboxes, err := a.ListInboxes(ctx)
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, parallel)
	for _, in := range inboxes {
		p, ok := a.channels[in.Channel].(PollingChannel)
		if !in.Enabled || !ok || !want(in) {
			continue
		}
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() {
				if r := recover(); r != nil {
					a.Log.Error("poll panic", "inbox", in.Name, "panic", r)
				}
				<-slots
				wg.Done()
			}()
			err := p.Poll(ctx, in)
			if errors.Is(err, errNotPolled) || ctx.Err() != nil {
				return
			}
			if err != nil {
				if ok, skipped := a.noted.allow("poll:"+in.ID+err.Error(), 10*time.Minute); ok {
					a.Log.Warn("poll failed", "inbox", in.Name, "channel", in.Channel, "err", err, "similar_since_last", skipped)
				}
				a.notePoll(ctx, in.ID, err)
				return
			}
			if ok, _ := a.noted.allow("pollok:"+in.ID, 5*time.Minute); ok {
				a.notePoll(ctx, in.ID, nil)
			}
		}()
	}
	wg.Wait()
}

// errNotPolled is returned by Poll for an inbox that isn't set to polling.
var errNotPolled = errors.New("not polled")

// fetchToAttachment downloads a remote file (channel media) into storage.
func (a *App) fetchToAttachment(ctx context.Context, url, filename, mimeType string, headers map[string]string) (*Attachment, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := a.Media.Do(req)
	if err != nil {
		return nil, blockedErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("download %d", resp.StatusCode)
	}
	if mimeType == "" {
		mimeType = resp.Header.Get("Content-Type")
	}
	return a.SaveAttachment(ctx, filename, mimeType, resp.Body)
}

func verifyHMAC(secret string, body []byte, sigHex string) bool {
	if secret == "" {
		return false // an empty key is public knowledge
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(expected), []byte(strings.TrimPrefix(sigHex, "sha256="))) == 1
}

func readBody(r *http.Request) []byte {
	b, _ := io.ReadAll(io.LimitReader(r.Body, 10<<20))
	return b
}

func ptr[T any](v T) *T { return &v }

// ================= live chat =================

type liveChatChannel struct{ a *App }

// Send has nothing to deliver: the widget receives messages over its
// WebSocket the moment they are created. But a visitor who has left sees
// nothing, so a person's reply is followed up by email if they gave one.
func (c *liveChatChannel) Send(ctx context.Context, inbox *Inbox, conv *Conversation, contact *Contact, msg *Message) (string, error) {
	if msg.SenderType == "agent" && contact.Email != "" {
		// One email collects everything written in the meantime.
		_ = c.a.enqueueKeyed(ctx, "widget_email", "widget_email:"+conv.ID, map[string]any{"conversation_id": conv.ID, "since": msg.CreatedAt}, 3*time.Minute)
	}
	return "", nil
}

// jobWidgetEmail sends a visitor the replies they weren't there to see.
// Only people's replies are mailed, never the AI's: the address is whatever
// the visitor typed, and nobody should be able to make Hollr mail a stranger
// by chatting with a bot.
func (a *App) jobWidgetEmail(ctx context.Context, payload json.RawMessage) error {
	var p struct {
		ConversationID string `json:"conversation_id"`
		Since          int64  `json:"since"`
	}
	_ = json.Unmarshal(payload, &p)
	if a.Hub.CustomerWatching(p.ConversationID) {
		return nil
	}
	conv, err := a.getConv(ctx, p.ConversationID)
	if err != nil {
		return nil
	}
	contact, err := a.GetContact(ctx, conv.Contact.ID)
	if err != nil || contact.Email == "" || contact.Blocked {
		return nil
	}
	msgs, err := a.ListMessages(ctx, conv.ID, false, 0, 50)
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, m := range msgs {
		if m.CreatedAt < p.Since {
			continue
		}
		if m.Kind == "incoming" {
			return nil // they came back and carried on in the chat
		}
		if m.SenderType != "agent" {
			continue
		}
		b.WriteString("<p><b>" + html.EscapeString(m.SenderName) + "</b></p>")
		if m.ContentType == "html" {
			b.WriteString(textToHTML(stripHTML(m.Content)))
		} else {
			b.WriteString(textToHTML(m.Content))
		}
		for _, at := range m.Attachments {
			b.WriteString(`<p><a href="` + html.EscapeString(a.PublicURL()+at.URL) + `">` + html.EscapeString(at.Filename) + `</a></p>`)
		}
	}
	if b.Len() == 0 {
		return nil
	}
	g := a.General()
	ar := strings.HasPrefix(conv.Language, "ar")
	subject, foot, dir := "New reply from "+g.Name, "You're getting this because you left your email in our website chat. To answer, open the chat on our website again.", "ltr"
	if ar {
		subject, foot, dir = "رد جديد من "+g.Name, "وصلتك هذه الرسالة لأنك تركت بريدك في دردشة موقعنا. للرد، افتح الدردشة على موقعنا مرة أخرى.", "rtl"
	}
	if a.Portal().Enabled {
		link := `<a href="` + html.EscapeString(a.PublicURL()) + `/portal">`
		if ar {
			foot += " أو " + link + "تابع المحادثة هنا</a>."
		} else {
			foot += " Or " + link + "continue the conversation here</a>."
		}
	}
	err = a.SendSystemEmail(ctx, contact.Email, subject, `<div dir="`+dir+`">`+b.String()+`<p style="color:#666;font-size:13px">`+foot+`</p></div>`)
	var ve ValidationError
	if errors.As(err, &ve) {
		return nil // email isn't set up
	}
	return err
}

// VisitorToken binds a visitor id to this install so it can't be forged.
func (a *App) VisitorToken(visitorID string) string {
	return visitorID + "." + a.Sign("visitor", visitorID)
}

func (a *App) ParseVisitorToken(tok string) (string, bool) {
	id, sig, ok := strings.Cut(tok, ".")
	if !ok || len(id) < 10 {
		return "", false
	}
	return id, subtle.ConstantTimeCompare([]byte(sig), []byte(a.Sign("visitor", id))) == 1
}

type WidgetSession struct {
	Token          string       `json:"token"`
	Contact        *Contact     `json:"contact"`
	ConversationID string       `json:"conversation_id"`
	Inbox          WidgetConfig `json:"inbox"`
}

type WidgetConfig struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Workspace      string `json:"workspace"`
	Logo           string `json:"logo"`
	Greeting       string `json:"greeting"`
	GreetingAr     string `json:"greeting_ar"`
	Color          string `json:"color"`
	Position       string `json:"position"`
	AskEmail       bool   `json:"ask_email"`
	Online         bool   `json:"online"`
	OfflineMessage string `json:"offline_message"`
	ShowArticles   bool   `json:"show_articles"`
	AIEnabled      bool   `json:"ai_enabled"`
}

func (a *App) WidgetConfigFor(ctx context.Context, inbox *Inbox) WidgetConfig {
	var cfg LiveChatConfig
	_ = inbox.Decode(&cfg)
	g := a.General()
	online := false
	for id := range a.Hub.Online() {
		if u, err := a.GetUser(ctx, id); err == nil && u.Availability == "online" && !u.IsBot {
			online = true
			break
		}
	}
	return WidgetConfig{
		ID: inbox.ID, Name: inbox.Name, Workspace: g.Name, Logo: g.Logo, Greeting: cfg.Greeting, GreetingAr: cfg.GreetingAr,
		Color: orDefault(cfg.Color, g.Accent), Position: orDefault(cfg.Position, "right"), AskEmail: cfg.AskEmail,
		Online: online && a.InBusinessHours(ctx, "", time.Now()), OfflineMessage: cfg.OfflineMessage, ShowArticles: cfg.ShowArticles,
		AIEnabled: inbox.AIEnabled && a.AI().Enabled && a.AI().AssistantEnabled,
	}
}

type WidgetIdentify struct {
	Token    string `json:"token"`
	Name     string `json:"name"`
	Email    string `json:"email"`
	Phone    string `json:"phone"`
	Language string `json:"language"`
	UserID   string `json:"user_id"`   // the site's own user id, for verified identity
	UserHash string `json:"user_hash"` // HMAC-SHA256(identity_secret, user_id)
}

// StartWidgetSession returns (or creates) the visitor behind a widget token.
func (a *App) StartWidgetSession(ctx context.Context, inbox *Inbox, in WidgetIdentify) (*WidgetSession, error) {
	if inbox.Channel != "livechat" {
		return nil, ErrNotFound
	}
	var cfg struct {
		IdentitySecret string `json:"identity_secret"`
	}
	_ = inbox.Decode(&cfg)

	visitorID, ok := a.ParseVisitorToken(in.Token)
	if !ok {
		visitorID = "v_" + randToken(12)
	}
	hint := ContactInput{}
	if in.Name != "" {
		hint.Name = &in.Name
	}
	if in.Email != "" {
		e := strings.ToLower(strings.TrimSpace(in.Email))
		if !validEmail(e) {
			return nil, Invalid("Enter a valid email address")
		}
		hint.Email = &e
	}
	if in.Phone != "" {
		hint.Phone = &in.Phone
	}
	if in.Language != "" {
		hint.Language = &in.Language
	}

	// The contact this browser's visitor token currently points at, if any.
	var tokenContact string
	_ = a.DB.Row(ctx, `SELECT contact_id FROM contact_identities WHERE channel = 'livechat' AND external_id = ?`, visitorID).Scan(&tokenContact)
	newVisitor := func() { visitorID, tokenContact = "v_"+randToken(12), "" }

	var contact *Contact
	var err error
	if in.UserID != "" && cfg.IdentitySecret != "" {
		// Verified identity: the site vouches for this user, so we can link to
		// their existing contact and history safely.
		if !verifyHMAC(cfg.IdentitySecret, []byte(in.UserID), in.UserHash) {
			return nil, Invalid("identity verification failed")
		}
		contact, err = a.resolveContact(ctx, "livechat_user", in.UserID, hint, false)
		if err == nil {
			if tokenContact != "" && tokenContact != contact.ID {
				// The token belongs to someone else (an earlier anonymous
				// session, or another user on a shared browser): start a
				// fresh token for this user instead of reusing it.
				newVisitor()
			}
			if tokenContact == "" {
				_, err = a.DB.X(ctx, `INSERT INTO contact_identities (id, contact_id, channel, external_id, created_at) VALUES (?, ?, 'livechat', ?, ?)`,
					randToken(13), contact.ID, visitorID, time.Now().UnixMilli())
			}
		}
	} else {
		// Unverified visitors never auto-link by email: anyone can type any
		// address, so matching on it would leak someone else's history.
		cid := tokenContact
		if cid != "" && a.contactIsVerified(ctx, cid) {
			// This token belonged to a signed-in user who has since signed
			// out of the site; the next person on this browser starts fresh.
			newVisitor()
			cid = ""
		}
		if cid != "" {
			contact, err = a.GetContact(ctx, cid)
			if err == nil && (hint.Name != nil || hint.Email != nil || hint.Phone != nil) {
				upd := ContactInput{}
				if contact.Name == "" {
					upd.Name = hint.Name
				}
				if contact.Email == "" {
					upd.Email = hint.Email
				}
				if contact.Phone == "" {
					upd.Phone = hint.Phone
				}
				contact, err = a.UpdateContact(ctx, System, contact.ID, upd)
			}
		} else {
			contact, err = a.CreateContact(ctx, System, hint)
			if err == nil {
				_, err = a.DB.X(ctx, `INSERT INTO contact_identities (id, contact_id, channel, external_id, created_at) VALUES (?, ?, 'livechat', ?, ?)`,
					randToken(13), contact.ID, visitorID, time.Now().UnixMilli())
			}
		}
	}
	if err != nil {
		return nil, err
	}
	var convID string
	_ = a.DB.Row(ctx, `SELECT id FROM conversations WHERE inbox_id = ? AND contact_id = ? ORDER BY last_message_at DESC LIMIT 1`, inbox.ID, contact.ID).Scan(&convID)
	return &WidgetSession{Token: a.VisitorToken(visitorID), Contact: contact, ConversationID: convID, Inbox: a.WidgetConfigFor(ctx, inbox)}, nil
}

// contactIsVerified reports whether a contact came from a site-verified
// widget identity.
func (a *App) contactIsVerified(ctx context.Context, contactID string) bool {
	var n int
	_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM contact_identities WHERE contact_id = ? AND channel = 'livechat_user'`, contactID).Scan(&n)
	return n > 0
}

// WidgetContact resolves a token to its contact.
func (a *App) WidgetContact(ctx context.Context, inbox *Inbox, token string) (*Contact, error) {
	vid, ok := a.ParseVisitorToken(token)
	if !ok {
		return nil, ErrUnauthorized
	}
	var cid string
	if a.DB.Row(ctx, `SELECT contact_id FROM contact_identities WHERE channel = 'livechat' AND external_id = ?`, vid).Scan(&cid) != nil {
		return nil, ErrUnauthorized
	}
	return a.GetContact(ctx, cid)
}

func (a *App) WidgetSend(ctx context.Context, inbox *Inbox, contact *Contact, content string, attachments []string) (*Conversation, *Message, error) {
	content = strings.TrimSpace(content)
	if content == "" && len(attachments) == 0 {
		return nil, nil, Invalid("Type a message")
	}
	if len(content) > 10000 {
		return nil, nil, Invalid("That message is too long")
	}
	in := InboundMessage{Inbox: inbox, Contact: contact, Content: content, Attachments: attachments}
	conv, msg, err := a.ReceiveMessage(ctx, in)
	if err == nil && conv != nil && conv.Language == "" {
		if l := DetectScript(content); l == "ar" {
			_, _ = a.DB.X(ctx, `UPDATE conversations SET language = 'ar' WHERE id = ?`, conv.ID)
		}
	}
	return conv, msg, err
}

// ================= API channel =================

// apiChannel lets you build your own chat surface: post customer messages to
// /webhooks/api/{inbox} and receive agent replies at your callback URL.
type apiChannel struct{ a *App }

func (c *apiChannel) Send(ctx context.Context, inbox *Inbox, conv *Conversation, contact *Contact, msg *Message) (string, error) {
	var cfg APIChannelConfig
	_ = inbox.Decode(&cfg)
	if cfg.CallbackURL == "" {
		// Nothing was pushed anywhere: the app has to fetch the message.
		msg.Meta["delivery"] = "stored"
		return "", nil
	}
	// The receiving app talks to the customer, so it gets what a customer may
	// see, not the team's notes about the contact or delivery internals.
	var userID string
	for _, i := range contact.Identities {
		if i.Channel == "api:"+inbox.ID {
			userID = i.ExternalID
		}
	}
	body := mustJSON(map[string]any{"event": "message.created", "conversation_id": conv.ID, "message": PublicMessage(msg),
		"contact": map[string]any{"id": contact.ID, "external_id": userID, "name": contact.Name, "email": contact.Email, "phone": contact.Phone}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.CallbackURL, bytes.NewBufferString(body))
	if err != nil {
		return "", PermanentError{err.Error()}
	}
	// A delivery can be repeated when the answer got lost; the key lets the
	// receiver drop the second one.
	req.Header.Set("Idempotency-Key", msg.ID)
	req.Header.Set("Content-Type", "application/json")
	mac := hmac.New(sha256.New, []byte(cfg.Secret))
	mac.Write([]byte(body))
	req.Header.Set("X-Hollr-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	resp, err := c.a.Outbound.Do(req)
	if err != nil {
		return "", blockedErr(err)
	}
	resp.Body.Close()
	if resp.StatusCode >= 500 || resp.StatusCode == 429 {
		return "", fmt.Errorf("callback returned %d", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return "", PermanentError{fmt.Sprintf("callback returned %d", resp.StatusCode)}
	}
	if resp.StatusCode >= 300 {
		// Redirects aren't followed: a callback that moves must be updated.
		return "", PermanentError{fmt.Sprintf("callback returned %d (redirects aren't followed)", resp.StatusCode)}
	}
	return "", nil
}

func (c *apiChannel) Webhook(ctx context.Context, inbox *Inbox, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var cfg APIChannelConfig
	_ = inbox.Decode(&cfg)
	body := readBody(r)
	if cfg.Secret == "" || (!verifyHMAC(cfg.Secret, body, r.Header.Get("X-Hollr-Signature")) &&
		subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Hollr-Secret")), []byte(cfg.Secret)) != 1) {
		c.a.webhookProblem(ctx, inbox.ID, inbox.Channel, "bad_signature", "neither X-Hollr-Signature nor X-Hollr-Secret matched")
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	c.a.noteWebhook(ctx, inbox.ID)
	var p struct {
		Contact struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			Email string `json:"email"`
			Phone string `json:"phone"`
		} `json:"contact"`
		Content   string `json:"content"`
		MessageID string `json:"message_id"`
	}
	if json.Unmarshal(body, &p) != nil || p.Contact.ID == "" {
		http.Error(w, "contact.id and content are required", http.StatusBadRequest)
		return
	}
	hint := ContactInput{Name: &p.Contact.Name, Email: &p.Contact.Email, Phone: &p.Contact.Phone}
	contact, err := c.a.ResolveContact(ctx, "api:"+inbox.ID, p.Contact.ID, hint)
	if err != nil {
		c.refuse(w, inbox, err)
		return
	}
	conv, msg, err := c.a.ReceiveMessage(ctx, InboundMessage{Inbox: inbox, Contact: contact, Content: p.Content, ExternalID: p.MessageID})
	if err != nil {
		c.refuse(w, inbox, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	out := map[string]any{"ok": true}
	if conv != nil {
		out["conversation_id"] = conv.ID
		out["message_id"] = msg.ID
	}
	_ = json.NewEncoder(w).Encode(out)
}

// refuse answers 400 when the request itself is the problem and 503 when
// trying again can help, so the calling app knows which it is.
func (c *apiChannel) refuse(w http.ResponseWriter, inbox *Inbox, err error) {
	if skippable(err) {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	c.a.Log.Warn("api channel receive", "inbox", inbox.Name, "err", err)
	http.Error(w, "try again", http.StatusServiceUnavailable)
}
