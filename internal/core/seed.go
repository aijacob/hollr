package core

import (
	"context"

	"github.com/aijacob/hollr/internal/db"
)

// seed creates the built-in roles, the AI assistant identity and a starter
// live chat inbox. It is idempotent.
func (a *App) seed(ctx context.Context) error {
	roles := []struct {
		id, name, desc string
		perms          []string
	}{
		{"admin", "Admin", "Full access to everything", []string{"*"}},
		{"supervisor", "Supervisor", "Runs the floor: sees and assigns everything, reads reports", []string{
			"conversations:read_all", "conversations:reply", "conversations:update", "conversations:assign",
			"contacts:read", "contacts:write", "contacts:merge", "reports:read", "helpcenter:write", "macros:write", "audit:read",
		}},
		{"agent", "Agent", "Answers conversations in their teams", []string{
			"conversations:read_team", "conversations:read_assigned", "conversations:reply", "conversations:update",
			"contacts:read", "contacts:write",
		}},
	}
	for _, r := range roles {
		q := `INSERT INTO roles (id, name, description, permissions, builtin, created_at) VALUES (?, ?, ?, ?, 1, ?) ON CONFLICT (id) DO NOTHING`
		if _, err := a.DB.X(ctx, q, r.id, r.name, r.desc, mustJSON(r.perms), db.Now()); err != nil {
			return err
		}
	}

	var bots int
	if err := a.DB.Row(ctx, `SELECT COUNT(*) FROM users WHERE is_bot = 1`).Scan(&bots); err != nil {
		return err
	}
	if bots == 0 {
		now := db.Now()
		_, err := a.DB.X(ctx, `INSERT INTO users (id, email, name, role_id, is_bot, status, availability, created_at, updated_at)
			VALUES (?, 'assistant@hollr.local', 'Hollr AI', 'agent', 1, 'active', 'online', ?, ?)`, db.NewID(), now, now)
		if err != nil {
			return err
		}
	}

	var inboxes int
	if err := a.DB.Row(ctx, `SELECT COUNT(*) FROM inboxes`).Scan(&inboxes); err != nil {
		return err
	}
	if inboxes == 0 {
		cfg := LiveChatConfig{
			Greeting:       "Hi there! How can we help?",
			GreetingAr:     "أهلاً! كيف نقدر نساعدك؟",
			Color:          "#1B1F3B",
			Position:       "right",
			AskEmail:       true,
			AllowedOrigins: []string{},
		}
		_, err := a.DB.X(ctx, `INSERT INTO inboxes (id, name, channel, config, created_at) VALUES (?, 'Website chat', 'livechat', ?, ?)`,
			db.NewID(), a.Seal([]byte(mustJSON(cfg))), db.Now())
		if err != nil {
			return err
		}
	}
	return nil
}
