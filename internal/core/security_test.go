package core

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func sign(secret, msg string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(msg))
	return hex.EncodeToString(m.Sum(nil))
}

func TestTOTPCodeCannotBeReplayed(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	u, err := a.CreateUser(ctx, System, UserInput{Email: "sara@oldport.ae", Name: "Sara", Password: "correct-horse-1"})
	if err != nil {
		t.Fatal(err)
	}
	secret, _, _, err := a.TOTPSetup(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	u, _ = a.GetUser(ctx, u.ID)
	spent := totpCode(secret, time.Now())
	if err := a.TOTPEnable(ctx, u, spent, ""); err != nil {
		t.Fatalf("enable: %v", err)
	}
	res, err := a.Login(ctx, "sara@oldport.ae", "correct-horse-1", "203.0.113.9", "test")
	if err != nil || !res.NeedsTOTP {
		t.Fatalf("login: %v", err)
	}
	// The code used to enable 2FA was spent; reusing it must fail. Signing in
	// takes a while, so a code made now could already be the next one.
	if _, err := a.VerifyTOTP(ctx, res.Token, spent, "203.0.113.9"); err == nil {
		t.Fatal("a spent TOTP code was accepted again")
	}
	// The next step's code is fresh and works once.
	next := totpCode(secret, time.Now().Add(30*time.Second))
	if _, err := a.VerifyTOTP(ctx, res.Token, next, "203.0.113.9"); err != nil {
		t.Fatalf("fresh code rejected: %v", err)
	}
	res2, _ := a.Login(ctx, "sara@oldport.ae", "correct-horse-1", "203.0.113.9", "test")
	if _, err := a.VerifyTOTP(ctx, res2.Token, next, "203.0.113.9"); err == nil {
		t.Fatal("replayed code accepted on a second session")
	}
}

func TestCheckPasswordCreatesNoSession(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	u, _ := a.CreateUser(ctx, System, UserInput{Email: "omar@oldport.ae", Name: "Omar", Password: "correct-horse-2"})
	var before, after int
	_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM sessions`).Scan(&before)
	if err := a.CheckPassword(ctx, u, "correct-horse-2"); err != nil {
		t.Fatal(err)
	}
	if err := a.CheckPassword(ctx, u, "wrong-password"); err == nil {
		t.Fatal("wrong password accepted")
	}
	_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM sessions`).Scan(&after)
	if after != before {
		t.Fatalf("password check created %d session(s)", after-before)
	}
}

func TestNoPrivilegeEscalation(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	lead, err := a.SaveRole(ctx, System, Role{Name: "Team lead", Permissions: []string{"settings:users", "settings:roles", "conversations:read_all"}})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := a.CreateUser(ctx, System, UserInput{Email: "lead@oldport.ae", Name: "Lead", Password: "correct-horse-3", RoleID: lead.ID})
	admin, _ := a.CreateUser(ctx, System, UserInput{Email: "boss@oldport.ae", Name: "Boss", Password: "correct-horse-4", RoleID: "admin"})

	if err := a.CanGrantRole(ctx, u, "admin"); err == nil {
		t.Fatal("a team lead could grant the admin role")
	}
	if err := a.CanGrantRole(ctx, u, "agent"); err == nil {
		// agent has conversations:reply etc. which the lead doesn't hold.
		t.Fatal("a team lead could grant permissions they don't have")
	}
	if err := a.CanManageUser(u, admin); err == nil {
		t.Fatal("a team lead could edit an admin")
	}
	if err := a.CanEditRole(ctx, u, lead.ID, []string{"*"}); err == nil {
		t.Fatal("a team lead could give their own role every permission")
	}
	if err := a.CanEditRole(ctx, u, lead.ID, []string{"settings:users"}); err != nil {
		t.Fatalf("narrowing within own access should work: %v", err)
	}
	if err := a.CanGrantRole(ctx, admin, "admin"); err != nil {
		t.Fatalf("admins can grant admin: %v", err)
	}
}

func TestAssignWithoutAssignPermission(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	agent, _ := a.CreateUser(ctx, System, UserInput{Email: "a1@oldport.ae", Name: "A1", Password: "correct-horse-5", RoleID: "agent"})
	other, _ := a.CreateUser(ctx, System, UserInput{Email: "a2@oldport.ae", Name: "A2", Password: "correct-horse-6", RoleID: "agent"})
	inboxes, _ := a.ListInboxes(ctx)
	contact, _ := a.ResolveContact(ctx, "livechat", "visitor-assign", ContactInput{Name: ptr("Priya")})
	conv, _, err := a.ReceiveMessage(ctx, InboundMessage{Inbox: inboxes[0], Contact: contact, Content: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	me, none, them := agent.ID, "", other.ID
	if _, err := a.UpdateConversation(ctx, agent, UserActor(agent, ""), conv.ID, ConvUpdate{AssigneeID: &me}); err != nil {
		t.Fatalf("claiming an unassigned conversation: %v", err)
	}
	if _, err := a.UpdateConversation(ctx, agent, UserActor(agent, ""), conv.ID, ConvUpdate{AssigneeID: &them}); err == nil {
		t.Fatal("agent without assign permission reassigned to a colleague")
	}
	if _, err := a.UpdateConversation(ctx, nil, System, conv.ID, ConvUpdate{AssigneeID: &them}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.UpdateConversation(ctx, agent, UserActor(agent, ""), conv.ID, ConvUpdate{AssigneeID: &none}); err == nil {
		t.Fatal("agent unassigned a colleague's conversation")
	}
	if _, err := a.UpdateConversation(ctx, agent, UserActor(agent, ""), conv.ID, ConvUpdate{AssigneeID: &me}); err == nil {
		t.Fatal("agent took over a colleague's conversation")
	}
}

func TestCustomerSocketsOnlyGetPublicData(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	inboxes, _ := a.ListInboxes(ctx)
	contact, _ := a.ResolveContact(ctx, "livechat", "visitor-ws", ContactInput{Name: ptr("Maya"), Email: ptr("maya@example.com")})
	conv, _, _ := a.ReceiveMessage(ctx, InboundMessage{Inbox: inboxes[0], Contact: contact, Content: "first"})
	if _, err := a.UpdateConversation(ctx, nil, System, conv.ID, ConvUpdate{AddTags: []string{"vip-angry"}}); err != nil {
		t.Fatal(err)
	}
	sub := &Subscriber{C: make(chan []byte, 64), Conversations: map[string]bool{conv.ID: true}}
	a.Hub.Add(sub)
	defer a.Hub.Remove(sub)

	if _, _, err := a.ReceiveMessage(ctx, InboundMessage{Inbox: inboxes[0], Contact: contact, Content: "second"}); err != nil {
		t.Fatal(err)
	}
	a.addActivity(ctx, conv, System, "Sara assigned to Omar")

	got := 0
	timeout := time.After(500 * time.Millisecond)
	for done := false; !done; {
		select {
		case b := <-sub.C:
			got++
			s := string(b)
			for _, leak := range []string{"vip-angry", "maya@example.com", "attributes", "team_id", "assigned to Omar", "translation"} {
				if strings.Contains(s, leak) {
					t.Fatalf("customer socket received %q: %s", leak, s)
				}
			}
			var ev struct {
				Type string         `json:"type"`
				Data map[string]any `json:"data"`
			}
			_ = json.Unmarshal(b, &ev)
			if ev.Type == "" || ev.Data == nil {
				t.Fatalf("malformed public event: %s", s)
			}
		case <-timeout:
			done = true
		}
	}
	if got == 0 {
		t.Fatal("customer socket received nothing for its own message")
	}
}

func TestWidgetTokensNeverCarryIdentity(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	inboxes, _ := a.ListInboxes(ctx)
	inbox := inboxes[0]
	inbox.Config["identity_secret"] = "site-secret"
	saved, err := a.SaveInbox(ctx, System, *inbox)
	if err != nil {
		t.Fatal(err)
	}
	inbox, _ = a.GetInbox(ctx, saved.ID)

	anon, err := a.StartWidgetSession(ctx, inbox, WidgetIdentify{})
	if err != nil {
		t.Fatal(err)
	}
	// Signing in on the site must move this browser to the user's contact.
	user, err := a.StartWidgetSession(ctx, inbox, WidgetIdentify{Token: anon.Token, UserID: "cust-42", UserHash: sign("site-secret", "cust-42"), Name: "Yusuf"})
	if err != nil {
		t.Fatal(err)
	}
	if user.Token == anon.Token {
		t.Fatal("verified user kept the anonymous visitor's token")
	}
	c, err := a.WidgetContact(ctx, inbox, user.Token)
	if err != nil || c.ID != user.Contact.ID {
		t.Fatalf("token resolves to %v, want the verified contact %s", c, user.Contact.ID)
	}
	// After signing out of the site, the next visitor on this browser must
	// not inherit the user's contact.
	next, err := a.StartWidgetSession(ctx, inbox, WidgetIdentify{Token: user.Token})
	if err != nil {
		t.Fatal(err)
	}
	if next.Contact.ID == user.Contact.ID || next.Token == user.Token {
		t.Fatal("anonymous visitor inherited a signed-in user's session")
	}
}

func TestWebhooksFailClosed(t *testing.T) {
	if verifyHMAC("", []byte("body"), sign("", "body")) {
		t.Fatal("empty HMAC key accepted")
	}
	r := httptest.NewRequest("POST", "/webhooks/whatsapp/x", nil)
	if checkMetaSignature(r, []byte("{}"), "") {
		t.Fatal("Meta webhook accepted without an app secret")
	}
	r.Header.Set("X-Hub-Signature-256", "sha256="+sign("app-secret", "{}"))
	if !checkMetaSignature(r, []byte("{}"), "app-secret") {
		t.Fatal("valid Meta signature rejected")
	}
	if err := validateChannelConfig("whatsapp", map[string]any{"phone_number_id": "1", "access_token": "t"}, true); err == nil {
		t.Fatal("WhatsApp inbox saved without an app secret")
	}
}

func TestValidOrigin(t *testing.T) {
	for _, ok := range []string{"https://oldport.ae", "https://www.oldport.ae/", "https://*.oldport.ae", "*.oldport.ae", "http://localhost:3000"} {
		if !ValidOrigin(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"https://oldport.ae; script-src *", "*", "https://a.com https://b.com", "javascript:alert(1)", ""} {
		if ValidOrigin(bad) {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

func TestPublicMessageHidesInternals(t *testing.T) {
	if PublicMessage(&Message{Kind: "note", Content: "secret"}) != nil {
		t.Fatal("note exposed")
	}
	m := PublicMessage(&Message{Kind: "outgoing", Content: "مرحبا", Translation: "hello (agent original)",
		Meta: map[string]any{"error": "smtp 550", "csat_token": "tok"}})
	b, _ := json.Marshal(m)
	if strings.Contains(string(b), "agent original") || strings.Contains(string(b), "smtp 550") || !strings.Contains(string(b), "tok") {
		t.Fatalf("unexpected public message: %s", b)
	}
}
