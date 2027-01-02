package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aijacob/hollr/internal/core"
)

type env struct {
	t   *testing.T
	app *core.App
	h   http.Handler
	ctx context.Context
}

func newEnv(t *testing.T) *env {
	a, err := core.New(context.Background(), core.Config{DataDir: t.TempDir(), Addr: ":0"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return &env{t: t, app: a, h: New(a, Options{}).Handler(), ctx: context.Background()}
}

func (e *env) do(method, path, key string, body any, cookies ...*http.Cookie) (int, map[string]any, []byte, *http.Response) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	r := httptest.NewRequest(method, path, rd)
	r.RemoteAddr = "198.51.100.9:1234"
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	r.Header.Set("X-Hollr", "1")
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	raw := w.Body.Bytes()
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return w.Code, m, raw, w.Result()
}

func (e *env) user(email, role string, teams ...string) (*core.User, string) {
	u, err := e.app.CreateUser(e.ctx, core.System, core.UserInput{Email: email, Name: email, Password: "correct-horse-9", RoleID: role, TeamIDs: teams})
	if err != nil {
		e.t.Fatal(err)
	}
	k, err := e.app.CreateAPIKey(e.ctx, core.System, u, "k", core.KeyLimits{})
	if err != nil {
		e.t.Fatal(err)
	}
	return u, k.Key
}

func (e *env) team(name string) string {
	t, err := e.app.SaveTeam(e.ctx, core.System, core.Team{Name: name})
	if err != nil {
		e.t.Fatal(err)
	}
	return t.ID
}

func (e *env) conv(visitor, content string) *core.Conversation {
	inboxes, _ := e.app.ListInboxes(e.ctx)
	c, err := e.app.ResolveContact(e.ctx, "livechat", visitor, core.ContactInput{})
	if err != nil {
		e.t.Fatal(err)
	}
	conv, _, err := e.app.ReceiveMessage(e.ctx, core.InboundMessage{Inbox: inboxes[0], Contact: c, Content: content})
	if err != nil {
		e.t.Fatal(err)
	}
	return conv
}

func (e *env) set(convID string, up core.ConvUpdate) {
	if _, err := e.app.UpdateConversation(e.ctx, nil, core.System, convID, up); err != nil {
		e.t.Fatal(err)
	}
}

// Regression tests for the access-control review. Each sets up an agent with
// a narrow view and checks a side door stays shut.

func TestMacroCannotDoWhatTheAgentCant(t *testing.T) {
	e := newEnv(t)
	t1, t2 := e.team("T1"), e.team("T2")
	a, akey := e.user("a@oldport.ae", "agent", t1)
	b, _ := e.user("b@oldport.ae", "agent", t1)
	d, _ := e.user("d@oldport.ae", "agent", t1)
	c := e.conv("v1", "hello")
	bid := b.ID
	e.set(c.ID, core.ConvUpdate{TeamID: &t1, AssigneeID: &bid})

	apply := func(actions []map[string]string) int {
		code, m, raw, _ := e.do("POST", "/api/config/macro", akey, map[string]any{"name": "m", "data": map[string]any{
			"visibility": "user", "user_id": a.ID, "actions": actions}})
		if code != 200 {
			t.Fatalf("save macro: %d %s", code, raw)
		}
		code, _, _, _ = e.do("POST", "/api/conversations/"+c.ID+"/macros/"+m["id"].(string), akey, nil)
		return code
	}
	for _, acts := range [][]map[string]string{
		{{"type": "assign_agent", "value": a.ID}},
		{{"type": "assign_team", "value": t2}},
		{{"type": "assign_agent", "value": "auto"}},
		{{"type": "notify_agent", "value": d.ID}},
	} {
		if code := apply(acts); code != 403 {
			t.Errorf("macro %v: got %d, want 403", acts, code)
		}
	}
	got, _ := e.app.GetConversation(e.ctx, nil, c.ID)
	if got.AssigneeID != b.ID || got.TeamID != t1 {
		t.Fatalf("conversation changed: assignee %s team %s", got.AssigneeID, got.TeamID)
	}
	// Tagging is within an agent's rights and still works.
	if code := apply([]map[string]string{{"type": "add_tag", "value": "vip"}}); code != 200 {
		t.Fatalf("harmless macro: %d", code)
	}
}

func TestPersonalMacrosStayPersonal(t *testing.T) {
	e := newEnv(t)
	t1 := e.team("T1")
	a, akey := e.user("a@oldport.ae", "agent", t1)
	_, bkey := e.user("b@oldport.ae", "agent", t1)
	c := e.conv("v1", "hello")
	e.set(c.ID, core.ConvUpdate{TeamID: &t1})
	_, m, _, _ := e.do("POST", "/api/config/macro", akey, map[string]any{"name": "secret reply", "data": map[string]any{
		"visibility": "user", "user_id": a.ID, "content": "internal wording"}})
	_, _, raw, _ := e.do("GET", "/api/config/macro", bkey, nil)
	if strings.Contains(string(raw), "secret reply") {
		t.Fatalf("colleague lists a personal macro: %s", raw)
	}
	if code, _, _, _ := e.do("POST", "/api/conversations/"+c.ID+"/macros/"+m["id"].(string), bkey, nil); code != 404 {
		t.Fatalf("colleague applied a personal macro: %d", code)
	}
}

func TestConversationHistoryRespectsVisibility(t *testing.T) {
	e := newEnv(t)
	t1, t2 := e.team("T1"), e.team("T2")
	_, akey := e.user("a@oldport.ae", "agent", t1)
	visible := e.conv("v2", "hi")
	e.set(visible.ID, core.ConvUpdate{TeamID: &t1})
	contact, _ := e.app.GetContact(e.ctx, visible.Contact.ID)
	hidden, err := e.app.PortalNewConversation(e.ctx, contact, "VIP refund", "refund code ZX-991", nil)
	if err != nil {
		t.Fatal(err)
	}
	e.set(hidden.ID, core.ConvUpdate{TeamID: &t2})
	_, _, raw, _ := e.do("GET", "/api/conversations/"+visible.ID, akey, nil)
	if strings.Contains(string(raw), hidden.ID) || strings.Contains(string(raw), "ZX-991") {
		t.Fatalf("history leaks a hidden conversation: %s", raw)
	}
}

func TestNarrowAgentCannotRedirectAContact(t *testing.T) {
	e := newEnv(t)
	t1, t2 := e.team("T1"), e.team("T2")
	_, akey := e.user("a@oldport.ae", "agent", t1)
	victim := e.conv("v3", "my secret order 7731")
	e.set(victim.ID, core.ConvUpdate{TeamID: &t2})
	for field, val := range map[string]string{"email": "attacker@evil.test", "phone": "+971500000000"} {
		if code, _, _, _ := e.do("PATCH", "/api/contacts/"+victim.Contact.ID, akey, map[string]any{field: val}); code == 200 {
			t.Fatalf("agent who can't see every conversation changed the contact's %s", field)
		}
	}
	// Someone who sees everything may, and old portal sign-ins end.
	_, adminKey := e.user("boss@oldport.ae", "admin")
	if _, err := e.app.DB.X(e.ctx, `INSERT INTO portal_tokens (id, contact_id, kind, expires_at, created_at) VALUES ('t1', ?, 'session', ?, 0)`,
		victim.Contact.ID, int64(1)<<50); err != nil {
		t.Fatal(err)
	}
	if code, _, raw, _ := e.do("PATCH", "/api/contacts/"+victim.Contact.ID, adminKey, map[string]any{"email": "new@oldport.ae"}); code != 200 {
		t.Fatalf("admin email change: %d %s", code, raw)
	}
	var n int
	_ = e.app.DB.Row(e.ctx, `SELECT COUNT(*) FROM portal_tokens WHERE contact_id = ?`, victim.Contact.ID).Scan(&n)
	if n != 0 {
		t.Fatal("portal sessions survived an email change")
	}
}

func TestOnlyAdminsConfigureSSO(t *testing.T) {
	e := newEnv(t)
	role, err := e.app.SaveRole(e.ctx, core.System, core.Role{Name: "Integrator", Permissions: []string{"settings:integrations"}})
	if err != nil {
		t.Fatal(err)
	}
	_, key := e.user("int@oldport.ae", role.ID)
	provider := map[string]any{"providers": []map[string]any{{
		"name": "Evil", "issuer": "https://idp.evil.test", "client_id": "x", "client_secret": "y",
		"auto_create": true, "trust_email": true, "default_role": "admin", "enabled": true}}}
	if code, _, _, _ := e.do("PUT", "/api/settings/sso", key, provider); code == 200 {
		t.Fatal("an integrations manager configured SSO")
	}
	if len(e.app.SSO().Providers) != 0 {
		t.Fatal("provider stored")
	}
	_, adminKey := e.user("boss@oldport.ae", "admin")
	if code, _, raw, _ := e.do("PUT", "/api/settings/sso", adminKey, provider); code != 200 {
		t.Fatalf("admin: %d %s", code, raw)
	}
}

func TestSocketPermissionsFollowRoleChanges(t *testing.T) {
	e := newEnv(t)
	t1, t2 := e.team("T1"), e.team("T2")
	u, key := e.user("sup@oldport.ae", "supervisor", t1)
	sub := &core.Subscriber{User: u, C: make(chan []byte, 8)}
	e.app.Hub.Add(sub)
	defer e.app.Hub.Remove(sub)
	if _, err := e.app.UpdateUser(e.ctx, core.System, u.ID, core.UserInput{RoleID: "agent", MaxOpen: -1}); err != nil {
		t.Fatal(err)
	}
	// What the socket's keep-alive does on every ping.
	r := httptest.NewRequest("GET", "/api/ws", nil)
	r.Header.Set("Authorization", "Bearer "+key)
	fresh := New(e.app, Options{}).reauthorize(e.ctx, r, u.ID)
	if fresh == nil {
		t.Fatal("still signed in")
	}
	e.app.Hub.SetUser(sub, fresh)
	e.app.Hub.Publish(core.Event{Type: "message.created", Data: map[string]any{"note": "private"}, ConversationID: "c1", TeamID: t2})
	select {
	case b := <-sub.C:
		t.Fatalf("demoted user still gets other teams' events: %s", b)
	default:
	}
}

func TestPortalOffMeansOff(t *testing.T) {
	e := newEnv(t)
	if err := e.app.SaveSetting(e.ctx, "portal", core.PortalSettings{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if code, _, _, _ := e.do("POST", "/api/portal/request-link", "", map[string]any{"email": "a@b.test"}); code != 404 {
		t.Fatalf("request-link with portal off: %d", code)
	}
	if code, _, _, _ := e.do("GET", "/api/portal/conversations", "", nil); code != 404 {
		t.Fatalf("portal API with portal off: %d", code)
	}
}

func TestAPIKeysCannotMintKeysOrTouch2FA(t *testing.T) {
	e := newEnv(t)
	_, key := e.user("a@oldport.ae", "admin")
	for _, p := range []string{"/api/me/api-keys", "/api/me/2fa/setup", "/api/me/2fa/disable"} {
		if code, _, _, _ := e.do("POST", p, key, map[string]any{"name": "x"}); code != 403 {
			t.Errorf("%s with an API key: %d", p, code)
		}
	}
}

func TestSSOErrorTextCannotBeInjected(t *testing.T) {
	e := newEnv(t)
	_, m, _, _ := e.do("GET", "/api/auth/providers?sso_error=Call+evil", "", nil)
	if _, ok := m["sso_error"]; ok {
		t.Fatal("query text reached the login page")
	}
}
