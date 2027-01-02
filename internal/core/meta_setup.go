package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/aijacob/hollr/internal/db"
)

// ---- connecting Meta channels and finding out why nothing arrives ----

// SetupCheck is one line of an inbox's setup checklist. Key and Args are
// stable, so the app can translate the text.
type SetupCheck struct {
	Key    string `json:"key"`
	Status string `json:"status"` // ok, warn, fail, unknown
	Detail string `json:"detail,omitempty"`
}

const pageFields = "messages,messaging_postbacks,message_reads,message_deliveries,message_echoes"

func (c *metaChannel) Setup(ctx context.Context, inbox *Inbox) error {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	var cfg MetaConfig
	_ = inbox.Decode(&cfg)
	me, err := c.identity(ctx, inbox, cfg)
	if err != nil {
		return fmt.Errorf("Meta didn't accept the access token: %w", err)
	}
	if err := me.matches(inbox, cfg); err != nil {
		return err
	}
	if err := c.subscribe(ctx, cfg, me); err != nil {
		return fmt.Errorf("Meta didn't let Hollr subscribe to messages: %w", err)
	}
	return nil
}

// metaIdentity is who an access token speaks for.
type metaIdentity struct {
	ID        string `json:"id"`
	UserID    string `json:"user_id"` // Instagram Login: the professional account id
	Name      string `json:"name"`
	Username  string `json:"username"`
	Instagram struct {
		ID string `json:"id"`
	} `json:"instagram_business_account"`
}

func (c *metaChannel) identity(ctx context.Context, inbox *Inbox, cfg MetaConfig) (metaIdentity, error) {
	fields := "id,name"
	switch {
	case cfg.LoginType == "instagram":
		fields = "id,user_id,username"
	case inbox.Channel == "instagram":
		fields = "id,name,instagram_business_account"
	}
	var me metaIdentity
	err := c.a.graphGET(ctx, cfg.api()+"me?fields="+fields, cfg.PageAccessToken, &me)
	return me, err
}

func (me metaIdentity) matches(inbox *Inbox, cfg MetaConfig) error {
	switch {
	case inbox.Channel == "messenger":
		if me.ID != cfg.PageID {
			return fmt.Errorf("this token belongs to the Page %s (%s), not to %s", me.ID, me.Name, cfg.PageID)
		}
	case cfg.LoginType == "instagram":
		if cfg.InstagramID != me.UserID && cfg.InstagramID != me.ID {
			return fmt.Errorf("this token belongs to the Instagram account %s (@%s), not to %s", orDefault(me.UserID, me.ID), me.Username, cfg.InstagramID)
		}
	case me.Instagram.ID == "":
		return fmt.Errorf("the Page %s has no linked Instagram professional account", me.Name)
	case me.Instagram.ID != cfg.InstagramID:
		return fmt.Errorf("the Page %s is linked to the Instagram account %s, not to %s", me.Name, me.Instagram.ID, cfg.InstagramID)
	}
	return nil
}

// subscribe makes the Page (or Instagram account) deliver its webhooks to
// the app. Without it Meta accepts the callback URL but never calls it.
func (c *metaChannel) subscribe(ctx context.Context, cfg MetaConfig, me metaIdentity) error {
	node, fields := me.ID, pageFields
	if cfg.LoginType == "instagram" {
		node, fields = "me", "messages,messaging_postbacks,messaging_seen,message_echoes"
	}
	return c.a.graphPOST(ctx, cfg.api()+graphNode(node)+"/subscribed_apps?subscribed_fields="+url.QueryEscape(fields), cfg.PageAccessToken, map[string]any{}, nil)
}

func (c *whatsAppChannel) Setup(ctx context.Context, inbox *Inbox) error {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	var cfg WhatsAppConfig
	_ = inbox.Decode(&cfg)
	var num struct {
		ID string `json:"id"`
	}
	base := graphBase + graphVersion(cfg.APIVersion) + "/"
	if err := c.a.graphGET(ctx, base+graphNode(cfg.PhoneNumberID)+"?fields=id", cfg.AccessToken, &num); err != nil {
		return fmt.Errorf("Meta didn't accept the access token for this phone number: %w", err)
	}
	if cfg.BusinessAccountID != "" {
		if err := c.a.graphPOST(ctx, base+graphNode(cfg.BusinessAccountID)+"/subscribed_apps", cfg.AccessToken, map[string]any{}, nil); err != nil {
			return fmt.Errorf("Meta didn't let Hollr subscribe to messages: %w", err)
		}
	}
	return nil
}

// tokenInfo is Graph's debug_token answer.
type tokenInfo struct {
	Data struct {
		IsValid   bool     `json:"is_valid"`
		Scopes    []string `json:"scopes"`
		ExpiresAt int64    `json:"expires_at"`
		DataUntil int64    `json:"data_access_expires_at"`
		Error     struct {
			Message string `json:"message"`
		} `json:"error"`
	} `json:"data"`
}

// CheckInbox runs the setup checklist of a channel against the provider.
func (a *App) CheckInbox(ctx context.Context, id string) ([]SetupCheck, error) {
	inbox, err := a.GetInbox(ctx, id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	var out []SetupCheck
	add := func(key, status, detail string) { out = append(out, SetupCheck{key, status, truncate(detail, 300)}) }
	if !inbox.Enabled {
		add("inbox_on", "fail", "")
	}
	switch inbox.Channel {
	case "messenger", "instagram", "whatsapp":
		a.checkMeta(ctx, inbox, add)
	default:
		return nil, Invalid("This channel has no setup check")
	}
	h := a.Health(ctx, id)
	switch {
	case h.LastProblemAt > h.LastWebhookAt:
		add("webhook_"+h.LastProblem, "fail", h.ProblemDetail)
	case h.LastWebhookAt > 0:
		add("webhook_received", "ok", time.UnixMilli(h.LastWebhookAt).In(a.Location()).Format("2 Jan 2006 15:04"))
	default:
		add("webhook_received", "warn", "")
	}
	if h.LastSendErrAt > h.LastSendOKAt {
		add("last_send", "fail", h.LastSendError)
	}
	if !strings.HasPrefix(a.PublicURL(), "https://") {
		add("public_url", "fail", a.PublicURL())
	}
	return out, nil
}

func (a *App) checkMeta(ctx context.Context, inbox *Inbox, add func(key, status, detail string)) {
	var cfg MetaConfig
	_ = inbox.Decode(&cfg)
	token, scope, node, secret := cfg.PageAccessToken, "pages_messaging", "", cfg.AppSecret
	base := cfg.api()
	switch inbox.Channel {
	case "whatsapp":
		var wa WhatsAppConfig
		_ = inbox.Decode(&wa)
		token, scope, node = wa.AccessToken, "whatsapp_business_messaging", wa.BusinessAccountID
		var num struct {
			Phone string `json:"display_phone_number"`
			Name  string `json:"verified_name"`
		}
		if err := a.graphGET(ctx, base+graphNode(wa.PhoneNumberID)+"?fields=display_phone_number,verified_name", token, &num); err != nil {
			add("token", "fail", err.Error())
			return
		}
		add("token", "ok", strings.TrimSpace(num.Name+" "+num.Phone))
	default:
		if inbox.Channel == "instagram" {
			scope = "instagram_manage_messages"
		}
		c := &metaChannel{a: a}
		me, err := c.identity(ctx, inbox, cfg)
		if err != nil {
			add("token", "fail", err.Error())
			return
		}
		if err := me.matches(inbox, cfg); err != nil {
			add("account", "fail", err.Error())
			return
		}
		add("token", "ok", orDefault(me.Name, "@"+me.Username))
		node = me.ID
		if cfg.LoginType == "instagram" {
			// Instagram Login has no token inspection; the subscription call
			// fails when the messaging permission is missing.
			if err := c.subscribe(ctx, cfg, me); err != nil {
				add("subscribed", "fail", err.Error())
			} else {
				add("subscribed", "ok", "")
			}
			return
		}
	}
	// The app's own token (id|secret) shows whether the secret is right, and
	// can look into the access token.
	var app metaIdentity
	if err := a.graphGET(ctx, base+"app?fields=id,name", token, &app); err != nil || app.ID == "" {
		add("permissions", "unknown", "")
	} else {
		var info tokenInfo
		err := a.graphGET(ctx, base+"debug_token?input_token="+url.QueryEscape(token), app.ID+"|"+secret, &info)
		switch {
		case err != nil:
			add("app_secret", "fail", app.Name)
		default:
			add("app_secret", "ok", app.Name)
			if slices.Contains(info.Data.Scopes, scope) {
				add("permissions", "ok", scope)
			} else {
				add("permissions", "fail", scope)
			}
			if exp := info.Data.ExpiresAt; exp > 0 {
				status := "warn"
				if time.Until(time.Unix(exp, 0)) < 7*24*time.Hour {
					status = "fail"
				}
				add("token_expires", status, time.Unix(exp, 0).In(a.Location()).Format("2 Jan 2006 15:04"))
			}
		}
	}
	if node == "" {
		add("business_account", "warn", "")
		return
	}
	var subs struct {
		Data []struct {
			ID     string   `json:"id"`
			Fields []string `json:"subscribed_fields"`
			WA     metaID   `json:"whatsapp_business_api_data"`
		} `json:"data"`
	}
	if err := a.graphGET(ctx, base+graphNode(node)+"/subscribed_apps", token, &subs); err != nil {
		add("subscribed", "unknown", err.Error())
		return
	}
	for _, s := range subs.Data {
		if s.ID == app.ID || s.WA.ID == app.ID || app.ID == "" {
			if inbox.Channel != "whatsapp" && !slices.Contains(s.Fields, "messages") {
				break
			}
			add("subscribed", "ok", "")
			return
		}
	}
	add("subscribed", "fail", "")
}

// refreshInstagramTokens renews Instagram Login tokens, which last 60 days,
// once they are a month old.
func (a *App) refreshInstagramTokens(ctx context.Context) {
	if ok, _ := a.noted.allow("ig-refresh", 6*time.Hour); !ok {
		return
	}
	inboxes, err := a.ListInboxes(ctx)
	if err != nil {
		return
	}
	for _, in := range inboxes {
		var cfg MetaConfig
		_ = in.Decode(&cfg)
		if in.Channel != "instagram" || !in.Enabled || cfg.LoginType != "instagram" || cfg.PageAccessToken == "" ||
			time.Since(time.UnixMilli(cfg.TokenRefreshedAt)) < 30*24*time.Hour {
			continue
		}
		tok, err := a.refreshInstagramToken(ctx, cfg.PageAccessToken)
		if err != nil {
			a.Log.Warn("renewing the Instagram token", "inbox", in.Name, "err", err)
			a.noteSend(ctx, in.ID, fmt.Errorf("renewing the Instagram token: %w", err))
			continue
		}
		a.updateInboxConfig(ctx, in, map[string]any{"page_access_token": tok, "token_refreshed_at": db.Now()})
	}
}

func (a *App) refreshInstagramToken(ctx context.Context, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, instagramBase+"refresh_access_token?grant_type=ig_refresh_token&access_token="+url.QueryEscape(token), nil)
	if err != nil {
		return "", errors.New("invalid token")
	}
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return "", scrubURL(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if json.Unmarshal(raw, &out) != nil || out.AccessToken == "" {
		return "", fmt.Errorf("graph returned %d", resp.StatusCode)
	}
	return out.AccessToken, nil
}
