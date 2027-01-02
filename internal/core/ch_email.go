package core

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/smtp"
	"net/textproto"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/client"
	"github.com/emersion/go-message"
	_ "github.com/emersion/go-message/charset"
	"github.com/emersion/go-message/mail"
	"github.com/jackc/pgx/v5/pgconn"
)

type emailChannel struct{ a *App }

// ---- outbound ----

func (c *emailChannel) Send(ctx context.Context, inbox *Inbox, conv *Conversation, contact *Contact, msg *Message) (string, error) {
	var cfg EmailConfig
	_ = inbox.Decode(&cfg)
	if contact.Email == "" {
		return "", PermanentError{"the contact has no email address"}
	}
	domain := "hollr.local"
	if at := strings.LastIndex(cfg.Address, "@"); at > 0 {
		domain = cfg.Address[at+1:]
	}
	msgID := fmt.Sprintf("hollr.%s@%s", msg.ID, domain)

	// Thread onto the customer's latest email.
	var refs []string
	if conv.ExternalRef != "" {
		refs = append(refs, conv.ExternalRef)
	}
	var lastIncoming string
	_ = c.a.DB.Row(ctx, `SELECT external_id FROM messages WHERE conversation_id = ? AND external_id <> '' ORDER BY created_at DESC LIMIT 1`, conv.ID).Scan(&lastIncoming)
	if lastIncoming != "" && lastIncoming != conv.ExternalRef {
		refs = append(refs, lastIncoming)
	}

	subject := conv.Subject
	if subject == "" {
		subject = "Your conversation with " + c.a.General().Name
	}
	if !strings.Contains(subject, fmt.Sprintf("[#%d]", conv.Number)) {
		subject = fmt.Sprintf("%s [#%d]", subject, conv.Number)
	}
	if len(refs) > 0 && !strings.HasPrefix(strings.ToLower(subject), "re:") {
		subject = "Re: " + subject
	}

	text := msg.Content
	htmlBody := ""
	if msg.ContentType == "html" {
		htmlBody = msg.Content
		text = stripHTML(msg.Content)
	} else {
		htmlBody = textToHTML(msg.Content)
	}
	if cfg.Signature != "" {
		text += "\n\n" + cfg.Signature
		htmlBody += textToHTML(cfg.Signature)
	}
	dir := ""
	if strings.HasPrefix(conv.Language, "ar") {
		dir = ` dir="rtl"`
	}
	htmlBody = `<!doctype html><html><body` + dir + ` style="font-family:-apple-system,Segoe UI,Roboto,Arial,sans-serif;font-size:15px;line-height:1.5;color:#1f2328">` +
		htmlBody + `</body></html>`

	to, cc := c.a.replyAddress(ctx, conv, contact), strSlice(msg.Meta["cc"])
	auto := msg.SenderType == "system" || msg.SenderType == "bot"
	raw, err := c.a.buildMIME(mailOut{fromName: cfg.FromName, from: cfg.Address, toName: contact.DisplayName(), to: to, cc: cc, subject: subject, msgID: msgID,
		refs: refs, text: text, html: htmlBody, atts: msg.Attachments, auto: auto})
	if err != nil {
		return "", PermanentError{err.Error()}
	}
	srv, err := c.a.smtpLogin(ctx, cfg)
	if err != nil {
		return "", err
	}
	// A retry after a lost answer carries the same Message-ID, which mail
	// servers and apps use to drop the second copy.
	if err := sendSMTP(srv, cfg.Address, append([]string{to}, cc...), raw); err != nil {
		var te *textproto.Error
		if errors.As(err, &te) && te.Code >= 500 && te.Code < 600 {
			return "", PermanentError{err.Error()}
		}
		return "", err
	}
	return msgID, nil
}

// replyAddress is where the customer wants answers: the Reply-To of their
// latest verified email, or else their own address.
func (a *App) replyAddress(ctx context.Context, conv *Conversation, contact *Contact) string {
	var meta string
	_ = a.DB.Row(ctx, `SELECT meta FROM messages WHERE conversation_id = ? AND kind = 'incoming' AND sender_id = ? ORDER BY created_at DESC LIMIT 1`,
		conv.ID, contact.ID).Scan(&meta)
	var m struct {
		ReplyTo string `json:"reply_to"`
	}
	if json.Unmarshal([]byte(meta), &m) == nil && validEmail(m.ReplyTo) {
		return m.ReplyTo
	}
	return contact.Email
}

func encodeHeader(s string) string { return mime.QEncoding.Encode("utf-8", s) }

// foldHeader encodes a non-ASCII header value as base64 encoded-words of at
// most 72 characters each, folded onto continuation lines, so long Arabic
// subjects stay within the mail line limits.
func foldHeader(s string) string {
	if isPlainASCII(s) {
		return s // fine as is; RFC 5322 allows up to 998 characters
	}
	var words []string
	var chunk []rune
	flush := func() {
		if len(chunk) > 0 {
			// Always encode, even an ASCII-only chunk: whitespace between
			// encoded words is dropped when read, but not next to plain text.
			words = append(words, "=?utf-8?b?"+base64.StdEncoding.EncodeToString([]byte(string(chunk)))+"?=")
			chunk = chunk[:0]
		}
	}
	size := 0
	for _, r := range s {
		n := len(string(r))
		// 45 bytes of UTF-8 encode to 60 base64 characters, plus the
		// "=?utf-8?b?" and "?=" wrapper: 72 in all.
		if size+n > 45 {
			flush()
			size = 0
		}
		chunk = append(chunk, r)
		size += n
	}
	flush()
	return strings.Join(words, "\r\n ")
}

func isPlainASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func formatAddr(name, addr string) string {
	if name == "" {
		return "<" + addr + ">"
	}
	return encodeHeader(name) + " <" + addr + ">"
}

type mailOut struct {
	fromName, from, toName, to, subject, msgID, text, html string
	cc, refs                                               []string
	atts                                                   []Attachment
	auto                                                   bool
}

// buildMIME assembles the message. auto marks mail no person wrote
// (automations, AI, CSAT, notifications) with Auto-Submitted, which stops
// vacation responders from looping; a human reply must not carry it, or
// other helpdesks discard it.
func (a *App) buildMIME(o mailOut) ([]byte, error) {
	var buf bytes.Buffer
	h := func(k, v string) { fmt.Fprintf(&buf, "%s: %s\r\n", k, v) }
	h("From", formatAddr(o.fromName, o.from))
	h("To", formatAddr(o.toName, o.to))
	if len(o.cc) > 0 {
		h("Cc", "<"+strings.Join(o.cc, ">,\r\n <")+">")
	}
	h("Subject", foldHeader(o.subject))
	h("Date", time.Now().Format(time.RFC1123Z))
	h("Message-ID", "<"+o.msgID+">")
	if len(o.refs) > 0 {
		var br []string
		for _, r := range o.refs {
			br = append(br, "<"+strings.Trim(r, "<>")+">")
		}
		h("In-Reply-To", br[len(br)-1])
		h("References", strings.Join(br, " "))
	}
	h("MIME-Version", "1.0")
	if o.auto {
		h("Auto-Submitted", "auto-replied")
	}
	h("X-Mailer", "Hollr/"+Version)

	mixed := multipart.NewWriter(&buf)
	h("Content-Type", `multipart/mixed; boundary="`+mixed.Boundary()+`"`)
	buf.WriteString("\r\n")

	altHeader := textproto.MIMEHeader{}
	altBuf := &bytes.Buffer{}
	alt := multipart.NewWriter(altBuf)
	altHeader.Set("Content-Type", `multipart/alternative; boundary="`+alt.Boundary()+`"`)
	for _, part := range []struct{ ct, body string }{{"text/plain", o.text}, {"text/html", o.html}} {
		w, err := alt.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {part.ct + "; charset=utf-8"},
			"Content-Transfer-Encoding": {"quoted-printable"},
		})
		if err != nil {
			return nil, err
		}
		qp := quotedprintable.NewWriter(w)
		_, _ = qp.Write([]byte(part.body))
		_ = qp.Close()
	}
	_ = alt.Close()
	w, err := mixed.CreatePart(altHeader)
	if err != nil {
		return nil, err
	}
	_, _ = w.Write(altBuf.Bytes())

	for _, at := range o.atts {
		data, err := a.readAttachment(at)
		if err != nil {
			return nil, errors.New("the attachment " + at.Filename + " is missing")
		}
		w, err := mixed.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {at.Mime + `; name="` + encodeHeader(at.Filename) + `"`},
			"Content-Disposition":       {`attachment; filename="` + encodeHeader(at.Filename) + `"`},
			"Content-Transfer-Encoding": {"base64"},
		})
		if err != nil {
			return nil, err
		}
		enc := base64.StdEncoding.EncodeToString(data)
		for i := 0; i < len(enc); i += 76 {
			end := min(i+76, len(enc))
			_, _ = w.Write([]byte(enc[i:end] + "\r\n"))
		}
	}
	_ = mixed.Close()
	return buf.Bytes(), nil
}

type smtpServer struct {
	host     string
	port     int
	security string // starttls, tls, none
	auth     smtp.Auth
}

func sendSMTP(srv smtpServer, from string, to []string, raw []byte) error {
	host, port, security := srv.host, srv.port, srv.security
	if host == "" {
		return PermanentError{"SMTP host is not set"}
	}
	if port == 0 {
		switch security {
		case "tls":
			port = 465
		case "none":
			port = 25
		default:
			port = 587
		}
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	tlsCfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	var conn net.Conn
	var err error
	dialer := &net.Dialer{Timeout: 20 * time.Second}
	if security == "tls" {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, tlsCfg)
	} else {
		conn, err = dialer.Dial("tcp", addr)
	}
	if err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(60 * time.Second))
	cl, err := smtp.NewClient(conn, host)
	if err != nil {
		conn.Close()
		return err
	}
	defer cl.Close()
	if security != "tls" && security != "none" {
		if ok, _ := cl.Extension("STARTTLS"); !ok {
			return PermanentError{"the SMTP server doesn't offer STARTTLS; pick TLS or None"}
		}
		if err := cl.StartTLS(tlsCfg); err != nil {
			return err
		}
	}
	if srv.auth != nil {
		if err := cl.Auth(srv.auth); err != nil {
			return PermanentError{"SMTP login failed: " + err.Error()}
		}
	}
	if err := cl.Mail(from); err != nil {
		return err
	}
	for _, r := range to {
		if err := cl.Rcpt(r); err != nil {
			return err
		}
	}
	w, err := cl.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(raw); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	_ = cl.Quit() // the message is already accepted
	return nil
}

// ---- inbound (IMAP) ----

func (c *emailChannel) Poll(ctx context.Context, inbox *Inbox) error {
	var cfg EmailConfig
	_ = inbox.Decode(&cfg)
	if cfg.IMAPHost == "" {
		return errNotPolled // outbound-only inbox
	}
	port := cfg.IMAPPort
	if port == 0 {
		port = 993
	}
	addr := net.JoinHostPort(cfg.IMAPHost, strconv.Itoa(port))
	var cl *client.Client
	var err error
	if port == 143 {
		cl, err = client.DialWithDialer(&net.Dialer{Timeout: 20 * time.Second}, addr)
		if err == nil {
			err = cl.StartTLS(&tls.Config{ServerName: cfg.IMAPHost, MinVersion: tls.VersionTLS12})
		}
	} else {
		cl, err = client.DialWithDialerTLS(&net.Dialer{Timeout: 20 * time.Second}, addr, &tls.Config{ServerName: cfg.IMAPHost, MinVersion: tls.VersionTLS12})
	}
	if err != nil {
		return fmt.Errorf("imap connect: %w", err)
	}
	cl.Timeout = 60 * time.Second
	defer cl.Logout()
	if err := c.a.imapLogin(ctx, cl, cfg); err != nil {
		return fmt.Errorf("imap login: %w", err)
	}
	folder := cfg.IMAPFolder
	if folder == "" {
		folder = "INBOX"
	}
	mbox, err := cl.Select(folder, false)
	if err != nil {
		return fmt.Errorf("imap select: %w", err)
	}
	if mbox.UidValidity != 0 && mbox.UidValidity != cfg.UIDValidity {
		// The server renumbered the mailbox (or it is a different one): the
		// old cursor means nothing now. Message-ID dedupe covers overlap.
		if cfg.UIDValidity != 0 {
			cfg.LastUID = 0
			c.a.updateInboxConfig(ctx, inbox, map[string]any{"last_uid": 0})
		}
		cfg.UIDValidity = mbox.UidValidity
		c.a.updateInboxConfig(ctx, inbox, map[string]any{"uid_validity": mbox.UidValidity})
	}
	crit := imap.NewSearchCriteria()
	if cfg.LastUID == 0 {
		// First run: only pick up recent unread mail, not the whole mailbox.
		crit.WithoutFlags = []string{imap.SeenFlag}
		crit.Since = time.Now().AddDate(0, 0, -3)
	} else {
		crit.Uid = new(imap.SeqSet)
		crit.Uid.AddRange(cfg.LastUID+1, 0)
	}
	uids, err := cl.UidSearch(crit)
	if err != nil {
		return fmt.Errorf("imap search: %w", err)
	}
	var fresh []uint32
	for _, u := range uids {
		if u > cfg.LastUID {
			fresh = append(fresh, u)
		}
	}
	if len(fresh) == 0 {
		return nil
	}
	if len(fresh) > 50 {
		fresh = fresh[:50] // catch up gradually
	}
	set := new(imap.SeqSet)
	set.AddNum(fresh...)
	section := &imap.BodySectionName{Peek: true}
	msgs := make(chan *imap.Message, 10)
	done := make(chan error, 1)
	go func() { done <- cl.UidFetch(set, []imap.FetchItem{imap.FetchUid, section.FetchItem()}, msgs) }()
	var processed []uint32
	var failed uint32 // lowest UID that couldn't be saved; retried next poll
	for m := range msgs {
		body := m.GetBody(section)
		if body == nil {
			continue
		}
		if failed != 0 && m.Uid > failed {
			continue // keep order: nothing past a failure is marked done
		}
		if err := c.ingest(ctx, inbox, cfg, body); err != nil {
			c.a.Log.Warn("email ingest", "inbox", inbox.Name, "uid", m.Uid, "err", err)
			key := fmt.Sprintf("%s:%d:%d", inbox.ID, cfg.UIDValidity, m.Uid)
			if !skippable(err) && !giveUpOn(key) {
				if failed == 0 || m.Uid < failed {
					failed = m.Uid
				}
				continue
			}
		}
		processed = append(processed, m.Uid)
	}
	if err := <-done; err != nil {
		return fmt.Errorf("imap fetch: %w", err)
	}
	maxUID := cfg.LastUID
	for _, u := range processed {
		if u > maxUID && (failed == 0 || u < failed) {
			maxUID = u
		}
	}
	if len(processed) > 0 {
		seen := new(imap.SeqSet)
		seen.AddNum(processed...)
		_ = cl.UidStore(seen, imap.FormatFlagsOp(imap.AddFlags, true), []interface{}{imap.SeenFlag}, nil)
	}
	c.a.updateInboxConfig(ctx, inbox, map[string]any{"last_uid": maxUID})
	return nil
}

var (
	quoteHeaderRe = regexp.MustCompile(`(?im)^(on .{4,200}wrote:|في .{4,200}كتب:|-{2,}\s*original message\s*-{2,}|from:\s.+\nsent:\s.+|_{10,})\s*$`)
)

// stripQuoted drops the quoted history customers' mail apps append.
func stripQuoted(text string) string {
	if loc := quoteHeaderRe.FindStringIndex(text); loc != nil && loc[0] > 0 {
		text = text[:loc[0]]
	}
	var out []string
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), ">") {
			continue
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func (c *emailChannel) ingest(ctx context.Context, inbox *Inbox, cfg EmailConfig, r io.Reader) error {
	mr, err := mail.CreateReader(r)
	if err != nil && !message.IsUnknownCharset(err) {
		return PermanentError{"unreadable email: " + err.Error()}
	}
	h := mr.Header
	// Skip bounces, vacation replies and our own messages to avoid loops.
	if as := strings.ToLower(h.Get("Auto-Submitted")); as != "" && as != "no" {
		return nil
	}
	if h.Get("X-Autoreply") != "" || h.Get("X-Autorespond") != "" || strings.EqualFold(h.Get("Precedence"), "bulk") || strings.EqualFold(h.Get("Precedence"), "junk") ||
		strings.EqualFold(h.Get("Precedence"), "auto_reply") {
		return nil
	}
	froms, _ := h.AddressList("From")
	if len(froms) == 0 {
		return PermanentError{"email has no From address"}
	}
	from := froms[0]
	email := strings.ToLower(from.Address)
	if email == strings.ToLower(cfg.Address) || strings.HasPrefix(email, "mailer-daemon@") || strings.HasPrefix(email, "postmaster@") {
		return nil
	}
	sender := checkSender(cfg, h, email)
	if sender == senderUnknown && len(trustedAuthServers(cfg)) == 0 {
		// Tell the admin whose verdict they could choose to trust.
		id, _ := parseAuthResults(h.Get("Authentication-Results"))
		if ok, _ := c.a.noted.allow("mailvia:"+inbox.ID, time.Hour); ok {
			c.a.updateHealth(ctx, inbox.ID, func(h *InboxHealth) { h.UnknownMailVia = truncate(id, 100) })
		}
	}
	via, replyAddr := "", ""
	if rt, _ := h.AddressList("Reply-To"); len(rt) > 0 && validEmail(strings.ToLower(rt[0].Address)) {
		addr := strings.ToLower(rt[0].Address)
		switch {
		case strings.Contains(email, "noreply") || strings.Contains(email, "no-reply"):
			// Contact forms often send from a no-reply address with Reply-To
			// set to whatever the visitor typed. The message is filed under
			// that address, as one nobody has verified.
			via, email = email, addr
			if sender == senderVerified {
				sender = senderUnknown
			}
			if rt[0].Name != "" {
				from.Name = rt[0].Name
			}
		case sender == senderVerified && addr != email && addr != strings.ToLower(cfg.Address):
			replyAddr = addr // they really asked for answers there
		}
	}
	subject, _ := h.Subject()
	msgID, _ := h.MessageID()
	inReplyTo, _ := h.MsgIDList("In-Reply-To")
	refs, _ := h.MsgIDList("References")

	var textParts []string
	var htmlBody string
	var attachments []string
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil && (p == nil || !message.IsUnknownCharset(err)) {
			break // a broken part ends the walk; keep what we have
		}
		switch ph := p.Header.(type) {
		case *mail.InlineHeader:
			ct, params, _ := ph.ContentType()
			_, isFile := params["name"]
			if disp, dp, _ := ph.ContentDisposition(); disp == "inline" && dp["filename"] != "" {
				isFile = true
			}
			switch {
			case ct == "text/plain" && !isFile:
				b, _ := io.ReadAll(io.LimitReader(p.Body, 2<<20))
				textParts = append(textParts, string(b))
			case ct == "text/html" && htmlBody == "" && !isFile:
				b, _ := io.ReadAll(io.LimitReader(p.Body, 2<<20))
				htmlBody = string(b)
			default:
				// Inline images, and files some mail apps mark inline (Apple
				// Mail sends PDFs this way), are kept as attachments whole.
				name := ""
				if _, dp, err := ph.ContentDisposition(); err == nil {
					name = dp["filename"]
				}
				if name == "" {
					name = params["name"]
				}
				if name == "" {
					name = strings.SplitN(ct, "/", 2)[0] + extFor(ct)
				}
				if at, err := c.a.SaveAttachment(ctx, name, ct, p.Body); err == nil {
					attachments = append(attachments, at.ID)
				}
			}
		case *mail.AttachmentHeader:
			name, _ := ph.Filename()
			ct, _, _ := ph.ContentType()
			if at, err := c.a.SaveAttachment(ctx, name, ct, p.Body); err == nil {
				attachments = append(attachments, at.ID)
			}
		}
	}
	content := strings.Join(textParts, "\n\n")
	if strings.TrimSpace(content) == "" && htmlBody != "" {
		content = stripHTML(htmlBody)
	}
	content = stripQuoted(strings.ReplaceAll(content, "\r\n", "\n"))
	meta := map[string]any{"from": email, "subject": subject, "sender": sender.String()}
	if replyAddr != "" {
		meta["reply_to"] = replyAddr
	}
	if via != "" {
		meta["via"] = via
	}
	if htmlBody != "" && len(htmlBody) < 400<<10 {
		meta["html"] = sanitizeHTML(htmlBody)
	}
	if to, _ := h.AddressList("Cc"); len(to) > 0 {
		var cc []string
		for _, a := range to {
			if addr := strings.ToLower(a.Address); addr != strings.ToLower(cfg.Address) && validEmail(addr) && len(cc) < 50 {
				cc = append(cc, addr)
			}
		}
		if len(cc) > 0 {
			meta["cc"] = cc
		}
	}

	name := from.Name
	threadRef := ""
	if len(refs) > 0 {
		threadRef = refs[0]
	}
	replyTo := append(inReplyTo, refs...)
	contact, err := c.a.emailContact(ctx, inbox.ID, email, name, sender, replyTo)
	if err != nil {
		return err
	}
	conv, _, err := c.a.ReceiveMessage(ctx, InboundMessage{
		Inbox: inbox, Contact: contact, Content: content, Subject: subject, ExternalID: msgID,
		ThreadRef: threadRef, ReplyTo: replyTo, Attachments: attachments, Meta: meta,
		Sender: sender, NoAI: sender == senderFailed,
	})
	if err == nil && conv != nil && conv.Language == "" {
		if l := DetectScript(content); l != "" {
			_, _ = c.a.DB.X(ctx, `UPDATE conversations SET language = ? WHERE id = ?`, l, conv.ID)
		}
	}
	return err
}

// skippable reports whether an inbound message failed for good (bad mail,
// a blocked sender) rather than for a reason worth retrying (a database
// hiccup), so polling can move past it.
func skippable(err error) bool {
	var perm PermanentError
	var ve ValidationError
	var pg *pgconn.PgError
	// Postgres class 22 is "data exception": the same data fails every time.
	return asPermanent(err, &perm) || errors.As(err, &ve) || (errors.As(err, &pg) && strings.HasPrefix(pg.Code, "22"))
}

// imapFailures counts consecutive failed attempts per inbox and UID, so one
// message that keeps failing for an unforeseen reason is eventually passed
// over instead of holding up the mailbox for good.
var imapFailures sync.Map

func giveUpOn(key string) bool {
	n, _ := imapFailures.LoadOrStore(key, new(atomic.Int32))
	return n.(*atomic.Int32).Add(1) >= 5
}

func extFor(ct string) string {
	if exts, _ := mime.ExtensionsByType(ct); len(exts) > 0 {
		return exts[0]
	}
	return ""
}

// ---- system email (portal links, agent notifications) ----

type SMTPSettings struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`
	Security string `json:"security"`
	From     string `json:"from"`
	FromName string `json:"from_name"`
}

// SendSystemEmail uses Settings → Email delivery, or else the first email
// inbox's SMTP account.
func (a *App) SendSystemEmail(ctx context.Context, to, subject, htmlBody string) error {
	var s SMTPSettings
	a.Setting("smtp", &s)
	srv := smtpServer{host: s.Host, port: s.Port, security: s.Security}
	if s.User != "" {
		srv.auth = smtp.PlainAuth("", s.User, s.Password, s.Host)
	}
	if s.Host == "" {
		inboxes, _ := a.ListInboxes(ctx)
		for _, in := range inboxes {
			if in.Channel == "email" && in.Enabled {
				var cfg EmailConfig
				_ = in.Decode(&cfg)
				s = SMTPSettings{Host: cfg.SMTPHost, From: cfg.Address, FromName: orDefault(cfg.FromName, a.General().Name)}
				var err error
				if srv, err = a.smtpLogin(ctx, cfg); err != nil {
					return err
				}
				break
			}
		}
	}
	if s.Host == "" || s.From == "" {
		return Invalid("Email delivery isn't set up. Add SMTP details in Settings → Email delivery.")
	}
	domain := s.From[strings.LastIndex(s.From, "@")+1:]
	raw, err := a.buildMIME(mailOut{fromName: orDefault(s.FromName, a.General().Name), from: s.From, to: to, subject: subject,
		msgID: "sys." + randToken(8) + "@" + domain, text: stripHTML(htmlBody), html: htmlBody, auto: true})
	if err != nil {
		return err
	}
	return sendSMTP(srv, s.From, []string{to}, raw)
}

func (a *App) jobEmailNotify(ctx context.Context, payload json.RawMessage) error {
	var p struct{ To, Subject, HTML string }
	_ = json.Unmarshal(payload, &p)
	err := a.SendSystemEmail(ctx, p.To, p.Subject, p.HTML)
	if _, ok := err.(ValidationError); ok {
		return nil // not configured; nothing to retry
	}
	return err
}
