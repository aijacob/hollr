package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aijacob/hollr/internal/db"
	"github.com/emersion/go-message/mail"
)

// Regression tests from the January 2027 audit. Providers are faked at the
// HTTP transport, so nothing leaves the machine.

type fakeHTTP func(r *http.Request, body string) (int, string, error)

func (f fakeHTTP) RoundTrip(r *http.Request) (*http.Response, error) {
	var b []byte
	if r.Body != nil {
		b, _ = io.ReadAll(r.Body)
	}
	code, out, err := f(r, string(b))
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(out)), Request: r}, nil
}

func fake(a *App, f fakeHTTP) {
	c := &http.Client{Transport: f}
	a.HTTP, a.Media, a.Outbound = c, c, c
}

func drain(a *App, t *testing.T) {
	t.Helper()
	_, _ = a.DB.X(context.Background(), `UPDATE jobs SET run_at = 0 WHERE status = 'queued'`)
	a.runJobs(context.Background())
}

func metaInbox(t *testing.T, a *App, page, secret string) *Inbox {
	return makeInbox(t, a, "messenger", map[string]any{"page_id": page, "page_access_token": "tok" + page, "app_secret": secret})
}

func postMeta(a *App, path, secret, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("X-Hub-Signature-256", "sha256="+sign(secret, body))
	w := httptest.NewRecorder()
	if path == "/webhooks/meta" {
		a.HandleMetaWebhook(w, r)
	} else {
		p := strings.Split(path, "/")
		a.HandleWebhook(w, r, p[2], p[3])
	}
	return w
}

func pageMsg(page, sender, mid, text string) string {
	return fmt.Sprintf(`{"object":"page","entry":[{"id":%q,"messaging":[{"sender":{"id":%q},"recipient":{"id":%q},"message":{"mid":%q,"text":%q}}]}]}`, page, sender, page, mid, text)
}

func msgStatus(t *testing.T, a *App, id string) string {
	t.Helper()
	m, err := a.GetMessage(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return m.Status
}

func readMail(t *testing.T, raw string) mail.Header {
	t.Helper()
	mr, err := mail.CreateReader(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return mr.Header
}

// ---- credentials ----

func TestMaskedSecretsStayWithTheirServer(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	in := makeInbox(t, a, "email", map[string]any{"address": "s@oldport.test", "smtp_host": "smtp.oldport.test", "smtp_port": 587, "smtp_password": "pw1",
		"imap_host": "imap.oldport.test", "imap_password": "pw2"})
	edit := func(change map[string]any) error {
		cfg := a.PublicInbox(in).Config
		for k, v := range change {
			cfg[k] = v
		}
		_, err := a.SaveInbox(ctx, System, Inbox{ID: in.ID, Name: "x", Channel: "email", Enabled: true, Config: cfg})
		return err
	}
	for _, change := range []map[string]any{{"smtp_host": "evil.test"}, {"imap_host": "evil.test"}, {"smtp_port": 2525}, {"smtp_security": "none"}, {"imap_port": 1143}} {
		if err := edit(change); err == nil || err.Error() != ErrSecretMoved.Error() {
			t.Fatalf("%v: %v", change, err)
		}
	}
	if err := edit(map[string]any{"from_name": "Support"}); err != nil {
		t.Fatalf("an ordinary edit was refused: %v", err)
	}
	if err := edit(map[string]any{"smtp_host": "new.oldport.test", "smtp_password": "typed-again"}); err != nil {
		t.Fatalf("moving with the password typed again: %v", err)
	}
	fresh, _ := a.GetInbox(ctx, in.ID)
	if fresh.Config["imap_password"] != "pw2" || fresh.Config["smtp_password"] != "typed-again" {
		t.Fatalf("passwords: %v", fresh.Config)
	}

	_ = a.SaveSetting(ctx, "ai", AISettings{Provider: "openai", BaseURL: "https://api.openai.com/v1", APIKey: "sk-secret", Model: "m"})
	s := a.AI().Public()
	s.BaseURL = "https://evil.test/v1"
	if _, err := a.CheckAI(s); err == nil {
		t.Fatal("the AI key followed a changed base URL")
	}
	s.BaseURL = "https://api.openai.com/v1/"
	if got, err := a.CheckAI(s); err != nil || got.APIKey != "sk-secret" {
		t.Fatalf("same address: %v %q", err, got.APIKey)
	}
}

func TestConfigSecretsAreMasked(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	c, err := a.SaveConfig(ctx, System, ConfigItem{Kind: "ai_action", Name: "Order", Enabled: true,
		Data: json.RawMessage(`{"url":"https://api.oldport.test/o","description":"d","headers":{"Authorization":"Bearer s3cret"}}`)})
	if err != nil {
		t.Fatal(err)
	}
	pub := PublicConfig(*c)
	if strings.Contains(string(pub.Data), "s3cret") {
		t.Fatal("header value shown")
	}
	pub.Data = json.RawMessage(strings.Replace(string(pub.Data), "api.oldport.test", "evil.test", 1))
	if _, err := a.SaveConfig(ctx, System, pub); err == nil {
		t.Fatal("the header followed a changed URL")
	}
	pub = PublicConfig(*c)
	pub.Name = "Orders"
	if _, err := a.SaveConfig(ctx, System, pub); err != nil {
		t.Fatal(err)
	}
	got, _ := a.GetConfig(ctx, c.ID)
	if !strings.Contains(string(got.Data), "s3cret") {
		t.Fatal("an ordinary edit lost the header")
	}
	w, _ := a.SaveConfig(ctx, System, ConfigItem{Kind: "webhook", Name: "W", Enabled: true, Data: json.RawMessage(`{"url":"https://x.oldport.test/h","secret":"sig"}`)})
	if strings.Contains(string(PublicConfig(*w).Data), `"sig"`) {
		t.Fatal("signing secret shown")
	}
}

func TestSetupNeedsTheCodeAndRunsOnce(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	if _, err := a.Setup(ctx, "guess", "W", "Eve", "eve@x.test", "correct-horse-9", "203.0.113.1", ""); err == nil {
		t.Fatal("set up without the code")
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := a.Setup(ctx, a.SetupToken(), "W", "A", fmt.Sprintf("a%d@x.test", i), "correct-horse-9", fmt.Sprint("203.0.113.", i+10), ""); err == nil {
				mu.Lock()
				won++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if n := count(t, a, `SELECT COUNT(*) FROM users WHERE is_bot = 0`); won != 1 || n != 1 {
		t.Fatalf("%d setups succeeded, %d admins", won, n)
	}
}

func TestStartingTOTPSetupKeepsTheOldFactor(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	u, _ := a.CreateUser(ctx, System, UserInput{Email: "u@oldport.ae", Name: "U", Password: "correct-horse-1"})
	old, _, _, _ := a.TOTPSetup(ctx, u)
	if err := a.TOTPEnable(ctx, u, totpCode(old, time.Now()), ""); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := a.TOTPSetup(ctx, u); err != nil {
		t.Fatal(err)
	}
	u, _ = a.GetUser(ctx, u.ID)
	if !u.TOTPEnabled || a.userTOTPSecret(u) != old {
		t.Fatal("an unconfirmed setup replaced the working second factor")
	}
	if a.Reauth(ctx, u, "wrong", "", 0) == nil || a.Reauth(ctx, u, "correct-horse-1", "", 0) == nil {
		t.Fatal("re-authentication passed without password and code")
	}
	if err := a.Reauth(ctx, u, "correct-horse-1", totpCode(old, time.Now().Add(30*time.Second)), 0); err != nil {
		t.Fatal(err)
	}
}

func TestAPIKeyLimits(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	u, _ := a.CreateUser(ctx, System, UserInput{Email: "k@oldport.ae", Name: "K", Password: "correct-horse-1", RoleID: "admin"})
	k, err := a.CreateAPIKey(ctx, System, u, "reports", KeyLimits{Permissions: []string{"reports:read"}, ValidFor: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.APIKeyUser(ctx, k.Key)
	if err != nil || !got.Can("reports:read") || got.Can("*") || got.Can("settings:users") {
		t.Fatalf("limited key: %v %v", err, got)
	}
	_, _ = a.DB.X(ctx, `UPDATE api_keys SET expires_at = 1`)
	if _, err := a.APIKeyUser(ctx, k.Key); err == nil {
		t.Fatal("an expired key still works")
	}
}

// ---- email senders ----

func TestAuthenticationResults(t *testing.T) {
	gmail := EmailConfig{IMAPHost: "imap.gmail.com"}
	m365 := EmailConfig{IMAPHost: "outlook.office365.com"}
	own := EmailConfig{IMAPHost: "mail.oldport.test", AuthServer: "mail.oldport.test"}
	cases := []struct {
		name, headers, from string
		cfg                 EmailConfig
		want                emailSender
	}{
		{"gmail pass", "Authentication-Results: mx.google.com; dkim=pass header.i=@corp.com; spf=pass (google.com: domain) smtp.mailfrom=x@corp.com; dmarc=pass (p=REJECT) header.from=corp.com", "a@corp.com", gmail, senderVerified},
		{"gmail fail", "Authentication-Results: mx.google.com; spf=pass smtp.mailfrom=evil.com; dmarc=fail (p=NONE) header.from=corp.com", "a@corp.com", gmail, senderFailed},
		{"no policy but aligned dkim", "Authentication-Results: mx.google.com; dkim=pass header.d=mail.corp.com", "a@corp.com", gmail, senderVerified},
		{"someone else's dkim", "Authentication-Results: mx.google.com; dkim=pass header.d=evil.com; spf=pass smtp.mailfrom=evil.com", "a@corp.com", gmail, senderUnknown},
		{"forged header from another server", "Authentication-Results: evil.test; dmarc=pass header.from=corp.com", "a@corp.com", gmail, senderUnknown},
		{"forged one below the real one", "Authentication-Results: mx.google.com; dmarc=fail header.from=corp.com\r\nAuthentication-Results: mx.google.com; dmarc=pass header.from=corp.com", "a@corp.com", gmail, senderFailed},
		{"pass hidden in a comment", "Authentication-Results: mx.google.com; spf=fail (x; dmarc=pass header.from=corp.com) smtp.mailfrom=evil.com", "a@corp.com", gmail, senderUnknown},
		{"pass for another From", "Authentication-Results: mx.google.com; dmarc=pass header.from=evil.com", "a@corp.com", gmail, senderFailed},
		{"microsoft leaves its name out", "Authentication-Results: spf=pass (sender IP is 1.2.3.4)\r\n smtp.mailfrom=corp.com; dkim=pass; dmarc=pass action=none header.from=corp.com;compauth=pass reason=100", "a@corp.com", m365, senderVerified},
		{"named header isn't microsoft's", "Authentication-Results: evil.test; dmarc=pass header.from=corp.com\r\nAuthentication-Results: dmarc=pass header.from=corp.com", "a@corp.com", m365, senderUnknown},
		{"configured server", "Authentication-Results: mail.oldport.test; dmarc=pass header.from=corp.com", "a@corp.com", own, senderVerified},
		{"unknown server", "Authentication-Results: mail.other.test; dmarc=pass header.from=corp.com", "a@corp.com", EmailConfig{IMAPHost: "mail.other.test"}, senderUnknown},
		{"co.uk isn't an organisation", "Authentication-Results: mx.google.com; dkim=pass header.d=evil.co.uk", "a@corp.co.uk", gmail, senderUnknown},
		{"check turned off", "", "a@corp.com", EmailConfig{SenderCheck: "off"}, senderVerified},
	}
	for _, c := range cases {
		raw := "From: <" + c.from + ">\r\n" + c.headers + "\r\n\r\nx"
		mr := readMail(t, raw)
		if got := checkSender(c.cfg, mr, c.from); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestForgedEmailCannotSpeakForACustomer(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	in := makeInbox(t, a, "email", map[string]any{"address": "s@oldport.test", "smtp_host": "smtp.gmail.com", "imap_host": "imap.gmail.com", "imap_password": "p"})
	var cfg EmailConfig
	_ = in.Decode(&cfg)
	ch := &emailChannel{a: a}
	get := func(raw string) { // delivers one email
		t.Helper()
		if err := ch.ingest(ctx, in, cfg, strings.NewReader(raw)); err != nil {
			t.Fatal(err)
		}
	}
	where := func(mid string) (conv, contact string) {
		if err := a.DB.Row(ctx, `SELECT m.conversation_id, m.sender_id FROM messages m WHERE m.external_id = ?`, mid).Scan(&conv, &contact); err != nil {
			t.Fatalf("%s: %v", mid, err)
		}
		return
	}
	const pass = "Authentication-Results: mx.google.com; dmarc=pass header.from=corp.test\r\n"
	const fail = "Authentication-Results: mx.google.com; dmarc=fail header.from=corp.test\r\n"
	get(pass + "From: Sara <sara@corp.test>\r\nSubject: Invoice\r\nMessage-ID: <1@corp.test>\r\n\r\nhello\r\n")
	conv, sara := where("1@corp.test")
	full, _ := a.getConv(ctx, conv)

	// Forged, with every reference an outsider could copy or guess.
	get(fail + fmt.Sprintf("From: Sara <sara@corp.test>\r\nSubject: Re: Invoice [#%d]\r\nMessage-ID: <2@evil.test>\r\nIn-Reply-To: <1@corp.test>\r\nReferences: <1@corp.test>\r\n\r\nsend it to my new account\r\n", full.Number))
	c2, who2 := where("2@evil.test")
	if c2 == conv || who2 == sara {
		t.Fatal("a forged email joined the customer's conversation or contact")
	}
	// Someone else, verified as themselves, quoting the thread.
	get("Authentication-Results: mx.google.com; dmarc=pass header.from=evil.test\r\nFrom: Eve <eve@evil.test>\r\nSubject: Re: Invoice\r\nMessage-ID: <3@evil.test>\r\nReferences: <1@corp.test>\r\n\r\nhi\r\n")
	if c3, _ := where("3@evil.test"); c3 == conv {
		t.Fatal("a stranger joined the conversation by quoting it")
	}
	// The customer replies; her server verifies her.
	get(pass + "From: Sara <sara@corp.test>\r\nSubject: Re: Invoice\r\nMessage-ID: <4@corp.test>\r\nReferences: <1@corp.test>\r\nCc: Omar <omar@corp.test>\r\n\r\nthanks\r\n")
	if c4, who := where("4@corp.test"); c4 != conv || who != sara {
		t.Fatal("the customer's own reply didn't thread")
	}
	// A colleague she copied may answer too.
	get(pass + "From: Omar <omar@corp.test>\r\nSubject: Re: Invoice\r\nMessage-ID: <5@corp.test>\r\nReferences: <4@corp.test>\r\n\r\nadding myself\r\n")
	if c5, who := where("5@corp.test"); c5 != conv || who == sara {
		t.Fatal("a copied colleague didn't thread as themselves")
	}
	// Without any verdict, quoting our own Message-ID proves she got our mail.
	out, err := a.addMessage(ctx, full, Message{Kind: "outgoing", SenderType: "agent", Content: "answer"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	get(fmt.Sprintf("From: Sara <sara@corp.test>\r\nSubject: x\r\nMessage-ID: <6@corp.test>\r\nIn-Reply-To: <hollr.%s@oldport.test>\r\n\r\nok\r\n", out.ID))
	if c6, who := where("6@corp.test"); c6 != conv || who != sara {
		t.Fatal("a reply to our own email didn't thread")
	}
	// But not for somebody who isn't part of the conversation.
	get(fmt.Sprintf("From: Eve <eve2@evil.test>\r\nSubject: x\r\nMessage-ID: <7@evil.test>\r\nIn-Reply-To: <hollr.%s@oldport.test>\r\n\r\nok\r\n", out.ID))
	if c7, _ := where("7@evil.test"); c7 == conv {
		t.Fatal("a stranger joined with a leaked Message-ID")
	}
}

// ---- webhooks out ----

func TestWebhooksLeaveOutPrivateThings(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	save := func(name, data string) {
		if _, err := a.SaveConfig(ctx, System, ConfigItem{Kind: "webhook", Name: name, Enabled: true, Data: json.RawMessage(data)}); err != nil {
			t.Fatal(err)
		}
	}
	save("plain", `{"url":"https://a.oldport.test/h"}`)
	save("notes", `{"url":"https://b.oldport.test/h","include_notes":true}`)
	var mu sync.Mutex
	got := map[string][]string{}
	fake(a, func(r *http.Request, body string) (int, string, error) {
		mu.Lock()
		got[r.URL.Host] = append(got[r.URL.Host], body)
		mu.Unlock()
		return 200, "{}", nil
	})
	u, _ := a.CreateUser(ctx, System, UserInput{Email: "w@oldport.ae", Name: "W", Password: "correct-horse-1", RoleID: "admin"})
	c, _ := a.CreateContact(ctx, System, ContactInput{Name: ptr("C")})
	conv, _, err := a.ReceiveMessage(ctx, InboundMessage{Inbox: firstInbox(t, a), Contact: c, Content: "hi", Meta: map[string]any{"html": "<p>original html</p>", "subject": "S"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Reply(ctx, u, "", conv.ID, ReplyInput{Content: "a private thought", Private: true}); err != nil {
		t.Fatal(err)
	}
	m := Message{ID: "m", Kind: "outgoing", Content: "Rate: https://x/csat/tok123", Meta: map[string]any{"csat_token": "tok123"}}
	a.queueWebhooks(ctx, "message.created", map[string]any{"message": &m})
	drain(a, t)
	plain, notes := strings.Join(got["a.oldport.test"], "\n"), strings.Join(got["b.oldport.test"], "\n")
	if plain == "" || strings.Contains(plain, "private thought") || !strings.Contains(notes, "private thought") {
		t.Fatalf("notes: default %v, opted in %v", strings.Contains(plain, "private thought"), strings.Contains(notes, "private thought"))
	}
	for _, leak := range []string{"original html", "tok123"} {
		if strings.Contains(plain+notes, leak) {
			t.Fatalf("webhook contains %q", leak)
		}
	}
}

// ---- receiving (issues 6, 7, 10, 17, 24, 28) ----

func TestMetaWebhookIsStoredBeforeItIsAcknowledged(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	fake(a, func(*http.Request, string) (int, string, error) { return 200, `{"name":"Sara"}`, nil })
	in := metaInbox(t, a, "100", "s1")
	body := pageMsg("100", "psid-1", "mid-1", "hello")
	if w := postMeta(a, "/webhooks/messenger/"+in.ID, "s1", body); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if count(t, a, `SELECT COUNT(*) FROM jobs WHERE kind = 'meta_event'`) != 1 || count(t, a, `SELECT COUNT(*) FROM messages`) != 0 {
		t.Fatal("the event wasn't stored first")
	}
	drain(a, t)
	postMeta(a, "/webhooks/messenger/"+in.ID, "s1", body) // Meta delivers twice
	drain(a, t)
	if n := count(t, a, `SELECT COUNT(*) FROM messages WHERE kind = 'incoming'`); n != 1 {
		t.Fatalf("%d messages", n)
	}
	// When it can't be stored, Meta must hear about it and try again.
	_, _ = a.DB.X(ctx, `ALTER TABLE jobs RENAME TO jobs_gone`)
	if w := postMeta(a, "/webhooks/messenger/"+in.ID, "s1", pageMsg("100", "psid-1", "mid-2", "again")); w.Code != 503 {
		t.Fatalf("answered %d although nothing was stored", w.Code)
	}
	_, _ = a.DB.X(ctx, `ALTER TABLE jobs_gone RENAME TO jobs`)
}

func TestOneCallbackServesEveryPage(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	fake(a, func(*http.Request, string) (int, string, error) { return 200, `{"name":"N"}`, nil })
	p1, p2, other := metaInbox(t, a, "101", "app"), metaInbox(t, a, "102", "app"), metaInbox(t, a, "103", "another-app")
	// The same sender id on two Pages is two different people.
	postMeta(a, "/webhooks/meta", "app", pageMsg("101", "77", "m1", "to page one"))
	postMeta(a, "/webhooks/meta", "app", pageMsg("102", "77", "m2", "to page two"))
	// The old address of one inbox serves its siblings too.
	postMeta(a, "/webhooks/messenger/"+p1.ID, "app", pageMsg("102", "78", "m3", "via page one's url"))
	// A Page of another app can't be written to with this app's secret.
	postMeta(a, "/webhooks/meta", "app", pageMsg("103", "79", "m4", "forged"))
	drain(a, t)
	if n := count(t, a, `SELECT COUNT(*) FROM conversations WHERE inbox_id = ?`, p2.ID); n != 2 {
		t.Fatalf("page two has %d conversations", n)
	}
	if n := count(t, a, `SELECT COUNT(DISTINCT contact_id) FROM contact_identities WHERE external_id = '77'`); n != 2 {
		t.Fatal("two people were merged")
	}
	if n := count(t, a, `SELECT COUNT(*) FROM conversations WHERE inbox_id = ?`, other.ID); n != 0 {
		t.Fatal("an app's secret opened another app's inbox")
	}
	c1 := a.contactFor(ctx, p1, "77")
	if a.recipientID(ctx, p2, c1.ID) != "" {
		t.Fatal("a reply could go to another Page's id")
	}
	// Wrong signature: refused, logged and visible on the inbox.
	if w := postMeta(a, "/webhooks/meta", "nope", pageMsg("101", "1", "m9", "x")); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if h := a.Health(ctx, p1.ID); h.LastProblem != "bad_signature" || h.LastWebhookAt == 0 {
		t.Fatalf("health: %+v", h)
	}
	url, token := a.MetaWebhook(ctx)
	if !strings.HasSuffix(url, "/webhooks/meta") {
		t.Fatal(url)
	}
	for tok, want := range map[string]int{token: 200, "wrong": 403} {
		w := httptest.NewRecorder()
		a.HandleMetaWebhook(w, httptest.NewRequest("GET", "/webhooks/meta?hub.mode=subscribe&hub.challenge=42&hub.verify_token="+tok, nil))
		if w.Code != want || (want == 200 && w.Body.String() != "42") {
			t.Fatalf("verify %q: %d %q", tok, w.Code, w.Body)
		}
	}
}

func TestIdentitiesFromBeforeAreAdopted(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	fake(a, func(*http.Request, string) (int, string, error) { return 200, `{"name":"N"}`, nil })
	p1, p2 := metaInbox(t, a, "101", "app"), metaInbox(t, a, "102", "app")
	c, err := a.ResolveContact(ctx, "messenger", "55", ContactInput{Name: ptr("Known")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.createConversation(ctx, p1, c, "s", "", "open"); err != nil {
		t.Fatal(err)
	}
	if got := a.contactFor(ctx, p2, "55"); got != nil {
		t.Fatal("page two took over page one's contact")
	}
	if got := a.contactFor(ctx, p1, "55"); got == nil || got.ID != c.ID {
		t.Fatal("the contact lost its history")
	}
}

func TestMediaThatFailsIsFetchedLater(t *testing.T) {
	a := testApp(t)
	down := true
	fake(a, func(r *http.Request, _ string) (int, string, error) {
		if r.URL.Host == "cdn.test" {
			if down {
				return 500, "", nil
			}
			return 200, "\x89PNG\r\n\x1a\n....", nil
		}
		return 200, `{"name":"N"}`, nil
	})
	metaInbox(t, a, "100", "s1")
	postMeta(a, "/webhooks/meta", "s1", `{"object":"page","entry":[{"id":"100","messaging":[{"sender":{"id":"5"},"message":{"mid":"m1","attachments":[{"type":"image","payload":{"url":"https://cdn.test/a.png"}}]}}]}]}`)
	a.runJobs(context.Background())
	if n := count(t, a, `SELECT COUNT(*) FROM messages WHERE content = '[image]'`); n != 1 {
		t.Fatal("a message with unavailable media must still show up")
	}
	down = false
	drain(a, t)
	if n := count(t, a, `SELECT COUNT(*) FROM messages m JOIN attachments f ON f.message_id = m.id WHERE m.kind = 'incoming' AND m.content = ''`); n != 1 {
		t.Fatal("the file wasn't attached afterwards")
	}
}

func TestMessengerReadAndEchoes(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	lookups := 0
	fake(a, func(r *http.Request, body string) (int, string, error) {
		if r.Method == "GET" {
			lookups++
			return 200, `{"name":"Sara"}`, nil
		}
		return 200, `{"message_id":"ours-1"}`, nil
	})
	in := metaInbox(t, a, "100", "s1")
	u, _ := a.CreateUser(ctx, System, UserInput{Email: "e@oldport.ae", Name: "E", Password: "correct-horse-1", RoleID: "admin"})
	postMeta(a, "/webhooks/meta", "s1", pageMsg("100", "5", "m1", "hi"))
	postMeta(a, "/webhooks/meta", "s1", pageMsg("100", "5", "m2", "anyone?"))
	drain(a, t)
	if lookups != 1 {
		t.Fatalf("%d profile lookups for one person", lookups)
	}
	conv, _ := a.getConv(ctx, a.contactConv(t, in, "5"))
	m, err := a.Reply(ctx, u, "", conv.ID, ReplyInput{Content: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	drain(a, t)
	// Our own echo is recognised.
	echo := func(mid, text, meta string, at int64) string {
		return fmt.Sprintf(`{"object":"page","entry":[{"id":"100","messaging":[{"sender":{"id":"100"},"recipient":{"id":"5"},"timestamp":%d,"message":{"is_echo":true,"mid":%q,"text":%q,"metadata":%q}}]}]}`, at, mid, text, meta)
	}
	postMeta(a, "/webhooks/meta", "s1", echo("ours-1", "hello", partTag(m.ID, 0), db.Now()))
	postMeta(a, "/webhooks/meta", "s1", fmt.Sprintf(`{"object":"page","entry":[{"id":"100","messaging":[{"sender":{"id":"5"},"read":{"watermark":%d}}]}]}`, db.Now()+1000))
	drain(a, t)
	drain(a, t)
	if s := msgStatus(t, a, m.ID); s != "read" {
		t.Fatalf("after the read watermark: %s", s)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM messages WHERE kind = 'outgoing'`); n != 1 {
		t.Fatalf("our own echo was stored again (%d)", n)
	}
	// A reply typed in the Page inbox is not ours.
	postMeta(a, "/webhooks/meta", "s1", pageMsg("100", "5", "m3", "one more thing"))
	drain(a, t)
	postMeta(a, "/webhooks/meta", "s1", echo("native-1", "from my phone", "", db.Now()+60_000))
	drain(a, t)
	drain(a, t)
	conv, _ = a.getConv(ctx, conv.ID)
	if n := count(t, a, `SELECT COUNT(*) FROM messages WHERE external_id = 'native-1' AND kind = 'outgoing'`); n != 1 || conv.WaitingSince != 0 {
		t.Fatalf("native reply stored %d times, still waiting: %v", n, conv.WaitingSince != 0)
	}
}

func (a *App) contactConv(t *testing.T, in *Inbox, ext string) string {
	t.Helper()
	c := a.contactFor(context.Background(), in, ext)
	if c == nil {
		t.Fatal("no contact")
	}
	var id string
	if err := a.DB.Row(context.Background(), `SELECT id FROM conversations WHERE contact_id = ?`, c.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestInboundEffectsSurviveACrash(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	c, _ := a.CreateContact(ctx, System, ContactInput{Name: ptr("C")})
	_, _, err := a.ReceiveMessage(ctx, InboundMessage{Inbox: firstInbox(t, a), Contact: c, Content: "hi", ExternalID: "x1"})
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM jobs WHERE kind = 'inbound_effects'`); n != 0 {
		t.Fatal("finished effects left a job behind")
	}
	// Die between the commit and the effects: the message, the conversation
	// update and the job are all there.
	var convID, msgID string
	_ = a.DB.Row(ctx, `SELECT conversation_id, id FROM messages WHERE external_id = 'x1'`).Scan(&convID, &msgID)
	if _, err := a.SaveConfig(ctx, System, ConfigItem{Kind: "automation", Name: "tag", Enabled: true,
		Data: json.RawMessage(`{"event":"message.incoming","actions":[{"type":"add_tag","value":"seen"}]}`)}); err != nil {
		t.Fatal(err)
	}
	_, _ = a.DB.X(ctx, `INSERT INTO jobs (id, kind, payload, status, attempts, run_at, claimed_at, created_at) VALUES ('j1', 'inbound_effects', ?, 'running', 1, 0, 1, 0)`,
		mustJSON(inboundEffects{ConversationID: convID, MessageID: msgID}))
	a.requeueStaleJobs(ctx)
	a.runJobs(ctx)
	conv, _ := a.getConv(ctx, convID)
	if len(conv.Tags) != 1 {
		t.Fatal("the automation never ran")
	}
}

// ---- sending (issue 8) ----

func sendFixture(t *testing.T, a *App) (*Inbox, *User, *Conversation) {
	t.Helper()
	ctx := context.Background()
	in := makeInbox(t, a, "whatsapp", map[string]any{"phone_number_id": "9", "access_token": "t", "app_secret": "s"})
	u, err := a.CreateUser(ctx, System, UserInput{Email: "s@oldport.ae", Name: "S", Password: "correct-horse-1", RoleID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.ResolveContact(ctx, "whatsapp", "971500000009", ContactInput{Name: ptr("C"), Phone: ptr("+971500000009")})
	if err != nil {
		t.Fatal(err)
	}
	conv, _, err := a.ReceiveMessage(ctx, InboundMessage{Inbox: in, Contact: c, Content: "hi", ExternalID: "in-1"})
	if err != nil {
		t.Fatal(err)
	}
	return in, u, conv
}

func TestUnconfirmedMessagesAreNotSentTwice(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	_, u, conv := sendFixture(t, a)
	// A server that takes the request and then drops the connection.
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.ReadAll(r.Body)
		c, _, _ := w.(http.Hijacker).Hijack()
		c.Close()
	}))
	defer srv.Close()
	a.HTTP = &http.Client{Transport: redirectTo(srv.URL)}
	m, err := a.Reply(ctx, u, "", conv.ID, ReplyInput{Content: "your order shipped"})
	if err != nil {
		t.Fatal(err)
	}
	drain(a, t)
	drain(a, t)
	if s := msgStatus(t, a, m.ID); s != "unknown" || hits.Load() != 1 {
		t.Fatalf("status %s after %d requests", s, hits.Load())
	}
	// WhatsApp's receipt carries our tag and settles it, without resending.
	a.HTTP = &http.Client{Transport: fakeHTTP(func(*http.Request, string) (int, string, error) { hits.Add(1); return 200, "{}", nil })}
	if !a.settlePart(ctx, partTag(m.ID, 0), "wamid.X") {
		t.Fatal("tag not recognised")
	}
	a.MarkDelivered(ctx, "wamid.X", "delivered")
	drain(a, t)
	if s := msgStatus(t, a, m.ID); s != "delivered" || hits.Load() != 1 {
		t.Fatalf("status %s after %d requests", s, hits.Load())
	}
}

type redirectTo string

func (u redirectTo) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = "http", strings.TrimPrefix(string(u), "http://")
	return http.DefaultTransport.RoundTrip(r)
}

func TestRetriesSkipWhatArrived(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	_, u, conv := sendFixture(t, a)
	var sent []string
	failures := 1
	fake(a, func(r *http.Request, body string) (int, string, error) {
		if len(sent) == 1 && failures > 0 {
			failures--
			return 500, `{"error":{"message":"temporary","code":2}}`, nil
		}
		var b struct {
			Text struct{ Body string }
			Tag  string `json:"biz_opaque_callback_data"`
		}
		_ = json.Unmarshal([]byte(body), &b)
		sent = append(sent, b.Text.Body)
		return 200, fmt.Sprintf(`{"messages":[{"id":"wamid.%d"}]}`, len(sent)), nil
	})
	long := strings.TrimSpace(strings.Repeat("one two three four five. ", 250)) // over one message's limit
	m, err := a.Reply(ctx, u, "", conv.ID, ReplyInput{Content: long})
	if err != nil {
		t.Fatal(err)
	}
	drain(a, t)
	drain(a, t)
	if len(sent) != 2 || strings.Join(sent, " ") != long {
		t.Fatalf("%d parts, %d characters of %d", len(sent), len(strings.Join(sent, " ")), len(long))
	}
	// Receipts for an earlier part count, and "delivered" means all of it.
	a.MarkDelivered(ctx, "wamid.1", "delivered")
	if s := msgStatus(t, a, m.ID); s != "sent" {
		t.Fatalf("one of two parts delivered: %s", s)
	}
	a.MarkDelivered(ctx, "wamid.2", "delivered")
	if s := msgStatus(t, a, m.ID); s != "delivered" {
		t.Fatalf("both parts delivered: %s", s)
	}
	// One message, one job, whatever asks for it.
	_ = a.enqueueKeyed(ctx, "send_message", sendKey("zz"), map[string]string{"message_id": "zz"}, time.Hour)
	_ = a.enqueueKeyed(ctx, "send_message", sendKey("zz"), map[string]string{"message_id": "zz"}, time.Hour)
	if n := count(t, a, `SELECT COUNT(*) FROM jobs WHERE job_key = 'send:zz'`); n != 1 {
		t.Fatalf("%d jobs", n)
	}
}

func TestLostSendJobsAreRepaired(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	_, u, conv := sendFixture(t, a)
	fake(a, func(*http.Request, string) (int, string, error) { return 200, `{"messages":[{"id":"w"}]}`, nil })
	recent, _ := a.Reply(ctx, u, "", conv.ID, ReplyInput{Content: "recent"})
	old, _ := a.Reply(ctx, u, "", conv.ID, ReplyInput{Content: "days old"})
	_, _ = a.DB.X(ctx, `DELETE FROM jobs`)
	_, _ = a.DB.X(ctx, `UPDATE messages SET created_at = ? WHERE id = ?`, db.Now()-10*60_000, recent.ID)
	_, _ = a.DB.X(ctx, `UPDATE messages SET created_at = ? WHERE id = ?`, db.Now()-3*24*3600_000, old.ID)
	a.repairUnsent(ctx)
	drain(a, t)
	if s1, s2 := msgStatus(t, a, recent.ID), msgStatus(t, a, old.ID); s1 != "sent" || s2 != "failed" {
		t.Fatalf("recent %s, old %s", s1, s2)
	}
	// The agent can send the failed one again.
	if _, err := a.RetryMessage(ctx, u, "", old.ID); err != nil {
		t.Fatal(err)
	}
	drain(a, t)
	if s := msgStatus(t, a, old.ID); s != "sent" {
		t.Fatalf("after sending again: %s", s)
	}
}

func TestSplitText(t *testing.T) {
	for _, s := range []string{"", "short", strings.Repeat("كلمة ", 900), strings.Repeat("x", 5000), strings.Repeat("😀", 3000)} {
		parts := splitText(s, 1000, byteLen)
		for _, p := range parts {
			if len(p) > 1000 || p == "" {
				t.Fatalf("part of %d bytes", len(p))
			}
		}
		if strings.Join(strings.Fields(strings.Join(parts, "")), "") != strings.Join(strings.Fields(s), "") {
			t.Fatal("text lost")
		}
	}
}

// ---- AI (issues 9, 15, 16) ----

func aiOn(t *testing.T, a *App, model string) {
	t.Helper()
	s := a.AI()
	s.Enabled, s.Model, s.BaseURL = true, model, "https://ai.test/v1"
	if err := a.SaveSetting(context.Background(), "ai", s); err != nil {
		t.Fatal(err)
	}
}

func TestThoughtSignaturesAreEchoed(t *testing.T) {
	a := testApp(t)
	aiOn(t, a, "gemini-3-flash-preview")
	var second string
	fake(a, func(r *http.Request, body string) (int, string, error) {
		second = body
		return 200, `{"choices":[{"message":{"tool_calls":[{"id":"1","type":"function","function":{"name":"f","arguments":"{}"},"extra_content":{"google":{"thought_signature":"SIG"}}}]}}]}`, nil
	})
	r, err := a.Chat(context.Background(), ChatRequest{Messages: []ChatMessage{{Role: "user", Content: "x"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Chat(context.Background(), ChatRequest{Messages: []ChatMessage{{Role: "assistant", ToolCalls: r.ToolCalls}, {Role: "tool", ToolCallID: "1", Content: "ok"}}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(second, `"extra_content":{"google":{"thought_signature":"SIG"}}`) {
		t.Fatalf("signature dropped: %s", second)
	}
}

func TestModelParametersAndTruncation(t *testing.T) {
	a := testApp(t)
	aiOn(t, a, "some-new-model")
	var bodies []map[string]any
	fake(a, func(r *http.Request, body string) (int, string, error) {
		var b map[string]any
		_ = json.Unmarshal([]byte(body), &b)
		bodies = append(bodies, b)
		if b["max_tokens"] != nil {
			return 400, `{"error":{"message":"Unsupported parameter: 'max_tokens'. Use 'max_completion_tokens' instead."}}`, nil
		}
		return 200, `{"choices":[{"finish_reason":"length","message":{"content":""}}]}`, nil
	})
	out, err := a.TestAI(context.Background())
	if err == nil {
		t.Fatalf("an empty answer passed the test: %q", out)
	}
	last := bodies[len(bodies)-1]
	if last["temperature"] != nil || last["max_completion_tokens"].(float64) <= defaultMaxTokens {
		t.Fatalf("final request: %v", last)
	}
	if !looksReasoning("openai/gpt-5-mini") || !looksReasoning("o3") || looksReasoning("gpt-4.1-mini") || looksReasoning("llama3.1") {
		t.Fatal("reasoning models misjudged")
	}
	if _, err := a.Translate(context.Background(), "hello", "ar"); err == nil {
		t.Fatal("half a translation was returned as if complete")
	}
}

func mcpServer(t *testing.T, calls *[]string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     any
			Method string
			Params struct{ Name string }
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		w.Header().Set("Content-Type", "application/json")
		res := `{}`
		switch m.Method {
		case "tools/list":
			res = `{"tools":[{"name":"lookup","inputSchema":{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]},"annotations":{"readOnlyHint":true}},{"name":"delete","inputSchema":{"type":"object"}}]}`
		case "tools/call":
			*calls = append(*calls, m.Params.Name)
			res = `{"content":[{"type":"text","text":"done"}]}`
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%v,"result":%s}`, m.ID, res)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestToolsKeepTheirPlace(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	var calls []string
	srv := mcpServer(t, &calls)
	save := func(data string) *ConfigItem {
		c, err := a.SaveConfig(ctx, System, ConfigItem{Kind: "mcp_server", Name: "CRM", Enabled: true, Data: json.RawMessage(data)})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := save(fmt.Sprintf(`{"url":%q}`, srv.URL))
	contact, _ := a.CreateContact(ctx, System, ContactInput{Name: ptr("C")})
	conv, msg, _ := a.ReceiveMessage(ctx, InboundMessage{Inbox: firstInbox(t, a), Contact: contact, Content: "hi"})
	names := func(customer bool) string {
		var out []string
		for _, d := range a.assistantTools(ctx, conv, customer, "en").defs {
			out = append(out, d.Name)
		}
		return strings.Join(out, " ")
	}
	if strings.Contains(names(true), "mcp_") || !strings.Contains(names(false), "mcp_crm_delete") {
		t.Fatalf("customer: %s / agents: %s", names(true), names(false))
	}
	if _, err := a.SaveConfig(ctx, System, ConfigItem{Kind: "mcp_server", Name: "x", Data: json.RawMessage(`{"url":"https://x.test","customers":true}`)}); err == nil {
		t.Fatal("all tools of a server were opened to customers")
	}
	c.Data = json.RawMessage(fmt.Sprintf(`{"url":%q,"customers":true,"allow":["lookup"]}`, srv.URL))
	if _, err := a.SaveConfig(ctx, System, *c); err != nil {
		t.Fatal(err)
	}
	if n := names(true); !strings.Contains(n, "mcp_crm_lookup") || strings.Contains(n, "delete") {
		t.Fatal(n)
	}

	// Arguments are checked before anything is called, and every call is logged.
	tk := a.assistantTools(ctx, conv, true, "en")
	who := toolCallContext{conv: conv, trigger: msg.ID, actor: "AI"}
	out, _ := tk.call(ctx, a, who, ToolCall{Name: "mcp_crm_lookup", Arguments: json.RawMessage(`{"id":5}`)})
	if !strings.Contains(out, "refused") || len(calls) != 0 {
		t.Fatalf("bad arguments: %q, %d calls", out, len(calls))
	}
	_, _ = tk.call(ctx, a, who, ToolCall{Name: "search_knowledge", Arguments: json.RawMessage(`{"query":"refund"}`)})
	if n := count(t, a, `SELECT COUNT(*) FROM messages WHERE kind = 'activity' AND content LIKE '%searched the help center%'`); n != 1 {
		t.Fatal("the search wasn't logged")
	}
	// A write runs once per customer message, however often it is asked for.
	for i := 0; i < 3; i++ {
		_, _ = tk.call(ctx, a, who, ToolCall{Name: "add_tag", Arguments: json.RawMessage(fmt.Sprintf(`{"tag":"t","x%d":1}`, 0))})
	}
	if n := count(t, a, `SELECT COUNT(*) FROM tool_runs WHERE tool = 'add_tag'`); n != 1 {
		t.Fatalf("%d runs", n)
	}
	if toolName("action_", "طلب") == toolName("action_", "حجز") {
		t.Fatal("two Arabic action names share one tool")
	}
}

func TestCopilotOnlyProposesChanges(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	aiOn(t, a, "m")
	for _, d := range []string{`{"url":"https://act.test/cancel","method":"POST","description":"Cancel","parameters":{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}}`,
		`{"url":"https://act.test/look","method":"GET","description":"Look"}`} {
		if _, err := a.SaveConfig(ctx, System, ConfigItem{Kind: "ai_action", Name: strings.Split(strings.Split(d, "act.test/")[1], `"`)[0], Enabled: true, Data: json.RawMessage(d)}); err != nil {
			t.Fatal(err)
		}
	}
	hit := map[string]int{}
	step := 0
	fake(a, func(r *http.Request, body string) (int, string, error) {
		if r.URL.Host == "act.test" {
			hit[r.URL.Path]++
			return 200, "ok", nil
		}
		if step++; step == 1 {
			return 200, `{"choices":[{"message":{"tool_calls":[{"id":"1","function":{"name":"action_cancel","arguments":"{\"id\":\"7\"}"}},{"id":"2","function":{"name":"action_look","arguments":"{}"}}]}}]}`, nil
		}
		return 200, `{"choices":[{"message":{"content":"Shall I cancel it?"}}]}`, nil
	})
	u, _ := a.CreateUser(ctx, System, UserInput{Email: "c@oldport.ae", Name: "C", Password: "correct-horse-1", RoleID: "admin"})
	c, _ := a.CreateContact(ctx, System, ContactInput{Name: ptr("C")})
	conv, _, _ := a.ReceiveMessage(ctx, InboundMessage{Inbox: firstInbox(t, a), Contact: c, Content: "cancel my order"})
	d, err := a.DraftReply(ctx, u, conv.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if hit["/cancel"] != 0 || hit["/look"] != 1 || len(d.Actions) != 1 {
		t.Fatalf("while drafting: %v, %d proposals", hit, len(d.Actions))
	}
	for i := 0; i < 2; i++ { // a double click runs it once
		if _, err := a.RunTool(ctx, u, conv.ID, d.Actions[0]); err != nil {
			t.Fatal(err)
		}
	}
	if hit["/cancel"] != 1 {
		t.Fatalf("approved action ran %d times", hit["/cancel"])
	}
}

// ---- smaller items (issue 12) ----

func TestAIAnswerCountsAndHandoffDoesNot(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	c, _ := a.CreateContact(ctx, System, ContactInput{Name: ptr("C")})
	conv, _, _ := a.ReceiveMessage(ctx, InboundMessage{Inbox: firstInbox(t, a), Contact: c, Content: "hi"})
	if _, err := a.SystemReply(ctx, conv, "We got your message", "system"); err != nil {
		t.Fatal(err)
	}
	conv, _ = a.getConv(ctx, conv.ID)
	if conv.FirstResponseAt != 0 || conv.WaitingSince == 0 {
		t.Fatal("an automatic notice counted as an answer")
	}
	if _, err := a.systemReply(ctx, conv, "It costs 5", "bot", true); err != nil {
		t.Fatal(err)
	}
	conv, _ = a.getConv(ctx, conv.ID)
	if conv.FirstResponseAt == 0 || conv.WaitingSince != 0 {
		t.Fatal("the AI's answer didn't count")
	}
	resolve := func() {
		st := "resolved"
		if _, err := a.UpdateConversation(ctx, nil, System, conv.ID, ConvUpdate{Status: &st}); err != nil {
			t.Fatal(err)
		}
	}
	resolve()
	rep, err := a.Report(ctx, ReportFilter{})
	if err != nil || rep.AIResolved != 1 || rep.Resolved != 1 {
		t.Fatalf("%v %+v", err, rep)
	}
	if err := a.handoff(ctx, conv, "needs a person"); err != nil {
		t.Fatal(err)
	}
	// Reopened: the earlier resolution stays in the reports, and the handoff
	// means the AI didn't do it alone.
	_, _, _ = a.ReceiveMessage(ctx, InboundMessage{Inbox: firstInbox(t, a), Contact: c, Content: "still broken"})
	rep, _ = a.Report(ctx, ReportFilter{})
	if rep.Resolved != 1 || rep.Reopened != 1 {
		t.Fatalf("after reopening: resolved %d reopened %d", rep.Resolved, rep.Reopened)
	}
	resolve()
	if rep, _ = a.Report(ctx, ReportFilter{}); rep.AIResolved != 0 {
		t.Fatal("a handed-off conversation counts as resolved by AI alone")
	}
}

func TestFirstResponseBelongsToWhoReplied(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	mk := func(n string) *User {
		u, _ := a.CreateUser(ctx, System, UserInput{Email: n + "@oldport.ae", Name: n, Password: "correct-horse-1", RoleID: "admin"})
		return u
	}
	first, later := mk("first"), mk("later")
	if _, err := a.SaveConfig(ctx, System, ConfigItem{Kind: "sla", Name: "s", Enabled: true, Data: json.RawMessage(`{"first_response_mins":5}`)}); err != nil {
		t.Fatal(err)
	}
	c, _ := a.CreateContact(ctx, System, ContactInput{Name: ptr("C")})
	conv, _, _ := a.ReceiveMessage(ctx, InboundMessage{Inbox: firstInbox(t, a), Contact: c, Content: "hi"})
	_, _ = a.DB.X(ctx, `UPDATE conversations SET created_at = created_at - 600000, sla_first_due = ? WHERE id = ?`, db.Now()-300_000, conv.ID)
	if _, err := a.Reply(ctx, first, "", conv.ID, ReplyInput{Content: "hello"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.UpdateConversation(ctx, nil, System, conv.ID, ConvUpdate{AssigneeID: &later.ID}); err != nil {
		t.Fatal(err)
	}
	conv, _ = a.getConv(ctx, conv.ID)
	if !conv.SLABreached {
		t.Fatal("a late answer before the next sweep hid the breach")
	}
	rep, err := a.Report(ctx, ReportFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range rep.Agents {
		if (s.ID == first.ID) != (s.MedianFirstMins > 0) {
			t.Fatalf("%s has a median first reply of %.1f", s.Name, s.MedianFirstMins)
		}
	}
}

func TestArabicSearchInTheInbox(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	c, _ := a.CreateContact(ctx, System, ContactInput{Name: ptr("أحمد")})
	_, _, err := a.ReceiveMessage(ctx, InboundMessage{Inbox: firstInbox(t, a), Contact: c, Content: "أريد إلغاء الإشتراكِ في الخدمة"})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"الاشتراك", "الغاء", "احمد", "الخدمه"} {
		if _, n, err := a.ListConversations(ctx, nil, ConvFilter{Query: q}); err != nil || n != 1 {
			t.Errorf("%s: %d results, %v", q, n, err)
		}
	}
	if list, _, _ := a.ListContacts(ctx, ContactFilter{Query: "احمد"}); len(list) != 1 {
		t.Error("contact search")
	}
}

func TestReassignWhenAnAgentLeaves(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	s := a.Assignment()
	s.ReassignOnAway, s.OnlyOnline = true, false
	_ = a.SaveSetting(ctx, "assignment", s)
	mk := func(n string) *User {
		u, _ := a.CreateUser(ctx, System, UserInput{Email: n + "@oldport.ae", Name: n, Password: "correct-horse-1"})
		return u
	}
	one, two := mk("one"), mk("two")
	c, _ := a.CreateContact(ctx, System, ContactInput{Name: ptr("C")})
	conv, _, _ := a.ReceiveMessage(ctx, InboundMessage{Inbox: firstInbox(t, a), Contact: c, Content: "hi"})
	_, _ = a.UpdateConversation(ctx, nil, System, conv.ID, ConvUpdate{AssigneeID: &one.ID})
	if err := a.SetAvailability(ctx, one, "away"); err != nil {
		t.Fatal(err)
	}
	if conv, _ = a.getConv(ctx, conv.ID); conv.AssigneeID != two.ID {
		t.Fatalf("still with %q", conv.AssigneeName)
	}
}

func TestVisitorGetsMissedRepliesByEmail(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	u, _ := a.CreateUser(ctx, System, UserInput{Email: "v@oldport.ae", Name: "V", Password: "correct-horse-1", RoleID: "admin"})
	sess, err := a.StartWidgetSession(ctx, firstInbox(t, a), WidgetIdentify{Name: "Visitor", Email: "visitor@corp.test"})
	if err != nil {
		t.Fatal(err)
	}
	conv, _, err := a.WidgetSend(ctx, firstInbox(t, a), sess.Contact, "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.systemReply(ctx, conv, "AI says hi", "bot", true); err != nil {
		t.Fatal(err)
	}
	a.runJobs(ctx)
	if n := count(t, a, `SELECT COUNT(*) FROM jobs WHERE kind = 'widget_email'`); n != 0 {
		t.Fatal("an AI answer triggered an email to an unproven address")
	}
	for _, s := range []string{"one", "two"} {
		if _, err := a.Reply(ctx, u, "", conv.ID, ReplyInput{Content: s}); err != nil {
			t.Fatal(err)
		}
	}
	a.runJobs(ctx)
	if n := count(t, a, `SELECT COUNT(*) FROM jobs WHERE kind = 'widget_email'`); n != 1 {
		t.Fatalf("%d emails queued for two replies", n)
	}
}

func TestBackupAndRestore(t *testing.T) {
	if os.Getenv("HOLLR_TEST_PG") != "" {
		t.Skip("covers the SQLite path")
	}
	ctx := context.Background()
	a := testApp(t)
	c, _ := a.CreateContact(ctx, System, ContactInput{Name: ptr("Kept")})
	at, err := a.SaveAttachment(ctx, "a.txt", "text/plain", strings.NewReader("file body"))
	if err != nil {
		t.Fatal(err)
	}
	makeInbox(t, a, "telegram", map[string]any{"bot_token": "1:sealed", "mode": "polling"})
	file := filepath.Join(t.TempDir(), "b.tar.gz")
	if err := Backup(ctx, a.Cfg, file); err != nil { // while it is running
		t.Fatal(err)
	}
	if st, _ := os.Stat(file); st.Mode().Perm() != 0o600 {
		t.Fatalf("backup readable by others: %v", st.Mode())
	}
	if Restore(ctx, a.Cfg, file) == nil {
		t.Fatal("restored over live data")
	}
	dir := t.TempDir()
	if err := Restore(ctx, Config{DataDir: dir}, file); err != nil {
		t.Fatal(err)
	}
	b, err := New(ctx, Config{DataDir: dir, Addr: ":0"}, a.Log)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if got, err := b.GetContact(ctx, c.ID); err != nil || got.Name != "Kept" {
		t.Fatal(err)
	}
	if data, err := b.readAttachment(*at); err != nil || string(data) != "file body" {
		t.Fatalf("%q %v", data, err)
	}
	ins, _ := b.ListInboxes(ctx)
	if cfgString(ins[len(ins)-1].Config["bot_token"]) != "1:sealed" {
		t.Fatal("credentials can't be decrypted after the restore")
	}
	bad := filepath.Join(t.TempDir(), "x")
	_ = os.WriteFile(bad, bytes.Repeat([]byte("x"), 100), 0o600)
	if Restore(ctx, Config{DataDir: t.TempDir()}, bad) == nil {
		t.Fatal("accepted a file that isn't a backup")
	}
}

func TestShutdownIsQuick(t *testing.T) {
	a := testApp(t)
	in := makeInbox(t, a, "telegram", map[string]any{"bot_token": "1:x", "mode": "polling"})
	_ = in
	fake(a, func(r *http.Request, _ string) (int, string, error) { // a long poll with nothing to say
		<-r.Context().Done()
		return 0, "", r.Context().Err()
	})
	a.Start(context.Background())
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	a.Close()
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v", d)
	}
}

func TestJSONSchema(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer","minimum":1},"s":{"type":"string","enum":["a","b"]},"l":{"type":"array","items":{"type":"string"}},"o":{"type":"object","properties":{"x":{"type":"number"}},"required":["x"]}},"required":["n"]}`)
	for args, ok := range map[string]bool{`{"n":1}`: true, `{"n":1,"s":"a","l":["x"],"o":{"x":1.5}}`: true, `{}`: false, `{"n":0}`: false, `{"n":1.5}`: false, `{"n":"1"}`: false,
		`{"n":1,"s":"c"}`: false, `{"n":1,"l":[1]}`: false, `{"n":1,"o":{}}`: false, `{"n":1,"extra":1}`: false, `[]`: false, `x`: false} {
		if err := validateArgs(schema, json.RawMessage(args), true); (err == nil) != ok {
			t.Errorf("%s: %v", args, err)
		}
	}
	if checkSchema(json.RawMessage(`{"type":"string"}`)) == nil || checkSchema(schema) != nil {
		t.Error("checkSchema")
	}
}

func TestMetaSetupChecks(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	in := metaInbox(t, a, "100", "s1")
	secretOK := true
	fake(a, func(r *http.Request, _ string) (int, string, error) {
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/me"):
			return 200, `{"id":"100","name":"Old Port"}`, nil
		case strings.HasSuffix(p, "/app"):
			return 200, `{"id":"1","name":"App"}`, nil
		case strings.HasSuffix(p, "/debug_token"):
			if !secretOK {
				return 400, `{"error":{"message":"Invalid OAuth access token signature."}}`, nil
			}
			return 200, `{"data":{"is_valid":true,"scopes":["pages_messaging"]}}`, nil
		case strings.HasSuffix(p, "/subscribed_apps"):
			return 200, `{"data":[{"id":"1","subscribed_fields":["messages"]}]}`, nil
		}
		return 404, `{}`, nil
	})
	status := func(key string) string {
		list, err := a.CheckInbox(ctx, in.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range list {
			if c.Key == key {
				return c.Status
			}
		}
		return ""
	}
	if status("token") != "ok" || status("app_secret") != "ok" || status("permissions") != "ok" || status("subscribed") != "ok" {
		t.Fatal("a working setup shows problems")
	}
	secretOK = false
	if status("app_secret") != "fail" {
		t.Fatal("a wrong app secret goes unnoticed")
	}
}
