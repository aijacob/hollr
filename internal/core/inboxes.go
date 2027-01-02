package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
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
	Health      *InboxHealth   `json:"health,omitempty"`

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

	// Who to believe about a sender. AuthServer names the mail server whose
	// Authentication-Results count (known for the big providers);
	// SenderCheck "off" trusts every From address.
	AuthServer  string `json:"auth_server"`
	SenderCheck string `json:"sender_check"`

	// AuthType "oauth2" signs in with an access token from OAuthTokenURL
	// instead of a password. Without a refresh token the client credentials
	// grant is used (Microsoft 365 app-only access).
	AuthType          string `json:"auth_type"`
	OAuthTokenURL     string `json:"oauth_token_url"`
	OAuthClientID     string `json:"oauth_client_id"`
	OAuthClientSecret string `json:"oauth_client_secret"`
	OAuthRefreshToken string `json:"oauth_refresh_token"`
	OAuthScope        string `json:"oauth_scope"`
}

type WhatsAppConfig struct {
	PhoneNumberID     string `json:"phone_number_id"`
	BusinessAccountID string `json:"business_account_id"`
	AccessToken       string `json:"access_token"`
	AppSecret         string `json:"app_secret"`
	VerifyToken       string `json:"verify_token"`
	APIVersion        string `json:"api_version"`
	SendReadReceipts  bool   `json:"send_read_receipts"`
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

	// Instagram can be connected two ways. "facebook" (the default) uses the
	// token of the linked Page; "instagram" uses an Instagram user token.
	LoginType          string `json:"login_type"`
	InstagramAppSecret string `json:"instagram_app_secret"`
	TokenRefreshedAt   int64  `json:"token_refreshed_at"`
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
	"instagram_app_secret": true, "oauth_client_secret": true, "oauth_refresh_token": true,
}

// Masked stands in for a stored secret in everything sent to the browser.
const Masked = "••••••••"

// secretGoesTo lists, for each secret that is sent to an address from the
// same form, the fields that make up that address. When one of them changes
// the secret has to be typed again: otherwise someone who may edit the
// settings but not see the secret could have it delivered to their server.
var secretGoesTo = map[string][]string{
	"imap_password":       {"imap_host", "imap_port"},
	"smtp_password":       {"smtp_host", "smtp_port", "smtp_security"},
	"oauth_client_secret": {"oauth_token_url", "imap_host", "imap_port", "smtp_host", "smtp_port", "smtp_security"},
	"oauth_refresh_token": {"oauth_token_url", "imap_host", "imap_port", "smtp_host", "smtp_port", "smtp_security"},
}

// ErrSecretMoved is what the forms show in that case.
var ErrSecretMoved = Invalid("The server address changed, so enter the password or key again")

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
	out := []*Inbox{}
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
		if secretFields[k] && v != nil && v != "" {
			v = Masked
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
	old := &Inbox{Config: map[string]any{}}
	if in.ID != "" {
		var err error
		if old, err = a.GetInbox(ctx, in.ID); err != nil {
			return nil, err
		}
		in.Channel = old.Channel
	}
	same := func(keys ...string) bool {
		for _, k := range keys {
			if cfgString(in.Config[k]) != cfgString(old.Config[k]) {
				return false
			}
		}
		return true
	}
	for k := range secretFields {
		if v, _ := in.Config[k].(string); v == Masked {
			if cfgString(old.Config[k]) != "" && !same(secretGoesTo[k]...) {
				return nil, ErrSecretMoved
			}
			in.Config[k] = old.Config[k]
		}
	}
	if in.ID != "" {
		// Internal cursors are never edited from the UI, and they only carry
		// over while the account stays the same: a new mailbox or bot starts
		// from scratch instead of skipping everything below the old cursor.
		cursors := map[string][]string{
			"last_uid": {"imap_host", "imap_user", "imap_folder"}, "uid_validity": {"imap_host", "imap_user", "imap_folder"},
			"last_update_id": {"bot_token"}, "last_update_at": {"bot_token"},
			"token_refreshed_at": {"page_access_token"},
		}
		for k, keys := range cursors {
			delete(in.Config, k)
			if v, ok := old.Config[k]; ok && same(keys...) {
				in.Config[k] = v
			}
		}
	}
	if err := validateChannelConfig(in.Channel, in.Config, in.Enabled); err != nil {
		return nil, err
	}
	if in.Channel == "instagram" && in.Config["token_refreshed_at"] == nil {
		in.Config["token_refreshed_at"] = db.Now()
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
		// Skip the provider when nothing it knows about changed.
		unchanged := in.ID == old.ID && old.Enabled && mustJSON(saved.Config) == mustJSON(old.Config) && saved.Channel != "telegram"
		if s, ok := ch.(interface {
			Setup(context.Context, *Inbox) error
		}); ok && saved.Enabled && !unchanged {
			if err := s.Setup(ctx, saved); err != nil {
				a.Log.Warn("channel setup", "inbox", saved.ID, "err", err)
				return a.PublicInbox(saved), Invalid("Saved, but the channel setup step failed: %s", err.Error())
			}
		}
	}
	return a.PublicInbox(saved), nil
}

// cfgString compares config values loosely: a missing key, "" and 0 (an
// empty port field) are the same.
func cfgString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case float64:
		if x == 0 {
			return ""
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	if s := strings.TrimSpace(fmt.Sprint(v)); s != "0" {
		return s
	}
	return ""
}

// updateInboxConfig stores internal keys (poll cursors, a renewed token) on
// top of the inbox's current config, so an admin's edit made meanwhile
// survives.
func (a *App) updateInboxConfig(ctx context.Context, i *Inbox, values map[string]any) {
	cur := i.Config
	if fresh, err := a.GetInbox(ctx, i.ID); err == nil {
		cur = fresh.Config
	}
	for k, v := range values {
		cur[k], i.Config[k] = v, v
	}
	_, _ = a.DB.X(ctx, `UPDATE inboxes SET config = ? WHERE id = ?`, a.Seal([]byte(mustJSON(cur))), i.ID)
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

// validateChannelConfig checks a channel's settings. An inbox that is turned
// off may be saved half finished; what is filled in must still make sense.
func validateChannelConfig(channel string, c map[string]any, complete bool) error {
	str := func(k string) string { return cfgString(c[k]) }
	need := func(msg string, keys ...string) error {
		for _, k := range keys {
			if complete && str(k) == "" {
				return Invalid("%s", msg)
			}
		}
		return nil
	}
	digits := func(keys ...string) error {
		for _, k := range keys {
			if v := str(k); v != "" && strings.Trim(v, "0123456789") != "" {
				return Invalid("The IDs from Meta are numbers only. Check %q", v)
			}
		}
		return nil
	}
	if v := str("api_version"); v != "" && !graphVersionRe.MatchString(v) {
		return Invalid("The API version looks like v25.0")
	}
	switch channel {
	case "email":
		if str("address") != "" || complete {
			if !validEmail(str("address")) {
				return Invalid("Enter the inbox email address")
			}
		}
		if str("auth_type") == "oauth2" {
			if err := need("OAuth needs a token address and a client ID", "oauth_token_url", "oauth_client_id"); err != nil {
				return err
			}
			if u := str("oauth_token_url"); u != "" && !strings.HasPrefix(u, "https://") {
				return Invalid("The OAuth token address must start with https://")
			}
		}
		return need("SMTP host is required to send replies", "smtp_host")
	case "whatsapp":
		if err := need("WhatsApp needs a phone number ID and an access token from Meta", "phone_number_id", "access_token"); err != nil {
			return err
		}
		if err := digits("phone_number_id", "business_account_id"); err != nil {
			return err
		}
	case "messenger":
		if err := need("Messenger needs a Facebook page ID and page access token", "page_id", "page_access_token"); err != nil {
			return err
		}
		if err := digits("page_id"); err != nil {
			return err
		}
	case "instagram":
		if str("login_type") == "instagram" {
			if err := need("Instagram needs the Instagram account ID and its access token", "instagram_id", "page_access_token"); err != nil {
				return err
			}
			if err := need("Add the Instagram app secret (Instagram → API setup with Instagram login) so Hollr can verify that messages really come from Meta", "instagram_app_secret"); err != nil {
				return err
			}
		} else {
			if err := need("Instagram needs the Instagram account ID and the linked page access token", "instagram_id", "page_access_token"); err != nil {
				return err
			}
			if strings.HasPrefix(str("page_access_token"), "IGA") {
				return Invalid("This is an Instagram Login token. Choose Instagram Login above, or paste the Page access token instead")
			}
		}
		if err := digits("instagram_id"); err != nil {
			return err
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
		if str("login_type") != "instagram" {
			return need("Add your Meta app secret (App settings → Basic) so Hollr can verify that messages really come from Meta", "app_secret")
		}
	case "telegram":
		if (complete || str("bot_token") != "") && !strings.Contains(str("bot_token"), ":") {
			return Invalid("Paste the bot token from @BotFather")
		}
	}
	return nil
}
