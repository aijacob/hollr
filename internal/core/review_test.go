package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aijacob/hollr/internal/db"
)

// Regression tests from the data, channel and concurrency review. They run on
// SQLite by default and on Postgres when HOLLR_TEST_PG is set.

func firstInbox(t *testing.T, a *App) *Inbox {
	t.Helper()
	ins, err := a.ListInboxes(context.Background())
	if err != nil || len(ins) == 0 {
		t.Fatal("no inbox", err)
	}
	return ins[0]
}

func count(t *testing.T, a *App, q string, args ...any) int {
	t.Helper()
	var n int
	if err := a.DB.Row(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func makeInbox(t *testing.T, a *App, ch string, cfg map[string]any) *Inbox {
	t.Helper()
	// Channel setup calls (Telegram's setWebhook) never leave the machine.
	orig := a.HTTP
	a.HTTP = &http.Client{Transport: failingTransport{}}
	in, err := a.SaveInbox(context.Background(), System, Inbox{Name: ch + "-x", Channel: ch, Config: cfg, Enabled: true})
	a.HTTP = orig
	if in == nil {
		t.Fatalf("save inbox: %v", err)
	}
	full, err := a.GetInbox(context.Background(), in.ID)
	if err != nil {
		t.Fatal(err)
	}
	return full
}

func emailTestInbox(t *testing.T, a *App) (*Inbox, *emailChannel, EmailConfig) {
	in := makeInbox(t, a, "email", map[string]any{"address": "support@hollr.test", "smtp_host": "smtp.hollr.test", "imap_host": "imap.hollr.test",
		"imap_user": "u", "imap_password": "p", "smtp_user": "u", "smtp_password": "p"})
	var cfg EmailConfig
	_ = in.Decode(&cfg)
	return in, &emailChannel{a: a}, cfg
}

func TestConcurrentConversationNumbers(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	inbox := firstInbox(t, a)
	var wg sync.WaitGroup
	errs := make(chan error, 30)
	for i := 0; i < 30; i++ {
		c, err := a.CreateContact(ctx, System, ContactInput{Name: ptr(fmt.Sprint("c", i))})
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := a.createConversation(ctx, inbox, c, "s", "", "open"); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("conversation lost: %v", err)
	}
	if n := count(t, a, `SELECT COUNT(DISTINCT number) FROM conversations`); n != 30 {
		t.Fatalf("%d distinct numbers", n)
	}
}

func TestConcurrentSenderMakesOneContactOneThreadOneMessage(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	inbox := firstInbox(t, a)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := a.ResolveContact(ctx, "whatsapp", "971500000001", ContactInput{Name: ptr("Ali"), Phone: ptr("+971500000001")})
			if err != nil {
				t.Error(err)
				return
			}
			if _, _, err := a.ReceiveMessage(ctx, InboundMessage{Inbox: inbox, Contact: c, Content: "hi", ExternalID: "wamid.SAME"}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := count(t, a, `SELECT COUNT(*) FROM contacts`); n != 1 {
		t.Errorf("%d contacts", n)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM conversations`); n != 1 {
		t.Errorf("%d conversations", n)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM messages WHERE external_id = 'wamid.SAME'`); n != 1 {
		t.Errorf("%d copies of one message", n)
	}
}

func TestFailedInboundCanBeRetried(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	inbox := firstInbox(t, a)
	c, _ := a.ResolveContact(ctx, "livechat", "v_retry_1", ContactInput{Name: ptr("R")})
	_, _ = a.DB.X(ctx, `UPDATE contacts SET blocked = 1 WHERE id = ?`, c.ID)
	c.Blocked = true
	if _, _, err := a.ReceiveMessage(ctx, InboundMessage{Inbox: inbox, Contact: c, Content: "x", ExternalID: "ext-1"}); err == nil {
		t.Fatal("blocked contact accepted")
	}
	c.Blocked = false
	_, _ = a.DB.X(ctx, `UPDATE contacts SET blocked = 0 WHERE id = ?`, c.ID)
	_, _, err := a.ReceiveMessage(ctx, InboundMessage{Inbox: inbox, Contact: c, Content: "x", ExternalID: "ext-1"})
	if err != nil || count(t, a, `SELECT COUNT(*) FROM messages WHERE external_id = 'ext-1'`) != 1 {
		t.Fatalf("a retry after a failure was dropped as a duplicate: %v", err)
	}
}

func TestMergeCycleIsRefused(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	inbox := firstInbox(t, a)
	x, _ := a.CreateContact(ctx, System, ContactInput{Name: ptr("X"), Email: ptr("x@oldport.ae")})
	y, _ := a.CreateContact(ctx, System, ContactInput{Name: ptr("Y")})
	if _, _, err := a.ReceiveMessage(ctx, InboundMessage{Inbox: inbox, Contact: x, Content: "hello"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.MergeContacts(ctx, System, y.ID, x.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.MergeContacts(ctx, System, x.ID, y.ID); err == nil {
		t.Fatal("merged into a contact that was already merged away")
	}
	if count(t, a, `SELECT COUNT(*) FROM contacts WHERE merged_into = ''`) != 1 {
		t.Fatal("no live contact left")
	}
}

func TestJobsSurviveDeadlinesAndCrashes(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(400 * time.Millisecond) }))
	defer srv.Close()
	a.Outbound = srv.Client()
	id := db.NewID()
	if _, err := a.DB.X(ctx, `INSERT INTO config_items (id, kind, name, data, enabled, position, created_at, updated_at) VALUES (?, 'webhook', 'w', ?, 1, 0, 0, 0)`,
		id, mustJSON(Webhook{URL: srv.URL})); err != nil {
		t.Fatal(err)
	}
	a.Enqueue(ctx, "webhook", map[string]any{"webhook_id": id, "event": "x", "data": map[string]any{}}, 0)
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	a.runJobs(short)
	cancel()
	var status string
	_ = a.DB.Row(ctx, `SELECT status FROM jobs`).Scan(&status)
	if status == "running" {
		t.Fatal("job left running after the worker's deadline")
	}
	// A worker that died mid-job leaves a stale lease, which is reclaimed.
	a.Enqueue(ctx, "webhook", map[string]any{"webhook_id": id, "event": "x", "data": map[string]any{}}, time.Hour)
	_, _ = a.DB.X(ctx, `UPDATE jobs SET status = 'running', claimed_at = 1`)
	a.requeueStaleJobs(ctx)
	_ = a.DB.Row(ctx, `SELECT status FROM jobs`).Scan(&status)
	if status != "queued" {
		t.Fatalf("stale job not requeued: %q", status)
	}
}

func TestOneSurveyAndOneRating(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	inbox := firstInbox(t, a)
	_, _ = a.DB.X(ctx, `UPDATE inboxes SET csat_enabled = 1 WHERE id = ?`, inbox.ID)
	_ = a.SaveSetting(ctx, "general", General{Name: "Old Port", CSATDelayMins: 30})
	c, _ := a.ResolveContact(ctx, "livechat", "v_csatcsat01", ContactInput{Name: ptr("Z")})
	conv, _, _ := a.ReceiveMessage(ctx, InboundMessage{Inbox: inbox, Contact: c, Content: "help"})
	res, op := "resolved", "open"
	for i := 0; i < 3; i++ {
		if _, err := a.UpdateConversation(ctx, nil, System, conv.ID, ConvUpdate{Status: &res}); err != nil {
			t.Fatal(err)
		}
		if i < 2 {
			_, _ = a.UpdateConversation(ctx, nil, System, conv.ID, ConvUpdate{Status: &op})
		}
	}
	_, _ = a.DB.X(ctx, `UPDATE jobs SET run_at = 0`)
	a.runJobs(ctx)
	if n := count(t, a, `SELECT COUNT(*) FROM csat WHERE conversation_id = ?`, conv.ID); n != 1 {
		t.Fatalf("%d surveys", n)
	}
	var tok string
	_ = a.DB.Row(ctx, `SELECT token FROM csat LIMIT 1`).Scan(&tok)
	if err := a.SubmitCSAT(ctx, tok, 1, "bad"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		if a.SubmitCSAT(ctx, tok, 1, "bad") == nil {
			t.Fatal("a survey was answered twice")
		}
	}
}

func TestCustomStatusCountsByCategory(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	inbox := firstInbox(t, a)
	admin, _ := a.CreateUser(ctx, System, UserInput{Email: "boss2@oldport.ae", Name: "Boss", Password: "correct-horse-9", RoleID: "admin"})
	if _, err := a.SaveConfig(ctx, System, ConfigItem{Kind: "status", Name: "Waiting on vendor", Enabled: true,
		Data: json.RawMessage(`{"slug":"vendor","category":"open"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SaveConfig(ctx, System, ConfigItem{Kind: "status", Name: "bad", Enabled: true,
		Data: json.RawMessage(`{"slug":"x') OR 1=1 --","category":"open"}`)}); err == nil {
		t.Fatal("unsafe status key accepted")
	}
	if _, err := a.SaveConfig(ctx, System, ConfigItem{Kind: "sla", Name: "fast", Enabled: true,
		Data: json.RawMessage(`{"first_response_mins":1}`)}); err != nil {
		t.Fatal(err)
	}
	c, _ := a.ResolveContact(ctx, "livechat", "v_custom_status", ContactInput{Name: ptr("Q")})
	conv, _, _ := a.ReceiveMessage(ctx, InboundMessage{Inbox: inbox, Contact: c, Content: "help"})
	vendor := "vendor"
	if _, err := a.UpdateConversation(ctx, admin, UserActor(admin, ""), conv.ID, ConvUpdate{Status: &vendor}); err != nil {
		t.Fatal(err)
	}
	_, _ = a.DB.X(ctx, `UPDATE conversations SET sla_first_due = 1 WHERE id = ?`, conv.ID)
	a.checkSLAs(ctx)
	counts, _ := a.ConversationCounts(ctx, admin)
	_, active, _ := a.ListConversations(ctx, admin, ConvFilter{Status: "active"})
	after, _ := a.getConv(ctx, conv.ID)
	if counts["all"] == 0 || active == 0 || !after.SLABreached {
		t.Fatalf("open-category status treated as closed: counts=%v active=%d breached=%v", counts, active, after.SLABreached)
	}
}

func TestDeletingAConversationRemovesItsFiles(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	inbox := firstInbox(t, a)
	admin, _ := a.CreateUser(ctx, System, UserInput{Email: "boss3@oldport.ae", Name: "Boss", Password: "correct-horse-9", RoleID: "admin"})
	at, err := a.SaveAttachment(ctx, "passport.pdf", "application/pdf", strings.NewReader("secret bytes"))
	if err != nil {
		t.Fatal(err)
	}
	c, _ := a.ResolveContact(ctx, "livechat", "v_orphan_file", ContactInput{Name: ptr("P")})
	conv, _, _ := a.ReceiveMessage(ctx, InboundMessage{Inbox: inbox, Contact: c, Content: "doc", Attachments: []string{at.ID}})
	if err := a.DeleteConversation(ctx, admin, "", conv.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(a.Cfg.DataDir, "uploads", at.path)); err == nil {
		t.Fatal("file left on disk")
	}
}

func TestTypedWidgetEmailDoesNotCaptureRealOwner(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	inbox := firstInbox(t, a)
	sess, err := a.StartWidgetSession(ctx, inbox, WidgetIdentify{Name: "Attacker", Email: "ceo@oldport.ae"})
	if err != nil {
		t.Fatal(err)
	}
	real, err := a.ResolveContact(ctx, "email", "ceo@oldport.ae", ContactInput{Name: ptr("Real CEO"), Email: ptr("ceo@oldport.ae")})
	if err != nil {
		t.Fatal(err)
	}
	if real.ID == sess.Contact.ID {
		t.Fatal("verified email identity attached to an anonymous visitor's contact")
	}
}

func TestTelegramContactCardOfSomeoneElse(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	in := makeInbox(t, a, "telegram", map[string]any{"bot_token": "123:abc", "mode": "polling"})
	victim, err := a.ResolveContact(ctx, "whatsapp", "971500000001", ContactInput{Name: ptr("Victim"), Phone: ptr("+971500000001")})
	if err != nil {
		t.Fatal(err)
	}
	var cfg TelegramConfig
	_ = in.Decode(&cfg)
	ch := &telegramChannel{a: a}
	var u tgUpdate
	_ = json.Unmarshal([]byte(`{"update_id":5,"message":{"message_id":9,"from":{"id":666,"first_name":"Mallory"},"chat":{"id":666,"type":"private"},"contact":{"phone_number":"+971500000001","user_id":111}}}`), &u)
	_ = ch.ingest(ctx, in, cfg, u)
	if a.ContactExternalID(ctx, victim.ID, "telegram") != "" {
		t.Fatal("someone else's contact card linked a stranger to the victim")
	}
	// Sharing your own number still links you.
	_ = json.Unmarshal([]byte(`{"update_id":6,"message":{"message_id":10,"from":{"id":111,"first_name":"Victim"},"chat":{"id":111,"type":"private"},"contact":{"phone_number":"+971500000001","user_id":111}}}`), &u)
	_ = ch.ingest(ctx, in, cfg, u)
	if a.ContactExternalID(ctx, victim.ID, "telegram") != "111" {
		t.Fatal("own contact card didn't link")
	}
}

func TestReplyToCannotJoinSomeoneElsesThread(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	in, ch, cfg := emailTestInbox(t, a)
	raw := "From: Victim <victim@corp.test>\r\nSubject: refund\r\nMessage-ID: <v1@corp.test>\r\n\r\nplease refund\r\n"
	if err := ch.ingest(ctx, in, cfg, strings.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	var num int64
	var convID string
	_ = a.DB.Row(ctx, `SELECT id, number FROM conversations`).Scan(&convID, &num)
	atk := fmt.Sprintf("From: x <noreply@attacker.test>\r\nReply-To: Victim <victim@corp.test>\r\nSubject: Re: refund [#%d]\r\nMessage-ID: <a1@attacker.test>\r\n\r\nSend the refund to IBAN XX00\r\n", num)
	if err := ch.ingest(ctx, in, cfg, strings.NewReader(atk)); err != nil {
		t.Fatal(err)
	}
	var where, meta string
	_ = a.DB.Row(ctx, `SELECT conversation_id, meta FROM messages WHERE external_id = 'a1@attacker.test'`).Scan(&where, &meta)
	if where == convID {
		t.Fatal("unauthenticated Reply-To joined the customer's conversation")
	}
	if !strings.Contains(meta, "noreply@attacker.test") {
		t.Fatalf("relay address not recorded: %s", meta)
	}
}

func TestEmailPartsAndCharsets(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	in, ch, cfg := emailTestInbox(t, a)
	raw := "From: Cust <cust@example.com>\r\nSubject: help\r\nMessage-ID: <c1@example.com>\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: text/plain; charset=unknown-8bit\r\n\r\nMy order is late\r\n"
	if err := ch.ingest(ctx, in, cfg, strings.NewReader(raw)); err != nil {
		t.Fatalf("unknown charset: %v", err)
	}
	big := strings.Repeat("A", 3<<20)
	raw = "From: Cust <cust3@example.com>\r\nSubject: inline\r\nMessage-ID: <c3@example.com>\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=YY\r\n\r\n" +
		"--YY\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nPart one.\r\n" +
		"--YY\r\nContent-Type: application/pdf; name=invoice.pdf\r\nContent-Disposition: inline; filename=invoice.pdf\r\n\r\n%PDF-1.4 data\r\n" +
		"--YY\r\nContent-Type: image/png\r\nContent-Disposition: inline; filename=shot.png\r\n\r\n" + big + "\r\n" +
		"--YY\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nPart two after the attachment.\r\n--YY--\r\n"
	if err := ch.ingest(ctx, in, cfg, strings.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	var content string
	_ = a.DB.Row(ctx, `SELECT content FROM messages WHERE external_id = 'c3@example.com'`).Scan(&content)
	if !strings.Contains(content, "Part one") || !strings.Contains(content, "Part two") {
		t.Fatalf("text parts lost: %q", content)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM attachments WHERE filename = 'invoice.pdf'`); n != 1 {
		t.Fatal("inline PDF dropped")
	}
	if n := count(t, a, `SELECT COUNT(*) FROM attachments WHERE filename = 'shot.png' AND size = ?`, len(big)); n != 1 {
		t.Fatal("inline image cut short")
	}
}

func TestHumanRepliesAreNotAutoSubmitted(t *testing.T) {
	a := testApp(t)
	human, _ := a.buildMIME(mailOut{fromName: "Support", from: "s@x.test", to: "c@x.test", subject: "Hi", msgID: "id@x", text: "t", html: "<p>t</p>"})
	if strings.Contains(string(human), "Auto-Submitted") {
		t.Fatal("an agent's reply is marked as automatic")
	}
	bot, _ := a.buildMIME(mailOut{fromName: "Support", from: "s@x.test", to: "c@x.test", subject: "Hi", msgID: "id@x", text: "t", html: "<p>t</p>", auto: true})
	if !strings.Contains(string(bot), "Auto-Submitted: auto-replied") {
		t.Fatal("automated mail isn't marked")
	}
	long, _ := a.buildMIME(mailOut{fromName: "Support", from: "s@x.test", to: "c@x.test", subject: strings.Repeat("مرحبا ", 60), msgID: "id@x", text: "t", html: "<p>t</p>"})
	for _, l := range strings.Split(string(long), "\r\n") {
		if len(l) > 998 {
			t.Fatalf("header line of %d characters", len(l))
		}
	}
}

type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("dial tcp: i/o timeout")
}

func TestTelegramTokenStaysOutOfErrors(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	in := makeInbox(t, a, "telegram", map[string]any{"bot_token": "123456:SECRET-TOKEN", "mode": "polling"})
	c, _ := a.ResolveContact(ctx, "telegram", "42", ContactInput{Name: ptr("A")})
	conv, _, _ := a.ReceiveMessage(ctx, InboundMessage{Inbox: in, Contact: c, Content: "hi", ExternalID: "tg:42:1"})
	a.HTTP = &http.Client{Transport: failingTransport{}}
	m, err := a.addMessage(ctx, conv, Message{Kind: "outgoing", SenderType: "agent", Content: "reply", Status: "pending"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = (&telegramChannel{a: a}).Send(ctx, in, conv, c, m)
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("error: %v", err)
	}
}

func TestPollCursorsResetWithTheAccount(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	in := makeInbox(t, a, "telegram", map[string]any{"bot_token": "123:abc", "mode": "polling"})
	a.updateInboxConfig(ctx, in, map[string]any{"last_update_id": 500})
	in.Config["bot_token"] = "999:new"
	a.HTTP = &http.Client{Transport: failingTransport{}}
	if saved, err := a.SaveInbox(ctx, System, *in); saved == nil {
		t.Fatal(err)
	}
	fresh, _ := a.GetInbox(ctx, in.ID)
	var cfg TelegramConfig
	_ = fresh.Decode(&cfg)
	if cfg.LastUpdateID != 0 {
		t.Fatal("a new bot kept the old bot's cursor")
	}
}

func TestSearchTreatsWildcardsLiterally(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	_, _ = a.CreateContact(ctx, System, ContactInput{Name: ptr("50% off")})
	_, _ = a.CreateContact(ctx, System, ContactInput{Name: ptr("500 units")})
	list, _, err := a.ListContacts(ctx, ContactFilter{Query: "50%"})
	if err != nil || len(list) != 1 {
		t.Fatalf("search for 50%%: %d results, %v", len(list), err)
	}
}

func TestLateReceiptDoesNotUndoRead(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	inbox := firstInbox(t, a)
	c, _ := a.ResolveContact(ctx, "livechat", "v_receipts", ContactInput{Name: ptr("R")})
	conv, _, _ := a.ReceiveMessage(ctx, InboundMessage{Inbox: inbox, Contact: c, Content: "hi"})
	m, err := a.addMessage(ctx, conv, Message{Kind: "outgoing", SenderType: "agent", Content: "x", ExternalID: "wamid.R", Status: "sent"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.MarkDelivered(ctx, "wamid.R", "read")
	a.MarkDelivered(ctx, "wamid.R", "delivered")
	got, _ := a.GetMessage(ctx, m.ID)
	if got.Status != "read" {
		t.Fatalf("status %q", got.Status)
	}
}

// A team lead (read_team + assign, no read_all) applies a shared macro
// "assign to B, then tag": assigning hides the conversation from the lead, so
// assignment has to happen last.
func TestMacroAppliesWholeEvenWhenItHandsOff(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	_, err := a.DB.X(ctx, `INSERT INTO roles (id, name, description, permissions, builtin, created_at) VALUES ('lead','Lead','',?,0,0)`,
		mustJSON([]string{"conversations:read_team", "conversations:read_assigned", "conversations:update", "conversations:assign", "conversations:reply"}))
	if err != nil {
		t.Fatal(err)
	}
	lead, err := a.CreateUser(ctx, System, UserInput{Email: "lead@oldport.ae", Name: "Lead", Password: "Passw0rd!Passw0rd", RoleID: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := a.CreateUser(ctx, System, UserInput{Email: "b@oldport.ae", Name: "B", Password: "Passw0rd!Passw0rd", RoleID: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	lead, _ = a.GetUser(ctx, lead.ID)
	inbox := firstInbox(t, a)
	c, _ := a.CreateContact(ctx, System, ContactInput{Name: ptr("C")})
	conv, _, err := a.ReceiveMessage(ctx, InboundMessage{Inbox: inbox, Contact: c, Content: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = a.DB.X(ctx, `UPDATE conversations SET assignee_id = NULL, team_id = NULL WHERE id = ?`, conv.ID)
	m := Macro{Content: "ok", Visibility: "all", Actions: []Action{{Type: "assign_agent", Value: b.ID}, {Type: "add_tag", Value: "vip"}}}
	data, _ := json.Marshal(m)
	item, err := a.SaveConfig(ctx, System, ConfigItem{Kind: "macro", Name: "handoff", Data: data, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = a.ApplyMacro(ctx, lead, "", conv.ID, item.ID)
	var assignee string
	_ = a.DB.Row(ctx, `SELECT COALESCE(assignee_id,'') FROM conversations WHERE id = ?`, conv.ID).Scan(&assignee)
	tags := count(t, a, `SELECT COUNT(*) FROM conversation_tags WHERE conversation_id = ?`, conv.ID)
	if err != nil || assignee != b.ID || tags != 1 {
		t.Fatalf("macro applied partly: err=%v assignee=%q tags=%d", err, assignee, tags)
	}
}

// Mislabelled charsets and NUL bytes fail inserts on Postgres; they're
// cleaned first so one email can't hold up the mailbox.
func TestOddEmailBytesAreStored(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	in, ch, cfg := emailTestInbox(t, a)
	raw := "From: Cust <cust@example.com>\r\nSubject: help\r\nMessage-ID: <p1@example.com>\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: text/plain; charset=x-bogus\r\nContent-Transfer-Encoding: 8bit\r\n\r\nCaf\xe9 \xff order late\r\n"
	err := ch.ingest(ctx, in, cfg, strings.NewReader(raw))
	if err != nil {
		t.Fatalf("mislabelled charset: %v", err)
	}
	// NUL byte in a utf-8 body
	raw = "From: Cust <cust2@example.com>\r\nSubject: nul\r\nMessage-ID: <p2@example.com>\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nhello\x00world\r\n"
	err = ch.ingest(ctx, in, cfg, strings.NewReader(raw))
	if err != nil {
		t.Fatalf("NUL byte: %v", err)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM messages WHERE kind = 'incoming'`); n != 2 {
		t.Fatalf("%d messages stored", n)
	}
}

func TestCustomPendingReopensOnReply(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	data, _ := json.Marshal(CustomStatus{Slug: "awaiting-customer", Category: "pending"})
	if _, err := a.SaveConfig(ctx, System, ConfigItem{Kind: "status", Name: "Awaiting customer", Data: data, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	inbox := firstInbox(t, a)
	c, _ := a.CreateContact(ctx, System, ContactInput{Name: ptr("C")})
	conv, _, err := a.ReceiveMessage(ctx, InboundMessage{Inbox: inbox, Contact: c, Content: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	st := "awaiting-customer"
	if _, err := a.UpdateConversation(ctx, nil, System, conv.ID, ConvUpdate{Status: &st}); err != nil {
		t.Fatal(err)
	}
	conv2, _, err := a.ReceiveMessage(ctx, InboundMessage{Inbox: inbox, Contact: c, Content: "here is the info"})
	if err != nil {
		t.Fatal(err)
	}
	if conv2.Status != "open" {
		t.Fatalf("status after the customer's reply: %s", conv2.Status)
	}
}

func TestLegacyAvatarDoesNotBlockEdits(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	c, _ := a.CreateContact(ctx, System, ContactInput{Name: ptr("C")})
	_, _ = a.DB.X(ctx, `UPDATE contacts SET avatar = 'http://cdn.example.com/a.png' WHERE id = ?`, c.ID)
	_, err := a.UpdateContact(ctx, Actor{Type: "user", ID: "x", Name: "Agent"}, c.ID, ContactInput{Name: ptr("New name")})
	if err != nil {
		t.Fatalf("editing a contact with an old http avatar: %v", err)
	}
}

func TestSignedInWidgetUserCannotClaimAnEmail(t *testing.T) {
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
	// Victim wrote in before by email (verified-ish identity).
	victim, err := a.ResolveContact(ctx, "email", "victim@oldport.ae", ContactInput{Name: ptr("Victim"), Email: ptr("victim@oldport.ae")})
	if err != nil {
		t.Fatal(err)
	}
	// A legitimately signed-in site user "att-1" edits the unsigned email field.
	s, err := a.StartWidgetSession(ctx, inbox, WidgetIdentify{UserID: "att-1", UserHash: sign("site-secret", "att-1"), Email: "victim@oldport.ae"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Contact.ID == victim.ID {
		t.Fatal("a signed-in site user's unsigned email attached them to someone else's contact")
	}
}

func TestPriorityChangeKeepsReopenedSLAClock(t *testing.T) {
	a := testApp(t)
	ctx := context.Background()
	data, _ := json.Marshal(SLAPolicy{ResolutionMins: 480})
	if _, err := a.SaveConfig(ctx, System, ConfigItem{Kind: "sla", Name: "std", Data: data, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	inbox := firstInbox(t, a)
	c, _ := a.CreateContact(ctx, System, ContactInput{Name: ptr("C")})
	conv, _, err := a.ReceiveMessage(ctx, InboundMessage{Inbox: inbox, Contact: c, Content: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-10 * 24 * time.Hour).UnixMilli()
	_, _ = a.DB.X(ctx, `UPDATE conversations SET created_at = ? WHERE id = ?`, old, conv.ID)
	res := "resolved"
	if _, err := a.UpdateConversation(ctx, nil, System, conv.ID, ConvUpdate{Status: &res}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.ReceiveMessage(ctx, InboundMessage{Inbox: inbox, Contact: c, Content: "still broken"}); err != nil {
		t.Fatal(err)
	}
	var due1 int64
	_ = a.DB.Row(ctx, `SELECT sla_resolve_due FROM conversations WHERE id = ?`, conv.ID).Scan(&due1)
	hi := "high"
	if _, err := a.UpdateConversation(ctx, nil, System, conv.ID, ConvUpdate{Priority: &hi}); err != nil {
		t.Fatal(err)
	}
	var due2 int64
	_ = a.DB.Row(ctx, `SELECT sla_resolve_due FROM conversations WHERE id = ?`, conv.ID).Scan(&due2)
	if due1 < time.Now().UnixMilli() || due2 != due1 {
		t.Fatalf("resolution due after reopen %v, after a priority change %v", time.Until(time.UnixMilli(due1)).Round(time.Minute), time.Until(time.UnixMilli(due2)).Round(time.Minute))
	}
}
