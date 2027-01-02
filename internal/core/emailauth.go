package core

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/emersion/go-message/mail"
	"golang.org/x/net/publicsuffix"
)

// Anyone can write any address in an email's From line. Hollr only treats
// the sender as that person when the mail server that received the message
// says so (an Authentication-Results header with a DMARC pass, or an aligned
// DKIM or SPF pass), or when the sender quotes a Message-ID that Hollr
// itself put in an email to them, which nobody else can know.

type emailSender int

const (
	senderUnknown  emailSender = iota // no trustworthy result either way
	senderVerified                    // the domain vouches for the address
	senderFailed                      // the domain disowns the message
)

func (s emailSender) String() string {
	return [...]string{"unknown", "verified", "failed"}[s]
}

// unverifiedEmail is the identity channel for senders that were only
// claimed. It keeps them apart from the real owner of the address.
const unverifiedEmail = "email_unverified"

// authServers are the names well-known mailbox providers put at the start of
// their Authentication-Results, by IMAP host. A leading dot matches any name
// under that domain. "-" means the provider leaves the name out.
var authServers = []struct{ imap, server string }{
	{"gmail.com", "mx.google.com"}, {"googlemail.com", "mx.google.com"},
	{"office365.com", "-"}, {"outlook.com", "-"},
	{"zoho.com", ".zohomail.com .zoho.com"}, {"zoho.eu", ".zohomail.eu .zoho.eu .zohomail.com"}, {"zoho.in", ".zohomail.in .zoho.in .zohomail.com"},
	{"zohomail.com", ".zohomail.com .zoho.com"},
	{"fastmail.com", ".messagingengine.com"},
	{"yahoo.com", ".yahoo.com"}, {"aol.com", ".aol.com .yahoo.com"},
	{"mail.me.com", "dmarc.icloud.com"},
}

// trustedAuthServers returns the authserv-ids whose results count for this
// mailbox: the configured ones, or the provider's known ones.
func trustedAuthServers(cfg EmailConfig) []string {
	if s := strings.TrimSpace(cfg.AuthServer); s != "" {
		return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return r == ',' || r == ' ' })
	}
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(cfg.IMAPHost), "."))
	for _, k := range authServers {
		if host == k.imap || strings.HasSuffix(host, "."+k.imap) {
			return strings.Fields(k.server)
		}
	}
	return nil
}

func matchAuthServer(id string, trusted []string) bool {
	id = strings.ToLower(id)
	for _, t := range trusted {
		switch {
		case t == "-":
			if id == "" {
				return true
			}
		case strings.HasPrefix(t, "."):
			if id == t[1:] || strings.HasSuffix(id, t) {
				return true
			}
		case id == t:
			return true
		}
	}
	return false
}

// checkSender reads the verdict for the From address from the message's
// headers.
func checkSender(cfg EmailConfig, h mail.Header, from string) emailSender {
	if cfg.SenderCheck == "off" {
		return senderVerified // the operator's mail server rejects forged mail itself
	}
	trusted := trustedAuthServers(cfg)
	if len(trusted) == 0 {
		return senderUnknown
	}
	// Servers add headers on top, so the first one carrying a trusted name is
	// the receiving server's. Later ones could have come with the message.
	fields := h.FieldsByKey("Authentication-Results")
	for fields.Next() {
		id, results := parseAuthResults(fields.Value())
		if matchAuthServer(id, trusted) {
			return judge(results, domainOf(from))
		}
		if id == "" || slices.Contains(trusted, "-") {
			return senderUnknown // an unnamed result is only good at the very top
		}
	}
	return senderUnknown
}

type authResult struct {
	method, result string
	props          map[string]string
}

func judge(results []authResult, domain string) emailSender {
	if domain == "" {
		return senderUnknown
	}
	for _, r := range results {
		if r.method != "dmarc" {
			continue
		}
		if hf := r.props["header.from"]; hf != "" && !alignedDomains(hf, domain) {
			return senderFailed // the result is about some other From
		}
		switch r.result {
		case "pass", "bestguesspass":
			return senderVerified
		case "fail":
			return senderFailed
		}
	}
	// No DMARC policy: the same test by hand, DKIM or SPF aligned with From.
	for _, r := range results {
		if r.result != "pass" {
			continue
		}
		var d string
		switch r.method {
		case "dkim":
			d = orDefault(r.props["header.d"], domainOf(r.props["header.i"]))
		case "spf":
			d = r.props["smtp.mailfrom"]
			if strings.Contains(d, "@") {
				d = domainOf(d)
			}
		}
		if d != "" && alignedDomains(d, domain) {
			return senderVerified
		}
	}
	return senderUnknown
}

func domainOf(addr string) string {
	return strings.ToLower(strings.Trim(addr[strings.LastIndex(addr, "@")+1:], "<>. "))
}

// alignedDomains is DMARC's relaxed alignment: same organisation.
func alignedDomains(a, b string) bool {
	a, b = domainOf(a), domainOf(b)
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	oa, err1 := publicsuffix.EffectiveTLDPlusOne(a)
	ob, err2 := publicsuffix.EffectiveTLDPlusOne(b)
	return err1 == nil && err2 == nil && oa == ob
}

// parseAuthResults splits an Authentication-Results value (RFC 8601) into
// the server name and its results. Comments are dropped first, so text an
// attacker got into one (an SPF explanation, say) is never read as a result.
func parseAuthResults(v string) (string, []authResult) {
	var id string
	var out []authResult
	for i, part := range splitAuth(stripComments(v)) {
		part = strings.TrimSpace(part)
		if i == 0 && !strings.Contains(part, "=") {
			if f := strings.Fields(part); len(f) > 0 {
				id = strings.ToLower(strings.Trim(f[0], `"`))
			}
			continue
		}
		var r authResult
		for _, tok := range authTokens(part) {
			k, val, ok := strings.Cut(tok, "=")
			if !ok {
				continue
			}
			k, val = strings.ToLower(strings.TrimSpace(k)), strings.ToLower(strings.Trim(strings.TrimSpace(val), `"`))
			if r.method == "" {
				r.method, _, _ = strings.Cut(k, "/")
				r.result, r.props = val, map[string]string{}
				continue
			}
			if _, dup := r.props[k]; !dup {
				r.props[k] = val
			}
		}
		if r.method != "" {
			out = append(out, r)
		}
	}
	return id, out
}

var authEq = regexp.MustCompile(`\s*=\s*`)

func authTokens(s string) []string {
	var out []string
	var b strings.Builder
	quoted := false
	for _, r := range authEq.ReplaceAllString(s, "=") {
		if r == '"' {
			quoted = !quoted
		}
		if !quoted && (r == ' ' || r == '\t' || r == '\r' || r == '\n') {
			if b.Len() > 0 {
				out = append(out, b.String())
				b.Reset()
			}
			continue
		}
		b.WriteRune(r)
	}
	if b.Len() > 0 {
		out = append(out, b.String())
	}
	return out
}

func stripComments(s string) string {
	var b strings.Builder
	depth, quoted, esc := 0, false, false
	for _, r := range s {
		switch {
		case esc:
			esc = false
			if depth == 0 {
				b.WriteRune(r)
			}
			continue
		case r == '\\' && (quoted || depth > 0):
			esc = true
			continue
		case r == '"' && depth == 0:
			quoted = !quoted
		case r == '(' && !quoted:
			depth++
			continue
		case r == ')' && !quoted && depth > 0:
			depth--
			b.WriteByte(' ')
			continue
		}
		if depth == 0 {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func splitAuth(s string) []string {
	var out []string
	var b strings.Builder
	quoted := false
	for _, r := range s {
		if r == '"' {
			quoted = !quoted
		}
		if r == ';' && !quoted {
			out = append(out, b.String())
			b.Reset()
			continue
		}
		b.WriteRune(r)
	}
	return append(out, b.String())
}

// ---- which conversation and contact an email belongs to ----

// ourMessageID reports whether ref is the Message-ID of an email Hollr sent
// in this inbox, and in which conversation. Those ids contain 80 random
// bits, so quoting one proves the sender has received (or been shown) it.
func (a *App) ourMessageID(ctx context.Context, inboxID, ref string) string {
	ref = strings.Trim(ref, "<> ")
	local, _, ok := strings.Cut(ref, "@")
	id, ours := strings.CutPrefix(local, "hollr.")
	if !ok || !ours {
		return ""
	}
	var conv string
	_ = a.DB.Row(ctx, `SELECT m.conversation_id FROM messages m JOIN conversations c ON c.id = m.conversation_id
		WHERE m.id = ? AND m.kind = 'outgoing' AND c.inbox_id = ?`, id, inboxID).Scan(&conv)
	return conv
}

// takesPart reports whether an address belongs to a conversation: the
// customer's own, the one they asked for replies at, or one on Cc.
func (a *App) takesPart(ctx context.Context, conv *Conversation, email string) bool {
	if email == "" {
		return false
	}
	if strings.EqualFold(conv.Contact.Email, email) {
		return true
	}
	return slices.Contains(a.peopleOn(ctx, conv.ID), strings.ToLower(email))
}

// peopleOn lists everyone who was copied on a conversation's emails, and
// the customer's own reply address if they set one.
func (a *App) peopleOn(ctx context.Context, convID string) []string {
	msgs, err := a.ListMessages(ctx, convID, false, 0, 200)
	if err != nil {
		return nil
	}
	var out []string
	for _, m := range msgs {
		list := strSlice(m.Meta["cc"])
		if rt, _ := m.Meta["reply_to"].(string); rt != "" {
			list = append(list, rt)
		}
		for _, addr := range list {
			if addr = strings.ToLower(addr); !slices.Contains(out, addr) {
				out = append(out, addr)
			}
		}
	}
	return out
}

// emailProof finds the conversation an email proves it belongs to by
// quoting one of Hollr's own Message-IDs, if its sender takes part in it.
func (a *App) emailProof(ctx context.Context, inboxID, from string, refs []string) *Conversation {
	for _, r := range refs {
		id := a.ourMessageID(ctx, inboxID, r)
		if id == "" {
			continue
		}
		if conv, err := a.getConv(ctx, id); err == nil && a.takesPart(ctx, conv, from) {
			return conv
		}
	}
	return nil
}

// findEmailThread finds the conversation an email continues, or ErrNotFound
// when it starts a new one. References and subject numbers can be copied or
// guessed, so they only count for a verified sender who takes part in the
// conversation; quoting Hollr's own Message-ID counts by itself.
func (a *App) findEmailThread(ctx context.Context, in InboundMessage) (*Conversation, error) {
	from, _ := in.Meta["from"].(string)
	refs := append([]string{in.ThreadRef}, in.ReplyTo...)
	if in.Sender != senderFailed {
		if conv := a.emailProof(ctx, in.Inbox.ID, from, refs); conv != nil {
			return conv, nil
		}
	}
	if in.Sender != senderVerified {
		return nil, ErrNotFound
	}
	try := func(id string) *Conversation {
		if conv, err := a.getConv(ctx, id); err == nil && (conv.Contact.ID == in.Contact.ID || a.takesPart(ctx, conv, from)) {
			return conv
		}
		return nil
	}
	for _, r := range refs {
		if r == "" {
			continue
		}
		for _, q := range []string{
			`SELECT c.id FROM conversations c WHERE c.inbox_id = ? AND c.external_ref = ? ORDER BY c.created_at DESC LIMIT 1`,
			`SELECT m.conversation_id FROM messages m JOIN conversations c ON c.id = m.conversation_id WHERE c.inbox_id = ? AND m.external_id = ? ORDER BY m.created_at DESC LIMIT 1`,
		} {
			var id string
			if a.DB.Row(ctx, q, in.Inbox.ID, r).Scan(&id) == nil {
				if conv := try(id); conv != nil {
					return conv, nil
				}
			}
		}
	}
	// Some mail apps drop the references; "[#1042]" in the subject remains.
	if i := strings.Index(in.Subject, "[#"); i >= 0 {
		if j := strings.Index(in.Subject[i:], "]"); j > 2 {
			if n, err := strconv.ParseInt(in.Subject[i+2:i+j], 10, 64); err == nil {
				var id string
				if a.DB.Row(ctx, `SELECT id FROM conversations WHERE number = ? AND inbox_id = ?`, n, in.Inbox.ID).Scan(&id) == nil {
					if conv := try(id); conv != nil {
						return conv, nil
					}
				}
			}
		}
	}
	return nil, ErrNotFound
}

// emailContact resolves the sender. A verified address is the contact with
// that address. Anything else gets a record of its own, so a forged From
// can't speak as an existing customer or reach their details.
func (a *App) emailContact(ctx context.Context, inboxID, email, name string, sender emailSender, refs []string) (*Contact, error) {
	hint := ContactInput{Name: &name, Email: &email}
	if sender != senderFailed {
		if conv := a.emailProof(ctx, inboxID, email, refs); conv != nil && strings.EqualFold(conv.Contact.Email, email) {
			return a.GetContact(ctx, conv.Contact.ID)
		}
	}
	if sender == senderVerified {
		return a.ResolveContact(ctx, "email", email, hint)
	}
	return a.resolveContact(ctx, unverifiedEmail, email, hint, false)
}

// contactEmailVerified reports whether the contact has written from their
// address and the mail server vouched for it.
func (a *App) contactEmailVerified(ctx context.Context, c *Contact) bool {
	if c == nil || c.Email == "" {
		return false
	}
	var n int
	_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM contact_identities WHERE contact_id = ? AND channel = 'email' AND external_id = ?`, c.ID, strings.ToLower(c.Email)).Scan(&n)
	return n > 0
}

// replyCC validates the extra recipients an agent picked for a reply.
func (a *App) replyCC(ctx context.Context, conv *Conversation, in []string) ([]string, error) {
	own := ""
	if inbox, err := a.GetInbox(ctx, conv.InboxID); err == nil {
		own = strings.ToLower(cfgString(inbox.Config["address"]))
	}
	var out []string
	for _, addr := range in {
		addr = strings.ToLower(strings.TrimSpace(addr))
		if addr == "" || addr == own || strings.EqualFold(addr, conv.Contact.Email) || slices.Contains(out, addr) {
			continue
		}
		if !validEmail(addr) {
			return nil, Invalid("%q isn't a valid email address", addr)
		}
		out = append(out, addr)
	}
	if len(out) > 20 {
		return nil, Invalid("A reply can have at most 20 people on Cc")
	}
	return out, nil
}
