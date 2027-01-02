package db

import (
	"context"
	"fmt"
	"strings"
)

// migrations run in order, once each. The SQL is portable between SQLite and
// Postgres: ids are TEXT, timestamps are BIGINT unix milliseconds, flags are
// INTEGER 0/1 and structured data is JSON stored as TEXT.
var migrations = []string{
	// 1: initial schema
	`
CREATE TABLE settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE roles (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL UNIQUE,
	description TEXT NOT NULL DEFAULT '',
	permissions TEXT NOT NULL DEFAULT '[]',
	builtin INTEGER NOT NULL DEFAULT 0,
	created_at BIGINT NOT NULL
);

CREATE TABLE users (
	id TEXT PRIMARY KEY,
	email TEXT NOT NULL UNIQUE,
	name TEXT NOT NULL,
	password_hash TEXT NOT NULL DEFAULT '',
	role_id TEXT NOT NULL REFERENCES roles(id),
	avatar TEXT NOT NULL DEFAULT '',
	locale TEXT NOT NULL DEFAULT 'en',
	status TEXT NOT NULL DEFAULT 'active',
	availability TEXT NOT NULL DEFAULT 'offline',
	totp_secret TEXT NOT NULL DEFAULT '',
	totp_enabled INTEGER NOT NULL DEFAULT 0,
	max_open INTEGER NOT NULL DEFAULT 0,
	is_bot INTEGER NOT NULL DEFAULT 0,
	last_seen_at BIGINT NOT NULL DEFAULT 0,
	created_at BIGINT NOT NULL,
	updated_at BIGINT NOT NULL
);

CREATE TABLE teams (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL UNIQUE,
	emoji TEXT NOT NULL DEFAULT '',
	auto_assign INTEGER NOT NULL DEFAULT 1,
	created_at BIGINT NOT NULL
);

CREATE TABLE team_members (
	team_id TEXT NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	PRIMARY KEY (team_id, user_id)
);

CREATE TABLE sessions (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	mfa_pending INTEGER NOT NULL DEFAULT 0,
	ip TEXT NOT NULL DEFAULT '',
	user_agent TEXT NOT NULL DEFAULT '',
	expires_at BIGINT NOT NULL,
	created_at BIGINT NOT NULL
);
CREATE INDEX idx_sessions_user ON sessions(user_id);

CREATE TABLE api_keys (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	prefix TEXT NOT NULL,
	key_hash TEXT NOT NULL UNIQUE,
	last_used_at BIGINT NOT NULL DEFAULT 0,
	created_at BIGINT NOT NULL
);

CREATE TABLE inboxes (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	channel TEXT NOT NULL,
	config TEXT NOT NULL DEFAULT '{}',
	enabled INTEGER NOT NULL DEFAULT 1,
	team_id TEXT REFERENCES teams(id) ON DELETE SET NULL,
	ai_enabled INTEGER NOT NULL DEFAULT 0,
	csat_enabled INTEGER NOT NULL DEFAULT 1,
	language TEXT NOT NULL DEFAULT '',
	created_at BIGINT NOT NULL
);

CREATE TABLE contacts (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL DEFAULT '',
	email TEXT NOT NULL DEFAULT '',
	phone TEXT NOT NULL DEFAULT '',
	avatar TEXT NOT NULL DEFAULT '',
	language TEXT NOT NULL DEFAULT '',
	attributes TEXT NOT NULL DEFAULT '{}',
	notes TEXT NOT NULL DEFAULT '',
	blocked INTEGER NOT NULL DEFAULT 0,
	merged_into TEXT NOT NULL DEFAULT '',
	created_at BIGINT NOT NULL,
	updated_at BIGINT NOT NULL
);
CREATE INDEX idx_contacts_email ON contacts(email);
CREATE INDEX idx_contacts_phone ON contacts(phone);

CREATE TABLE contact_identities (
	id TEXT PRIMARY KEY,
	contact_id TEXT NOT NULL REFERENCES contacts(id) ON DELETE CASCADE,
	channel TEXT NOT NULL,
	external_id TEXT NOT NULL,
	created_at BIGINT NOT NULL,
	UNIQUE (channel, external_id)
);
CREATE INDEX idx_identities_contact ON contact_identities(contact_id);

CREATE TABLE conversations (
	id TEXT PRIMARY KEY,
	number BIGINT NOT NULL UNIQUE,
	inbox_id TEXT NOT NULL REFERENCES inboxes(id) ON DELETE CASCADE,
	contact_id TEXT NOT NULL REFERENCES contacts(id) ON DELETE CASCADE,
	subject TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'open',
	priority TEXT NOT NULL DEFAULT 'normal',
	assignee_id TEXT REFERENCES users(id) ON DELETE SET NULL,
	team_id TEXT REFERENCES teams(id) ON DELETE SET NULL,
	language TEXT NOT NULL DEFAULT '',
	snoozed_until BIGINT NOT NULL DEFAULT 0,
	attributes TEXT NOT NULL DEFAULT '{}',
	external_ref TEXT NOT NULL DEFAULT '',
	ai_active INTEGER NOT NULL DEFAULT 0,
	sla_policy_id TEXT NOT NULL DEFAULT '',
	sla_first_due BIGINT NOT NULL DEFAULT 0,
	sla_resolve_due BIGINT NOT NULL DEFAULT 0,
	sla_breached INTEGER NOT NULL DEFAULT 0,
	first_response_at BIGINT NOT NULL DEFAULT 0,
	resolved_at BIGINT NOT NULL DEFAULT 0,
	waiting_since BIGINT NOT NULL DEFAULT 0,
	last_message_at BIGINT NOT NULL DEFAULT 0,
	last_preview TEXT NOT NULL DEFAULT '',
	created_at BIGINT NOT NULL,
	updated_at BIGINT NOT NULL
);
CREATE INDEX idx_conv_status ON conversations(status, last_message_at);
CREATE INDEX idx_conv_assignee ON conversations(assignee_id, status);
CREATE INDEX idx_conv_contact ON conversations(contact_id);
CREATE INDEX idx_conv_team ON conversations(team_id, status);
CREATE INDEX idx_conv_ref ON conversations(external_ref);

CREATE TABLE conversation_tags (
	conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
	tag TEXT NOT NULL,
	PRIMARY KEY (conversation_id, tag)
);
CREATE INDEX idx_conv_tags_tag ON conversation_tags(tag);

CREATE TABLE conversation_participants (
	conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	last_read_at BIGINT NOT NULL DEFAULT 0,
	PRIMARY KEY (conversation_id, user_id)
);

CREATE TABLE messages (
	id TEXT PRIMARY KEY,
	conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
	kind TEXT NOT NULL,
	sender_type TEXT NOT NULL,
	sender_id TEXT NOT NULL DEFAULT '',
	content TEXT NOT NULL DEFAULT '',
	content_type TEXT NOT NULL DEFAULT 'text',
	translation TEXT NOT NULL DEFAULT '',
	translation_lang TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'sent',
	external_id TEXT NOT NULL DEFAULT '',
	meta TEXT NOT NULL DEFAULT '{}',
	created_at BIGINT NOT NULL
);
CREATE INDEX idx_messages_conv ON messages(conversation_id, created_at);
CREATE INDEX idx_messages_ext ON messages(external_id);

CREATE TABLE attachments (
	id TEXT PRIMARY KEY,
	message_id TEXT REFERENCES messages(id) ON DELETE CASCADE,
	filename TEXT NOT NULL,
	mime TEXT NOT NULL,
	size BIGINT NOT NULL,
	path TEXT NOT NULL,
	created_at BIGINT NOT NULL
);
CREATE INDEX idx_attachments_msg ON attachments(message_id);

CREATE TABLE tags (
	name TEXT PRIMARY KEY,
	color TEXT NOT NULL DEFAULT '#64748b',
	created_at BIGINT NOT NULL
);

CREATE TABLE config_items (
	id TEXT PRIMARY KEY,
	kind TEXT NOT NULL,
	name TEXT NOT NULL,
	data TEXT NOT NULL DEFAULT '{}',
	enabled INTEGER NOT NULL DEFAULT 1,
	position INTEGER NOT NULL DEFAULT 0,
	created_at BIGINT NOT NULL,
	updated_at BIGINT NOT NULL
);
CREATE INDEX idx_config_kind ON config_items(kind, position);

CREATE TABLE csat (
	id TEXT PRIMARY KEY,
	conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
	token TEXT NOT NULL UNIQUE,
	rating INTEGER NOT NULL DEFAULT 0,
	comment TEXT NOT NULL DEFAULT '',
	agent_id TEXT NOT NULL DEFAULT '',
	created_at BIGINT NOT NULL,
	responded_at BIGINT NOT NULL DEFAULT 0
);

CREATE TABLE hc_collections (
	id TEXT PRIMARY KEY,
	slug TEXT NOT NULL,
	locale TEXT NOT NULL DEFAULT 'en',
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	icon TEXT NOT NULL DEFAULT '',
	position INTEGER NOT NULL DEFAULT 0,
	created_at BIGINT NOT NULL,
	UNIQUE (slug, locale)
);

CREATE TABLE hc_articles (
	id TEXT PRIMARY KEY,
	collection_id TEXT REFERENCES hc_collections(id) ON DELETE SET NULL,
	slug TEXT NOT NULL,
	locale TEXT NOT NULL DEFAULT 'en',
	group_id TEXT NOT NULL,
	title TEXT NOT NULL,
	summary TEXT NOT NULL DEFAULT '',
	body TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'draft',
	ai_source INTEGER NOT NULL DEFAULT 1,
	views BIGINT NOT NULL DEFAULT 0,
	helpful BIGINT NOT NULL DEFAULT 0,
	not_helpful BIGINT NOT NULL DEFAULT 0,
	author_id TEXT NOT NULL DEFAULT '',
	position INTEGER NOT NULL DEFAULT 0,
	created_at BIGINT NOT NULL,
	updated_at BIGINT NOT NULL,
	UNIQUE (slug, locale)
);
CREATE INDEX idx_articles_group ON hc_articles(group_id);

CREATE TABLE audit_logs (
	id TEXT PRIMARY KEY,
	actor_type TEXT NOT NULL,
	actor_id TEXT NOT NULL DEFAULT '',
	actor_name TEXT NOT NULL DEFAULT '',
	action TEXT NOT NULL,
	target_type TEXT NOT NULL DEFAULT '',
	target_id TEXT NOT NULL DEFAULT '',
	meta TEXT NOT NULL DEFAULT '{}',
	ip TEXT NOT NULL DEFAULT '',
	created_at BIGINT NOT NULL
);
CREATE INDEX idx_audit_created ON audit_logs(created_at);

CREATE TABLE notifications (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	kind TEXT NOT NULL,
	title TEXT NOT NULL,
	body TEXT NOT NULL DEFAULT '',
	conversation_id TEXT NOT NULL DEFAULT '',
	read_at BIGINT NOT NULL DEFAULT 0,
	created_at BIGINT NOT NULL
);
CREATE INDEX idx_notif_user ON notifications(user_id, read_at);

CREATE TABLE jobs (
	id TEXT PRIMARY KEY,
	kind TEXT NOT NULL,
	payload TEXT NOT NULL DEFAULT '{}',
	status TEXT NOT NULL DEFAULT 'queued',
	attempts INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT '',
	run_at BIGINT NOT NULL,
	created_at BIGINT NOT NULL
);
CREATE INDEX idx_jobs_due ON jobs(status, run_at);

CREATE TABLE portal_tokens (
	id TEXT PRIMARY KEY,
	contact_id TEXT NOT NULL REFERENCES contacts(id) ON DELETE CASCADE,
	kind TEXT NOT NULL DEFAULT 'session',
	expires_at BIGINT NOT NULL,
	created_at BIGINT NOT NULL
);
`,
	// 2: remember the last accepted TOTP step so a code can't be replayed.
	`ALTER TABLE users ADD COLUMN totp_last_step BIGINT NOT NULL DEFAULT 0;`,
	// 3: race-free conversation numbers, inbound dedupe, job leases and the
	// SLA clock's start (reset when a conversation reopens).
	`
CREATE TABLE counters (
	name TEXT PRIMARY KEY,
	n BIGINT NOT NULL
);
INSERT INTO counters (name, n) SELECT 'conversation', COALESCE(MAX(number), 1000) FROM conversations;
CREATE TABLE inbound_seen (
	inbox_id TEXT NOT NULL,
	external_id TEXT NOT NULL,
	created_at BIGINT NOT NULL,
	PRIMARY KEY (inbox_id, external_id)
);
CREATE INDEX idx_inbound_seen_age ON inbound_seen(created_at);
ALTER TABLE jobs ADD COLUMN claimed_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE conversations ADD COLUMN sla_started_at BIGINT NOT NULL DEFAULT 0;
`,
	// 4: reliable sending and receiving, scoped credentials, channel health and
	// report history.
	`
ALTER TABLE users ADD COLUMN totp_pending TEXT NOT NULL DEFAULT '';
ALTER TABLE api_keys ADD COLUMN expires_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE api_keys ADD COLUMN permissions TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN job_key TEXT;
DELETE FROM jobs WHERE kind = 'send_message' AND id NOT IN (SELECT MIN(id) FROM jobs WHERE kind = 'send_message' GROUP BY payload);
UPDATE jobs SET job_key = 'send:' || substr(payload, 16, 26) WHERE kind = 'send_message' AND payload LIKE '{"message_id":"%';
CREATE UNIQUE INDEX idx_jobs_key ON jobs(job_key);
CREATE TABLE message_parts (
	message_id TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
	part INTEGER NOT NULL,
	external_id TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	updated_at BIGINT NOT NULL,
	PRIMARY KEY (message_id, part)
);
CREATE INDEX idx_parts_ext ON message_parts(external_id);
CREATE TABLE inbox_health (
	inbox_id TEXT PRIMARY KEY REFERENCES inboxes(id) ON DELETE CASCADE,
	data TEXT NOT NULL DEFAULT '{}',
	updated_at BIGINT NOT NULL
);
CREATE TABLE tool_runs (
	run_key TEXT PRIMARY KEY,
	conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
	tool TEXT NOT NULL,
	status TEXT NOT NULL,
	result TEXT NOT NULL DEFAULT '',
	created_at BIGINT NOT NULL
);
CREATE INDEX idx_tool_runs_age ON tool_runs(created_at);
CREATE TABLE resolutions (
	id TEXT PRIMARY KEY,
	conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
	agent_id TEXT NOT NULL DEFAULT '',
	resolved_at BIGINT NOT NULL,
	reopened_at BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX idx_resolutions_at ON resolutions(resolved_at);
CREATE INDEX idx_resolutions_conv ON resolutions(conversation_id);
INSERT INTO resolutions (id, conversation_id, agent_id, resolved_at)
	SELECT id, id, COALESCE(assignee_id, ''), resolved_at FROM conversations WHERE resolved_at > 0;
ALTER TABLE conversations ADD COLUMN first_responder_id TEXT NOT NULL DEFAULT '';
UPDATE conversations SET first_responder_id = COALESCE((SELECT m.sender_id FROM messages m WHERE m.conversation_id = conversations.id
	AND m.kind = 'outgoing' AND m.sender_type = 'agent' ORDER BY m.created_at LIMIT 1), '') WHERE first_response_at > 0;
ALTER TABLE conversations ADD COLUMN ai_handoff_at BIGINT NOT NULL DEFAULT 0;
UPDATE conversations SET ai_handoff_at = updated_at WHERE EXISTS (SELECT 1 FROM messages m WHERE m.conversation_id = conversations.id
	AND m.kind = 'note' AND m.sender_type = 'bot' AND m.content LIKE 'Handed off to the team:%');
`,
}

// Migrate applies any migration that has not run yet.
func (d *DB) Migrate(ctx context.Context) error {
	if d.Driver == "postgres" {
		// Two instances starting together must not both migrate. The lock
		// is per session, so hold one connection for the whole run.
		conn, err := d.Conn(ctx)
		if err != nil {
			return err
		}
		defer conn.Close()
		if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(7240114)`); err != nil {
			return err
		}
		defer func() { _, _ = conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(7240114)`) }()
	}
	if _, err := d.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at BIGINT NOT NULL)`); err != nil {
		return err
	}
	var current int
	if err := d.Row(ctx, `SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&current); err != nil {
		return err
	}
	for i := current; i < len(migrations); i++ {
		version := i + 1
		err := d.Tx(ctx, func(tx *Tx) error {
			for _, stmt := range splitSQL(migrations[i]) {
				if _, err := tx.ExecContext(ctx, stmt); err != nil {
					return fmt.Errorf("migration %d: %w\n%s", version, err, stmt)
				}
			}
			_, err := tx.X(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, version, Now())
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func splitSQL(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ";") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}
