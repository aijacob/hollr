package core

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
)

const graphBase = "https://graph.facebook.com/"

func graphVersion(v string) string {
	if v == "" {
		return "v21.0"
	}
	return v
}

// metaVerify answers the GET handshake Meta sends when you register a webhook.
func metaVerify(w http.ResponseWriter, r *http.Request, verifyToken string) bool {
	if r.Method != http.MethodGet {
		return false
	}
	q := r.URL.Query()
	if q.Get("hub.mode") == "subscribe" && verifyToken != "" && subtle.ConstantTimeCompare([]byte(q.Get("hub.verify_token")), []byte(verifyToken)) == 1 {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(q.Get("hub.challenge")))
	} else {
		http.Error(w, "verification failed", http.StatusForbidden)
	}
	return true
}

func (a *App) graphGET(ctx context.Context, url, token string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("graph %d: %s", resp.StatusCode, truncate(string(b), 300))
	}
	return json.Unmarshal(b, out)
}

// graphError classifies Graph API failures; window and recipient errors are
// permanent.
type graphError struct {
	Error struct {
		Message      string `json:"message"`
		Code         int    `json:"code"`
		ErrorSubcode int    `json:"error_subcode"`
		ErrorData    struct {
			Details string `json:"details"`
		} `json:"error_data"`
	} `json:"error"`
}

func (a *App) graphPOST(ctx context.Context, url, token string, body any, out any) error {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	return a.graphDo(req, out)
}

func (a *App) graphDo(req *http.Request, out any) error {
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		var ge graphError
		_ = json.Unmarshal(raw, &ge)
		msg := ge.Error.Message
		if ge.Error.ErrorData.Details != "" {
			msg += " (" + ge.Error.ErrorData.Details + ")"
		}
		switch {
		case ge.Error.Code == 131047 || ge.Error.Code == 131026 || ge.Error.Code == 131051 || ge.Error.Code == 131053:
			if ge.Error.Code == 131047 {
				msg = "More than 24 hours have passed since the customer's last message. WhatsApp only allows an approved template now."
			}
			return PermanentError{msg}
		case ge.Error.Code == 10 && ge.Error.ErrorSubcode == 2018278, ge.Error.Code == 551, ge.Error.Code == 100:
			if ge.Error.ErrorSubcode == 2018278 {
				msg = "This message is outside Meta's 24-hour reply window."
			}
			return PermanentError{msg}
		case ge.Error.Code == 190:
			return PermanentError{"The access token is invalid or expired. Update it in the inbox settings."}
		case resp.StatusCode >= 500 || resp.StatusCode == 429:
			return fmt.Errorf("graph %d: %s", resp.StatusCode, msg)
		}
		return PermanentError{fmt.Sprintf("Meta rejected the message: %s", orDefault(msg, string(raw)))}
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// checkMetaSignature verifies X-Hub-Signature-256. Without an app secret
// there is nothing to verify against, so the webhook is refused rather than
// trusting whoever knows the URL.
func checkMetaSignature(r *http.Request, body []byte, appSecret string) bool {
	if appSecret == "" {
		return false
	}
	return verifyHMAC(appSecret, body, r.Header.Get("X-Hub-Signature-256"))
}

// ================= WhatsApp Cloud API =================

type whatsAppChannel struct{ a *App }

func (c *whatsAppChannel) Webhook(ctx context.Context, inbox *Inbox, w http.ResponseWriter, r *http.Request) {
	var cfg WhatsAppConfig
	_ = inbox.Decode(&cfg)
	if metaVerify(w, r, cfg.VerifyToken) {
		return
	}
	body := readBody(r)
	if !checkMetaSignature(r, body, cfg.AppSecret) {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	// Acknowledge fast; Meta retries anything slower than a few seconds.
	w.WriteHeader(http.StatusOK)
	if f, ok := w.(http.Flusher); ok {
		f.Flush() // send the 200 now, not after media downloads
	}

	var p struct {
		Entry []struct {
			Changes []struct {
				Value struct {
					Metadata struct {
						PhoneNumberID string `json:"phone_number_id"`
					} `json:"metadata"`
					Contacts []struct {
						WaID    string `json:"wa_id"`
						Profile struct {
							Name string `json:"name"`
						} `json:"profile"`
					} `json:"contacts"`
					Messages []waMessage `json:"messages"`
					Statuses []struct {
						ID     string `json:"id"`
						Status string `json:"status"`
						Errors []struct {
							Title string `json:"title"`
						} `json:"errors"`
					} `json:"statuses"`
				} `json:"value"`
			} `json:"changes"`
		} `json:"entry"`
	}
	if json.Unmarshal(body, &p) != nil {
		return
	}
	bg := context.WithoutCancel(ctx)
	for _, e := range p.Entry {
		for _, ch := range e.Changes {
			v := ch.Value
			if v.Metadata.PhoneNumberID != "" && cfg.PhoneNumberID != "" && v.Metadata.PhoneNumberID != cfg.PhoneNumberID {
				continue
			}
			names := map[string]string{}
			for _, ct := range v.Contacts {
				names[ct.WaID] = ct.Profile.Name
			}
			for _, m := range v.Messages {
				c.ingest(bg, inbox, cfg, m, names[m.From])
			}
			for _, s := range v.Statuses {
				switch s.Status {
				case "delivered", "read":
					c.a.MarkDelivered(bg, s.ID, s.Status)
				case "failed":
					reason := "WhatsApp couldn't deliver this message"
					if len(s.Errors) > 0 {
						reason = s.Errors[0].Title
					}
					var id string
					if c.a.DB.Row(bg, `SELECT id FROM messages WHERE external_id = ?`, s.ID).Scan(&id) == nil {
						c.a.setMessageStatus(bg, id, "failed", reason)
					}
				}
			}
		}
	}
}

type waMedia struct {
	ID       string `json:"id"`
	MimeType string `json:"mime_type"`
	Caption  string `json:"caption"`
	Filename string `json:"filename"`
}

type waMessage struct {
	From string `json:"from"`
	ID   string `json:"id"`
	Type string `json:"type"`
	Text struct {
		Body string `json:"body"`
	} `json:"text"`
	Image    *waMedia `json:"image"`
	Document *waMedia `json:"document"`
	Audio    *waMedia `json:"audio"`
	Video    *waMedia `json:"video"`
	Sticker  *waMedia `json:"sticker"`
	Button   struct {
		Text string `json:"text"`
	} `json:"button"`
	Interactive struct {
		ButtonReply struct {
			Title string `json:"title"`
		} `json:"button_reply"`
		ListReply struct {
			Title string `json:"title"`
		} `json:"list_reply"`
	} `json:"interactive"`
	Location *struct {
		Latitude  float64 `json:"latitude"`
		Longitude float64 `json:"longitude"`
		Name      string  `json:"name"`
		Address   string  `json:"address"`
	} `json:"location"`
	Context struct {
		ID string `json:"id"`
	} `json:"context"`
}

func (c *whatsAppChannel) ingest(ctx context.Context, inbox *Inbox, cfg WhatsAppConfig, m waMessage, profileName string) {
	phone := "+" + strings.TrimPrefix(m.From, "+")
	contact, err := c.a.ResolveContact(ctx, "whatsapp", m.From, ContactInput{Name: &profileName, Phone: &phone})
	if err != nil {
		c.a.Log.Warn("whatsapp contact", "err", err)
		return
	}
	content := m.Text.Body
	var attachments []string
	var media *waMedia
	switch m.Type {
	case "image":
		media = m.Image
	case "document":
		media = m.Document
	case "audio":
		media = m.Audio
	case "video":
		media = m.Video
	case "sticker":
		media = m.Sticker
	case "button":
		content = m.Button.Text
	case "interactive":
		content = orDefault(m.Interactive.ButtonReply.Title, m.Interactive.ListReply.Title)
	case "location":
		if m.Location != nil {
			content = fmt.Sprintf("📍 %s %s\nhttps://maps.google.com/?q=%f,%f", m.Location.Name, m.Location.Address, m.Location.Latitude, m.Location.Longitude)
		}
	case "text":
	default:
		if content == "" {
			content = "[" + m.Type + " message]"
		}
	}
	if media != nil {
		if media.Caption != "" {
			content = media.Caption
		}
		if at, err := c.downloadMedia(ctx, cfg, media, m.Type); err == nil {
			attachments = append(attachments, at.ID)
		} else {
			c.a.Log.Warn("whatsapp media", "err", err)
			if content == "" {
				content = "[" + m.Type + " couldn't be downloaded]"
			}
		}
	}
	conv, _, err := c.a.ReceiveMessage(ctx, InboundMessage{Inbox: inbox, Contact: contact, Content: content, ExternalID: m.ID,
		Attachments: attachments, Meta: map[string]any{"wa_type": m.Type}})
	if err != nil {
		c.a.Log.Warn("whatsapp receive", "err", err)
		return
	}
	if conv != nil && conv.Language == "" {
		if l := DetectScript(content); l != "" {
			_, _ = c.a.DB.X(ctx, `UPDATE conversations SET language = ? WHERE id = ?`, l, conv.ID)
		}
	}
}

func (c *whatsAppChannel) downloadMedia(ctx context.Context, cfg WhatsAppConfig, m *waMedia, kind string) (*Attachment, error) {
	var info struct {
		URL      string `json:"url"`
		MimeType string `json:"mime_type"`
	}
	if err := c.a.graphGET(ctx, graphBase+graphVersion(cfg.APIVersion)+"/"+m.ID, cfg.AccessToken, &info); err != nil {
		return nil, err
	}
	name := m.Filename
	if name == "" {
		name = kind + extFor(info.MimeType)
	}
	return c.a.fetchToAttachment(ctx, info.URL, name, info.MimeType, map[string]string{"Authorization": "Bearer " + cfg.AccessToken})
}

func (c *whatsAppChannel) Send(ctx context.Context, inbox *Inbox, conv *Conversation, contact *Contact, msg *Message) (string, error) {
	var cfg WhatsAppConfig
	_ = inbox.Decode(&cfg)
	to := c.a.ContactExternalID(ctx, contact.ID, "whatsapp")
	if to == "" {
		to = strings.TrimPrefix(contact.Phone, "+")
	}
	if to == "" {
		return "", PermanentError{"the contact has no WhatsApp number"}
	}
	url := graphBase + graphVersion(cfg.APIVersion) + "/" + cfg.PhoneNumberID + "/messages"
	var out struct {
		Messages []struct {
			ID string `json:"id"`
		} `json:"messages"`
	}
	base := map[string]any{"messaging_product": "whatsapp", "recipient_type": "individual", "to": to}

	// Approved template (needed outside the 24-hour window).
	if tpl, ok := msg.Meta["wa_template"].(map[string]any); ok {
		body := clone(base)
		components := []map[string]any{}
		if params, ok := tpl["params"].([]any); ok && len(params) > 0 {
			var ps []map[string]any
			for _, p := range params {
				ps = append(ps, map[string]any{"type": "text", "text": fmt.Sprint(p)})
			}
			components = append(components, map[string]any{"type": "body", "parameters": ps})
		}
		body["type"] = "template"
		body["template"] = map[string]any{"name": tpl["name"], "language": map[string]string{"code": fmt.Sprint(tpl["language"])}, "components": components}
		if err := c.a.graphPOST(ctx, url, cfg.AccessToken, body, &out); err != nil {
			return "", err
		}
		return firstID(out.Messages), nil
	}

	prog := c.a.progressOf(msg)
	lastID := prog.last
	for i, at := range msg.Attachments {
		if prog.sent(i) {
			// Already delivered; the first part may have carried the text.
			if i == 0 && !strings.HasPrefix(at.Mime, "audio/") && msg.Content != "" && len(msg.Content) < 1000 {
				msg.Content = ""
			}
			continue
		}
		mediaID, err := c.uploadMedia(ctx, cfg, at)
		if err != nil {
			return "", err
		}
		kind := "document"
		switch {
		case strings.HasPrefix(at.Mime, "image/") && (strings.HasSuffix(at.Mime, "jpeg") || strings.HasSuffix(at.Mime, "png")):
			kind = "image"
		case strings.HasPrefix(at.Mime, "video/"):
			kind = "video"
		case strings.HasPrefix(at.Mime, "audio/"):
			kind = "audio"
		}
		body := clone(base)
		body["type"] = kind
		media := map[string]any{"id": mediaID}
		if kind == "document" {
			media["filename"] = at.Filename
		}
		if i == 0 && kind != "audio" && msg.Content != "" && len(msg.Content) < 1000 {
			media["caption"] = msg.Content
		}
		body[kind] = media
		if err := c.a.graphPOST(ctx, url, cfg.AccessToken, body, &out); err != nil {
			return "", err
		}
		lastID = firstID(out.Messages)
		prog.mark(ctx, i, lastID)
		if i == 0 && media["caption"] != nil {
			msg.Content = ""
		}
	}
	if strings.TrimSpace(msg.Content) != "" && !prog.sent(len(msg.Attachments)) {
		text := msg.Content
		if msg.ContentType == "html" {
			text = stripHTML(text)
		}
		body := clone(base)
		body["type"] = "text"
		body["text"] = map[string]any{"body": truncate(text, 4096), "preview_url": strings.Contains(text, "http")}
		if err := c.a.graphPOST(ctx, url, cfg.AccessToken, body, &out); err != nil {
			return "", err
		}
		lastID = firstID(out.Messages)
	}
	return lastID, nil
}

func (c *whatsAppChannel) uploadMedia(ctx context.Context, cfg WhatsAppConfig, at Attachment) (string, error) {
	data, err := c.a.readAttachment(at)
	if err != nil {
		return "", PermanentError{"attachment missing"}
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("messaging_product", "whatsapp")
	_ = mw.WriteField("type", at.Mime)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, at.Filename))
	h.Set("Content-Type", at.Mime)
	pw, _ := mw.CreatePart(h)
	_, _ = pw.Write(data)
	_ = mw.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, graphBase+graphVersion(cfg.APIVersion)+"/"+cfg.PhoneNumberID+"/media", &buf)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.AccessToken)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	var out struct {
		ID string `json:"id"`
	}
	if err := c.a.graphDo(req, &out); err != nil {
		return "", err
	}
	return out.ID, nil
}

// WhatsAppTemplates lists the approved message templates for the inbox's
// WhatsApp Business Account.
func (a *App) WhatsAppTemplates(ctx context.Context, inboxID string) ([]map[string]any, error) {
	inbox, err := a.GetInbox(ctx, inboxID)
	if err != nil || inbox.Channel != "whatsapp" {
		return nil, ErrNotFound
	}
	var cfg WhatsAppConfig
	_ = inbox.Decode(&cfg)
	if cfg.BusinessAccountID == "" {
		return nil, Invalid("Add the WhatsApp Business Account ID to this inbox to load templates")
	}
	var out struct {
		Data []map[string]any `json:"data"`
	}
	url := graphBase + graphVersion(cfg.APIVersion) + "/" + cfg.BusinessAccountID + "/message_templates?status=APPROVED&limit=100"
	if err := a.graphGET(ctx, url, cfg.AccessToken, &out); err != nil {
		return nil, err
	}
	return out.Data, nil
}

// SendWhatsAppTemplate sends an approved template into a conversation.
func (a *App) SendWhatsAppTemplate(ctx context.Context, u *User, ip, convID, name, language string, params []string, preview string) (*Message, error) {
	conv, err := a.GetConversation(ctx, u, convID)
	if err != nil {
		return nil, err
	}
	if conv.Channel != "whatsapp" {
		return nil, Invalid("Templates are only for WhatsApp conversations")
	}
	if preview == "" {
		preview = "Template: " + name
	}
	ps := make([]any, len(params))
	for i, p := range params {
		ps[i] = p
	}
	m, err := a.addMessage(ctx, conv, Message{Kind: "outgoing", SenderType: "agent", SenderID: u.ID, Content: preview, Status: "pending",
		Meta: map[string]any{"wa_template": map[string]any{"name": name, "language": language, "params": ps}}}, nil)
	if err != nil {
		return nil, err
	}
	a.Enqueue(ctx, "send_message", map[string]string{"message_id": m.ID}, 0)
	a.emit(ctx, "message.created", conv, m, nil)
	return m, nil
}

func firstID(ms []struct {
	ID string `json:"id"`
}) string {
	if len(ms) == 0 {
		return ""
	}
	return ms[0].ID
}

func clone(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// ================= Messenger and Instagram =================

type metaChannel struct{ a *App }

func (c *metaChannel) Webhook(ctx context.Context, inbox *Inbox, w http.ResponseWriter, r *http.Request) {
	var cfg MetaConfig
	_ = inbox.Decode(&cfg)
	if metaVerify(w, r, cfg.VerifyToken) {
		return
	}
	body := readBody(r)
	if !checkMetaSignature(r, body, cfg.AppSecret) {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusOK)
	if f, ok := w.(http.Flusher); ok {
		f.Flush() // send the 200 now, not after media downloads
	}
	var p struct {
		Object string `json:"object"`
		Entry  []struct {
			ID        string `json:"id"`
			Messaging []struct {
				Sender struct {
					ID string `json:"id"`
				} `json:"sender"`
				Recipient struct {
					ID string `json:"id"`
				} `json:"recipient"`
				Message *struct {
					Mid         string `json:"mid"`
					Text        string `json:"text"`
					IsEcho      bool   `json:"is_echo"`
					Attachments []struct {
						Type    string `json:"type"`
						Payload struct {
							URL string `json:"url"`
						} `json:"payload"`
					} `json:"attachments"`
				} `json:"message"`
				Postback *struct {
					Title string `json:"title"`
				} `json:"postback"`
				Read *struct {
					Mid string `json:"mid"`
				} `json:"read"`
			} `json:"messaging"`
		} `json:"entry"`
	}
	if json.Unmarshal(body, &p) != nil {
		return
	}
	bg := context.WithoutCancel(ctx)
	own := cfg.PageID
	if inbox.Channel == "instagram" {
		own = cfg.InstagramID
	}
	for _, e := range p.Entry {
		for _, ev := range e.Messaging {
			if ev.Sender.ID == own {
				continue // our own echo
			}
			if ev.Read != nil && ev.Read.Mid != "" {
				c.a.MarkDelivered(bg, ev.Read.Mid, "read")
				continue
			}
			content := ""
			mid := ""
			var attachments []string
			if ev.Message != nil {
				if ev.Message.IsEcho {
					continue
				}
				content, mid = ev.Message.Text, ev.Message.Mid
				for i, at := range ev.Message.Attachments {
					if at.Payload.URL == "" {
						continue
					}
					name := fmt.Sprintf("%s-%d", at.Type, i+1)
					if saved, err := c.a.fetchToAttachment(bg, at.Payload.URL, name, "", nil); err == nil {
						attachments = append(attachments, saved.ID)
					}
				}
			} else if ev.Postback != nil {
				content = ev.Postback.Title
			} else {
				continue
			}
			name := c.profileName(bg, cfg, ev.Sender.ID, inbox.Channel)
			contact, err := c.a.ResolveContact(bg, inbox.Channel, ev.Sender.ID, ContactInput{Name: &name})
			if err != nil {
				continue
			}
			conv, _, err := c.a.ReceiveMessage(bg, InboundMessage{Inbox: inbox, Contact: contact, Content: content, ExternalID: mid, Attachments: attachments})
			if err == nil && conv != nil && conv.Language == "" {
				if l := DetectScript(content); l != "" {
					_, _ = c.a.DB.X(bg, `UPDATE conversations SET language = ? WHERE id = ?`, l, conv.ID)
				}
			}
		}
	}
}

func (c *metaChannel) profileName(ctx context.Context, cfg MetaConfig, psid, channel string) string {
	fields := "name"
	if channel == "instagram" {
		fields = "name,username"
	}
	var out struct {
		Name     string `json:"name"`
		Username string `json:"username"`
	}
	_ = c.a.graphGET(ctx, graphBase+graphVersion(cfg.APIVersion)+"/"+psid+"?fields="+fields, cfg.PageAccessToken, &out)
	if out.Name != "" {
		return out.Name
	}
	if out.Username != "" {
		return "@" + out.Username
	}
	return ""
}

func (c *metaChannel) Send(ctx context.Context, inbox *Inbox, conv *Conversation, contact *Contact, msg *Message) (string, error) {
	var cfg MetaConfig
	_ = inbox.Decode(&cfg)
	psid := c.a.ContactExternalID(ctx, contact.ID, inbox.Channel)
	if psid == "" {
		return "", PermanentError{"no " + inbox.Channel + " id for this contact"}
	}
	sender := cfg.PageID
	if inbox.Channel == "instagram" {
		sender = cfg.InstagramID
	}
	url := graphBase + graphVersion(cfg.APIVersion) + "/" + sender + "/messages"
	var out struct {
		MessageID string `json:"message_id"`
	}
	prog := c.a.progressOf(msg)
	last := prog.last
	for i, at := range msg.Attachments {
		if prog.sent(i) {
			continue
		}
		kind := "file"
		switch {
		case strings.HasPrefix(at.Mime, "image/"):
			kind = "image"
		case strings.HasPrefix(at.Mime, "video/"):
			kind = "video"
		case strings.HasPrefix(at.Mime, "audio/"):
			kind = "audio"
		}
		body := map[string]any{"recipient": map[string]string{"id": psid}, "messaging_type": "RESPONSE",
			"message": map[string]any{"attachment": map[string]any{"type": kind, "payload": map[string]any{"url": c.a.PublicURL() + at.URL, "is_reusable": false}}}}
		if err := c.a.graphPOST(ctx, url, cfg.PageAccessToken, body, &out); err != nil {
			return "", err
		}
		last = out.MessageID
		prog.mark(ctx, i, last)
	}
	if strings.TrimSpace(msg.Content) != "" && !prog.sent(len(msg.Attachments)) {
		text := msg.Content
		if msg.ContentType == "html" {
			text = stripHTML(text)
		}
		body := map[string]any{"recipient": map[string]string{"id": psid}, "messaging_type": "RESPONSE",
			"message": map[string]any{"text": truncate(text, 2000)}}
		if err := c.a.graphPOST(ctx, url, cfg.PageAccessToken, body, &out); err != nil {
			return "", err
		}
		last = out.MessageID
	}
	return last, nil
}
