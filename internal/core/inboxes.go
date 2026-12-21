package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/aijacob/hollr/internal/db"
)

var Channels = []string{"livechat", "email", "whatsapp", "instagram", "messenger", "telegram", "api"}

type Inbox struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Channel     string         `json:"channel"`
	Config      map[string]any `json:"config"`
	Enabled     bool           `json:"enabled"`
	TeamID      string         `json:"team_id"`
	AIEnabled   bool           `json:"ai_enabled"`
	CSATEnabled bool           `json:"csat_enabled"`
	Language    string         `json:"language"`
	CreatedAt   int64          `json:"created_at"`
	WebhookURL  string         `json:"webhook_url,omitempty"`

	raw json.RawMessage
}

// Decode fills a channel-specific config struct.
func (i *Inbox) Decode(out any) error { return json.Unmarshal(i.raw, out) }

// ---- channel configs ----

type LiveChatConfig struct {
	Greeting       string   `json:"greeting"`
	GreetingAr     string   `json:"greeting_ar"`
	Color          string   `json:"color"`
	Position       string   `json:"position"`
	AskEmail       bool     `json:"ask_email"`
	AllowedOrigins []string `json:"allowed_origins"`
	OfflineMessage string   `json:"offline_message"`
	ShowArticles   bool     `json:"show_articles"`
	IdentitySecret string   `json:"identity_secret"` // HMAC key for verified user identity
}

type EmailConfig struct {
	Address      string `json:"address"`
	FromName     string `json:"from_name"`
	IMAPHost     string `json:"imap_host"`
	IMAPPort     int    `json:"imap_port"`
	IMAPUser     string `json:"imap_user"`
	IMAPPassword string `json:"imap_password"`
	IMAPFolder   string `json:"imap_folder"`
	SMTPHost     string `json:"smtp_host"`
	SMTPPort     int    `json:"smtp_port"`
	SMTPUser     string `json:"smtp_user"`
	SMTPPassword string `json:"smtp_password"`
	SMTPSecurity string `json:"smtp_security"` // starttls, tls, none
	Signature    string `json:"signature"`
	LastUID      uint32 `json:"last_uid"`
	UIDValidity  uint32 `json:"uid_validity"`
}

type WhatsAppConfig struct {
	PhoneNumberID     string `json:"phone_number_id"`
	BusinessAccountID string `json:"business_account_id"`
	AccessToken       string `json:"access_token"`
	AppSecret         string `json:"app_secret"`
	VerifyToken       string `json:"verify_token"`
	APIVersion        string `json:"api_version"`
}

// MetaConfig covers Facebook Messenger and Instagram Direct, which share the
// Messenger Platform.
type MetaConfig struct {
	PageID          string `json:"page_id"`
	InstagramID     string `json:"instagram_id"`
	PageAccessToken string `json:"page_access_token"`
	AppSecret       string `json:"app_secret"`
	VerifyToken     string `json:"verify_token"`
	APIVersion      string `json:"api_version"`
}

type TelegramConfig struct {
	BotToken      string `json:"bot_token"`
	Mode          string `json:"mode"` // webhook or polling
	WebhookSecret string `json:"webhook_secret"`
	LastUpdateID  int64  `json:"last_update_id"`
	LastUpdateAt  int64  `json:"last_update_at"`
}

type APIChannelConfig struct {
	CallbackURL string `json:"callback_url"`
	Secret      string `json:"secret"`
}

var secretFields = map[string]bool{
	"imap_password": true, "smtp_password": true, "access_token": true, "app_secret": true,
	"page_access_token": true, "bot_token": true, "secret": true, "webhook_secret": true, "identity_secret": true,
}

const masked = "••••••••"

func (a *App) scanInbox(sc interface{ Scan(...any) error }) (*Inbox, error) {
	var i Inbox
	var cfg string
	var team sql.NullString
	var en, ai, csat int
	if err := sc.Scan(&i.ID, &i.Name, &i.Channel, &cfg, &en, &team, &ai, &csat, &i.Language, &i.CreatedAt); err != nil {
		return nil, err
	}
	plain, err := a.Unseal(cfg)
	if err != nil {
		plain = []byte("{}")
	}
	i.raw = plain
	i.Enabled, i.AIEnabled, i.CSATEnabled, i.TeamID = en == 1, ai == 1, csat == 1, team.String
	_ = json.Unmarshal(plain, &i.Config)
	if i.Config == nil {
		i.Config = map[string]any{}
	}
	return &i, nil
}

const inboxCols = `id, name, channel, config, enabled, team_id, ai_enabled, csat_enabled, language, created_at`

func (a *App) GetInbox(ctx context.Context, id string) (*Inbox, error) {
	i, err := a.scanInbox(a.DB.Row(ctx, `SELECT `+inboxCols+` FROM inboxes WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return i, err
}

func (a *App) ListInboxes(ctx context.Context) ([]*Inbox, error) {
	rows, err := a.DB.Q(ctx, `SELECT `+inboxCols+` FROM inboxes ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Inbox
	for rows.Next() {
		i, err := a.scanInbox(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// Public returns a copy safe to send to the browser: secrets masked and the
// inbound webhook URL filled in.
func (a *App) PublicInbox(i *Inbox) *Inbox {
	c := *i
	c.Config = map[string]any{}
	for k, v := range i.Config {
		if secretFields[k] {
			if s, _ := v.(string); s != "" {
				v = masked
			}
		}
		c.Config[k] = v
	}
	switch i.Channel {
	case "whatsapp", "instagram", "messenger", "telegram", "api":
		c.WebhookURL = a.PublicURL() + "/webhooks/" + i.Channel + "/" + i.ID
	}
	return &c
}

func (a *App) SaveInbox(ctx context.Context, actor Actor, in Inbox) (*Inbox, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return nil, Invalid("Name the inbox")
	}
	valid := false
	for _, c := range Channels {
		valid = valid || c == in.Channel
	}
	if !valid {
		return nil, Invalid("Unknown channel")
	}
	if in.Config == nil {
		in.Config = map[string]any{}
	}
	// Keep stored secrets when the browser sends back the mask.
	if in.ID != "" {
		old, err := a.GetInbox(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		in.Channel = old.Channel
		for k := range secretFields {
			if v, _ := in.Config[k].(string); v == masked {
				in.Config[k] = old.Config[k]
			}
		}
		// Internal cursors are never edited from the UI, and they only carry
		// over while the account stays the same: a new mailbox or bot starts
		// from scratch instead of skipping everything below the old cursor.
		same := func(keys ...string) bool {
			for _, k := range keys {
				if cfgString(in.Config[k]) != cfgString(old.Config[k]) {
					return false
				}
			}
			return true
		}
		cursors := map[string][]string{
			"last_uid": {"imap_host", "imap_user", "imap_folder"}, "uid_validity": {"imap_host", "imap_user", "imap_folder"},
			"last_update_id": {"bot_token"}, "last_update_at": {"bot_token"},
		}
		for k, keys := range cursors {
			delete(in.Config, k)
			if v, ok := old.Config[k]; ok && same(keys...) {
				in.Config[k] = v
			}
		}
	}
	if err := validateChannelConfig(in.Channel, in.Config); err != nil {
		return nil, err
	}
	if in.Channel == "whatsapp" || in.Channel == "instagram" || in.Channel == "messenger" {
		if s, _ := in.Config["verify_token"].(string); s == "" {
			in.Config["verify_token"] = randToken(12)
		}
	}
	if in.Channel == "telegram" {
		if s, _ := in.Config["webhook_secret"].(string); s == "" {
			in.Config["webhook_secret"] = randToken(16)
		}
	}
	if in.Channel == "api" {
		if s, _ := in.Config["secret"].(string); s == "" {
			in.Config["secret"] = randToken(20)
		}
		if cb, _ := in.Config["callback_url"].(string); strings.TrimSpace(cb) != "" {
			if err := a.CheckOutboundURL(cb, "The callback URL"); err != nil {
				return nil, err
			}
		}
	}
	sealed := a.Seal([]byte(mustJSON(in.Config)))
	var team any
	if in.TeamID != "" {
		team = in.TeamID
	}
	var err error
	if in.ID == "" {
		in.ID = db.NewID()
		_, err = a.DB.X(ctx, `INSERT INTO inboxes (id, name, channel, config, enabled, team_id, ai_enabled, csat_enabled, language, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, in.ID, in.Name, in.Channel, sealed, b2i(in.Enabled), team, b2i(in.AIEnabled),
			b2i(in.CSATEnabled), in.Language, db.Now())
	} else {
		_, err = a.DB.X(ctx, `UPDATE inboxes SET name=?, config=?, enabled=?, team_id=?, ai_enabled=?, csat_enabled=?, language=? WHERE id=?`,
			in.Name, sealed, b2i(in.Enabled), team, b2i(in.AIEnabled), b2i(in.CSATEnabled), in.Language, in.ID)
	}
	if err != nil {
		return nil, err
	}
	a.Audit(ctx, actor, "inbox.saved", "inbox", in.ID, map[string]any{"name": in.Name, "channel": in.Channel})
	saved, err := a.GetInbox(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	if ch, ok := a.channels[saved.Channel]; ok {
		if s, ok := ch.(interface {
			Setup(context.Context, *Inbox) error
		}); ok && saved.Enabled {
			if err := s.Setup(ctx, saved); err != nil {
				a.Log.Warn("channel setup", "inbox", saved.ID, "err", err)
				return a.PublicInbox(saved), Invalid("Saved, but the channel setup step failed: %s", err.Error())
			}
		}
	}
	return a.PublicInbox(saved), nil
}

// cfgString compares config values loosely: a missing key equals "".
func cfgString(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

// updateInboxConfig stores one internal key (a poll cursor) on top of the
// inbox's current config, so an admin's edit made during a poll survives.
func (a *App) updateInboxConfig(ctx context.Context, i *Inbox, key string, value any) {
	cur := i.Config
	if fresh, err := a.GetInbox(ctx, i.ID); err == nil {
		cur = fresh.Config
	}
	cur[key] = value
	_, _ = a.DB.X(ctx, `UPDATE inboxes SET config = ? WHERE id = ?`, a.Seal([]byte(mustJSON(cur))), i.ID)
	i.Config[key] = value
	i.raw = json.RawMessage(mustJSON(i.Config))
}

func (a *App) DeleteInbox(ctx context.Context, actor Actor, id string) error {
	files := a.attachmentFiles(ctx, `c.inbox_id = ?`, id)
	res, err := a.DB.X(ctx, `DELETE FROM inboxes WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	a.removeFiles(files)
	a.Audit(ctx, actor, "inbox.deleted", "inbox", id, nil)
	return nil
}

var originRe = regexp.MustCompile(`^(https?://)?(\*\.)?[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*(:[0-9]{1,5})?$`)

// ValidOrigin accepts https://example.com, https://*.example.com and
// *.example.com. Anything else could smuggle directives into the widget's
// Content-Security-Policy header.
func ValidOrigin(o string) bool {
	return originRe.MatchString(strings.ToLower(strings.TrimRight(strings.TrimSpace(o), "/")))
}

func strSlice(v any) []string {
	var out []string
	switch x := v.(type) {
	case []string:
		out = x
	case []any:
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func validateChannelConfig(channel string, c map[string]any) error {
	str := func(k string) string { s, _ := c[k].(string); return strings.TrimSpace(s) }
	switch channel {
	case "email":
		if !validEmail(str("address")) {
			return Invalid("Enter the inbox email address")
		}
		if str("smtp_host") == "" {
			return Invalid("SMTP host is required to send replies")
		}
	case "whatsapp":
		if str("phone_number_id") == "" || str("access_token") == "" {
			return Invalid("WhatsApp needs a phone number ID and an access token from Meta")
		}
	case "messenger":
		if str("page_id") == "" || str("page_access_token") == "" {
			return Invalid("Messenger needs a Facebook page ID and page access token")
		}
	case "instagram":
		if str("instagram_id") == "" || str("page_access_token") == "" {
			return Invalid("Instagram needs the Instagram account ID and the linked page access token")
		}
	case "livechat":
		for _, o := range strSlice(c["allowed_origins"]) {
			if !ValidOrigin(o) {
				return Invalid("%q isn't a valid site address. Use the form https://example.com", o)
			}
		}
	}
	switch channel {
	case "whatsapp", "messenger", "instagram":
		// Hollr only accepts webhooks it can verify came from Meta.
		if str("app_secret") == "" {
			return Invalid("Add your Meta app secret (App settings → Basic) so Hollr can verify that messages really come from Meta")
		}
	case "telegram":
		if !strings.Contains(str("bot_token"), ":") {
			return Invalid("Paste the bot token from @BotFather")
		}
	}
	return nil
}
