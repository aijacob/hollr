package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/aijacob/hollr/internal/db"
)

// ConfigItem is a named configuration object (macro, automation, SLA policy,
// webhook, AI action ...). Each kind has its own data shape, decoded by the
// typed helpers below.
type ConfigItem struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"`
	Name      string          `json:"name"`
	Data      json.RawMessage `json:"data"`
	Enabled   bool            `json:"enabled"`
	Position  int             `json:"position"`
	CreatedAt int64           `json:"created_at"`
	UpdatedAt int64           `json:"updated_at"`
}

var ConfigKinds = map[string]string{
	"macro":          "macros:write",
	"automation":     "settings:automations",
	"sla":            "settings:sla",
	"business_hours": "settings:sla",
	"webhook":        "settings:integrations",
	"ai_action":      "settings:ai",
	"mcp_server":     "settings:ai",
	"attribute":      "settings:tags",
	"status":         "settings:tags",
}

// sealedKinds hold credentials (webhook secrets, auth headers) and are
// encrypted at rest.
var sealedKinds = map[string]bool{"webhook": true, "ai_action": true, "mcp_server": true}

func (a *App) ListConfig(ctx context.Context, kind string) ([]ConfigItem, error) {
	rows, err := a.DB.Q(ctx, `SELECT id, kind, name, data, enabled, position, created_at, updated_at
		FROM config_items WHERE kind = ? ORDER BY position, created_at`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConfigItem{}
	for rows.Next() {
		var c ConfigItem
		var data string
		var en int
		if err := rows.Scan(&c.ID, &c.Kind, &c.Name, &data, &en, &c.Position, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		plain, err := a.Unseal(data)
		if err != nil {
			plain = []byte("{}")
		}
		c.Data, c.Enabled = plain, en == 1
		out = append(out, c)
	}
	return out, rows.Err()
}

func (a *App) GetConfig(ctx context.Context, id string) (*ConfigItem, error) {
	var c ConfigItem
	var data string
	var en int
	err := a.DB.Row(ctx, `SELECT id, kind, name, data, enabled, position, created_at, updated_at FROM config_items WHERE id = ?`, id).
		Scan(&c.ID, &c.Kind, &c.Name, &data, &en, &c.Position, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	plain, err := a.Unseal(data)
	if err != nil {
		return nil, err
	}
	c.Data, c.Enabled = plain, en == 1
	return &c, nil
}

func (a *App) SaveConfig(ctx context.Context, actor Actor, c ConfigItem) (*ConfigItem, error) {
	if _, ok := ConfigKinds[c.Kind]; !ok {
		return nil, Invalid("Unknown configuration type")
	}
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		return nil, Invalid("Name is required")
	}
	if len(c.Data) == 0 {
		c.Data = json.RawMessage("{}")
	}
	if !json.Valid(c.Data) {
		return nil, Invalid("Invalid configuration data")
	}
	if err := a.validateConfig(c); err != nil {
		return nil, err
	}
	stored := string(c.Data)
	if sealedKinds[c.Kind] {
		stored = a.Seal(c.Data)
	}
	now := db.Now()
	var err error
	if c.ID == "" {
		c.ID = db.NewID()
		c.CreatedAt = now
		_, err = a.DB.X(ctx, `INSERT INTO config_items (id, kind, name, data, enabled, position, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			c.ID, c.Kind, c.Name, stored, b2i(c.Enabled), c.Position, now, now)
	} else {
		_, err = a.DB.X(ctx, `UPDATE config_items SET name=?, data=?, enabled=?, position=?, updated_at=? WHERE id=? AND kind=?`,
			c.Name, stored, b2i(c.Enabled), c.Position, now, c.ID, c.Kind)
	}
	if err != nil {
		return nil, err
	}
	c.UpdatedAt = now
	a.Audit(ctx, actor, c.Kind+".saved", c.Kind, c.ID, map[string]any{"name": c.Name})
	return &c, nil
}

func (a *App) DeleteConfig(ctx context.Context, actor Actor, kind, id string) error {
	res, err := a.DB.X(ctx, `DELETE FROM config_items WHERE id = ? AND kind = ?`, id, kind)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	a.Audit(ctx, actor, kind+".deleted", kind, id, nil)
	return nil
}

func (a *App) validateConfig(c ConfigItem) error {
	switch c.Kind {
	case "webhook":
		var w Webhook
		_ = json.Unmarshal(c.Data, &w)
		if err := a.CheckOutboundURL(w.URL, "The webhook URL"); err != nil {
			return err
		}
	case "ai_action":
		var x AIAction
		_ = json.Unmarshal(c.Data, &x)
		if err := a.CheckOutboundURL(x.URL, "The action URL"); err != nil {
			return err
		}
		if strings.TrimSpace(x.Description) == "" {
			return Invalid("Describe what the action does, so the AI knows when to use it")
		}
	case "status":
		var s CustomStatus
		_ = json.Unmarshal(c.Data, &s)
		switch s.Category {
		case "open", "pending", "resolved":
		default:
			return Invalid("Pick whether this status counts as open, pending or resolved")
		}
		if !statusSlugRe.MatchString(s.Slug) {
			return Invalid("Status keys use lower-case letters, digits and dashes")
		}
		switch s.Slug {
		case "open", "pending", "snoozed", "resolved", "closed":
			return Invalid("%q is a built-in status", s.Slug)
		}
	case "attribute":
		var at AttributeDef
		_ = json.Unmarshal(c.Data, &at)
		if at.Key == "" || strings.ContainsAny(at.Key, " .") {
			return Invalid("Attribute keys can't be empty or contain spaces or dots")
		}
	}
	return nil
}

// typedConfig decodes every enabled item of kind into T.
func typedConfig[T any](a *App, ctx context.Context, kind string) []struct {
	Item ConfigItem
	Data T
} {
	items, err := a.ListConfig(ctx, kind)
	if err != nil {
		return nil
	}
	var out []struct {
		Item ConfigItem
		Data T
	}
	for _, it := range items {
		if !it.Enabled {
			continue
		}
		var d T
		if json.Unmarshal(it.Data, &d) == nil {
			out = append(out, struct {
				Item ConfigItem
				Data T
			}{it, d})
		}
	}
	return out
}

// ---- typed shapes ----

type Webhook struct {
	URL    string   `json:"url"`
	Events []string `json:"events"`
	Secret string   `json:"secret"`
}

type CustomStatus struct {
	Slug     string `json:"slug"`
	Color    string `json:"color"`
	Category string `json:"category"` // open, pending, resolved
}

type AttributeDef struct {
	Key       string   `json:"key"`
	Type      string   `json:"type"` // text, number, date, boolean, select, link
	Options   []string `json:"options"`
	AppliesTo string   `json:"applies_to"` // contact or conversation
}

var statusSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

// statusesIn returns an SQL list literal, such as ('open','pending','vendor'),
// of every status whose category is one of cats: the built-in ones plus the
// custom statuses filed under them. Slugs are validated on save and again
// here, so they are safe to inline.
func (a *App) statusesIn(ctx context.Context, cats ...string) string {
	var slugs []string
	for _, c := range cats {
		switch c {
		case "open", "pending", "snoozed":
			slugs = append(slugs, c)
		case "resolved":
			slugs = append(slugs, "resolved", "closed")
		}
	}
	for _, st := range typedConfig[CustomStatus](a, ctx, "status") {
		if slices.Contains(cats, st.Data.Category) && statusSlugRe.MatchString(st.Data.Slug) {
			slugs = append(slugs, st.Data.Slug)
		}
	}
	return "('" + strings.Join(slugs, "','") + "')"
}

// statusCategory maps a status (built-in or custom) to its behaviour.
func (a *App) statusCategory(ctx context.Context, status string) string {
	switch status {
	case "open", "pending", "snoozed":
		return status
	case "resolved", "closed":
		return "resolved"
	}
	for _, s := range typedConfig[CustomStatus](a, ctx, "status") {
		if s.Data.Slug == status {
			return s.Data.Category
		}
	}
	return ""
}
