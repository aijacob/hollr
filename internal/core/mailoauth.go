package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/smtp"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap/client"
)

// Gmail and Microsoft 365 are retiring passwords for IMAP and SMTP. With
// auth_type "oauth2" Hollr gets short-lived access tokens from the
// provider's token endpoint and signs in with XOAUTH2.

type mailToken struct {
	value   string
	expires time.Time
}

var (
	mailTokenMu sync.Mutex
	mailTokens  = map[string]mailToken{}
)

func (a *App) mailAccessToken(ctx context.Context, cfg EmailConfig) (string, error) {
	key := hashToken(strings.Join([]string{cfg.OAuthTokenURL, cfg.OAuthClientID, cfg.OAuthClientSecret, cfg.OAuthRefreshToken, cfg.OAuthScope}, "\x00"))
	mailTokenMu.Lock()
	defer mailTokenMu.Unlock()
	if t, ok := mailTokens[key]; ok && time.Until(t.expires) > time.Minute {
		return t.value, nil
	}
	form := url.Values{"client_id": {cfg.OAuthClientID}, "client_secret": {cfg.OAuthClientSecret}}
	if cfg.OAuthRefreshToken != "" {
		form.Set("grant_type", "refresh_token")
		form.Set("refresh_token", cfg.OAuthRefreshToken)
	} else {
		form.Set("grant_type", "client_credentials")
	}
	if cfg.OAuthScope != "" {
		form.Set("scope", cfg.OAuthScope)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.OAuthTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", PermanentError{"the OAuth token address isn't valid"}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("mail sign-in: %w", scrubURL(err))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(raw, &out)
	if out.AccessToken == "" {
		msg := fmt.Sprintf("mail sign-in was refused (%d %s %s)", resp.StatusCode, out.Error, truncate(out.Description, 200))
		if resp.StatusCode >= 500 || resp.StatusCode == 429 {
			return "", errors.New(msg)
		}
		return "", PermanentError{msg}
	}
	if out.ExpiresIn <= 0 {
		out.ExpiresIn = 300
	}
	mailTokens[key] = mailToken{out.AccessToken, time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)}
	return out.AccessToken, nil
}

// xoauth2 is the SASL mechanism Google and Microsoft use for access tokens.
type xoauth2 struct{ user, token string }

func (x xoauth2) initial() []byte {
	return []byte("user=" + x.user + "\x01auth=Bearer " + x.token + "\x01\x01")
}

// For IMAP (go-sasl's Client interface).
type imapXOAUTH2 struct{ xoauth2 }

func (x imapXOAUTH2) Start() (string, []byte, error) { return "XOAUTH2", x.initial(), nil }

func (x imapXOAUTH2) Next([]byte) ([]byte, error) {
	return []byte{}, nil // the challenge is an error report; an empty answer ends it
}

// For SMTP (net/smtp's Auth interface).
type smtpXOAUTH2 struct{ xoauth2 }

func (x smtpXOAUTH2) Start(s *smtp.ServerInfo) (string, []byte, error) {
	if !s.TLS {
		return "", nil, errors.New("refusing to send an access token without TLS")
	}
	return "XOAUTH2", x.initial(), nil
}

func (x smtpXOAUTH2) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return []byte{}, nil
	}
	return nil, nil
}

func (a *App) imapLogin(ctx context.Context, cl *client.Client, cfg EmailConfig) error {
	if cfg.AuthType != "oauth2" {
		return cl.Login(cfg.IMAPUser, cfg.IMAPPassword)
	}
	tok, err := a.mailAccessToken(ctx, cfg)
	if err != nil {
		return err
	}
	return cl.Authenticate(imapXOAUTH2{xoauth2{user: orDefault(cfg.IMAPUser, cfg.Address), token: tok}})
}

func (a *App) smtpLogin(ctx context.Context, cfg EmailConfig) (smtpServer, error) {
	srv := smtpServer{host: cfg.SMTPHost, port: cfg.SMTPPort, security: cfg.SMTPSecurity}
	switch {
	case cfg.AuthType == "oauth2":
		tok, err := a.mailAccessToken(ctx, cfg)
		if err != nil {
			return srv, err
		}
		srv.auth = smtpXOAUTH2{xoauth2{user: orDefault(cfg.SMTPUser, cfg.Address), token: tok}}
	case cfg.SMTPUser != "":
		srv.auth = smtp.PlainAuth("", cfg.SMTPUser, cfg.SMTPPassword, cfg.SMTPHost)
	}
	return srv, nil
}
