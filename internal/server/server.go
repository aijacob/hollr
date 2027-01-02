// Package server is Hollr's HTTP layer: the JSON API, WebSockets, the
// embedded agent app, the chat widget, help center, portal and webhooks.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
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
	opts   Options
	warned sync.Once
}

// Options are the operator's choices for the HTTP layer.
type Options struct {
	// TrustedProxies are the reverse proxies whose X-Forwarded-For is
	// believed. Loopback always is.
	TrustedProxies []netip.Prefix
	// LogRequests writes one line per request.
	LogRequests bool
}

// ParseTrustedProxies reads a comma-separated list of addresses and CIDR
// ranges. "private" stands for every private network.
func ParseTrustedProxies(list string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, p := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' }) {
		if p == "private" {
			for _, n := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"} {
				out = append(out, netip.MustParsePrefix(n))
			}
			continue
		}
		if ip, err := netip.ParseAddr(p); err == nil {
			out = append(out, netip.PrefixFrom(ip.Unmap(), ip.Unmap().BitLen()))
			continue
		}
		n, err := netip.ParsePrefix(p)
		if err != nil {
			return nil, fmt.Errorf("%q isn't an address or range like 10.0.0.0/8", p)
		}
		out = append(out, n.Masked())
	}
	return out, nil
}

const sessionCookie = "hollr_session"
const portalCookie = "hollr_portal"

func New(app *core.App, opts Options) *Server {
	s := &Server{app: app, log: app.Log, mux: http.NewServeMux(), static: web.FS, opts: opts}
	s.tpl = loadTemplates()
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.recoverer(s.resolveClient(s.accessLog(s.securityHeaders(s.mux))))
}

// ---- helpers ----

type ctxKey int

const userKey ctxKey = 1

func userFrom(r *http.Request) *core.User {
	u, _ := r.Context().Value(userKey).(*core.User)
	return u
}

// client is who sent a request, as far as that can be known.
type client struct {
	ip string
	// claimed is the address an untrusted hop on a private network passed on.
	// It may be a proxy nobody declared, or someone making addresses up.
	claimed string
}

const clientKey ctxKey = 2

func clientFrom(r *http.Request) client {
	if c, ok := r.Context().Value(clientKey).(client); ok {
		return c
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return client{ip: host}
}

func clientIP(r *http.Request) string { return clientFrom(r).ip }

func (s *Server) resolveClient(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := s.findClient(r)
		if c.claimed != "" {
			s.warned.Do(func() {
				s.log.Warn("requests arrive through a proxy Hollr doesn't trust, so all visitors share one address in rate limits and logs; set HOLLR_TRUSTED_PROXIES to its address or network",
					"proxy", c.ip)
			})
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientKey, c)))
	})
}

func (s *Server) trusts(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.IsLoopback() {
		return true
	}
	for _, p := range s.opts.TrustedProxies {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// findClient works out the sender's address. Forwarding headers are only
// believed from a declared proxy. Proxies append the address they saw, so the
// sender controls the left end of X-Forwarded-For: walk from the right past
// our own proxies and take the first address that isn't one of them.
func (s *Server) findClient(r *http.Request) client {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return client{ip: host}
	}
	peer = peer.Unmap()
	var hops []string
	if xf := r.Header.Values("X-Forwarded-For"); len(xf) > 0 {
		hops = strings.Split(strings.Join(xf, ","), ",")
	}
	if !s.trusts(peer) {
		c := client{ip: peer.String()}
		if peer.IsPrivate() && len(hops) > 0 {
			if ip, err := netip.ParseAddr(strings.TrimSpace(hops[len(hops)-1])); err == nil {
				c.claimed = ip.Unmap().String()
			}
		}
		return c
	}
	last := peer
	for i := len(hops) - 1; i >= 0; i-- {
		ip, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		last = ip.Unmap()
		if !s.trusts(last) {
			return client{ip: last.String()}
		}
	}
	if len(hops) == 0 {
		if ip, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get("X-Real-IP"))); err == nil {
			return client{ip: ip.Unmap().String()}
		}
	}
	return client{ip: last.String()}
}

// accessLog writes one line per request when switched on. One-time links
// carry their token in the path and query, so those are left out.
func (s *Server) accessLog(next http.Handler) http.Handler {
	if !s.opts.LogRequests {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		s.log.Info("request", "method", r.Method, "path", loggedPath(r.URL.Path), "status", rec.status,
			"ms", time.Since(start).Milliseconds(), "ip", clientIP(r))
	})
}

func loggedPath(p string) string {
	for _, secret := range []string{"/portal/login/", "/csat/", "/files/"} {
		if strings.HasPrefix(p, secret) {
			return secret + "…"
		}
	}
	if len(p) > 200 {
		p = p[:200]
	}
	return p
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (w *statusRecorder) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController and WebSocket upgrades reach the
// connection underneath.
func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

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
		writeJSON(w, http.StatusUnprocessableEntity, errorBody(ve))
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

// errorBody carries the message and, for the app's other languages, the
// untranslated text with its values kept apart.
func errorBody(ve core.ValidationError) map[string]any {
	out := map[string]any{"error": ve.Msg}
	if len(ve.Args) > 0 {
		out["error_key"], out["error_args"] = ve.Key, ve.Args
	}
	return out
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

// allow takes one token from key's bucket, which is scale times the normal
// size.
func (l *rateLimiter) allow(key string, scale float64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	bk := l.b[key]
	if bk == nil {
		if len(l.b) > 50000 {
			l.b = map[string]*bucket{}
		}
		bk = &bucket{tokens: l.burst * scale, last: now}
		l.b[key] = bk
	}
	bk.tokens = min(l.burst*scale, bk.tokens+now.Sub(bk.last).Seconds()*l.rate*scale)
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

// limitClient spends one request of the sender's budget. Behind a proxy that
// wasn't declared, each claimed address gets its own budget, and the proxy as
// a whole ten times that: real visitors aren't lumped together, and making up
// addresses gains little.
func limitClient(l *rateLimiter, r *http.Request) bool {
	c := clientFrom(r)
	if c.claimed == "" {
		return l.allow(c.ip, 1)
	}
	return l.allow(c.ip+" via", 10) && l.allow(c.ip+" "+c.claimed, 1)
}

func (s *Server) uploadLimited(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !limitClient(uploadLimiter, r) {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "That's a lot of uploads. Try again in a few minutes."})
			return
		}
		h(w, r)
	}
}

func (s *Server) limited(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !limitClient(publicLimiter, r) {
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
