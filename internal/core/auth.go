package core

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/aijacob/hollr/internal/db"
	"github.com/coreos/go-oidc/v3/oidc"
	qrcode "github.com/skip2/go-qrcode"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/oauth2"
)

const (
	SessionTTL    = 30 * 24 * time.Hour
	mfaPendingTTL = 10 * time.Minute
)

func randToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func hashToken(t string) string {
	s := sha256.Sum256([]byte(t))
	return hex.EncodeToString(s[:])
}

// ---- login throttling ----

type limiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

var loginLimiter = &limiter{hits: map[string][]time.Time{}}

var dummyHash = sync.OnceValue(func() []byte {
	h, _ := bcrypt.GenerateFromPassword([]byte(randToken(16)), 12)
	return h
})

// allow permits max attempts per key inside window.
func (l *limiter) allow(key string, max int, window time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	kept := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if now.Sub(t) < window {
			kept = append(kept, t)
		}
	}
	if len(kept) >= max {
		l.hits[key] = kept
		return false
	}
	l.hits[key] = append(kept, now)
	if len(l.hits) > 10000 {
		// Keys are per IP and per address, so a spray of attempts would
		// grow the map forever; forget keys idle for an hour.
		for k, ts := range l.hits {
			if len(ts) == 0 || now.Sub(ts[len(ts)-1]) > time.Hour {
				delete(l.hits, k)
			}
		}
	}
	return true
}

// LoginResult tells the HTTP layer what to do next.
type LoginResult struct {
	Token     string
	NeedsTOTP bool
	User      *User
	ExpiresAt time.Time
}

// Login verifies a password. With 2FA on, the returned session is marked
// mfa_pending and only VerifyTOTP can upgrade it.
func (a *App) Login(ctx context.Context, email, password, ip, ua string) (*LoginResult, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if !loginLimiter.allow("ip:"+ip, 20, time.Minute) || !loginLimiter.allow("email:"+email, 8, 5*time.Minute) {
		return nil, Invalid("Too many attempts. Wait a few minutes and try again.")
	}
	u, err := a.GetUserByEmail(ctx, email)
	if err != nil || u.passwordHash == "" || u.IsBot {
		// Burn comparable time so response timing doesn't reveal accounts.
		_ = bcrypt.CompareHashAndPassword(dummyHash(), []byte(password))
		a.Audit(ctx, Actor{Type: "anonymous", Name: email, IP: ip}, "auth.login_failed", "", "", nil)
		return nil, Invalid("Email or password is incorrect")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.passwordHash), []byte(password)); err != nil {
		a.Audit(ctx, Actor{Type: "user", ID: u.ID, Name: u.Name, IP: ip}, "auth.login_failed", "user", u.ID, nil)
		return nil, Invalid("Email or password is incorrect")
	}
	if u.Status != "active" {
		return nil, Invalid("This account is disabled")
	}
	return a.startSession(ctx, u, u.TOTPEnabled, ip, ua)
}

// CheckPassword re-confirms a signed-in user's password (before sensitive
// changes) without creating a session or writing a sign-in to the log.
func (a *App) CheckPassword(ctx context.Context, u *User, password string) error {
	if !loginLimiter.allow("email:"+strings.ToLower(u.Email), 8, 5*time.Minute) {
		return Invalid("Too many attempts. Wait a few minutes and try again.")
	}
	fresh, err := a.GetUser(ctx, u.ID)
	if err != nil || fresh.passwordHash == "" {
		_ = bcrypt.CompareHashAndPassword(dummyHash(), []byte(password))
		return Invalid("Your password is incorrect")
	}
	if bcrypt.CompareHashAndPassword([]byte(fresh.passwordHash), []byte(password)) != nil {
		return Invalid("Your password is incorrect")
	}
	return nil
}

// Reauth confirms it is really u before a change that outlives the session,
// such as a new API key or a different second factor. People with a password
// enter it, plus a code when two-step verification is on. People who only use
// SSO need a sign-in from the last few minutes (sessionStarted).
func (a *App) Reauth(ctx context.Context, u *User, password, code string, sessionStarted int64) error {
	fresh, err := a.GetUser(ctx, u.ID)
	if err != nil {
		return ErrUnauthorized
	}
	if fresh.passwordHash != "" {
		if err := a.CheckPassword(ctx, fresh, password); err != nil {
			return err
		}
	} else if time.Since(time.UnixMilli(sessionStarted)) > 15*time.Minute {
		return Invalid("For this change, sign out and sign in again first")
	}
	if !fresh.TOTPEnabled {
		return nil
	}
	if !loginLimiter.allow("totp:"+u.ID, 6, 5*time.Minute) {
		return Invalid("Too many attempts. Wait a few minutes and try again.")
	}
	if !a.useTOTP(ctx, fresh, code) {
		return Invalid("Enter a new code from your authenticator app")
	}
	return nil
}

// SessionStarted returns when the session behind a cookie was created.
func (a *App) SessionStarted(ctx context.Context, token string) int64 {
	var at int64
	_ = a.DB.Row(ctx, `SELECT created_at FROM sessions WHERE id = ?`, hashToken(token)).Scan(&at)
	return at
}

func (a *App) startSession(ctx context.Context, u *User, pending bool, ip, ua string) (*LoginResult, error) {
	token := randToken(32)
	ttl := SessionTTL
	if pending {
		ttl = mfaPendingTTL
	}
	exp := time.Now().Add(ttl)
	_, err := a.DB.X(ctx, `INSERT INTO sessions (id, user_id, mfa_pending, ip, user_agent, expires_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		hashToken(token), u.ID, b2i(pending), ip, truncate(ua, 250), exp.UnixMilli(), db.Now())
	if err != nil {
		return nil, err
	}
	if !pending {
		a.Audit(ctx, UserActor(u, ip), "auth.login", "user", u.ID, nil)
	}
	return &LoginResult{Token: token, NeedsTOTP: pending, User: u, ExpiresAt: exp}, nil
}

// SessionUser resolves a session token. allowPending lets the 2FA screen use
// a half-logged-in session.
func (a *App) SessionUser(ctx context.Context, token string, allowPending bool) (*User, bool, error) {
	if token == "" {
		return nil, false, ErrUnauthorized
	}
	var uid string
	var pending int
	var exp int64
	err := a.DB.Row(ctx, `SELECT user_id, mfa_pending, expires_at FROM sessions WHERE id = ?`, hashToken(token)).Scan(&uid, &pending, &exp)
	if err != nil || exp < db.Now() {
		return nil, false, ErrUnauthorized
	}
	if pending == 1 && !allowPending {
		return nil, true, ErrUnauthorized
	}
	u, err := a.GetUser(ctx, uid)
	if err != nil || u.Status != "active" {
		return nil, false, ErrUnauthorized
	}
	return u, pending == 1, nil
}

func (a *App) Logout(ctx context.Context, token string) {
	_, _ = a.DB.X(ctx, `DELETE FROM sessions WHERE id = ?`, hashToken(token))
}

// APIKeyUser authenticates "Authorization: Bearer hk_..." requests.
func (a *App) APIKeyUser(ctx context.Context, key string) (*User, error) {
	if !strings.HasPrefix(key, "hk_") {
		return nil, ErrUnauthorized
	}
	var id, uid, perms string
	var expires int64
	if err := a.DB.Row(ctx, `SELECT id, user_id, permissions, expires_at FROM api_keys WHERE key_hash = ?`, hashToken(key)).Scan(&id, &uid, &perms, &expires); err != nil {
		return nil, ErrUnauthorized
	}
	if expires > 0 && expires < db.Now() {
		return nil, ErrUnauthorized
	}
	u, err := a.GetUser(ctx, uid)
	if err != nil || u.Status != "active" {
		return nil, ErrUnauthorized
	}
	if perms != "" {
		// A limited key can do what was picked for it, and never more than
		// its owner can today.
		var picked, both []string
		_ = json.Unmarshal([]byte(perms), &picked)
		for _, p := range picked {
			if u.Can(p) {
				both = append(both, p)
			}
		}
		u.Permissions, u.perms = both, nil
		u.Can("")
	}
	_, _ = a.DB.X(ctx, `UPDATE api_keys SET last_used_at = ? WHERE id = ?`, db.Now(), id)
	return u, nil
}

type APIKey struct {
	ID          string   `json:"id"`
	UserID      string   `json:"user_id"`
	UserName    string   `json:"user_name"`
	Name        string   `json:"name"`
	Prefix      string   `json:"prefix"`
	Key         string   `json:"key,omitempty"` // only returned on creation
	Permissions []string `json:"permissions"`   // empty: everything the owner can do
	ExpiresAt   int64    `json:"expires_at"`    // 0: never
	LastUsedAt  int64    `json:"last_used_at"`
	CreatedAt   int64    `json:"created_at"`
}

// KeyLimits narrows an API key.
type KeyLimits struct {
	Permissions []string      // empty: everything the owner can do
	ValidFor    time.Duration // 0: no expiry
}

func (a *App) CreateAPIKey(ctx context.Context, actor Actor, u *User, name string, limits KeyLimits) (*APIKey, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, Invalid("Give the key a name")
	}
	perms := ""
	if len(limits.Permissions) > 0 {
		picked := validPerms(limits.Permissions)
		if len(picked) == 0 || !PermsWithin(u, picked) {
			return nil, Invalid("A key can't have more access than you do")
		}
		limits.Permissions, perms = picked, mustJSON(picked)
	}
	key := "hk_" + randToken(24)
	k := &APIKey{ID: db.NewID(), UserID: u.ID, UserName: u.Name, Name: name, Prefix: key[:10], Key: key, Permissions: limits.Permissions, CreatedAt: db.Now()}
	if k.Permissions == nil {
		k.Permissions = []string{}
	}
	if limits.ValidFor > 0 {
		k.ExpiresAt = time.Now().Add(limits.ValidFor).UnixMilli()
	}
	_, err := a.DB.X(ctx, `INSERT INTO api_keys (id, user_id, name, prefix, key_hash, permissions, expires_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		k.ID, u.ID, name, k.Prefix, hashToken(key), perms, k.ExpiresAt, k.CreatedAt)
	if err != nil {
		return nil, err
	}
	a.Audit(ctx, actor, "api_key.created", "api_key", k.ID, map[string]any{"name": name, "expires_at": k.ExpiresAt, "permissions": k.Permissions})
	return k, nil
}

func (a *App) ListAPIKeys(ctx context.Context, userID string) ([]APIKey, error) {
	q := `SELECT k.id, k.user_id, u.name, k.name, k.prefix, k.permissions, k.expires_at, k.last_used_at, k.created_at FROM api_keys k JOIN users u ON u.id = k.user_id`
	var args []any
	if userID != "" {
		q += ` WHERE k.user_id = ?`
		args = append(args, userID)
	}
	rows, err := a.DB.Q(ctx, q+` ORDER BY k.created_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIKey{}
	for rows.Next() {
		k := APIKey{Permissions: []string{}}
		var perms string
		if err := rows.Scan(&k.ID, &k.UserID, &k.UserName, &k.Name, &k.Prefix, &perms, &k.ExpiresAt, &k.LastUsedAt, &k.CreatedAt); err != nil {
			return nil, err
		}
		if perms != "" {
			_ = json.Unmarshal([]byte(perms), &k.Permissions)
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (a *App) DeleteAPIKey(ctx context.Context, actor Actor, id, ownerID string) error {
	q, args := `DELETE FROM api_keys WHERE id = ?`, []any{id}
	if ownerID != "" {
		q += ` AND user_id = ?`
		args = append(args, ownerID)
	}
	res, err := a.DB.X(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	a.Audit(ctx, actor, "api_key.revoked", "api_key", id, nil)
	return nil
}

// ---- TOTP (RFC 6238) ----

func totpCode(secret string, t time.Time) string {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(secret))
	if err != nil {
		return ""
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(t.Unix()/30))
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", v%1000000)
}

// totpMatch checks a code against the current step and one step either
// side, and returns the step it matched.
func totpMatch(secret, code string, now time.Time) (int64, bool) {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != 6 || secret == "" {
		return 0, false
	}
	for _, skew := range []time.Duration{0, -30 * time.Second, 30 * time.Second} {
		t := now.Add(skew)
		if subtle.ConstantTimeCompare([]byte(totpCode(secret, t)), []byte(code)) == 1 {
			return t.Unix() / 30, true
		}
	}
	return 0, false
}

func totpValid(secret, code string) bool {
	_, ok := totpMatch(secret, code, time.Now())
	return ok
}

// useTOTP accepts a code once: the matched step must be newer than the last
// one this user spent, so an intercepted code can't be replayed (RFC 6238 §5.2).
func (a *App) useTOTP(ctx context.Context, u *User, code string) bool {
	step, ok := totpMatch(a.userTOTPSecret(u), code, time.Now())
	if !ok {
		return false
	}
	res, err := a.DB.X(ctx, `UPDATE users SET totp_last_step = ? WHERE id = ? AND totp_last_step < ?`, step, u.ID, step)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

// TOTPSetup generates a new secret and a QR code. The secret waits on the
// side until TOTPEnable confirms it; two-step verification that is already on
// keeps working with the old one meanwhile.
func (a *App) TOTPSetup(ctx context.Context, u *User) (secret, uri, qrPNG string, err error) {
	raw := make([]byte, 20)
	_, _ = rand.Read(raw)
	secret = base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)
	issuer := a.General().Name
	uri = fmt.Sprintf("otpauth://totp/%s:%s?secret=%s&issuer=%s&digits=6&period=30",
		url.PathEscape(issuer), url.PathEscape(u.Email), secret, url.QueryEscape(issuer))
	png, err := qrcode.Encode(uri, qrcode.Medium, 240)
	if err != nil {
		return "", "", "", err
	}
	if _, err := a.DB.X(ctx, `UPDATE users SET totp_pending = ? WHERE id = ?`, a.Seal([]byte(secret)), u.ID); err != nil {
		return "", "", "", err
	}
	return secret, uri, "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), nil
}

func (a *App) userTOTPSecret(u *User) string {
	plain, err := a.Unseal(u.totpSecret)
	if err != nil {
		return ""
	}
	return string(plain)
}

func (a *App) TOTPEnable(ctx context.Context, u *User, code, ip string) error {
	if !loginLimiter.allow("totp:"+u.ID, 6, 5*time.Minute) {
		return Invalid("Too many attempts. Wait a few minutes and try again.")
	}
	var sealed string
	if err := a.DB.Row(ctx, `SELECT totp_pending FROM users WHERE id = ?`, u.ID).Scan(&sealed); err != nil {
		return err
	}
	secret, err := a.Unseal(sealed)
	if err != nil || len(secret) == 0 {
		return Invalid("Start the setup again")
	}
	step, ok := totpMatch(string(secret), code, time.Now())
	if !ok {
		return Invalid("That code didn't match. Check your phone's clock and try again.")
	}
	res, err := a.DB.X(ctx, `UPDATE users SET totp_secret = totp_pending, totp_pending = '', totp_enabled = 1, totp_last_step = ? WHERE id = ? AND totp_pending = ?`, step, u.ID, sealed)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Invalid("Start the setup again")
	}
	a.Audit(ctx, UserActor(u, ip), "auth.2fa_enabled", "user", u.ID, nil)
	return nil
}

func (a *App) TOTPDisable(ctx context.Context, actor Actor, userID string) error {
	_, err := a.DB.X(ctx, `UPDATE users SET totp_enabled = 0, totp_secret = '', totp_pending = '', totp_last_step = 0 WHERE id = ?`, userID)
	if err == nil {
		a.Audit(ctx, actor, "auth.2fa_disabled", "user", userID, nil)
	}
	return err
}

// VerifyTOTP upgrades a pending session after a valid code.
func (a *App) VerifyTOTP(ctx context.Context, token, code, ip string) (*User, error) {
	u, pending, err := a.SessionUser(ctx, token, true)
	if err != nil {
		return nil, err
	}
	if !pending {
		return u, nil
	}
	if !loginLimiter.allow("totp:"+u.ID, 6, 5*time.Minute) {
		return nil, Invalid("Too many attempts. Sign in again.")
	}
	if !a.useTOTP(ctx, u, code) {
		return nil, Invalid("That code didn't match")
	}
	_, err = a.DB.X(ctx, `UPDATE sessions SET mfa_pending = 0, expires_at = ? WHERE id = ?`,
		time.Now().Add(SessionTTL).UnixMilli(), hashToken(token))
	if err == nil {
		a.Audit(ctx, UserActor(u, ip), "auth.login", "user", u.ID, map[string]any{"2fa": true})
	}
	return u, err
}

// ---- first-run setup ----

func (a *App) NeedsSetup(ctx context.Context) bool {
	var n int
	_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM users WHERE is_bot = 0`).Scan(&n)
	return n == 0
}

// SetupToken is the code the setup form asks for. It is printed to the
// server's log, which only the person running Hollr can read, so a stranger
// who finds a fresh instance first can't claim it.
func (a *App) SetupToken() string { return a.setupToken }

// Setup creates the first admin. It only works while no human user exists.
func (a *App) Setup(ctx context.Context, setupToken, workspace, name, email, password, ip, ua string) (*LoginResult, error) {
	if !a.NeedsSetup(ctx) {
		return nil, ErrForbidden
	}
	if !loginLimiter.allow("setup:"+ip, 10, 5*time.Minute) {
		return nil, Invalid("Too many attempts. Wait a few minutes and try again.")
	}
	if subtle.ConstantTimeCompare([]byte(hashToken(strings.TrimSpace(setupToken))), []byte(hashToken(a.setupToken))) != 1 {
		return nil, Invalid("That setup code isn't right. You'll find it in Hollr's log")
	}
	if password == "" {
		return nil, checkPassword(password)
	}
	nu, err := newUser(UserInput{Email: email, Name: name, Password: password, RoleID: "admin"})
	if err != nil {
		return nil, err
	}
	err = a.DB.Tx(ctx, func(tx *db.Tx) error {
		// Everyone setting up writes this row first, so of two at once the
		// second waits here and then finds that an admin exists.
		if _, err := tx.X(ctx, `INSERT INTO settings (key, value) VALUES ('setup_lock', '1') ON CONFLICT (key) DO UPDATE SET value = excluded.value`); err != nil {
			return err
		}
		var n int
		if err := tx.Row(ctx, `SELECT COUNT(*) FROM users WHERE is_bot = 0`).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrForbidden
		}
		return nu.insert(ctx, tx)
	})
	if err != nil {
		return nil, err
	}
	a.Audit(ctx, System, "user.created", "user", nu.id, map[string]any{"email": nu.in.Email})
	u, err := a.GetUser(ctx, nu.id)
	if err != nil {
		return nil, err
	}
	g := a.General()
	if strings.TrimSpace(workspace) != "" {
		g.Name = strings.TrimSpace(workspace)
	}
	g.SetupDone = true
	if err := a.SaveSetting(ctx, "general", g); err != nil {
		return nil, err
	}
	return a.startSession(ctx, u, false, ip, ua)
}

// ---- SSO (OpenID Connect) ----

type SSOProvider struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"` // shown on the login button
	Issuer         string   `json:"issuer"`
	ClientID       string   `json:"client_id"`
	ClientSecret   string   `json:"client_secret"`
	AllowedDomains []string `json:"allowed_domains"`
	AutoCreate     bool     `json:"auto_create"`
	// TrustEmail accepts the email claim even when the provider doesn't
	// mark it verified. Only for single-tenant providers that control every
	// address (for example a company's own Microsoft Entra ID tenant).
	TrustEmail  bool   `json:"trust_email"`
	DefaultRole string `json:"default_role"`
	Enabled     bool   `json:"enabled"`
}

type SSOSettings struct {
	Providers       []SSOProvider `json:"providers"`
	DisablePassword bool          `json:"disable_password"`
}

func (a *App) SSO() SSOSettings {
	s := SSOSettings{Providers: []SSOProvider{}}
	a.Setting("sso", &s)
	return s
}

func (a *App) ssoProvider(id string) (*SSOProvider, error) {
	for _, p := range a.SSO().Providers {
		if p.ID == id && p.Enabled {
			return &p, nil
		}
	}
	return nil, ErrNotFound
}

func (a *App) oauthConfig(ctx context.Context, p *SSOProvider) (*oauth2.Config, *oidc.Provider, error) {
	// Discovery, token exchange and key fetches use the guarded client, so a
	// provider address can't be pointed at cloud metadata.
	ctx = oidc.ClientContext(ctx, a.HTTP)
	op, err := oidc.NewProvider(ctx, p.Issuer)
	if err != nil {
		return nil, nil, fmt.Errorf("sso discovery: %w", err)
	}
	return &oauth2.Config{
		ClientID:     p.ClientID,
		ClientSecret: p.ClientSecret,
		Endpoint:     op.Endpoint(),
		RedirectURL:  a.PublicURL() + "/auth/sso/" + p.ID + "/callback",
		Scopes:       []string{oidc.ScopeOpenID, "email", "profile"},
	}, op, nil
}

// SSOStart returns the provider's authorization URL for the given state.
func (a *App) SSOStart(ctx context.Context, id, state string) (string, error) {
	p, err := a.ssoProvider(id)
	if err != nil {
		return "", err
	}
	cfg, _, err := a.oauthConfig(ctx, p)
	if err != nil {
		return "", err
	}
	return cfg.AuthCodeURL(state), nil
}

// SSOFinish exchanges the code, verifies the ID token and signs the user in.
func (a *App) SSOFinish(ctx context.Context, id, code, ip, ua string) (*LoginResult, error) {
	p, err := a.ssoProvider(id)
	if err != nil {
		return nil, err
	}
	cfg, op, err := a.oauthConfig(ctx, p)
	if err != nil {
		return nil, err
	}
	tok, err := cfg.Exchange(context.WithValue(ctx, oauth2.HTTPClient, a.HTTP), code)
	if err != nil {
		return nil, fmt.Errorf("sso exchange: %w", err)
	}
	rawID, _ := tok.Extra("id_token").(string)
	if rawID == "" {
		return nil, errors.New("sso: provider returned no id_token")
	}
	idt, err := op.Verifier(&oidc.Config{ClientID: p.ClientID}).Verify(ctx, rawID)
	if err != nil {
		return nil, fmt.Errorf("sso verify: %w", err)
	}
	var claims struct {
		Email         string `json:"email"`
		EmailVerified *bool  `json:"email_verified"`
		Name          string `json:"name"`
		Picture       string `json:"picture"`
	}
	if err := idt.Claims(&claims); err != nil {
		return nil, err
	}
	email := strings.ToLower(claims.Email)
	verified := claims.EmailVerified != nil && *claims.EmailVerified
	if email == "" || (!verified && !p.TrustEmail) {
		// Matching accounts on an unverified email would let anyone who can
		// set that address at the provider sign in as the Hollr user.
		return nil, Invalid("Your identity provider didn't share a verified email")
	}
	if len(p.AllowedDomains) > 0 {
		ok := false
		for _, d := range p.AllowedDomains {
			if strings.HasSuffix(email, "@"+strings.ToLower(strings.TrimPrefix(d, "@"))) {
				ok = true
			}
		}
		if !ok {
			return nil, Invalid("Your email domain isn't allowed to sign in here")
		}
	}
	u, err := a.GetUserByEmail(ctx, email)
	if errors.Is(err, ErrNotFound) && p.AutoCreate {
		role := p.DefaultRole
		if role == "" {
			role = "agent"
		}
		name := claims.Name
		if name == "" {
			name = strings.Split(email, "@")[0]
		}
		u, err = a.CreateUser(ctx, Actor{Type: "system", Name: p.Name + " SSO"}, UserInput{Email: email, Name: name, RoleID: role})
		if err == nil && claims.Picture != "" {
			_, _ = a.DB.X(ctx, `UPDATE users SET avatar = ? WHERE id = ?`, claims.Picture, u.ID)
		}
	}
	if err != nil || u.IsBot {
		return nil, Invalid("No agent account exists for %s", email)
	}
	if u.Status != "active" {
		return nil, Invalid("This account is disabled")
	}
	// SSO counts as strong auth, but agents who turned 2FA on still get asked.
	return a.startSession(ctx, u, u.TOTPEnabled, ip, ua)
}
