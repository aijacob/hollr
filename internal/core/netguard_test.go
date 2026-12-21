package core

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
)

func testAppPrivate(t *testing.T) *App {
	t.Helper()
	a, err := New(context.Background(), Config{DataDir: t.TempDir(), Addr: ":0", AllowPrivateURLs: true},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a
}

func TestAddrAllowed(t *testing.T) {
	cases := []struct {
		ip                 string
		strict, permissive bool // allowInternal false / true
	}{
		{"8.8.8.8", true, true},
		{"2606:4700:4700::1111", true, true},
		{"127.0.0.1", false, true},
		{"::1", false, true},
		{"10.1.2.3", false, true},
		{"172.20.0.5", false, true},
		{"192.168.1.10", false, true},
		{"100.64.0.1", false, true},
		{"fd12::1", false, true},
		{"169.254.169.254", false, false}, // cloud metadata
		{"fe80::1", false, false},
		{"0.0.0.0", false, false},
		{"::", false, false},
		{"224.0.0.1", false, false},
		{"255.255.255.255", false, false},
		{"::ffff:127.0.0.1", false, true},        // IPv4-mapped loopback
		{"::ffff:169.254.169.254", false, false}, // IPv4-mapped metadata
		{"64:ff9b::a9fe:a9fe", false, false},     // NAT64 embedding of metadata
		{"2002:a9fe:a9fe::1", false, false},      // 6to4 embedding
		{"2001:0:4136:e378::1", false, false},    // Teredo
		{"fec0::1", false, false},
	}
	for _, c := range cases {
		ip := netip.MustParseAddr(c.ip)
		if got := AddrAllowed(ip, false); got != c.strict {
			t.Errorf("%s strict: got %v want %v", c.ip, got, c.strict)
		}
		if got := AddrAllowed(ip, true); got != c.permissive {
			t.Errorf("%s permissive: got %v want %v", c.ip, got, c.permissive)
		}
	}
}

func TestCheckOutboundURL(t *testing.T) {
	a := testApp(t)
	if err := a.CheckOutboundURL("https://hooks.oldport.ae/hollr?x=1", "URL"); err != nil {
		t.Fatalf("public https rejected: %v", err)
	}
	for _, bad := range []string{
		"http://hooks.oldport.ae/x",
		"https://127.0.0.1/x", "https://[::1]/x", "https://10.0.0.5/x",
		"https://169.254.169.254/latest/meta-data/", "https://[::ffff:169.254.169.254]/",
		"https://user:pass@hooks.oldport.ae/x",
		"https://{{host}}/orders",
		"https://localhost:8080/x", "https://metadata.google.internal/", "https://printer.local/", "https://intranet/x",
		"ftp://hooks.oldport.ae/x", "file:///etc/passwd", "hooks.oldport.ae/x", "",
	} {
		if err := a.CheckOutboundURL(bad, "URL"); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	p := testAppPrivate(t)
	if err := p.CheckOutboundURL("http://10.0.0.5:5678/webhook", "URL"); err != nil {
		t.Fatalf("LAN URL rejected with private URLs allowed: %v", err)
	}
	if err := p.CheckOutboundURL("http://169.254.169.254/", "URL"); err == nil {
		t.Fatal("metadata accepted with private URLs allowed")
	}
}

func TestOutboundBlocksInternalAtDialTime(t *testing.T) {
	a := testApp(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	// An IP literal and a hostname that resolves to loopback: the check runs
	// on the dialled IP, so neither gets through.
	for _, target := range []string{srv.URL, "http://localhost:" + port} {
		for name, c := range map[string]*http.Client{"outbound": a.Outbound, "media": a.Media} {
			resp, err := c.Get(target)
			if err == nil {
				resp.Body.Close()
			}
			if !errors.Is(err, ErrBlockedAddress) {
				t.Errorf("%s client reached %s: %v", name, target, err)
			}
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("internal server was hit %d times", hits.Load())
	}
	// The AI/MCP client may reach loopback (Ollama) but never metadata.
	resp, err := a.HTTP.Get(srv.URL)
	if err != nil {
		t.Fatalf("AI client blocked from loopback: %v", err)
	}
	resp.Body.Close()
	if _, err := a.HTTP.Get("http://169.254.169.254/latest/meta-data/"); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("AI client not blocked from metadata: %v", err)
	}
}

func TestAPICallbackCannotReachInternalAddresses(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()

	// Saving the inbox with an internal callback is refused.
	if _, err := a.SaveInbox(ctx, System, Inbox{Name: "API", Channel: "api", Enabled: true,
		Config: map[string]any{"callback_url": srv.URL}}); err == nil {
		t.Fatal("API inbox saved with a loopback callback")
	}
	// A callback stored before this fix is still refused at delivery, as a
	// permanent failure so the job isn't retried.
	inbox := &Inbox{Channel: "api", Config: map[string]any{"callback_url": srv.URL + "/hook", "secret": "s"}}
	inbox.raw = json.RawMessage(mustJSON(inbox.Config))
	_, err := (&apiChannel{a: a}).Send(ctx, inbox, &Conversation{ID: "c"}, &Contact{}, &Message{ID: "m"})
	var perm PermanentError
	if !asPermanent(err, &perm) {
		t.Fatalf("want a permanent error, got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatal("callback reached the internal server")
	}
}

func TestOutboundDoesNotFollowRedirects(t *testing.T) {
	a := testAppPrivate(t) // allow loopback so the test servers are reachable
	var inner atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { inner.Add(1) }))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/internal", http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	inbox := &Inbox{Channel: "api", Config: map[string]any{"callback_url": redirector.URL, "secret": "s"}}
	inbox.raw = json.RawMessage(mustJSON(inbox.Config))
	_, err := (&apiChannel{a: a}).Send(context.Background(), inbox, &Conversation{ID: "c"}, &Contact{}, &Message{ID: "m"})
	var perm PermanentError
	if !asPermanent(err, &perm) {
		t.Fatalf("redirected callback should fail permanently, got %v", err)
	}
	if inner.Load() != 0 {
		t.Fatal("callback followed a redirect")
	}
}
