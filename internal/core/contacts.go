package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/aijacob/hollr/internal/db"
)

type Contact struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	Email      string         `json:"email"`
	Phone      string         `json:"phone"`
	Avatar     string         `json:"avatar"`
	Language   string         `json:"language"`
	Attributes map[string]any `json:"attributes"`
	Notes      string         `json:"notes"`
	Blocked    bool           `json:"blocked"`
	CreatedAt  int64          `json:"created_at"`
	UpdatedAt  int64          `json:"updated_at"`
	Identities []Identity     `json:"identities,omitempty"`
	OpenCount  int            `json:"open_conversations"`
}

type Identity struct {
	Channel    string `json:"channel"`
	ExternalID string `json:"external_id"`
}

const contactCols = `id, name, email, phone, avatar, language, attributes, notes, blocked, created_at, updated_at`

func scanContact(sc interface{ Scan(...any) error }) (*Contact, error) {
	var c Contact
	var attrs string
	var blocked int
	if err := sc.Scan(&c.ID, &c.Name, &c.Email, &c.Phone, &c.Avatar, &c.Language, &attrs, &c.Notes, &blocked, &c.CreatedAt, &c.UpdatedAt); err != nil {
		return nil, err
	}
	c.Blocked = blocked == 1
	_ = json.Unmarshal([]byte(attrs), &c.Attributes)
	if c.Attributes == nil {
		c.Attributes = map[string]any{}
	}
	return &c, nil
}

func (c *Contact) DisplayName() string {
	switch {
	case c.Name != "":
		return c.Name
	case c.Email != "":
		return c.Email
	case c.Phone != "":
		return c.Phone
	}
	return "Visitor"
}

func (a *App) GetContact(ctx context.Context, id string) (*Contact, error) {
	c, err := scanContact(a.DB.Row(ctx, `SELECT `+contactCols+` FROM contacts WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rows, err := a.DB.Q(ctx, `SELECT channel, external_id FROM contact_identities WHERE contact_id = ? ORDER BY created_at`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	c.Identities = []Identity{}
	for rows.Next() {
		var i Identity
		if err := rows.Scan(&i.Channel, &i.ExternalID); err != nil {
			return nil, err
		}
		c.Identities = append(c.Identities, i)
	}
	_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM conversations WHERE contact_id = ? AND status NOT IN `+a.statusesIn(ctx, "resolved"), id).Scan(&c.OpenCount)
	return c, rows.Err()
}

type ContactFilter struct {
	Query  string
	Limit  int
	Offset int
}

func (a *App) ListContacts(ctx context.Context, f ContactFilter) ([]*Contact, int, error) {
	where := ` WHERE merged_into = ''`
	var args []any
	if q := strings.TrimSpace(f.Query); q != "" {
		like := db.Contains(q)
		where += ` AND (` + a.DB.FoldLike("name") + ` OR ` + a.DB.Like("email") + ` OR ` + a.DB.Like("phone") + `)`
		args = append(args, db.Contains(db.FoldText(q)), like, like)
	}
	var total int
	if err := a.DB.Row(ctx, `SELECT COUNT(*) FROM contacts`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 50
	}
	rows, err := a.DB.Q(ctx, `SELECT `+contactCols+` FROM contacts`+where+` ORDER BY updated_at DESC LIMIT ? OFFSET ?`,
		append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []*Contact{}
	for rows.Next() {
		c, err := scanContact(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, c)
	}
	return out, total, rows.Err()
}

type ContactInput struct {
	Name       *string        `json:"name"`
	Email      *string        `json:"email"`
	Phone      *string        `json:"phone"`
	Avatar     *string        `json:"avatar"`
	Language   *string        `json:"language"`
	Notes      *string        `json:"notes"`
	Blocked    *bool          `json:"blocked"`
	Attributes map[string]any `json:"attributes"`
}

func normPhone(p string) string {
	var b strings.Builder
	for i, r := range strings.TrimSpace(p) {
		if (r >= '0' && r <= '9') || (r == '+' && i == 0) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (a *App) CreateContact(ctx context.Context, actor Actor, in ContactInput) (*Contact, error) {
	c := &Contact{ID: db.NewID(), Attributes: map[string]any{}}
	applyContactInput(c, in)
	if c.Email != "" && !validEmail(c.Email) {
		return nil, Invalid("Enter a valid email address")
	}
	if !validAvatar(c.Avatar) {
		c.Avatar = "" // channel profile pictures that aren't https are skipped
	}
	now := db.Now()
	_, err := a.DB.X(ctx, `INSERT INTO contacts (id, name, email, phone, avatar, language, attributes, notes, blocked, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, c.ID, c.Name, c.Email, c.Phone, c.Avatar, c.Language, mustJSON(c.Attributes),
		c.Notes, b2i(c.Blocked), now, now)
	if err != nil {
		return nil, err
	}
	if actor.Type == "user" {
		a.Audit(ctx, actor, "contact.created", "contact", c.ID, nil)
	}
	return a.GetContact(ctx, c.ID)
}

func applyContactInput(c *Contact, in ContactInput) {
	if in.Name != nil {
		c.Name = cleanText(strings.TrimSpace(*in.Name))
	}
	if in.Email != nil {
		c.Email = cleanText(strings.ToLower(strings.TrimSpace(*in.Email)))
	}
	if in.Phone != nil {
		c.Phone = normPhone(*in.Phone)
	}
	if in.Avatar != nil {
		c.Avatar = *in.Avatar
	}
	if in.Language != nil {
		c.Language = *in.Language
	}
	if in.Notes != nil {
		c.Notes = cleanText(*in.Notes)
	}
	if in.Blocked != nil {
		c.Blocked = *in.Blocked
	}
	for k, v := range in.Attributes {
		if v == nil {
			delete(c.Attributes, k)
		} else {
			c.Attributes[k] = v
		}
	}
}

func (a *App) UpdateContact(ctx context.Context, actor Actor, id string, in ContactInput) (*Contact, error) {
	c, err := a.GetContact(ctx, id)
	if err != nil {
		return nil, err
	}
	oldEmail := c.Email
	if !validAvatar(c.Avatar) {
		c.Avatar = "" // an older, now-disallowed value doesn't block other edits
	}
	applyContactInput(c, in)
	if c.Email != "" && !validEmail(c.Email) {
		return nil, Invalid("Enter a valid email address")
	}
	if !validAvatar(c.Avatar) {
		if actor.Type != "user" && actor.Type != "api" {
			c.Avatar = ""
		} else {
			return nil, Invalid("The avatar must be an https:// image address")
		}
	}
	_, err = a.DB.X(ctx, `UPDATE contacts SET name=?, email=?, phone=?, avatar=?, language=?, attributes=?, notes=?, blocked=?, updated_at=? WHERE id=?`,
		c.Name, c.Email, c.Phone, c.Avatar, c.Language, mustJSON(c.Attributes), c.Notes, b2i(c.Blocked), db.Now(), id)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(oldEmail, c.Email) {
		// Portal sign-ins were proven against the old address; they must not
		// carry over to whoever owns the new one.
		_, _ = a.DB.X(ctx, `DELETE FROM portal_tokens WHERE contact_id = ?`, id)
	}
	if actor.Type == "user" || actor.Type == "api" {
		a.Audit(ctx, actor, "contact.updated", "contact", id, nil)
	}
	a.Hub.Publish(Event{Type: "contact.updated", Data: c, Perm: "contacts:read"})
	return a.GetContact(ctx, id)
}

// validAvatar accepts an https image URL or one of our own files.
func validAvatar(s string) bool {
	return s == "" || strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "/files/")
}

// SeesAllConversationsOf reports whether u can see every conversation of the
// contact. Changing how a contact is reached (email, phone) or merging it
// steers that contact's portal access and future messages, so agents with a
// narrower view may not do it.
func (a *App) SeesAllConversationsOf(ctx context.Context, u *User, contactID string) (bool, error) {
	if u == nil || u.Can("conversations:read_all") {
		return true, nil
	}
	_, all, err := a.ListConversations(ctx, nil, ConvFilter{ContactID: contactID, Limit: 1})
	if err != nil {
		return false, err
	}
	_, mine, err := a.ListConversations(ctx, u, ConvFilter{ContactID: contactID, Limit: 1})
	if err != nil {
		return false, err
	}
	return all == mine, nil
}

func (a *App) DeleteContact(ctx context.Context, actor Actor, id string) error {
	files := a.attachmentFiles(ctx, `c.contact_id = ?`, id)
	res, err := a.DB.X(ctx, `DELETE FROM contacts WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	a.removeFiles(files)
	a.Audit(ctx, actor, "contact.deleted", "contact", id, nil)
	return nil
}

// ResolveContact finds the contact behind a channel identity, creating one if
// needed. Email and phone are used to link a new identity to an existing
// contact, so one customer who writes on WhatsApp and by email stays one
// record.
func (a *App) ResolveContact(ctx context.Context, channel, externalID string, hint ContactInput) (*Contact, error) {
	return a.resolveContact(ctx, channel, externalID, hint, true)
}

// resolveContact is ResolveContact; with link false a new identity never
// joins an existing contact by email or phone, for senders whose identity is
// vouched for but whose stated email and phone are not.
func (a *App) resolveContact(ctx context.Context, channel, externalID string, hint ContactInput, link bool) (*Contact, error) {
	externalID = strings.TrimSpace(externalID)
	if externalID == "" {
		return nil, Invalid("missing sender id")
	}
	defer a.inbound.Lock("id\x00" + channel + "\x00" + externalID)()
	var cid string
	err := a.DB.Row(ctx, `SELECT contact_id FROM contact_identities WHERE channel = ? AND external_id = ?`, channel, externalID).Scan(&cid)
	if err == nil {
		c, err := a.GetContact(ctx, cid)
		if err == nil {
			// Fill blanks from the hint (e.g. a WhatsApp profile name).
			upd := ContactInput{}
			changed := false
			if c.Name == "" && hint.Name != nil && *hint.Name != "" {
				upd.Name, changed = hint.Name, true
			}
			if c.Email == "" && hint.Email != nil && *hint.Email != "" {
				upd.Email, changed = hint.Email, true
			}
			if changed {
				return a.UpdateContact(ctx, System, c.ID, upd)
			}
		}
		return c, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	// Link to an existing contact by email or phone, but never to one known
	// only from website chat or unverified email: a visitor (or a signed-in
	// site user, whose email isn't part of the signature) can type any address
	// there, and must not capture the real owner's later messages.
	const linkable = ` AND merged_into = '' AND (
		NOT EXISTS (SELECT 1 FROM contact_identities i WHERE i.contact_id = contacts.id AND i.channel IN ('livechat', 'livechat_user', 'email_unverified'))
		OR EXISTS (SELECT 1 FROM contact_identities i WHERE i.contact_id = contacts.id AND i.channel NOT IN ('livechat', 'livechat_user', 'email_unverified')))`
	var existing string
	if link && hint.Email != nil && *hint.Email != "" {
		_ = a.DB.Row(ctx, `SELECT id FROM contacts WHERE email = ?`+linkable+` ORDER BY created_at LIMIT 1`, strings.ToLower(*hint.Email)).Scan(&existing)
	}
	if link && existing == "" && hint.Phone != nil && normPhone(*hint.Phone) != "" {
		_ = a.DB.Row(ctx, `SELECT id FROM contacts WHERE phone = ?`+linkable+` ORDER BY created_at LIMIT 1`, normPhone(*hint.Phone)).Scan(&existing)
	}
	var c *Contact
	if existing != "" {
		c, err = a.GetContact(ctx, existing)
	} else {
		c, err = a.CreateContact(ctx, System, hint)
	}
	if err != nil {
		return nil, err
	}
	res, err := a.DB.X(ctx, `INSERT INTO contact_identities (id, contact_id, channel, external_id, created_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (channel, external_id) DO NOTHING`, db.NewID(), c.ID, channel, externalID, db.Now())
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// Another instance registered this sender first: use its contact and
		// drop the one we just made.
		if existing == "" {
			_, _ = a.DB.X(ctx, `DELETE FROM contacts WHERE id = ?`, c.ID)
		}
		if err := a.DB.Row(ctx, `SELECT contact_id FROM contact_identities WHERE channel = ? AND external_id = ?`, channel, externalID).Scan(&cid); err != nil {
			return nil, err
		}
		return a.GetContact(ctx, cid)
	}
	return a.GetContact(ctx, c.ID)
}

// ContactExternalID returns the contact's id on a channel (WhatsApp number,
// Telegram chat id ...).
func (a *App) ContactExternalID(ctx context.Context, contactID, channel string) string {
	var id string
	_ = a.DB.Row(ctx, `SELECT external_id FROM contact_identities WHERE contact_id = ? AND channel = ? ORDER BY created_at DESC LIMIT 1`,
		contactID, channel).Scan(&id)
	return id
}

// identityChannel is the namespace of an inbox's sender ids. Messenger and
// Instagram hand out ids per Page or account, so the same number can mean two
// different people; the namespace includes the account.
func (i *Inbox) identityChannel() string {
	switch i.Channel {
	case "messenger":
		return "messenger:" + cfgString(i.Config["page_id"])
	case "instagram":
		return "instagram:" + cfgString(i.Config["instagram_id"])
	case "api":
		return "api:" + i.ID
	}
	return i.Channel
}

// adoptIdentity moves an id stored before namespaces existed into this
// inbox's namespace, if its contact has talked through this inbox. Ids that
// belong to another Page are left alone.
func (a *App) adoptIdentity(ctx context.Context, inbox *Inbox, externalID string) {
	scoped := inbox.identityChannel()
	if scoped == inbox.Channel {
		return
	}
	_, _ = a.DB.X(ctx, `UPDATE contact_identities SET channel = ? WHERE channel = ? AND external_id = ?
		AND EXISTS (SELECT 1 FROM conversations c WHERE c.contact_id = contact_identities.contact_id AND c.inbox_id = ?)
		AND NOT EXISTS (SELECT 1 FROM contact_identities o WHERE o.channel = ? AND o.external_id = ?)`,
		scoped, inbox.Channel, externalID, inbox.ID, scoped, externalID)
}

// recipientID is the contact's id for sending through an inbox.
func (a *App) recipientID(ctx context.Context, inbox *Inbox, contactID string) string {
	if id := a.ContactExternalID(ctx, contactID, inbox.identityChannel()); id != "" {
		return id
	}
	// Stored before namespaces: usable when it is the only one.
	var id string
	var n int
	if a.DB.Row(ctx, `SELECT COUNT(*), COALESCE(MAX(external_id), '') FROM contact_identities WHERE contact_id = ? AND channel = ?`, contactID, inbox.Channel).Scan(&n, &id) == nil && n == 1 {
		return id
	}
	return ""
}

// contactFor finds the contact behind a sender id without creating one.
func (a *App) contactFor(ctx context.Context, inbox *Inbox, externalID string) *Contact {
	a.adoptIdentity(ctx, inbox, externalID)
	var cid string
	if a.DB.Row(ctx, `SELECT contact_id FROM contact_identities WHERE channel = ? AND external_id = ?`, inbox.identityChannel(), externalID).Scan(&cid) != nil {
		return nil
	}
	c, err := a.GetContact(ctx, cid)
	if err != nil {
		return nil
	}
	return c
}

// SeesContact reports whether u may work with a contact at all: someone
// whose conversations are all out of u's view is off limits.
func (a *App) SeesContact(ctx context.Context, u *User, contactID string) (bool, error) {
	if u == nil || u.Can("conversations:read_all") {
		return true, nil
	}
	_, all, err := a.ListConversations(ctx, nil, ConvFilter{ContactID: contactID, Limit: 1})
	if err != nil || all == 0 {
		return err == nil, err
	}
	_, mine, err := a.ListConversations(ctx, u, ConvFilter{ContactID: contactID, Limit: 1})
	return mine > 0, err
}

// MergeContacts folds source into target: conversations, identities and any
// blank fields move over, and source is kept as a tombstone pointing at
// target.
func (a *App) MergeContacts(ctx context.Context, actor Actor, targetID, sourceID string) (*Contact, error) {
	if targetID == sourceID {
		return nil, Invalid("Pick two different contacts")
	}
	t, err := a.GetContact(ctx, targetID)
	if err != nil {
		return nil, err
	}
	s, err := a.GetContact(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	if t.Name == "" {
		t.Name = s.Name
	}
	if t.Email == "" {
		t.Email = s.Email
	}
	if t.Phone == "" {
		t.Phone = s.Phone
	}
	if t.Avatar == "" {
		t.Avatar = s.Avatar
	}
	if t.Language == "" {
		t.Language = s.Language
	}
	for k, v := range s.Attributes {
		if _, ok := t.Attributes[k]; !ok {
			t.Attributes[k] = v
		}
	}
	if s.Notes != "" {
		t.Notes = strings.TrimSpace(t.Notes + "\n\n" + s.Notes)
	}
	err = a.DB.Tx(ctx, func(tx *db.Tx) error {
		// Lock both rows, then make sure neither was merged away meanwhile;
		// merging X into Y and Y into X at once would otherwise hide both.
		if _, err := tx.X(ctx, `UPDATE contacts SET updated_at = updated_at WHERE id IN (?, ?)`, t.ID, s.ID); err != nil {
			return err
		}
		var tm, sm string
		if err := tx.Row(ctx, `SELECT merged_into FROM contacts WHERE id = ?`, t.ID).Scan(&tm); err != nil {
			return ErrNotFound
		}
		if err := tx.Row(ctx, `SELECT merged_into FROM contacts WHERE id = ?`, s.ID).Scan(&sm); err != nil {
			return ErrNotFound
		}
		if tm != "" || sm != "" {
			return Invalid("One of these contacts was already merged into another")
		}
		if _, err := tx.X(ctx, `UPDATE conversations SET contact_id = ? WHERE contact_id = ?`, t.ID, s.ID); err != nil {
			return err
		}
		if _, err := tx.X(ctx, `UPDATE contact_identities SET contact_id = ? WHERE contact_id = ?`, t.ID, s.ID); err != nil {
			return err
		}
		// Portal sign-ins belonged to the source's address; they end here
		// rather than opening the merged history.
		if _, err := tx.X(ctx, `DELETE FROM portal_tokens WHERE contact_id = ?`, s.ID); err != nil {
			return err
		}
		// Free the source's email/phone so lookups land on the target.
		if _, err := tx.X(ctx, `UPDATE contacts SET merged_into = ?, email = '', phone = '', updated_at = ? WHERE id = ?`, t.ID, db.Now(), s.ID); err != nil {
			return err
		}
		_, err := tx.X(ctx, `UPDATE contacts SET name=?, email=?, phone=?, avatar=?, language=?, attributes=?, notes=?, updated_at=? WHERE id=?`,
			t.Name, t.Email, t.Phone, t.Avatar, t.Language, mustJSON(t.Attributes), t.Notes, db.Now(), t.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	a.Audit(ctx, actor, "contact.merged", "contact", t.ID, map[string]any{"merged": s.ID, "merged_name": s.DisplayName()})
	return a.GetContact(ctx, t.ID)
}

// DuplicateCandidates suggests contacts that share an email, phone or name.
func (a *App) DuplicateCandidates(ctx context.Context, id string) ([]*Contact, error) {
	c, err := a.GetContact(ctx, id)
	if err != nil {
		return nil, err
	}
	var conds []string
	var args []any
	if c.Email != "" {
		conds = append(conds, `email = ?`)
		args = append(args, c.Email)
	}
	if c.Phone != "" {
		conds = append(conds, `phone = ?`)
		args = append(args, c.Phone)
	}
	if c.Name != "" {
		conds = append(conds, `lower(name) = ?`)
		args = append(args, strings.ToLower(c.Name))
	}
	if len(conds) == 0 {
		return []*Contact{}, nil
	}
	q := `SELECT ` + contactCols + ` FROM contacts WHERE id <> ? AND merged_into = '' AND (` + strings.Join(conds, " OR ") + `) LIMIT 10`
	rows, err := a.DB.Q(ctx, q, append([]any{id}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Contact{}
	for rows.Next() {
		d, err := scanContact(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
