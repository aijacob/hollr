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
	"strconv"
	"strings"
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
	return c.do(req, out)
}

func (c *telegramChannel) do(req *http.Request, out any) error {
	resp, err := c.a.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var env struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		Description string          `json:"description"`
		ErrorCode   int             `json:"error_code"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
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
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var u tgUpdate
	if err := json.Unmarshal(readBody(r), &u); err != nil {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusOK)
	c.ingest(context.WithoutCancel(ctx), inbox, cfg, u)
}

func (c *telegramChannel) Poll(ctx context.Context, inbox *Inbox) error {
	var cfg TelegramConfig
	_ = inbox.Decode(&cfg)
	if cfg.Mode != "polling" || cfg.BotToken == "" {
		return nil
	}
	var updates []tgUpdate
	if err := c.api(ctx, cfg.BotToken, "getUpdates", map[string]any{"offset": cfg.LastUpdateID + 1, "timeout": 0, "allowed_updates": []string{"message"}}, &updates); err != nil {
		return err
	}
	last := cfg.LastUpdateID
	for _, u := range updates {
		c.ingest(ctx, inbox, cfg, u)
		if u.UpdateID > last {
			last = u.UpdateID
		}
	}
	if last != cfg.LastUpdateID {
		c.a.updateInboxConfig(ctx, inbox, "last_update_id", last)
	}
	return nil
}

func (c *telegramChannel) ingest(ctx context.Context, inbox *Inbox, cfg TelegramConfig, u tgUpdate) {
	m := u.Message
	if m == nil || m.Chat.Type != "private" {
		return
	}
	name := strings.TrimSpace(m.From.FirstName + " " + m.From.LastName)
	if name == "" && m.From.Username != "" {
		name = "@" + m.From.Username
	}
	hint := ContactInput{Name: &name}
	if m.From.LanguageCode != "" {
		hint.Language = &m.From.LanguageCode
	}
	if m.Contact != nil {
		hint.Phone = &m.Contact.PhoneNumber
	}
	contact, err := c.a.ResolveContact(ctx, "telegram", strconv.FormatInt(m.Chat.ID, 10), hint)
	if err != nil {
		return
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
	var attachments []string
	if file != nil {
		var f struct {
			FilePath string `json:"file_path"`
		}
		if err := c.api(ctx, cfg.BotToken, "getFile", map[string]string{"file_id": file.FileID}, &f); err == nil && f.FilePath != "" {
			name := file.FileName
			if name == "" {
				name = kind + extFor(file.MimeType)
				if name == kind {
					if i := strings.LastIndex(f.FilePath, "."); i >= 0 {
						name += f.FilePath[i:]
					}
				}
			}
			if at, err := c.a.fetchToAttachment(ctx, "https://api.telegram.org/file/bot"+cfg.BotToken+"/"+f.FilePath, name, file.MimeType, nil); err == nil {
				attachments = append(attachments, at.ID)
			}
		}
	}
	conv, _, err := c.a.ReceiveMessage(ctx, InboundMessage{Inbox: inbox, Contact: contact, Content: content,
		ExternalID: fmt.Sprintf("tg:%d:%d", m.Chat.ID, m.MessageID), Attachments: attachments})
	if err == nil && conv != nil && conv.Language == "" {
		lang := DetectScript(content)
		if lang == "" && m.From.LanguageCode != "" {
			lang = m.From.LanguageCode
		}
		if lang != "" {
			_, _ = c.a.DB.X(ctx, `UPDATE conversations SET language = ? WHERE id = ?`, lang, conv.ID)
		}
	}
}

func (c *telegramChannel) Send(ctx context.Context, inbox *Inbox, conv *Conversation, contact *Contact, msg *Message) (string, error) {
	var cfg TelegramConfig
	_ = inbox.Decode(&cfg)
	chatID := c.a.ContactExternalID(ctx, contact.ID, "telegram")
	if chatID == "" {
		return "", PermanentError{"no Telegram chat for this contact"}
	}
	var last string
	for _, at := range msg.Attachments {
		data, err := c.a.readAttachment(at)
		if err != nil {
			continue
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
			return "", err
		}
		req.Header.Set("Content-Type", mw.FormDataContentType())
		var out struct {
			MessageID int64 `json:"message_id"`
		}
		if err := c.do(req, &out); err != nil {
			return "", err
		}
		last = fmt.Sprintf("tg:%s:%d", chatID, out.MessageID)
	}
	if strings.TrimSpace(msg.Content) != "" {
		text := msg.Content
		if msg.ContentType == "html" {
			text = stripHTML(text)
		}
		var out struct {
			MessageID int64 `json:"message_id"`
		}
		if err := c.api(ctx, cfg.BotToken, "sendMessage", map[string]any{"chat_id": chatID, "text": truncate(text, 4096)}, &out); err != nil {
			return "", err
		}
		last = fmt.Sprintf("tg:%s:%d", chatID, out.MessageID)
	}
	return last, nil
}
