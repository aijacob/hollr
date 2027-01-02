package core

import (
	"context"
	"fmt"
	"html"
	"strings"
	"time"

	"github.com/aijacob/hollr/internal/db"
)

// The customer portal lets customers sign in with a magic link, see all
// their conversations across channels, and reply or open new ones.

type PortalSettings struct {
	Enabled bool   `json:"enabled"`
	InboxID string `json:"inbox_id"` // where new portal conversations land
}

func (a *App) Portal() PortalSettings {
	s := PortalSettings{Enabled: true}
	a.Setting("portal", &s)
	return s
}

// RequestPortalLink emails a sign-in link. It never reveals whether the email
// is known.
func (a *App) RequestPortalLink(ctx context.Context, email, ip string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	if !validEmail(email) {
		return Invalid("Enter a valid email address")
	}
	if !loginLimiter.allow("portal:"+ip, 10, 10*time.Minute) || !loginLimiter.allow("portal:"+email, 3, 10*time.Minute) {
		return Invalid("Too many requests. Try again in a few minutes.")
	}
	var cid string
	// Prefer the contact whose address is proven over one that only typed it.
	if a.DB.Row(ctx, `SELECT id FROM contacts WHERE email = ? AND merged_into = '' AND blocked = 0
		ORDER BY CASE WHEN EXISTS (SELECT 1 FROM contact_identities i WHERE i.contact_id = contacts.id AND i.channel = 'email') THEN 0
			WHEN EXISTS (SELECT 1 FROM contact_identities i WHERE i.contact_id = contacts.id AND i.channel = 'email_unverified') THEN 2 ELSE 1 END, created_at LIMIT 1`, email).Scan(&cid) != nil {
		return nil
	}
	token := randToken(24)
	_, err := a.DB.X(ctx, `INSERT INTO portal_tokens (id, contact_id, kind, expires_at, created_at) VALUES (?, ?, 'login', ?, ?)`,
		hashToken(token), cid, time.Now().Add(20*time.Minute).UnixMilli(), db.Now())
	if err != nil {
		return err
	}
	g := a.General()
	link := a.PublicURL() + "/portal/login/" + token
	body := fmt.Sprintf(`<p>Hi,</p><p>Use this link to sign in to your %s support portal. It works once and expires in 20 minutes.</p>
<p><a href="%s" style="display:inline-block;padding:10px 18px;background:%s;color:#fff;border-radius:8px;text-decoration:none">Sign in</a></p>
<p style="color:#666;font-size:13px">If you didn't ask for this, you can ignore this email.</p>`, html.EscapeString(g.Name), link, g.Accent)
	return a.Enqueue(ctx, "email_notify", map[string]string{"to": email, "subject": "Your sign-in link for " + g.Name, "html": body}, 0)
}

// ExchangePortalLogin swaps a one-time login token for a session token.
func (a *App) ExchangePortalLogin(ctx context.Context, token string) (string, error) {
	var cid string
	var exp int64
	h := hashToken(token)
	if a.DB.Row(ctx, `SELECT contact_id, expires_at FROM portal_tokens WHERE id = ? AND kind = 'login'`, h).Scan(&cid, &exp) != nil || exp < db.Now() {
		return "", Invalid("This link has expired. Request a new one.")
	}
	// Deleting is the redemption: of two racing requests only one wins.
	res, err := a.DB.X(ctx, `DELETE FROM portal_tokens WHERE id = ? AND kind = 'login'`, h)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return "", Invalid("This link has expired. Request a new one.")
	}
	session := randToken(32)
	_, err = a.DB.X(ctx, `INSERT INTO portal_tokens (id, contact_id, kind, expires_at, created_at) VALUES (?, ?, 'session', ?, ?)`,
		hashToken(session), cid, time.Now().Add(30*24*time.Hour).UnixMilli(), db.Now())
	return session, err
}

func (a *App) PortalContact(ctx context.Context, session string) (*Contact, error) {
	if session == "" {
		return nil, ErrUnauthorized
	}
	var cid string
	var exp int64
	if a.DB.Row(ctx, `SELECT contact_id, expires_at FROM portal_tokens WHERE id = ? AND kind = 'session'`, hashToken(session)).Scan(&cid, &exp) != nil || exp < db.Now() {
		return nil, ErrUnauthorized
	}
	c, err := a.GetContact(ctx, cid)
	if err != nil || c.Blocked {
		return nil, ErrUnauthorized
	}
	return c, nil
}

func (a *App) PortalLogout(ctx context.Context, session string) {
	_, _ = a.DB.X(ctx, `DELETE FROM portal_tokens WHERE id = ?`, hashToken(session))
}

func (a *App) PortalConversations(ctx context.Context, c *Contact) ([]*Conversation, error) {
	list, _, err := a.ListConversations(ctx, nil, ConvFilter{ContactID: c.ID, Limit: 100})
	for _, conv := range list {
		conv.AssigneeID, conv.TeamID, conv.TeamName, conv.SLAPolicyID = "", "", "", ""
		conv.Attributes = map[string]any{}
	}
	return list, err
}

func (a *App) PortalConversation(ctx context.Context, c *Contact, id string) (*Conversation, []*Message, error) {
	conv, err := a.getConv(ctx, id)
	if err != nil || conv.Contact.ID != c.ID {
		return nil, nil, ErrNotFound
	}
	msgs, err := a.ListMessages(ctx, conv.ID, false, 0, 500)
	conv.Attributes = map[string]any{}
	return conv, msgs, err
}

func (a *App) PortalReply(ctx context.Context, c *Contact, convID, content string, attachments []string) (*Message, error) {
	conv, err := a.getConv(ctx, convID)
	if err != nil || conv.Contact.ID != c.ID {
		return nil, ErrNotFound
	}
	if strings.TrimSpace(content) == "" && len(attachments) == 0 {
		return nil, Invalid("Write a message")
	}
	inbox, err := a.GetInbox(ctx, conv.InboxID)
	if err != nil {
		return nil, err
	}
	_, msg, err := a.storeIncoming(ctx, conv, InboundMessage{Inbox: inbox, Contact: c, Content: content, Attachments: attachments,
		Meta: map[string]any{"via": "portal"}})
	return msg, err
}

func (a *App) PortalNewConversation(ctx context.Context, c *Contact, subject, content string, attachments []string) (*Conversation, error) {
	s := a.Portal()
	inboxID := s.InboxID
	if inboxID == "" {
		inboxes, _ := a.ListInboxes(ctx)
		for _, in := range inboxes {
			if in.Enabled && (in.Channel == "email" || inboxID == "") {
				inboxID = in.ID
				if in.Channel == "email" {
					break
				}
			}
		}
	}
	inbox, err := a.GetInbox(ctx, inboxID)
	if err != nil {
		return nil, Invalid("The portal has no inbox to send to yet")
	}
	if strings.TrimSpace(content) == "" {
		return nil, Invalid("Describe what you need help with")
	}
	conv, _, err := a.storeIncoming(ctx, nil, InboundMessage{Inbox: inbox, Contact: c, Content: content, Attachments: attachments,
		Subject: orDefault(strings.TrimSpace(subject), truncate(content, 80)), Meta: map[string]any{"via": "portal"}})
	return conv, err
}
