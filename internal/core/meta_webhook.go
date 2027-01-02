package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aijacob/hollr/internal/db"
)

// ---- receiving from Meta ----

// A Meta app has one callback URL and one verify token for all its Pages,
// Instagram accounts and WhatsApp numbers. Hollr offers a single address,
// /webhooks/meta, for that, and routes each entry to the inbox it belongs to.
// The older per-inbox addresses keep working and route the same way.
//
// The request is verified, stored as a job and only then answered with 200:
// if storing fails Meta gets an error and delivers it again, and if
// processing fails the job is retried.

var metaObjects = map[string][]string{
	"page": {"messenger"}, "instagram": {"instagram"}, "whatsapp_business_account": {"whatsapp"},
}

func isMetaChannel(ch string) bool { return ch == "messenger" || ch == "instagram" || ch == "whatsapp" }

type metaSettings struct {
	VerifyToken string `json:"verify_token"`
}

// MetaWebhook returns the app-wide callback URL and verify token.
func (a *App) MetaWebhook(ctx context.Context) (url, token string) {
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	var s metaSettings
	a.Setting("meta", &s)
	if s.VerifyToken == "" {
		s.VerifyToken = randToken(16)
		if err := a.SaveSetting(ctx, "meta", s); err != nil {
			a.Log.Error("saving the Meta verify token", "err", err)
		}
	}
	return a.PublicURL() + "/webhooks/meta", s.VerifyToken
}

// metaSecrets lists the app secrets that may sign an inbox's webhooks.
// Webhooks set up on the Instagram product screen are signed with the
// Instagram app secret, which differs from the app's own.
func metaSecrets(in *Inbox) []string {
	var out []string
	for _, k := range []string{"app_secret", "instagram_app_secret"} {
		if s := cfgString(in.Config[k]); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func signedBy(r *http.Request, body []byte, secrets []string) bool {
	for _, s := range secrets {
		if checkMetaSignature(r, body, s) {
			return true
		}
	}
	return false
}

// HandleMetaWebhook serves the app-wide address.
func (a *App) HandleMetaWebhook(w http.ResponseWriter, r *http.Request) {
	_, token := a.MetaWebhook(r.Context())
	if r.Method == http.MethodGet {
		if !metaVerify(w, r, token) {
			a.webhookProblem(r.Context(), "", "meta", "bad_verify_token", "the verify token in Meta doesn't match the one shown in Hollr")
		}
		return
	}
	a.receiveMeta(w, r, nil)
}

// metaInboxWebhook serves the address of a single inbox.
func (a *App) metaInboxWebhook(ctx context.Context, inbox *Inbox, w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		if !metaVerify(w, r, cfgString(inbox.Config["verify_token"])) {
			a.webhookProblem(ctx, inbox.ID, inbox.Channel, "bad_verify_token", "the verify token in Meta doesn't match the one shown in this inbox")
		}
		return
	}
	a.receiveMeta(w, r, inbox)
}

type metaJob struct {
	InboxIDs []string        `json:"inbox_ids"` // inboxes whose app secret signed the request
	Via      string          `json:"via"`       // the inbox whose own address was called, if any
	Body     json.RawMessage `json:"body"`
}

func (a *App) receiveMeta(w http.ResponseWriter, r *http.Request, via *Inbox) {
	ctx := r.Context()
	body := readBody(r)
	inboxes, err := a.ListInboxes(ctx)
	if err != nil {
		http.Error(w, "try again", http.StatusServiceUnavailable)
		return
	}
	job := metaJob{Body: body}
	if via != nil {
		job.Via = via.ID
		if !signedBy(r, body, metaSecrets(via)) {
			a.webhookProblem(ctx, via.ID, via.Channel, "bad_signature", "the app secret in Hollr isn't the one Meta signed this with",
				"has_header", r.Header.Get("X-Hub-Signature-256") != "")
			http.Error(w, "bad signature", http.StatusUnauthorized)
			return
		}
	}
	var peek struct {
		Object string `json:"object"`
	}
	_ = json.Unmarshal(body, &peek)
	seen := map[string]bool{} // secret -> signed this request
	for _, in := range inboxes {
		if !in.Enabled || !isMetaChannel(in.Channel) {
			continue
		}
		for _, s := range metaSecrets(in) {
			ok, known := seen[s]
			if !known {
				ok = checkMetaSignature(r, body, s)
				seen[s] = ok
			}
			if ok {
				job.InboxIDs = append(job.InboxIDs, in.ID)
				break
			}
		}
	}
	if len(job.InboxIDs) == 0 {
		told := false
		for _, in := range inboxes {
			if in.Enabled && slices.Contains(metaObjects[peek.Object], in.Channel) {
				a.webhookProblem(ctx, in.ID, in.Channel, "bad_signature", "no app secret in Hollr matches the one Meta signed this with",
					"has_header", r.Header.Get("X-Hub-Signature-256") != "")
				told = true
			}
		}
		if !told {
			a.webhookProblem(ctx, "", "meta", "bad_signature", "no inbox has the app secret Meta signed this with", "object", truncate(peek.Object, 40))
		}
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	if !json.Valid(body) {
		w.WriteHeader(http.StatusOK) // signed, but nothing we can ever read
		return
	}
	if err := a.Enqueue(ctx, "meta_event", job, 0); err != nil {
		http.Error(w, "try again", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

type metaID struct {
	ID string `json:"id"`
}

type metaAttachment struct {
	Type    string `json:"type"`
	Payload struct {
		URL string `json:"url"`
	} `json:"payload"`
}

type metaEvent struct {
	Sender    metaID `json:"sender"`
	Recipient metaID `json:"recipient"`
	Timestamp int64  `json:"timestamp"`
	Message   *struct {
		Mid           string           `json:"mid"`
		Text          string           `json:"text"`
		IsEcho        bool             `json:"is_echo"`
		IsDeleted     bool             `json:"is_deleted"`
		IsUnsupported bool             `json:"is_unsupported"`
		Metadata      string           `json:"metadata"`
		Attachments   []metaAttachment `json:"attachments"`
	} `json:"message"`
	Postback *struct {
		Mid   string `json:"mid"`
		Title string `json:"title"`
	} `json:"postback"`
	Read *struct {
		Mid       string `json:"mid"`
		Watermark int64  `json:"watermark"`
	} `json:"read"`
	Delivery *struct {
		Mids      []string `json:"mids"`
		Watermark int64    `json:"watermark"`
	} `json:"delivery"`
}

type metaPayload struct {
	Object string `json:"object"`
	Entry  []struct {
		ID        string      `json:"id"`
		Messaging []metaEvent `json:"messaging"`
		Changes   []struct {
			Field string  `json:"field"`
			Value waValue `json:"value"`
		} `json:"changes"`
	} `json:"entry"`
}

// jobMetaEvent processes one stored webhook. It can run again after a
// failure: messages already stored are recognised by their id.
func (a *App) jobMetaEvent(ctx context.Context, payload json.RawMessage) error {
	var j metaJob
	if err := json.Unmarshal(payload, &j); err != nil {
		return PermanentError{err.Error()}
	}
	var p metaPayload
	if err := json.Unmarshal(j.Body, &p); err != nil {
		return PermanentError{"unreadable webhook: " + err.Error()}
	}
	var inboxes []*Inbox
	for _, id := range j.InboxIDs {
		in, err := a.GetInbox(ctx, id)
		if err != nil {
			continue // deleted meanwhile
		}
		inboxes = append(inboxes, in)
	}
	find := func(channel, key, id string) *Inbox {
		for _, in := range inboxes {
			if in.Channel == channel && id != "" && cfgString(in.Config[key]) == id {
				return in
			}
		}
		return nil
	}
	// A message for an account no inbox has is the classic sign of a wrong
	// id in the settings, so it is shown where the admin will look.
	stray := func(channel, id string) {
		for _, in := range inboxes {
			if in.Channel == channel && (j.Via == "" || j.Via == in.ID) {
				a.webhookProblem(ctx, in.ID, channel, "other_account", truncate(id, 60))
			}
		}
	}
	var first error
	keep := func(err error) {
		if err != nil && first == nil && !skippable(err) {
			first = err
		}
	}
	for _, e := range p.Entry {
		switch p.Object {
		case "page", "instagram":
			channel, key := "messenger", "page_id"
			if p.Object == "instagram" {
				channel, key = "instagram", "instagram_id"
			}
			inbox := find(channel, key, e.ID)
			if inbox == nil {
				stray(channel, e.ID)
				continue
			}
			a.noteWebhook(ctx, inbox.ID)
			for _, ev := range e.Messaging {
				keep(a.metaEvent(ctx, inbox, e.ID, ev))
			}
		case "whatsapp_business_account":
			for _, ch := range e.Changes {
				if ch.Field != "" && ch.Field != "messages" {
					continue
				}
				inbox := find("whatsapp", "phone_number_id", ch.Value.Metadata.PhoneNumberID)
				if inbox == nil {
					stray("whatsapp", ch.Value.Metadata.PhoneNumberID)
					continue
				}
				a.noteWebhook(ctx, inbox.ID)
				keep((&whatsAppChannel{a: a}).events(ctx, inbox, ch.Value))
			}
		}
	}
	return first
}

// metaEvent handles one Messenger or Instagram event.
func (a *App) metaEvent(ctx context.Context, inbox *Inbox, own string, ev metaEvent) error {
	if ev.Message != nil && (ev.Message.IsEcho || ev.Sender.ID == own) {
		return a.metaEcho(ctx, inbox, ev)
	}
	if ev.Sender.ID == own || ev.Sender.ID == "" {
		return nil
	}
	switch {
	case ev.Read != nil && ev.Read.Mid != "":
		a.MarkDelivered(ctx, ev.Read.Mid, "read")
		return nil
	case ev.Read != nil:
		// Messenger reports a moment in time: everything before it was read.
		if c := a.contactFor(ctx, inbox, ev.Sender.ID); c != nil && ev.Read.Watermark > 0 {
			a.MarkReadBefore(ctx, inbox.ID, c.ID, ev.Read.Watermark, "read")
		}
		return nil
	case ev.Delivery != nil && len(ev.Delivery.Mids) > 0:
		for _, mid := range ev.Delivery.Mids {
			a.MarkDelivered(ctx, mid, "delivered")
		}
		return nil
	case ev.Delivery != nil:
		if c := a.contactFor(ctx, inbox, ev.Sender.ID); c != nil && ev.Delivery.Watermark > 0 {
			a.MarkReadBefore(ctx, inbox.ID, c.ID, ev.Delivery.Watermark, "delivered")
		}
		return nil
	}
	in := InboundMessage{Inbox: inbox}
	var media []pendingMedia
	switch {
	case ev.Message != nil:
		if ev.Message.IsDeleted {
			return nil
		}
		in.Content, in.ExternalID = ev.Message.Text, ev.Message.Mid
		for i, at := range ev.Message.Attachments {
			if at.Payload.URL == "" {
				if in.Content == "" {
					in.Content = "[" + orDefault(at.Type, "unsupported") + " message]"
				}
				continue
			}
			media = append(media, pendingMedia{URL: at.Payload.URL, Name: fmt.Sprintf("%s-%d", orDefault(at.Type, "file"), i+1), Kind: orDefault(at.Type, "file")})
		}
		if ev.Message.IsUnsupported && in.Content == "" && len(media) == 0 {
			in.Content = "[unsupported message]"
		}
		if in.Content == "" && len(media) == 0 {
			return nil
		}
	case ev.Postback != nil:
		in.Content, in.ExternalID = ev.Postback.Title, ev.Postback.Mid
	default:
		return nil
	}
	if a.haveMessage(ctx, inbox.ID, in.ExternalID) {
		return nil
	}
	contact, err := a.metaContact(ctx, inbox, ev.Sender.ID)
	if err != nil {
		return err
	}
	in.Contact = contact
	return a.receiveWithMedia(ctx, in, media)
}

// haveMessage reports whether a provider message is stored already, so a
// repeated webhook doesn't download its files again.
func (a *App) haveMessage(ctx context.Context, inboxID, externalID string) bool {
	if externalID == "" {
		return false
	}
	var n int
	_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM inbound_seen WHERE inbox_id = ? AND external_id = ?`, inboxID, externalID).Scan(&n)
	return n > 0
}

// metaContact finds the sender's contact. The profile is only looked up
// while the name is unknown, and then at most once a day, to stay well
// inside Meta's rate limits.
func (a *App) metaContact(ctx context.Context, inbox *Inbox, id string) (*Contact, error) {
	if c := a.contactFor(ctx, inbox, id); c != nil && c.Name != "" {
		return c, nil
	}
	name := ""
	if ok, _ := a.noted.allow("profile:"+inbox.identityChannel()+":"+id, 24*time.Hour); ok {
		var cfg MetaConfig
		_ = inbox.Decode(&cfg)
		name = (&metaChannel{a: a}).profileName(ctx, cfg, id, inbox.Channel)
	}
	return a.ResolveContact(ctx, inbox.identityChannel(), id, ContactInput{Name: &name})
}

// ---- replies written in Meta's own apps ----

type metaEchoJob struct {
	InboxID string    `json:"inbox_id"`
	Event   metaEvent `json:"event"`
}

// metaEcho handles the copy Meta sends of every outgoing message. Ours are
// recognised by their tag or id. The id may not be saved yet when the echo
// arrives, so anything else is looked at again a little later.
func (a *App) metaEcho(ctx context.Context, inbox *Inbox, ev metaEvent) error {
	if ev.Message.IsDeleted || a.settlePart(ctx, ev.Message.Metadata, ev.Message.Mid) || a.sentByUs(ctx, ev.Message.Mid) {
		return nil
	}
	return a.Enqueue(ctx, "meta_echo", metaEchoJob{InboxID: inbox.ID, Event: ev}, 20*time.Second)
}

func (a *App) sentByUs(ctx context.Context, mid string) bool {
	if mid == "" {
		return true // nothing to identify it by
	}
	var n int
	_ = a.DB.Row(ctx, `SELECT (SELECT COUNT(*) FROM message_parts WHERE external_id = ?) + (SELECT COUNT(*) FROM messages WHERE external_id = ?)`, mid, mid).Scan(&n)
	return n > 0
}

// jobMetaEcho stores a reply that a teammate wrote in the Page inbox or the
// Instagram app, so the conversation shows it as answered.
func (a *App) jobMetaEcho(ctx context.Context, payload json.RawMessage) error {
	var j metaEchoJob
	if err := json.Unmarshal(payload, &j); err != nil || j.Event.Message == nil {
		return PermanentError{"unreadable echo"}
	}
	inbox, err := a.GetInbox(ctx, j.InboxID)
	if err != nil {
		return nil
	}
	ev := j.Event
	if a.sentByUs(ctx, ev.Message.Mid) || ev.Recipient.ID == "" {
		return nil
	}
	contact, err := a.metaContact(ctx, inbox, ev.Recipient.ID)
	if err != nil {
		return err
	}
	if contact.Blocked {
		return nil
	}
	defer a.inbound.Lock("conv\x00" + inbox.ID + "\x00" + contact.ID)()
	conv, err := a.findThread(ctx, InboundMessage{Inbox: inbox, Contact: contact})
	if err != nil && err != ErrNotFound {
		return err
	}
	// The echo may be one of ours whose answer got lost: Instagram has no
	// tag to tell, so compare the text with what is still unconfirmed.
	if conv != nil && ev.Message.Text != "" {
		var mid string
		var part int
		if a.DB.Row(ctx, `SELECT p.message_id, p.part FROM message_parts p JOIN messages m ON m.id = p.message_id
			WHERE m.conversation_id = ? AND p.status = 'sending' AND m.content LIKE ? ESCAPE '\' LIMIT 1`,
			conv.ID, db.Prefix(ev.Message.Text)).Scan(&mid, &part) == nil {
			a.settlePart(ctx, partTag(mid, part), ev.Message.Mid)
			return nil
		}
	}
	var media []pendingMedia
	for i, at := range ev.Message.Attachments {
		if at.Payload.URL != "" {
			media = append(media, pendingMedia{URL: at.Payload.URL, Name: fmt.Sprintf("%s-%d", orDefault(at.Type, "file"), i+1), Kind: orDefault(at.Type, "file")})
		}
	}
	content := ev.Message.Text
	if content == "" && len(media) == 0 {
		content = "[" + "message sent from " + map[string]string{"messenger": "the Facebook Page", "instagram": "Instagram"}[inbox.Channel] + "]"
	}
	m := Message{Kind: "outgoing", SenderType: "agent", Content: content, ExternalID: ev.Message.Mid, Status: "sent",
		Meta: map[string]any{"origin": inbox.Channel}}
	// Page greetings and away messages come back as echoes too. One sent
	// within seconds of the customer's message was not typed by a person, so
	// it doesn't count as the team's answer.
	automatic := conv != nil && conv.WaitingSince > 0 && ev.Timestamp > 0 && ev.Timestamp-conv.LastMessageAt < 10_000
	err = a.DB.Tx(ctx, func(tx *db.Tx) error {
		res, err := tx.X(ctx, `INSERT INTO inbound_seen (inbox_id, external_id, created_at) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, inbox.ID, ev.Message.Mid, db.Now())
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errDuplicate
		}
		if conv == nil {
			id, err := a.insertConversation(ctx, tx, inbox, contact, truncate(content, 80), ev.Message.Mid, "pending", false)
			if err != nil {
				return err
			}
			m.ConversationID = id
		} else {
			m.ConversationID = conv.ID
		}
		if err := insertMessage(ctx, tx, &m, nil); err != nil {
			return err
		}
		q := `UPDATE conversations SET last_message_at = ?, last_preview = ?, updated_at = ? WHERE id = ?`
		args := []any{m.CreatedAt, truncate(previewOf(&m), 140), m.CreatedAt, m.ConversationID}
		if !automatic {
			q = `UPDATE conversations SET last_message_at = ?, last_preview = ?, updated_at = ?, waiting_since = 0, ai_active = 0,
				first_response_at = CASE WHEN first_response_at = 0 THEN ? ELSE first_response_at END WHERE id = ?`
			args = []any{m.CreatedAt, truncate(previewOf(&m), 140), m.CreatedAt, m.CreatedAt, m.ConversationID}
		}
		_, err = tx.X(ctx, q, args...)
		return err
	})
	if err == errDuplicate {
		return nil
	}
	if err != nil {
		return err
	}
	a.fetchMedia(ctx, inbox, m.ID, media)
	msg, err := a.GetMessage(ctx, m.ID)
	if err != nil {
		return nil
	}
	if conv, err = a.getConv(ctx, m.ConversationID); err == nil {
		a.emit(ctx, "message.created", conv, msg, nil)
	}
	return nil
}

// ---- media ----

// pendingMedia is a file named in a customer's message. It is fetched right
// away; if that fails the message is stored anyway and the file is fetched
// later, so a media outage never hides or loses what the customer wrote.
type pendingMedia struct {
	URL  string `json:"url,omitempty"`
	ID   string `json:"id,omitempty"` // WhatsApp media id or Telegram file id
	Name string `json:"name"`
	Mime string `json:"mime,omitempty"`
	Kind string `json:"kind"` // image, document, voice ...
}

func (a *App) fetchOne(ctx context.Context, inbox *Inbox, m pendingMedia) (*Attachment, error) {
	switch {
	case inbox.Channel == "whatsapp":
		return (&whatsAppChannel{a: a}).downloadMedia(ctx, inbox, m)
	case inbox.Channel == "telegram":
		return (&telegramChannel{a: a}).downloadMedia(ctx, inbox, m)
	}
	return a.fetchToAttachment(ctx, m.URL, m.Name, m.Mime, nil)
}

func (a *App) receiveWithMedia(ctx context.Context, in InboundMessage, media []pendingMedia) error {
	var later []pendingMedia
	for _, m := range media {
		at, err := a.fetchOne(ctx, in.Inbox, m)
		if err != nil {
			a.Log.Warn("media download failed; trying again shortly", "channel", in.Inbox.Channel, "inbox", in.Inbox.ID, "kind", m.Kind, "err", scrubURL(err))
			later = append(later, m)
			continue
		}
		in.Attachments = append(in.Attachments, at.ID)
	}
	if len(later) > 0 {
		if in.Meta == nil {
			in.Meta = map[string]any{}
		}
		in.Meta["media"] = "pending"
		if in.Content == "" {
			in.Content = "[" + later[0].Kind + "]"
			in.Meta["media_placeholder"] = true
		}
	}
	conv, msg, err := a.ReceiveMessage(ctx, in)
	if err != nil {
		return err
	}
	if msg != nil && len(later) > 0 {
		if err := a.Enqueue(ctx, "fetch_media", map[string]any{"message_id": msg.ID, "inbox_id": in.Inbox.ID, "media": later}, 15*time.Second); err != nil {
			a.mediaDone(ctx, msg.ID, false)
		}
	}
	if conv != nil && conv.Language == "" {
		if l := DetectScript(in.Content); l != "" {
			_, _ = a.DB.X(ctx, `UPDATE conversations SET language = ? WHERE id = ? AND language = ''`, l, conv.ID)
		}
	}
	return nil
}

// fetchMedia attaches files to a stored message, now or through the queue.
func (a *App) fetchMedia(ctx context.Context, inbox *Inbox, messageID string, media []pendingMedia) {
	var later []pendingMedia
	for _, m := range media {
		at, err := a.fetchOne(ctx, inbox, m)
		if err != nil {
			later = append(later, m)
			continue
		}
		_, _ = a.DB.X(ctx, `UPDATE attachments SET message_id = ? WHERE id = ?`, messageID, at.ID)
	}
	if len(later) > 0 {
		_ = a.Enqueue(ctx, "fetch_media", map[string]any{"message_id": messageID, "inbox_id": inbox.ID, "media": later}, 15*time.Second)
	}
}

func (a *App) jobFetchMedia(ctx context.Context, payload json.RawMessage) error {
	var p struct {
		MessageID string         `json:"message_id"`
		InboxID   string         `json:"inbox_id"`
		Media     []pendingMedia `json:"media"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return PermanentError{err.Error()}
	}
	inbox, err := a.GetInbox(ctx, p.InboxID)
	if err != nil {
		return nil
	}
	m, err := a.GetMessage(ctx, p.MessageID)
	if err != nil {
		return nil
	}
	have := map[string]bool{}
	for _, at := range m.Attachments {
		have[at.Filename] = true
	}
	var failed error
	for _, md := range p.Media {
		if have[md.Name] {
			continue // attached by an earlier attempt
		}
		at, err := a.fetchOne(ctx, inbox, md)
		if err != nil {
			failed = scrubURL(err)
			continue
		}
		if _, err := a.DB.X(ctx, `UPDATE attachments SET message_id = ? WHERE id = ?`, p.MessageID, at.ID); err != nil {
			return err
		}
	}
	if failed != nil && !lastAttempt(ctx) {
		return failed
	}
	a.mediaDone(ctx, p.MessageID, failed == nil)
	return failed
}

// mediaDone clears or settles the "still downloading" state of a message.
func (a *App) mediaDone(ctx context.Context, messageID string, ok bool) {
	m, err := a.GetMessage(ctx, messageID)
	if err != nil {
		return
	}
	content := m.Content
	if ok {
		if m.Meta["media_placeholder"] == true {
			content = ""
		}
		delete(m.Meta, "media")
	} else {
		m.Meta["media"] = "failed"
	}
	delete(m.Meta, "media_placeholder")
	_, _ = a.DB.X(ctx, `UPDATE messages SET content = ?, meta = ? WHERE id = ?`, content, mustJSON(m.Meta), messageID)
	a.setMessageStatus(ctx, messageID, m.Status, "") // tells open screens
}

// graphNode checks an id from the settings before it goes into a path.
func graphNode(id string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_' || r == '-' || r == '.' {
			return r
		}
		return -1
	}, id)
}
