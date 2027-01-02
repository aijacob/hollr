// Package core holds Hollr's domain logic: conversations, contacts, channels,
// automations, SLA, AI and everything the HTTP layer exposes.
package core

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aijacob/hollr/internal/db"
)

// Version is set from the release tag at build time (see .goreleaser.yaml
// and the Dockerfile); Commit is the revision it was built from.
var (
	Version = "1.1.0"
	Commit  = ""
)

type Config struct {
	Addr        string // listen address, e.g. :9000
	DatabaseURL string // sqlite file path or postgres:// URL
	DataDir     string // uploads and the generated secret key live here
	BaseURL     string // public URL, used in links, webhooks and emails
	Secret      string // optional; generated into DataDir when empty
	Dev         bool

	// AllowPrivateURLs lets callbacks, webhooks and AI actions reach
	// loopback and private (LAN) addresses, and plain http://. Cloud
	// metadata and link-local addresses stay blocked either way.
	AllowPrivateURLs bool

	// SetupToken is the code the first-run setup form asks for. When empty,
	// one is generated at start and printed to the log.
	SetupToken string
}

type App struct {
	Cfg  Config
	DB   *db.DB
	Log  *slog.Logger
	Hub  *Hub
	HTTP *http.Client // AI providers, MCP servers and channel APIs

	// Outbound calls addresses people configure (API callbacks, webhooks,
	// AI actions); Media downloads attachments named in channel payloads.
	// Both refuse internal addresses at dial time.
	Outbound *http.Client
	Media    *http.Client

	key      []byte
	channels map[string]Channel

	mu       sync.RWMutex
	settings map[string]json.RawMessage

	inbound keyLock // per-sender serialisation of inbound messages

	healthMu sync.Mutex
	noted    throttle // rate limits for log lines and health updates
	wakeups  map[string]chan struct{}

	setupToken string

	// stop asks workers to finish. quitCtx ends with it, for work that only
	// waits (long polls); workCtx lives on until the shutdown runs out of
	// patience, so a message being sent is normally sent and recorded.
	stop       chan struct{}
	quitCtx    context.Context
	workCtx    context.Context
	quit       context.CancelFunc
	cancelWork context.CancelFunc
	closeOnce  sync.Once
	wg         sync.WaitGroup
}

// Errors the HTTP layer maps to status codes.
var (
	ErrNotFound     = errors.New("not found")
	ErrForbidden    = errors.New("forbidden")
	ErrUnauthorized = errors.New("unauthorized")
	ErrConflict     = errors.New("conflict")
)

// ValidationError is returned for bad input; the message is safe to show.
// Key and Args are the same message before its values were filled in, so the
// app can translate it.
type ValidationError struct {
	Msg  string
	Key  string
	Args []string
}

func (e ValidationError) Error() string { return e.Msg }

func Invalid(format string, args ...any) error {
	e := ValidationError{Msg: fmt.Sprintf(format, args...), Key: format}
	for _, a := range args {
		e.Args = append(e.Args, fmt.Sprint(a))
	}
	return e
}

func New(ctx context.Context, cfg Config, log *slog.Logger) (*App, error) {
	if cfg.DataDir == "" {
		cfg.DataDir = "data"
	}
	if err := os.MkdirAll(filepath.Join(cfg.DataDir, "uploads"), 0o750); err != nil {
		return nil, err
	}
	if cfg.DatabaseURL == "" {
		cfg.DatabaseURL = filepath.Join(cfg.DataDir, "hollr.db")
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")

	d, err := db.Open(cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}
	if err := d.Migrate(ctx); err != nil {
		return nil, err
	}

	a := &App{
		Cfg:      cfg,
		DB:       d,
		Log:      log,
		Hub:      NewHub(),
		settings: map[string]json.RawMessage{},
		stop:     make(chan struct{}),
		wakeups:  map[string]chan struct{}{},
	}
	a.quitCtx, a.quit = context.WithCancel(context.Background())
	a.workCtx, a.cancelWork = context.WithCancel(context.Background())
	for _, l := range jobLanes {
		a.wakeups[l.name] = make(chan struct{}, 1)
	}
	a.HTTP, a.Outbound, a.Media = newHTTPClients(cfg.AllowPrivateURLs)
	if err := a.loadKey(); err != nil {
		return nil, err
	}
	if err := a.loadSettings(ctx); err != nil {
		return nil, err
	}
	if err := a.seed(ctx); err != nil {
		return nil, err
	}
	a.registerChannels()
	a.setupToken = cfg.SetupToken
	if a.setupToken == "" {
		a.setupToken = randToken(16)
	}
	return a, nil
}

// Start launches background workers: the job lanes, snooze wake-ups, SLA
// checks and channel pollers (IMAP, Telegram long polling).
func (a *App) Start(ctx context.Context) {
	for _, l := range jobLanes {
		for i := 0; i < l.workers; i++ {
			a.goLoop("jobs-"+l.name, 2*time.Second, a.wakeups[l.name], func(ctx context.Context) { a.runLane(ctx, l) })
		}
	}
	a.goLoop("scheduler", 30*time.Second, nil, a.runScheduler)
	a.goLoop("pollers", 60*time.Second, nil, a.runPollers)
	a.goLoop("telegram", time.Second, nil, a.runTelegramPollers)
}

// goLoop runs fn every interval, and at once when wake (if any) is signalled.
func (a *App) goLoop(name string, every time.Duration, wake <-chan struct{}, fn func(context.Context)) {
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			ctx, cancel := context.WithTimeout(a.workCtx, 5*time.Minute)
			func() {
				defer func() {
					if r := recover(); r != nil {
						a.Log.Error("worker panic", "worker", name, "panic", r)
					}
				}()
				fn(ctx)
			}()
			cancel()
			select {
			case <-a.stop:
				return
			case <-t.C:
			case <-wake:
			}
		}
	}()
}

func (a *App) stopping() bool {
	select {
	case <-a.stop:
		return true
	default:
		return false
	}
}

// shutdownGrace is how long Close lets running work finish before it is
// cut off. Keep it below the container's stop grace period.
const shutdownGrace = 20 * time.Second

// Close stops the workers and closes the database. Jobs that were cut off
// stay in the queue and continue after the next start.
func (a *App) Close() {
	a.closeOnce.Do(func() {
		close(a.stop)
		a.quit()
		done := make(chan struct{})
		go func() { a.wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(shutdownGrace):
			a.Log.Warn("still busy; stopping running work")
			a.cancelWork()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
			}
		}
		a.cancelWork()
		_ = a.DB.Close()
	})
}

// ---- secrets at rest ----

func (a *App) loadKey() error {
	secret := a.Cfg.Secret
	if secret == "" {
		p := filepath.Join(a.Cfg.DataDir, "secret.key")
		b, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			buf := make([]byte, 32)
			_, _ = rand.Read(buf)
			secret = hex.EncodeToString(buf)
			if err := os.WriteFile(p, []byte(secret), 0o600); err != nil {
				return fmt.Errorf("writing secret key: %w", err)
			}
		} else if err != nil {
			return err
		} else {
			secret = strings.TrimSpace(string(b))
		}
	}
	sum := sha256.Sum256([]byte("hollr:" + secret))
	a.key = sum[:]
	return nil
}

// Seal encrypts plaintext with AES-256-GCM. Output is "enc:" + base64.
func (a *App) Seal(plain []byte) string {
	block, _ := aes.NewCipher(a.key)
	gcm, _ := cipher.NewGCM(block)
	nonce := make([]byte, gcm.NonceSize())
	_, _ = io.ReadFull(rand.Reader, nonce)
	return "enc:" + base64.RawStdEncoding.EncodeToString(gcm.Seal(nonce, nonce, plain, nil))
}

// Unseal reverses Seal. Values without the "enc:" prefix are returned as-is,
// which keeps hand-edited or legacy rows readable.
func (a *App) Unseal(s string) ([]byte, error) {
	if !strings.HasPrefix(s, "enc:") {
		return []byte(s), nil
	}
	raw, err := base64.RawStdEncoding.DecodeString(s[4:])
	if err != nil {
		return nil, err
	}
	block, _ := aes.NewCipher(a.key)
	gcm, _ := cipher.NewGCM(block)
	if len(raw) < gcm.NonceSize() {
		return nil, errors.New("ciphertext too short")
	}
	return gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
}

// Sign returns an HMAC-like token bound to the app key, used for CSAT and
// portal links.
func (a *App) Sign(parts ...string) string {
	h := sha256.New()
	h.Write(a.key)
	for _, p := range parts {
		h.Write([]byte{0})
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// ---- settings ----

func (a *App) loadSettings(ctx context.Context) error {
	rows, err := a.DB.Q(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return err
	}
	defer rows.Close()
	a.mu.Lock()
	defer a.mu.Unlock()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return err
		}
		if plain, err := a.Unseal(v); err == nil {
			a.settings[k] = plain
		}
	}
	return rows.Err()
}

// Setting decodes the stored setting into out. Missing keys leave out as is,
// so callers pass a struct pre-filled with defaults.
func (a *App) Setting(key string, out any) {
	a.mu.RLock()
	raw, ok := a.settings[key]
	a.mu.RUnlock()
	if ok {
		_ = json.Unmarshal(raw, out)
	}
}

// SecretSettings are encrypted at rest because they hold credentials.
var secretSettings = map[string]bool{"ai": true, "smtp": true, "sso": true, "meta": true}

func (a *App) SaveSetting(ctx context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	stored := string(raw)
	if secretSettings[key] {
		stored = a.Seal(raw)
	}
	q := `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`
	if _, err := a.DB.X(ctx, q, key, stored); err != nil {
		return err
	}
	a.mu.Lock()
	a.settings[key] = raw
	a.mu.Unlock()
	return nil
}

// General is the workspace-wide settings block.
type General struct {
	Name            string `json:"name"`
	BaseURL         string `json:"base_url"`
	Logo            string `json:"logo"`
	Accent          string `json:"accent"`
	DefaultLanguage string `json:"default_language"`
	Timezone        string `json:"timezone"`
	AutoResolveDays int    `json:"auto_resolve_days"`
	CSATDelayMins   int    `json:"csat_delay_minutes"`
	SetupDone       bool   `json:"setup_done"`
}

func (a *App) General() General {
	g := General{Name: "Hollr", Accent: "#1B1F3B", DefaultLanguage: "en", Timezone: "Asia/Dubai", AutoResolveDays: 0}
	a.Setting("general", &g)
	return g
}

// PublicURL returns the externally reachable base URL.
func (a *App) PublicURL() string {
	if g := a.General(); g.BaseURL != "" {
		return strings.TrimRight(g.BaseURL, "/")
	}
	if a.Cfg.BaseURL != "" {
		return a.Cfg.BaseURL
	}
	addr := a.Cfg.Addr
	if strings.HasPrefix(addr, ":") {
		addr = "localhost" + addr
	}
	return "http://" + addr
}

func (a *App) Location() *time.Location {
	if loc, err := time.LoadLocation(a.General().Timezone); err == nil {
		return loc
	}
	return time.UTC
}

// ---- small helpers ----

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// NewToken returns a random hex token for one-off values like OAuth state.
func NewToken() string { return randToken(16) }
