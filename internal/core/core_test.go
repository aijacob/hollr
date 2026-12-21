package core

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"
)

func testApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	// Each test starts with fresh sign-in throttling, also under -count=N.
	loginLimiter.mu.Lock()
	loginLimiter.hits = map[string][]time.Time{}
	loginLimiter.mu.Unlock()
	cfg := Config{DataDir: dir, Addr: ":0"}
	// HOLLR_TEST_PG=postgres://user@host:port runs the suite on Postgres,
	// with a fresh database per test.
	if base := os.Getenv("HOLLR_TEST_PG"); base != "" {
		name := "t_" + strings.ToLower(randToken(6))
		adm, err := sql.Open("pgx", base+"/postgres?sslmode=disable")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := adm.Exec("CREATE DATABASE " + name); err != nil {
			t.Fatal(err)
		}
		adm.Close()
		cfg.DatabaseURL = base + "/" + name + "?sslmode=disable"
	}
	a, err := New(context.Background(), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a
}

func TestSealRoundTrip(t *testing.T) {
	a := testApp(t)
	sealed := a.Seal([]byte("whatsapp-token"))
	if !strings.HasPrefix(sealed, "enc:") || strings.Contains(sealed, "whatsapp") {
		t.Fatalf("not encrypted: %s", sealed)
	}
	plain, err := a.Unseal(sealed)
	if err != nil || string(plain) != "whatsapp-token" {
		t.Fatalf("round trip failed: %q %v", plain, err)
	}
	if _, err := a.Unseal(sealed[:len(sealed)-4] + "AAAA"); err == nil {
		t.Fatal("tampered ciphertext must fail")
	}
}

func TestTOTP(t *testing.T) {
	// RFC 6238 test secret "12345678901234567890" in base32.
	secret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	if got := totpCode(secret, time.Unix(59, 0)); got != "287082" {
		t.Fatalf("RFC vector: got %s", got)
	}
	now := totpCode(secret, time.Now())
	if !totpValid(secret, now) || totpValid(secret, "000000") && now != "000000" || totpValid(secret, "12") {
		t.Fatal("validation mismatch")
	}
}

func TestBusinessHours(t *testing.T) {
	bh := &BusinessHours{Timezone: "Asia/Dubai", Days: map[string][]TimeSpan{
		"mon": {{"09:00", "18:00"}}, "tue": {{"09:00", "18:00"}},
	}}
	loc, _ := time.LoadLocation("Asia/Dubai")
	// Monday 17:30 + 60 business minutes = Tuesday 09:30.
	start := time.Date(2026, 12, 7, 17, 30, 0, 0, loc)
	got := bh.AddBusinessMinutes(start, 60).In(loc)
	want := time.Date(2026, 12, 8, 9, 30, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if bh.IsOpen(time.Date(2026, 12, 7, 8, 0, 0, 0, loc)) || !bh.IsOpen(time.Date(2026, 12, 7, 12, 0, 0, 0, loc)) {
		t.Fatal("IsOpen wrong")
	}
	bh.Holidays = []string{"2026-12-08"}
	got = bh.AddBusinessMinutes(start, 60).In(loc)
	if got.Weekday() != time.Monday || got.Day() != 14 {
		t.Fatalf("holiday not skipped: %v", got)
	}
}

func TestArabicNormalization(t *testing.T) {
	a, b := tokenize("إشتراكات الأطفال"), tokenize("اشتراكات اطفال")
	if strings.Join(a, " ") != strings.Join(b, " ") {
		t.Fatalf("%v != %v", a, b)
	}
	if DetectScript("مرحبا كيف الحال") != "ar" || DetectScript("hello there") != "en" {
		t.Fatal("script detection")
	}
}

func TestSanitizeHTML(t *testing.T) {
	in := `<p onclick="x()">Hi</p><script>alert(1)</script><a href="javascript:alert(1)">x</a><img src=x onerror=alert(1)>`
	out := sanitizeHTML(in)
	for _, bad := range []string{"<script", "onclick", "onerror", "javascript:"} {
		if strings.Contains(strings.ToLower(out), bad) {
			t.Fatalf("%q survived: %s", bad, out)
		}
	}
}

func TestStripQuoted(t *testing.T) {
	in := "Thanks, that works!\n\nOn Mon, 7 Dec 2026 at 10:00, Support <help@oldport.ae> wrote:\n> old text"
	if got := stripQuoted(in); got != "Thanks, that works!" {
		t.Fatalf("got %q", got)
	}
}

func TestConversationFlow(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	inboxes, _ := a.ListInboxes(ctx)
	contact, err := a.ResolveContact(ctx, "livechat", "visitor-1", ContactInput{Name: ptr("Sara")})
	if err != nil {
		t.Fatal(err)
	}
	conv, msg, err := a.ReceiveMessage(ctx, InboundMessage{Inbox: inboxes[0], Contact: contact, Content: "hello"})
	if err != nil || conv == nil || msg == nil {
		t.Fatalf("receive: %v", err)
	}
	// A webhook retry with the same external id is ignored.
	_, _, _ = a.ReceiveMessage(ctx, InboundMessage{Inbox: inboxes[0], Contact: contact, Content: "dup", ExternalID: "x1"})
	c2, m2, _ := a.ReceiveMessage(ctx, InboundMessage{Inbox: inboxes[0], Contact: contact, Content: "dup", ExternalID: "x1"})
	if c2 != nil || m2 != nil {
		t.Fatal("duplicate not ignored")
	}
	resolved := "resolved"
	if _, err := a.UpdateConversation(ctx, nil, System, conv.ID, ConvUpdate{Status: &resolved}); err != nil {
		t.Fatal(err)
	}
	conv2, _, _ := a.ReceiveMessage(ctx, InboundMessage{Inbox: inboxes[0], Contact: contact, Content: "again"})
	if conv2.ID != conv.ID || conv2.Status != "open" {
		t.Fatalf("expected reopen of %s, got %s/%s", conv.ID, conv2.ID, conv2.Status)
	}
}
