// Package server is Hollr's HTTP layer: the JSON API, WebSockets, the
// embedded agent app, the chat widget, help center, portal and webhooks.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aijacob/hollr/internal/core"
	"github.com/aijacob/hollr/web"
)

type Server struct {
	app    *core.App
	log    *slog.Logger
	mux    *http.ServeMux
	static fs.FS
	tpl    *templates
}

const sessionCookie = "hollr_session"
const portalCookie = "hollr_portal"

func New(app *core.App) *Server {
	s := &Server{app: app, log: app.Log, mux: http.NewServeMux(), static: web.FS}
	s.tpl = loadTemplates()
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.recoverer(s.securityHeaders(s.mux))
}

// ---- helpers ----

type ctxKey int

const userKey ctxKey = 1

func userFrom(r *http.Request) *core.User {
	u, _ := r.Context().Value(userKey).(*core.User)
	return u
}

func clientIP(r *http.Request) string {
	// Only trust proxy headers from a loopback/private hop.
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if !internalIP(host) {
		return host
	}
	// Proxies append the address they saw, so the client controls the left
	// end of X-Forwarded-For. Walk from the right past our own proxies and
	// take the first outside address.
	if xf := r.Header.Values("X-Forwarded-For"); len(xf) > 0 {
		hops := strings.Split(strings.Join(xf, ","), ",")
		for i := len(hops) - 1; i >= 0; i-- {
			hop := strings.TrimSpace(hops[i])
			if net.ParseIP(hop) == nil {
				break
			}
			if !internalIP(hop) || i == 0 {
				return hop
			}
		}
	}
	if xr := strings.TrimSpace(r.Header.Get("X-Real-IP")); net.ParseIP(xr) != nil {
		return xr
	}
	return host
}

func internalIP(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate())
}

func actor(r *http.Request) core.Actor {
	u := userFrom(r)
	if u == nil {
		return core.Actor{Type: "anonymous", IP: clientIP(r)}
	}
	return core.UserActor(u, clientIP(r))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	var ve core.ValidationError
	switch {
	case errors.As(err, &ve):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": ve.Msg})
	case errors.Is(err, core.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Not found"})
	case errors.Is(err, core.ErrForbidden):
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "You don't have permission to do that"})
	case errors.Is(err, core.ErrUnauthorized):
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Please sign in"})
	case errors.Is(err, core.ErrAIDisabled):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "AI isn't set up yet. Configure it in Settings → AI."})
	default:
		s.log.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Something went wrong on our side"})
	}
}

func decode(r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 2<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		return core.Invalid("Couldn't read the request: %s", err.Error())
	}
	return nil
}

// qint reads a non-negative integer query parameter (limits, offsets).
func qint(r *http.Request, k string, def int) int {
	if v, err := strconv.Atoi(r.URL.Query().Get(k)); err == nil && v >= 0 {
		return v
	}
	return def
}

func qint64(r *http.Request, k string) int64 {
	v, _ := strconv.ParseInt(r.URL.Query().Get(k), 10, 64)
	return v
}

// ---- middleware ----

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.log.Error("panic", "path", r.URL.Path, "panic", rec)
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		p := r.URL.Path
		switch {
		case strings.HasPrefix(p, "/widget/frame"):
			// The widget is meant to be framed by customer sites.
			h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: https:; style-src 'self' 'unsafe-inline'; "+
				"connect-src 'self' ws: wss:; frame-ancestors *; base-uri 'none'; form-action 'self'")
		case strings.HasPrefix(p, "/widget.js"), strings.HasPrefix(p, "/files/"), strings.HasPrefix(p, "/webhooks/"):
		default:
			h.Set("X-Frame-Options", "DENY")
			h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: https: blob:; style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; "+
				"font-src 'self' https://fonts.gstatic.com data:; connect-src 'self' ws: wss:; frame-src 'self' blob:; frame-ancestors 'none'; "+
				"base-uri 'none'; form-action 'self' https:; object-src 'none'")
		}
		next.ServeHTTP(w, r)
	})
}

// sameOrigin blocks cross-site state changes for cookie-authenticated
// requests (CSRF). API-key requests carry no cookie and are exempt.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		origin = r.Header.Get("Referer")
	}
	if origin == "" {
		return r.Header.Get("X-Hollr") == "1"
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := r.Host
	if fh := r.Header.Get("X-Forwarded-Host"); fh != "" {
		host = fh
	}
	return strings.EqualFold(u.Host, host)
}

// sessionOnly keeps account-security actions (two-factor, minting API keys)
// to a signed-in browser, so a leaked API key can't entrench itself.
func sessionOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Sign in to the app to do this; API keys can't"})
			return
		}
		h(w, r)
	}
}

// auth resolves the user from an API key or session cookie and checks perm.
func (s *Server) auth(perm string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var u *core.User
		var err error
		if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			u, err = s.app.APIKeyUser(r.Context(), strings.TrimSpace(bearer))
		} else {
			c, cerr := r.Cookie(sessionCookie)
			if cerr != nil {
				s.fail(w, r, core.ErrUnauthorized)
				return
			}
			u, _, err = s.app.SessionUser(r.Context(), c.Value, false)
			if err == nil && r.Method != http.MethodGet && r.Method != http.MethodHead && !sameOrigin(r) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "Cross-site request blocked"})
				return
			}
		}
		if err != nil {
			s.fail(w, r, core.ErrUnauthorized)
			return
		}
		if perm != "" && !u.Can(perm) {
			s.fail(w, r, core.ErrForbidden)
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), userKey, u)))
	}
}

// reauthorize re-checks the credentials a long-lived request (a WebSocket)
// arrived with and reloads the user behind them, or returns nil when they no
// longer belong to userID.
func (s *Server) reauthorize(ctx context.Context, r *http.Request, userID string) *core.User {
	var u *core.User
	var err error
	if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		u, err = s.app.APIKeyUser(ctx, strings.TrimSpace(bearer))
	} else if c, cerr := r.Cookie(sessionCookie); cerr == nil {
		u, _, err = s.app.SessionUser(ctx, c.Value, false)
	} else {
		return nil
	}
	if err != nil || u == nil || u.ID != userID {
		return nil
	}
	return u
}

// ---- public rate limiting ----

type bucket struct {
	tokens float64
	last   time.Time
}

type rateLimiter struct {
	mu    sync.Mutex
	b     map[string]*bucket
	rate  float64 // tokens per second
	burst float64
}

func newRateLimiter(perMinute, burst float64) *rateLimiter {
	return &rateLimiter{b: map[string]*bucket{}, rate: perMinute / 60, burst: burst}
}

func (l *rateLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	bk := l.b[key]
	if bk == nil {
		if len(l.b) > 50000 {
			l.b = map[string]*bucket{}
		}
		bk = &bucket{tokens: l.burst, last: now}
		l.b[key] = bk
	}
	bk.tokens = min(l.burst, bk.tokens+now.Sub(bk.last).Seconds()*l.rate)
	bk.last = now
	if bk.tokens < 1 {
		return false
	}
	bk.tokens--
	return true
}

var publicLimiter = newRateLimiter(60, 20)

// Customer uploads can be up to 25 MB each, so they get a much tighter
// budget than other public calls: 5 at once, then 20 an hour per address.
var uploadLimiter = newRateLimiter(20.0/60, 5)

func (s *Server) uploadLimited(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !uploadLimiter.allow(clientIP(r)) {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "That's a lot of uploads. Try again in a few minutes."})
			return
		}
		h(w, r)
	}
}

func (s *Server) limited(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !publicLimiter.allow(clientIP(r)) {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Slow down a little and try again"})
			return
		}
		h(w, r)
	}
}

func setCookie(w http.ResponseWriter, r *http.Request, name, value string, maxAge time.Duration, path string) {
	secure := r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: path, HttpOnly: true, Secure: secure,
		SameSite: http.SameSiteLaxMode, MaxAge: int(maxAge.Seconds()),
	})
}
