package core

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path"
	"strconv"
	"strings"
	"time"
)

type telegramChannel struct{ a *App }

type tgUser struct {
	ID           int64  `json:"id"`
	FirstName    string `json:"first_name"`
	LastName     string `json:"last_name"`
	Username     string `json:"username"`
	LanguageCode string `json:"language_code"`
}

type tgFile struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	MimeType string `json:"mime_type"`
}

type tgUpdate struct {
	UpdateID int64 `json:"update_id"`
	Message  *struct {
		MessageID int64  `json:"message_id"`
		From      tgUser `json:"from"`
		Chat      struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		} `json:"chat"`
		Text     string   `json:"text"`
		Caption  string   `json:"caption"`
		Photo    []tgFile `json:"photo"`
		Document *tgFile  `json:"document"`
		Voice    *tgFile  `json:"voice"`
		Audio    *tgFile  `json:"audio"`
		Video    *tgFile  `json:"video"`
		Sticker  *struct {
			Emoji string `json:"emoji"`
		} `json:"sticker"`
		Location *struct {
			Latitude  float64 `json:"latitude"`
			Longitude float64 `json:"longitude"`
		} `json:"location"`
		Contact *struct {
			PhoneNumber string `json:"phone_number"`
			UserID      int64  `json:"user_id"`
		} `json:"contact"`
	} `json:"message"`
}

func (c *telegramChannel) api(ctx context.Context, token, method string, body any, out any) error {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+token+"/"+method, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(req, out, strings.HasPrefix(method, "send"))
}

// do performs a Bot API request. sending marks calls that reach a customer,
// which aren't repeated when their outcome is unknown.
func (c *telegramChannel) do(req *http.Request, out any, sending bool) error {
	var resp *http.Response
	var err error
	if sending {
		resp, err = c.a.doSend(req)
	} else {
		resp, err = c.a.HTTP.Do(req)
	}
	if err != nil {
		// The request URL carries the bot token; keep it out of errors, which
		// end up in logs and on failed messages.
		return fmt.Errorf("telegram: %w", scrubURL(err))
	}
	defer resp.Body.Close()
	raw, err := readAnswer(resp, 4<<20)
	if err != nil && sending {
		return err
	}
	var env struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		Description string          `json:"description"`
		ErrorCode   int             `json:"error_code"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		if sending && (resp.StatusCode < 300 || resp.StatusCode >= 500) {
			return UnknownOutcomeError{fmt.Sprintf("telegram returned %d", resp.StatusCode)}
		}
		return fmt.Errorf("telegram: %s", truncate(string(raw), 200))
	}
	if !env.OK {
		if env.ErrorCode == 403 || env.ErrorCode == 400 || env.ErrorCode == 401 {
			return PermanentError{"Telegram: " + env.Description}
		}
		return fmt.Errorf("telegram %d: %s", env.ErrorCode, env.Description)
	}
	if out != nil {
		return json.Unmarshal(env.Result, out)
	}
	return nil
}

// Setup registers or removes the webhook depending on the chosen mode.
func (c *telegramChannel) Setup(ctx context.Context, inbox *Inbox) error {
	var cfg TelegramConfig
	_ = inbox.Decode(&cfg)
	if cfg.Mode == "polling" {
		return c.api(ctx, cfg.BotToken, "deleteWebhook", map[string]any{}, nil)
	}
	url := c.a.PublicURL() + "/webhooks/telegram/" + inbox.ID
	if !strings.HasPrefix(url, "https://") {
		return fmt.Errorf("Telegram webhooks need a public https:// base URL; set it in Settings → General or switch the inbox to polling")
	}
	return c.api(ctx, cfg.BotToken, "setWebhook", map[string]any{
		"url": url, "secret_token": cfg.WebhookSecret, "allowed_updates": []string{"message"},
	}, nil)
}

func (c *telegramChannel) Webhook(ctx context.Context, inbox *Inbox, w http.ResponseWriter, r *http.Request) {
	var cfg TelegramConfig
	_ = inbox.Decode(&cfg)
	if cfg.WebhookSecret == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Telegram-Bot-Api-Secret-Token")), []byte(cfg.WebhookSecret)) != 1 {
		c.a.webhookProblem(ctx, inbox.ID, inbox.Channel, "bad_signature", "the secret token didn't match; save the inbox again to register the webhook")
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	c.a.noteWebhook(ctx, inbox.ID)
	var u tgUpdate
	if err := json.Unmarshal(readBody(r), &u); err != nil {
		w.WriteHeader(http.StatusOK)
		return
	}
	// Answer only after the message is stored: a 5xx makes Telegram retry,
	// and the dedupe key makes the retry harmless.
	if err := c.ingest(context.WithoutCancel(ctx), inbox, cfg, u); err != nil && !skippable(err) {
		c.a.Log.Warn("telegram ingest", "inbox", inbox.Name, "err", err)
		http.Error(w, "try again", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (c *telegramChannel) Poll(ctx context.Context, inbox *Inbox) error {
	var cfg TelegramConfig
	_ = inbox.Decode(&cfg)
	if cfg.Mode != "polling" || cfg.BotToken == "" {
		return errNotPolled
	}
	// After a week without updates Telegram may restart update ids at a
	// random value, possibly below our cursor; an old cursor is dropped so
	// those updates aren't taken as already confirmed.
	offset := cfg.LastUpdateID + 1
	if cfg.LastUpdateID == 0 || time.Since(time.UnixMilli(cfg.LastUpdateAt)) > 6*24*time.Hour {
		offset = 0
	}
	var updates []tgUpdate
	if err := c.api(ctx, cfg.BotToken, "getUpdates", map[string]any{"offset": offset, "timeout": 25, "allowed_updates": []string{"message"}}, &updates); err != nil {
		select { // don't hammer a server that is refusing us
		case <-ctx.Done():
		case <-time.After(15 * time.Second):
		}
		return err
	}
	if len(updates) == 0 {
		return nil
	}
	last := int64(0)
	var ierr error
	ctx = context.WithoutCancel(ctx) // finish storing what was fetched
	for _, u := range updates {
		if err := c.ingest(ctx, inbox, cfg, u); err != nil && !skippable(err) {
			ierr = err // stop here; this update and later ones come again next poll
			break
		}
		last = u.UpdateID
	}
	if last != 0 {
		c.a.updateInboxConfig(ctx, inbox, map[string]any{"last_update_id": last, "last_update_at": time.Now().UnixMilli()})
	}
	return ierr
}

func (c *telegramChannel) ingest(ctx context.Context, inbox *Inbox, cfg TelegramConfig, u tgUpdate) error {
	m := u.Message
	if m == nil || m.Chat.Type != "private" {
		return nil
	}
	name := strings.TrimSpace(m.From.FirstName + " " + m.From.LastName)
	if name == "" && m.From.Username != "" {
		name = "@" + m.From.Username
	}
	hint := ContactInput{Name: &name}
	if m.From.LanguageCode != "" {
		hint.Language = &m.From.LanguageCode
	}
	// A shared contact card only identifies the sender when it is their own
	// (Telegram's "share my phone number"). Anyone can send someone else's
	// card, which must not link this chat to that person's contact.
	if m.Contact != nil && m.Contact.UserID != 0 && m.Contact.UserID == m.From.ID {
		hint.Phone = &m.Contact.PhoneNumber
	}
	contact, err := c.a.ResolveContact(ctx, "telegram", strconv.FormatInt(m.Chat.ID, 10), hint)
	if err != nil {
		return err
	}
	content := m.Text
	if content == "/start" {
		content = "👋 (started the chat)"
	}
	if m.Caption != "" {
		content = m.Caption
	}
	var file *tgFile
	kind := ""
	switch {
	case len(m.Photo) > 0:
		file, kind = &m.Photo[len(m.Photo)-1], "photo"
	case m.Document != nil:
		file, kind = m.Document, "document"
	case m.Voice != nil:
		file, kind = m.Voice, "voice"
	case m.Audio != nil:
		file, kind = m.Audio, "audio"
	case m.Video != nil:
		file, kind = m.Video, "video"
	case m.Sticker != nil:
		content = m.Sticker.Emoji
	case m.Location != nil:
		content = fmt.Sprintf("📍 https://maps.google.com/?q=%f,%f", m.Location.Latitude, m.Location.Longitude)
	case m.Contact != nil:
		content = "📞 " + m.Contact.PhoneNumber
	}
	extID := fmt.Sprintf("tg:%d:%d", m.Chat.ID, m.MessageID)
	if c.a.haveMessage(ctx, inbox.ID, extID) {
		return nil
	}
	var media []pendingMedia
	if file != nil {
		media = append(media, pendingMedia{ID: file.FileID, Name: file.FileName, Mime: file.MimeType, Kind: kind})
	}
	return c.a.receiveWithMedia(ctx, InboundMessage{Inbox: inbox, Contact: contact, Content: content, ExternalID: extID}, media)
}

func (c *telegramChannel) downloadMedia(ctx context.Context, inbox *Inbox, m pendingMedia) (*Attachment, error) {
	var cfg TelegramConfig
	_ = inbox.Decode(&cfg)
	var f struct {
		FilePath string `json:"file_path"`
	}
	if err := c.api(ctx, cfg.BotToken, "getFile", map[string]string{"file_id": m.ID}, &f); err != nil {
		return nil, err
	}
	if f.FilePath == "" {
		return nil, errors.New("telegram returned no file path")
	}
	name := m.Name
	if name == "" {
		if name = m.Kind + extFor(m.Mime); name == m.Kind {
			name += path.Ext(f.FilePath)
		}
	}
	at, err := c.a.fetchToAttachment(ctx, "https://api.telegram.org/file/bot"+cfg.BotToken+"/"+f.FilePath, name, m.Mime, nil)
	return at, scrubURL(err)
}

func (c *telegramChannel) Send(ctx context.Context, inbox *Inbox, conv *Conversation, contact *Contact, msg *Message) (string, error) {
	var cfg TelegramConfig
	_ = inbox.Decode(&cfg)
	chatID := c.a.ContactExternalID(ctx, contact.ID, "telegram")
	if chatID == "" {
		return "", PermanentError{"no Telegram chat for this contact"}
	}
	parts, err := c.a.partsOf(ctx, msg)
	if err != nil {
		return "", err
	}
	type sent struct {
		MessageID int64 `json:"message_id"`
	}
	n := 0
	for _, at := range msg.Attachments {
		err := parts.do(ctx, n, func() (string, error) {
			data, err := c.a.readAttachment(at)
			if err != nil {
				return "", PermanentError{"the attachment " + at.Filename + " is missing"}
			}
			method, field := "sendDocument", "document"
			if strings.HasPrefix(at.Mime, "image/") && at.Size < 10<<20 {
				method, field = "sendPhoto", "photo"
			}
			var buf bytes.Buffer
			mw := multipart.NewWriter(&buf)
			_ = mw.WriteField("chat_id", chatID)
			h := textproto.MIMEHeader{}
			h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, field, at.Filename))
			h.Set("Content-Type", at.Mime)
			pw, _ := mw.CreatePart(h)
			_, _ = pw.Write(data)
			_ = mw.Close()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+cfg.BotToken+"/"+method, &buf)
			if err != nil {
				return "", scrubURL(err)
			}
			req.Header.Set("Content-Type", mw.FormDataContentType())
			var out sent
			if err := c.do(req, &out, true); err != nil {
				return "", err
			}
			return fmt.Sprintf("tg:%s:%d", chatID, out.MessageID), nil
		})
		if err != nil {
			return "", err
		}
		n++
	}
	text := msg.Content
	if msg.ContentType == "html" {
		text = stripHTML(text)
	}
	for _, piece := range splitText(text, 4096, utf16Len) {
		err := parts.do(ctx, n, func() (string, error) {
			var out sent
			if err := c.api(ctx, cfg.BotToken, "sendMessage", map[string]any{"chat_id": chatID, "text": piece}, &out); err != nil {
				return "", err
			}
			return fmt.Sprintf("tg:%s:%d", chatID, out.MessageID), nil
		})
		if err != nil {
			return "", err
		}
		n++
	}
	return parts.last, nil
}
