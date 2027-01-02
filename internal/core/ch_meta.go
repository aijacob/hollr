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
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/aijacob/hollr/internal/db"
)

const (
	graphBase     = "https://graph.facebook.com/"
	instagramBase = "https://graph.instagram.com/"

	// Meta retires each Graph API version about two years after the next one
	// comes out; v25.0 is available until July 2028.
	defaultGraphVersion = "v25.0"
)

var graphVersionRe = regexp.MustCompile(`^v\d{1,3}\.\d{1,2}$`)

func graphVersion(v string) string {
	if !graphVersionRe.MatchString(v) {
		return defaultGraphVersion
	}
	return v
}

// metaVerify answers the GET handshake Meta sends when you register a
// webhook and reports whether the token was right.
func metaVerify(w http.ResponseWriter, r *http.Request, verifyToken string) bool {
	q := r.URL.Query()
	if q.Get("hub.mode") == "subscribe" && verifyToken != "" && subtle.ConstantTimeCompare([]byte(q.Get("hub.verify_token")), []byte(verifyToken)) == 1 {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(q.Get("hub.challenge")))
		return true
	}
	http.Error(w, "verification failed", http.StatusForbidden)
	return false
}

func (a *App) graphGET(ctx context.Context, url, token string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return scrubURL(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		var ge graphError
		if json.Unmarshal(b, &ge) == nil && ge.Error.Message != "" {
			return fmt.Errorf("graph %d: %s", resp.StatusCode, truncate(ge.Error.Message, 300))
		}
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

// graphPOST makes a call that is safe to repeat.
func (a *App) graphPOST(ctx context.Context, url, token string, body any, out any) error {
	req, err := graphRequest(ctx, url, token, body)
	if err != nil {
		return err
	}
	return a.graphDo(req, out, false)
}

// graphSend makes a call that sends something to a customer.
func (a *App) graphSend(ctx context.Context, url, token string, body any, out any) error {
	req, err := graphRequest(ctx, url, token, body)
	if err != nil {
		return err
	}
	return a.graphDo(req, out, true)
}

func graphRequest(ctx context.Context, url, token string, body any) (*http.Request, error) {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	return req, nil
}

func (a *App) graphDo(req *http.Request, out any, sending bool) error {
	var resp *http.Response
	var err error
	if sending {
		resp, err = a.doSend(req)
	} else if resp, err = a.HTTP.Do(req); err != nil {
		err = scrubURL(err)
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := readAnswer(resp, 1<<20)
	if err != nil && sending && resp.StatusCode < 500 {
		return err
	}
	if resp.StatusCode >= 300 {
		var ge graphError
		if json.Unmarshal(raw, &ge) != nil || ge.Error.Message == "" {
			if sending && resp.StatusCode >= 500 {
				// A gateway error page: Meta's servers may have acted on it.
				return UnknownOutcomeError{fmt.Sprintf("graph returned %d", resp.StatusCode)}
			}
		}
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
		case resp.StatusCode >= 500 || resp.StatusCode == 429 || ge.Error.Code == 4 || ge.Error.Code == 613 || ge.Error.Code == 80007 || ge.Error.Code == 130429:
			return fmt.Errorf("graph %d: %s", resp.StatusCode, msg)
		}
		return PermanentError{fmt.Sprintf("Meta rejected the message: %s", orDefault(msg, string(raw)))}
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil && !sending {
			return err // for a send, 2xx is what counts; only the id is missing
		}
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
	c.a.metaInboxWebhook(ctx, inbox, w, r)
}

type waValue struct {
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
		ID       string `json:"id"`
		Status   string `json:"status"`
		Callback string `json:"biz_opaque_callback_data"`
		Errors   []struct {
			Title     string `json:"title"`
			ErrorData struct {
				Details string `json:"details"`
			} `json:"error_data"`
		} `json:"errors"`
	} `json:"statuses"`
}

// events handles the messages and receipts of one WhatsApp number.
func (c *whatsAppChannel) events(ctx context.Context, inbox *Inbox, v waValue) error {
	names := map[string]string{}
	for _, ct := range v.Contacts {
		names[ct.WaID] = ct.Profile.Name
	}
	var first error
	for _, m := range v.Messages {
		if err := c.ingest(ctx, inbox, m, names[m.From]); err != nil && !skippable(err) && first == nil {
			first = err
		}
	}
	for _, s := range v.Statuses {
		if s.Callback != "" && s.Status != "failed" {
			c.a.settlePart(ctx, s.Callback, s.ID)
		}
		switch s.Status {
		case "delivered", "read":
			c.a.MarkDelivered(ctx, s.ID, s.Status)
		case "failed":
			reason := "WhatsApp couldn't deliver this message"
			if len(s.Errors) > 0 {
				reason = orDefault(s.Errors[0].ErrorData.Details, orDefault(s.Errors[0].Title, reason))
			}
			c.a.MarkFailed(ctx, s.ID, reason)
		}
	}
	return first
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

func (c *whatsAppChannel) ingest(ctx context.Context, inbox *Inbox, m waMessage, profileName string) error {
	if c.a.haveMessage(ctx, inbox.ID, m.ID) {
		return nil
	}
	phone := "+" + strings.TrimPrefix(m.From, "+")
	contact, err := c.a.ResolveContact(ctx, "whatsapp", m.From, ContactInput{Name: &profileName, Phone: &phone})
	if err != nil {
		return err
	}
	content := m.Text.Body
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
	var files []pendingMedia
	if media != nil {
		if media.Caption != "" {
			content = media.Caption
		}
		files = append(files, pendingMedia{ID: media.ID, Name: orDefault(media.Filename, m.Type+extFor(normalizeMime(media.MimeType))), Mime: media.MimeType, Kind: m.Type})
	}
	return c.a.receiveWithMedia(ctx, InboundMessage{Inbox: inbox, Contact: contact, Content: content, ExternalID: m.ID,
		Meta: map[string]any{"wa_type": m.Type}}, files)
}

func (c *whatsAppChannel) downloadMedia(ctx context.Context, inbox *Inbox, m pendingMedia) (*Attachment, error) {
	var cfg WhatsAppConfig
	_ = inbox.Decode(&cfg)
	var info struct {
		URL      string `json:"url"`
		MimeType string `json:"mime_type"`
	}
	if err := c.a.graphGET(ctx, graphBase+graphVersion(cfg.APIVersion)+"/"+graphNode(m.ID), cfg.AccessToken, &info); err != nil {
		return nil, err
	}
	return c.a.fetchToAttachment(ctx, info.URL, m.Name, info.MimeType, map[string]string{"Authorization": "Bearer " + cfg.AccessToken})
}

// templateComponents builds the variable parts of a template message. Body
// values are text; a header takes text or a file; each URL button takes the
// end of its address.
func templateComponents(tpl map[string]any, fileURL func(string) (kind, link, name string)) []map[string]any {
	text := func(vals []any) []map[string]any {
		var ps []map[string]any
		for _, p := range vals {
			ps = append(ps, map[string]any{"type": "text", "text": fmt.Sprint(p)})
		}
		return ps
	}
	out := []map[string]any{}
	if id, _ := tpl["header_file"].(string); id != "" {
		if kind, link, name := fileURL(id); link != "" {
			media := map[string]any{"link": link}
			if kind == "document" {
				media["filename"] = name
			}
			out = append(out, map[string]any{"type": "header", "parameters": []map[string]any{{"type": kind, kind: media}}})
		}
	} else if vals, ok := tpl["header"].([]any); ok && len(vals) > 0 {
		out = append(out, map[string]any{"type": "header", "parameters": text(vals)})
	}
	if vals, ok := tpl["params"].([]any); ok && len(vals) > 0 {
		out = append(out, map[string]any{"type": "body", "parameters": text(vals)})
	}
	if btns, ok := tpl["buttons"].(map[string]any); ok {
		var keys []string
		for k := range btns {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if v := fmt.Sprint(btns[k]); v != "" {
				out = append(out, map[string]any{"type": "button", "sub_type": "url", "index": k, "parameters": text([]any{v})})
			}
		}
	}
	return out
}

func mediaKind(mimeType string) string {
	switch {
	case mimeType == "image/jpeg" || mimeType == "image/png":
		return "image"
	case strings.HasPrefix(mimeType, "video/"):
		return "video"
	case strings.HasPrefix(mimeType, "audio/"):
		return "audio"
	}
	return "document"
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
	url := graphBase + graphVersion(cfg.APIVersion) + "/" + graphNode(cfg.PhoneNumberID) + "/messages"
	parts, err := c.a.partsOf(ctx, msg)
	if err != nil {
		return "", err
	}
	post := func(i int, kind string, fields map[string]any) error {
		return parts.do(ctx, i, func() (string, error) {
			body := map[string]any{"messaging_product": "whatsapp", "recipient_type": "individual", "to": to, "type": kind,
				"biz_opaque_callback_data": partTag(msg.ID, i)}
			for k, v := range fields {
				body[k] = v
			}
			var out struct {
				Messages []struct {
					ID string `json:"id"`
				} `json:"messages"`
			}
			if err := c.a.graphSend(ctx, url, cfg.AccessToken, body, &out); err != nil {
				return "", err
			}
			if len(out.Messages) == 0 {
				return "", nil
			}
			return out.Messages[0].ID, nil
		})
	}

	// Approved template (needed outside the 24-hour window).
	if tpl, ok := msg.Meta["wa_template"].(map[string]any); ok {
		comps := templateComponents(tpl, func(id string) (string, string, string) {
			for _, at := range msg.Attachments {
				if at.ID == id {
					return mediaKind(at.Mime), c.a.PublicURL() + at.URL, at.Filename
				}
			}
			return "", "", ""
		})
		err := post(0, "template", map[string]any{"template": map[string]any{"name": tpl["name"],
			"language": map[string]string{"code": fmt.Sprint(tpl["language"])}, "components": comps}})
		return parts.last, err
	}

	text := msg.Content
	if msg.ContentType == "html" {
		text = stripHTML(text)
	}
	n := 0
	for i, at := range msg.Attachments {
		kind := mediaKind(at.Mime)
		media := map[string]any{}
		if kind == "document" {
			media["filename"] = at.Filename
		}
		if i == 0 && kind != "audio" && text != "" && len([]rune(text)) < 1000 {
			media["caption"] = text
			text = ""
		}
		if _, done := parts.rows[n]; !done && n >= parts.legacy {
			id, err := c.uploadMedia(ctx, cfg, at)
			if err != nil {
				return "", err
			}
			media["id"] = id
		}
		if err := post(n, kind, map[string]any{kind: media}); err != nil {
			return "", err
		}
		n++
	}
	for _, piece := range splitText(text, 4096, runeLen) {
		if err := post(n, "text", map[string]any{"text": map[string]any{"body": piece, "preview_url": strings.Contains(piece, "http")}}); err != nil {
			return "", err
		}
		n++
	}
	return parts.last, nil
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
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, graphBase+graphVersion(cfg.APIVersion)+"/"+graphNode(cfg.PhoneNumberID)+"/media", &buf)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.AccessToken)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	var out struct {
		ID string `json:"id"`
	}
	if err := c.a.graphDo(req, &out, false); err != nil {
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
	// Follow the pages by cursor; the "next" link Meta returns carries the
	// access token.
	list := []map[string]any{}
	base := graphBase + graphVersion(cfg.APIVersion) + "/" + graphNode(cfg.BusinessAccountID) + "/message_templates?status=APPROVED&limit=100"
	after := ""
	for page := 0; page < 20; page++ {
		var out struct {
			Data   []map[string]any `json:"data"`
			Paging struct {
				Cursors struct {
					After string `json:"after"`
				} `json:"cursors"`
				Next string `json:"next"`
			} `json:"paging"`
		}
		u := base
		if after != "" {
			u += "&after=" + url.QueryEscape(after)
		}
		if err := a.graphGET(ctx, u, cfg.AccessToken, &out); err != nil {
			return nil, Invalid("Meta didn't return the templates: %s", err.Error())
		}
		list = append(list, out.Data...)
		if after = out.Paging.Cursors.After; after == "" || out.Paging.Next == "" {
			break
		}
	}
	return list, nil
}

// TemplateInput is an approved WhatsApp template with its values filled in.
type TemplateInput struct {
	Name       string            `json:"name"`
	Language   string            `json:"language"`
	Params     []string          `json:"params"`      // body variables
	Header     []string          `json:"header"`      // header text variable
	HeaderFile string            `json:"header_file"` // uploaded file for an image, video or document header
	Buttons    map[string]string `json:"buttons"`     // button index -> end of its URL
	Preview    string            `json:"preview"`
}

// SendWhatsAppTemplate sends an approved template into a conversation.
func (a *App) SendWhatsAppTemplate(ctx context.Context, u *User, ip, convID string, in TemplateInput) (*Message, error) {
	conv, err := a.GetConversation(ctx, u, convID)
	if err != nil {
		return nil, err
	}
	if !u.Can("conversations:reply") {
		return nil, ErrForbidden
	}
	if conv.Channel != "whatsapp" {
		return nil, Invalid("Templates are only for WhatsApp conversations")
	}
	if strings.TrimSpace(in.Name) == "" {
		return nil, Invalid("Pick a template")
	}
	tpl := map[string]any{"name": in.Name, "language": in.Language, "params": in.Params, "header": in.Header, "header_file": in.HeaderFile, "buttons": in.Buttons}
	m := Message{SenderType: "agent", SenderID: u.ID, Content: orDefault(in.Preview, "Template: "+in.Name), Meta: map[string]any{"wa_template": tpl}}
	var files []string
	if in.HeaderFile != "" {
		files = []string{in.HeaderFile}
	}
	msg, err := a.storeOutgoing(ctx, conv, m, files, func(tx *db.Tx, m *Message) error { return a.markAnswered(ctx, tx, conv, m, u) })
	if err != nil {
		return nil, err
	}
	a.recordLateAnswer(ctx, conv, msg.CreatedAt)
	if fresh, err := a.getConv(ctx, conv.ID); err == nil {
		conv = fresh
	}
	a.emit(ctx, "message.created", conv, msg, nil)
	return msg, nil
}

// jobWhatsAppRead shows the customer blue ticks for the messages an agent
// has opened. Inboxes choose this with send_read_receipts.
func (a *App) jobWhatsAppRead(ctx context.Context, payload json.RawMessage) error {
	var p struct {
		InboxID string `json:"inbox_id"`
		WamID   string `json:"wamid"`
	}
	_ = json.Unmarshal(payload, &p)
	inbox, err := a.GetInbox(ctx, p.InboxID)
	if err != nil || inbox.Channel != "whatsapp" {
		return nil
	}
	var cfg WhatsAppConfig
	_ = inbox.Decode(&cfg)
	return a.graphPOST(ctx, graphBase+graphVersion(cfg.APIVersion)+"/"+graphNode(cfg.PhoneNumberID)+"/messages", cfg.AccessToken,
		map[string]any{"messaging_product": "whatsapp", "status": "read", "message_id": p.WamID}, nil)
}

// ================= Messenger and Instagram =================

type metaChannel struct{ a *App }

func (c *metaChannel) Webhook(ctx context.Context, inbox *Inbox, w http.ResponseWriter, r *http.Request) {
	c.a.metaInboxWebhook(ctx, inbox, w, r)
}

// api is the address the inbox's token works at. Tokens from Instagram
// Login belong to graph.instagram.com, Page tokens to graph.facebook.com.
func (cfg MetaConfig) api() string {
	if cfg.LoginType == "instagram" {
		return instagramBase + graphVersion(cfg.APIVersion) + "/"
	}
	return graphBase + graphVersion(cfg.APIVersion) + "/"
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
	_ = c.a.graphGET(ctx, cfg.api()+graphNode(psid)+"?fields="+fields, cfg.PageAccessToken, &out)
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
	psid := c.a.recipientID(ctx, inbox, contact.ID)
	if psid == "" {
		return "", PermanentError{"no " + inbox.Channel + " id for this contact"}
	}
	sender, limit, size := cfg.PageID, 2000, runeLen
	if inbox.Channel == "instagram" {
		sender, limit, size = cfg.InstagramID, 1000, byteLen
	}
	url := cfg.api() + graphNode(sender) + "/messages"
	parts, err := c.a.partsOf(ctx, msg)
	if err != nil {
		return "", err
	}
	post := func(i int, message map[string]any) error {
		return parts.do(ctx, i, func() (string, error) {
			body := map[string]any{"recipient": map[string]string{"id": psid}, "message": message}
			if cfg.LoginType != "instagram" {
				body["messaging_type"] = "RESPONSE"
			}
			if inbox.Channel == "messenger" {
				message["metadata"] = partTag(msg.ID, i) // comes back in the echo
			}
			var out struct {
				MessageID string `json:"message_id"`
			}
			err := c.a.graphSend(ctx, url, cfg.PageAccessToken, body, &out)
			return out.MessageID, err
		})
	}
	n := 0
	for _, at := range msg.Attachments {
		kind := "file"
		switch {
		case strings.HasPrefix(at.Mime, "image/"):
			kind = "image"
		case strings.HasPrefix(at.Mime, "video/"):
			kind = "video"
		case strings.HasPrefix(at.Mime, "audio/"):
			kind = "audio"
		}
		payload := map[string]any{"url": c.a.PublicURL() + at.URL}
		if cfg.LoginType != "instagram" {
			payload["is_reusable"] = false
		}
		if err := post(n, map[string]any{"attachment": map[string]any{"type": kind, "payload": payload}}); err != nil {
			return "", err
		}
		n++
	}
	text := msg.Content
	if msg.ContentType == "html" {
		text = stripHTML(text)
	}
	for _, piece := range splitText(text, limit, size) {
		if err := post(n, map[string]any{"text": piece}); err != nil {
			return "", err
		}
		n++
	}
	return parts.last, nil
}
