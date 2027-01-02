package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aijacob/hollr/internal/core"
)

// Regression tests from the January 2027 audit, over HTTP.

func (e *env) login(email string) *http.Cookie {
	e.t.Helper()
	code, _, raw, res := e.do("POST", "/api/auth/login", "", map[string]any{"email": email, "password": "correct-horse-9"})
	if code != 200 {
		e.t.Fatalf("login: %d %s", code, raw)
	}
	for _, c := range res.Cookies() {
		if c.Name == sessionCookie {
			return c
		}
	}
	e.t.Fatal("no session cookie")
	return nil
}

func TestFreshInstallHasNoNullLists(t *testing.T) {
	e := newEnv(t)
	code, _, raw, res := e.do("POST", "/api/setup", "", map[string]any{"token": e.app.SetupToken(), "workspace": "Old Port", "name": "A", "email": "a@oldport.ae", "password": "correct-horse-9"})
	if code != 200 && code != 201 {
		t.Fatalf("setup: %d %s", code, raw)
	}
	me := res.Cookies()[0]
	inboxes, _ := e.app.ListInboxes(e.ctx)
	for _, in := range inboxes {
		_ = e.app.DeleteInbox(e.ctx, core.System, in.ID)
	}
	_, boot, _, _ := e.do("GET", "/api/bootstrap", "", nil, me)
	for _, k := range []string{"users", "teams", "roles", "inboxes", "statuses", "attributes", "hours", "tags", "permissions", "channels", "webhook_events"} {
		if _, ok := boot[k].([]any); !ok {
			t.Errorf("bootstrap %s: %v", k, boot[k])
		}
	}
	c, _ := e.app.CreateContact(e.ctx, core.System, core.ContactInput{Name: ptrTo("C")})
	for _, p := range []string{"/api/teams", "/api/users", "/api/roles", "/api/inboxes", "/api/tags", "/api/macros", "/api/me/api-keys", "/api/api-keys", "/api/audit",
		"/api/config/automation", "/api/config/macro", "/api/config/webhook", "/api/config/mcp_server", "/api/hc/articles", "/api/hc/collections",
		"/api/contacts/" + c.ID + "/conversations", "/api/contacts/" + c.ID + "/duplicates"} {
		if code, _, raw, _ := e.do("GET", p, "", nil, me); code != 200 || !bytes.HasPrefix(raw, []byte("[")) {
			t.Errorf("%s: %d %s", p, code, raw)
		}
	}
	for _, p := range []string{"/api/conversations", "/api/contacts?q=nobody", "/api/reports", "/api/search?q=zz", "/api/notifications"} {
		if code, _, raw, _ := e.do("GET", p, "", nil, me); code != 200 || bytes.Contains(raw, []byte(":null")) {
			t.Errorf("%s: %d %s", p, code, raw)
		}
	}
}

func ptrTo[T any](v T) *T { return &v }

func TestSetupOverHTTP(t *testing.T) {
	e := newEnv(t)
	body := map[string]any{"workspace": "W", "name": "E", "email": "e@x.test", "password": "correct-horse-9"}
	for _, tok := range []any{nil, "", "guess"} {
		body["token"] = tok
		if code, _, _, _ := e.do("POST", "/api/setup", "", body); code != 422 {
			t.Errorf("token %v: %d", tok, code)
		}
	}
	if _, _, raw, _ := e.do("GET", "/api/setup", "", nil); bytes.Contains(raw, []byte(e.app.SetupToken())) {
		t.Fatal("the setup code is public")
	}
}

func TestChangesToSignInNeedThePassword(t *testing.T) {
	e := newEnv(t)
	e.user("a@oldport.ae", "admin")
	me := e.login("a@oldport.ae")
	for _, p := range []string{"/api/me/api-keys", "/api/me/2fa/setup", "/api/me/2fa/disable"} {
		if code, _, _, _ := e.do("POST", p, "", map[string]any{"name": "k", "password": "wrong-password"}, me); code != 422 {
			t.Errorf("%s with a wrong password: %d", p, code)
		}
	}
	code, k, raw, _ := e.do("POST", "/api/me/api-keys", "", map[string]any{"name": "k", "password": "correct-horse-9", "permissions": []string{"reports:read"}, "expires_days": 30}, me)
	if code != 201 || k["expires_at"].(float64) == 0 {
		t.Fatalf("%d %s", code, raw)
	}
	key := k["key"].(string)
	if code, _, _, _ := e.do("GET", "/api/reports", key, nil); code != 200 {
		t.Errorf("allowed call: %d", code)
	}
	if code, _, _, _ := e.do("GET", "/api/settings/ai", key, nil); code != 403 {
		t.Errorf("a limited key reached the AI settings: %d", code)
	}
	// The password form sends current_password.
	if code, _, raw, _ := e.do("PATCH", "/api/me", "", map[string]any{"password": "another-horse-9", "current_password": "correct-horse-9"}, me); code != 200 {
		t.Errorf("changing the password: %d %s", code, raw)
	}
}

func TestChangingTheLanguageKeepsTheAvatar(t *testing.T) {
	e := newEnv(t)
	_, key := e.user("a@oldport.ae", "admin")
	e.do("PATCH", "/api/me", key, map[string]any{"avatar": "https://oldport.test/a.png"})
	_, m, _, _ := e.do("PATCH", "/api/me", key, map[string]any{"locale": "ar"})
	if m["avatar"] != "https://oldport.test/a.png" || m["locale"] != "ar" {
		t.Fatalf("%v", m)
	}
}

func TestRolesKeepToTheirArea(t *testing.T) {
	e := newEnv(t)
	sales, hr := e.team("Sales"), e.team("HR")
	role := func(name string, perms ...string) string {
		r, err := e.app.SaveRole(e.ctx, core.System, core.Role{Name: name, Permissions: perms})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	usersRole := role("People", "settings:users", "conversations:read_team", "conversations:reply")
	mgr, key := e.user("m@oldport.ae", usersRole, sales)
	// Managing agents isn't a way into other teams' conversations.
	if code, _, _, _ := e.do("PATCH", "/api/users/"+mgr.ID, key, map[string]any{"name": "M", "email": "m@oldport.ae", "role_id": usersRole, "team_ids": []string{sales, hr}}); code != 422 && code != 403 {
		t.Errorf("joined another team through the agents page: %d", code)
	}
	_, teamKey := e.user("t@oldport.ae", role("Teams", "settings:teams"), sales)
	if code, _, _, _ := e.do("PUT", "/api/teams/"+hr, teamKey, map[string]any{"name": "HR", "member_ids": []string{mgr.ID}}); code != 422 && code != 403 {
		t.Errorf("changed a team they aren't in: %d", code)
	}

	// Contacts: editing needs to see all of their conversations.
	conv := e.conv("v1", "private matter")
	e.set(conv.ID, core.ConvUpdate{TeamID: &hr})
	_, cKey := e.user("c@oldport.ae", role("Contacts", "contacts:read", "contacts:write", "contacts:delete", "conversations:read_team"), sales)
	path := "/api/contacts/" + conv.Contact.ID
	if code, _, _, _ := e.do("PATCH", path, cKey, map[string]any{"email": "eve@evil.test"}); code < 400 {
		t.Errorf("edited a hidden conversation's contact: %d", code)
	}
	if code, _, _, _ := e.do("DELETE", path, cKey, nil); code < 400 {
		t.Errorf("deleted it: %d", code)
	}

	// Help center drafts are for writers.
	a, err := e.app.SaveArticle(e.ctx, core.System, core.Article{Title: "Secret launch", Body: "soon", Locale: "en", Status: "draft"})
	if err != nil {
		t.Fatal(err)
	}
	if code, _, raw, _ := e.do("GET", "/api/hc/articles/"+a.ID, cKey, nil); code != 404 {
		t.Errorf("draft: %d %s", code, raw)
	}
	if _, _, raw, _ := e.do("GET", "/api/hc/articles", cKey, nil); strings.Contains(string(raw), "Secret launch") {
		t.Error("draft listed")
	}

	// Inbox managers don't get to point email or sign-in links elsewhere.
	_, gKey := e.user("g@oldport.ae", role("General", "settings:general"))
	_, g, _, _ := e.do("GET", "/api/settings/general", gKey, nil)
	g["base_url"] = "https://evil.test"
	if code, _, _, _ := e.do("PUT", "/api/settings/general", gKey, g); code < 400 {
		t.Error("changed the public URL")
	}
	if code, _, _, _ := e.do("PUT", "/api/settings/smtp", gKey, map[string]any{"host": "smtp.evil.test"}); code < 400 {
		t.Error("changed email delivery")
	}
}

func TestPersonalMacrosStayOutOfTheAdminList(t *testing.T) {
	e := newEnv(t)
	owner, _ := e.user("o@oldport.ae", "agent")
	if _, err := e.app.SaveConfig(e.ctx, core.System, core.ConfigItem{Kind: "macro", Name: "Mine", Enabled: true,
		Data: json.RawMessage(`{"content":"salary note","visibility":"user","user_id":"` + owner.ID + `"}`)}); err != nil {
		t.Fatal(err)
	}
	_, key := e.user("x@oldport.ae", "admin")
	if _, _, raw, _ := e.do("GET", "/api/config/macro", key, nil); strings.Contains(string(raw), "salary note") {
		t.Fatal("a colleague's personal macro is listed")
	}
}

func TestForwardedAddressesNeedATrustedProxy(t *testing.T) {
	e := newEnv(t)
	proxies, _ := ParseTrustedProxies("private")
	get := func(s *Server, remote, xff string) string {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		r.Header.Set("X-Forwarded-For", xff)
		return s.findClient(r).ip
	}
	none, private := New(e.app, Options{}), New(e.app, Options{TrustedProxies: proxies})
	if got := get(none, "172.17.0.1:1", "203.0.113.5"); got != "172.17.0.1" {
		t.Errorf("undeclared private hop believed: %s", got)
	}
	if got := get(private, "172.17.0.1:1", "203.0.113.5"); got != "203.0.113.5" {
		t.Errorf("declared proxy ignored: %s", got)
	}
	if got := get(private, "172.17.0.1:1", "203.0.113.5, 198.51.100.1"); got != "198.51.100.1" {
		t.Errorf("client-supplied hop believed: %s", got)
	}
	// Making up addresses behind such a hop doesn't get around the limits.
	l := newRateLimiter(60, 20)
	passed := 0
	h := none.resolveClient(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if limitClient(l, r) {
			passed++
		}
	}))
	for i := 0; i < 2000; i++ {
		r := httptest.NewRequest("POST", "/", nil)
		r.RemoteAddr = "172.17.0.1:1"
		r.Header.Set("X-Forwarded-For", fmt.Sprintf("203.%d.%d.1", i/250, i%250))
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	if passed > 260 {
		t.Errorf("%d of 2000 requests from made-up addresses passed", passed)
	}
}

func TestErrorsCanBeTranslated(t *testing.T) {
	e := newEnv(t)
	_, key := e.user("a@oldport.ae", "admin")
	_, m, _, _ := e.do("POST", "/api/config/webhook", key, map[string]any{"name": "w", "data": map[string]any{"url": "http://x.test"}})
	if m["error"] != "The webhook URL must use https://" || m["error_key"] != "%s must use https://" || m["error_args"].([]any)[0] != "The webhook URL" {
		t.Fatalf("%v", m)
	}
}

func TestMetaProblemsShowInLogAndInbox(t *testing.T) {
	var buf bytes.Buffer
	e := newEnv(t)
	e.app.Log = slog.New(slog.NewTextHandler(&buf, nil))
	s := New(e.app, Options{LogRequests: true})
	in, err := e.app.SaveInbox(e.ctx, core.System, core.Inbox{Name: "P", Channel: "messenger", Config: map[string]any{"page_id": "1", "page_access_token": "SECRETTOKEN", "app_secret": "s"}})
	if in == nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/webhooks/meta", "/webhooks/messenger/" + in.ID} {
		r := httptest.NewRequest("POST", p, strings.NewReader(`{"object":"page","entry":[{"id":"1"}]}`))
		r.Header.Set("X-Hub-Signature-256", "sha256=00")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 401 && w.Code != 404 { // the inbox is off
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	if out := buf.String(); !strings.Contains(out, "signature") || !strings.Contains(out, "path=/webhooks/meta") || strings.Contains(out, "SECRETTOKEN") {
		t.Fatalf("log:\n%s", out)
	}
}
