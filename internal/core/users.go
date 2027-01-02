package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/mail"
	"slices"
	"strings"

	"github.com/aijacob/hollr/internal/db"
	"golang.org/x/crypto/bcrypt"
)

// Permission catalogue. Roles hold a list of these; "*" grants everything.
var Permissions = []struct{ Key, Group, Label string }{
	{"conversations:read_all", "Conversations", "See every conversation"},
	{"conversations:read_team", "Conversations", "See their teams' and unassigned conversations"},
	{"conversations:read_assigned", "Conversations", "See conversations assigned to them"},
	{"conversations:reply", "Conversations", "Reply and add notes"},
	{"conversations:update", "Conversations", "Change status, priority, tags and attributes"},
	{"conversations:assign", "Conversations", "Assign to any agent or team"},
	{"conversations:delete", "Conversations", "Delete conversations"},
	{"contacts:read", "Contacts", "View contacts"},
	{"contacts:write", "Contacts", "Create and edit contacts"},
	{"contacts:merge", "Contacts", "Merge duplicate contacts"},
	{"contacts:delete", "Contacts", "Delete contacts"},
	{"reports:read", "Reports", "View reports and CSAT"},
	{"helpcenter:write", "Help center", "Write and publish articles"},
	{"macros:write", "Settings", "Manage macros"},
	{"settings:general", "Settings", "Workspace settings and branding"},
	{"settings:inboxes", "Settings", "Manage inboxes and channels"},
	{"settings:users", "Settings", "Manage agents"},
	{"settings:teams", "Settings", "Manage teams"},
	{"settings:roles", "Settings", "Manage roles"},
	{"settings:automations", "Settings", "Manage automations and assignment"},
	{"settings:sla", "Settings", "Manage SLA policies and business hours"},
	{"settings:ai", "Settings", "Configure AI, actions and MCP servers"},
	{"settings:integrations", "Settings", "Webhooks, API keys and SSO"},
	{"settings:tags", "Settings", "Manage tags, statuses and custom attributes"},
	{"audit:read", "Settings", "View the activity log"},
}

type User struct {
	ID           string   `json:"id"`
	Email        string   `json:"email"`
	Name         string   `json:"name"`
	RoleID       string   `json:"role_id"`
	RoleName     string   `json:"role_name"`
	Avatar       string   `json:"avatar"`
	Locale       string   `json:"locale"`
	Status       string   `json:"status"`
	Availability string   `json:"availability"`
	TOTPEnabled  bool     `json:"totp_enabled"`
	MaxOpen      int      `json:"max_open"`
	IsBot        bool     `json:"is_bot"`
	LastSeenAt   int64    `json:"last_seen_at"`
	CreatedAt    int64    `json:"created_at"`
	Permissions  []string `json:"permissions"`
	TeamIDs      []string `json:"team_ids"`

	passwordHash string
	totpSecret   string
	perms        map[string]bool
}

func (u *User) Can(p string) bool {
	if u == nil {
		return false
	}
	if u.perms == nil {
		u.perms = map[string]bool{}
		for _, x := range u.Permissions {
			u.perms[x] = true
		}
	}
	return u.perms["*"] || u.perms[p]
}

func (u *User) InTeam(teamID string) bool { return slices.Contains(u.TeamIDs, teamID) }

// CanSeeConversation applies the read_* permissions.
func (u *User) CanSeeConversation(teamID, assigneeID string) bool {
	if u.Can("conversations:read_all") {
		return true
	}
	if assigneeID != "" && assigneeID == u.ID && u.Can("conversations:read_assigned") {
		return true
	}
	if u.Can("conversations:read_team") {
		if teamID == "" && assigneeID == "" {
			return true
		}
		if teamID != "" && u.InTeam(teamID) {
			return true
		}
	}
	return false
}

// Actor identifies who performed an action, for audit logs and activity
// messages.
type Actor struct {
	Type string // user, contact, bot, system, api
	ID   string
	Name string
	IP   string
}

var System = Actor{Type: "system", Name: "Hollr"}

func UserActor(u *User, ip string) Actor {
	return Actor{Type: "user", ID: u.ID, Name: u.Name, IP: ip}
}

const userCols = `u.id, u.email, u.name, u.role_id, r.name, r.permissions, u.avatar, u.locale, u.status, u.availability,
	u.totp_enabled, u.totp_secret, u.max_open, u.is_bot, u.last_seen_at, u.created_at, u.password_hash`

func scanUser(sc interface{ Scan(...any) error }) (*User, error) {
	var u User
	var perms string
	var totp, bot int
	err := sc.Scan(&u.ID, &u.Email, &u.Name, &u.RoleID, &u.RoleName, &perms, &u.Avatar, &u.Locale, &u.Status,
		&u.Availability, &totp, &u.totpSecret, &u.MaxOpen, &bot, &u.LastSeenAt, &u.CreatedAt, &u.passwordHash)
	if err != nil {
		return nil, err
	}
	u.TOTPEnabled, u.IsBot = totp == 1, bot == 1
	_ = json.Unmarshal([]byte(perms), &u.Permissions)
	u.Can("") // build the permission set now; the hub reads it from many goroutines
	return &u, nil
}

func (a *App) loadTeams(ctx context.Context, users ...*User) error {
	if len(users) == 0 {
		return nil
	}
	byID := map[string]*User{}
	for _, u := range users {
		u.TeamIDs = []string{}
		byID[u.ID] = u
	}
	rows, err := a.DB.Q(ctx, `SELECT team_id, user_id FROM team_members`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var t, uid string
		if err := rows.Scan(&t, &uid); err != nil {
			return err
		}
		if u, ok := byID[uid]; ok {
			u.TeamIDs = append(u.TeamIDs, t)
		}
	}
	return rows.Err()
}

func (a *App) GetUser(ctx context.Context, id string) (*User, error) {
	u, err := scanUser(a.DB.Row(ctx, `SELECT `+userCols+` FROM users u JOIN roles r ON r.id = u.role_id WHERE u.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return u, a.loadTeams(ctx, u)
}

func (a *App) GetUserByEmail(ctx context.Context, email string) (*User, error) {
	u, err := scanUser(a.DB.Row(ctx, `SELECT `+userCols+` FROM users u JOIN roles r ON r.id = u.role_id WHERE lower(u.email) = ?`,
		strings.ToLower(strings.TrimSpace(email))))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return u, a.loadTeams(ctx, u)
}

func (a *App) ListUsers(ctx context.Context, includeBots bool) ([]*User, error) {
	q := `SELECT ` + userCols + ` FROM users u JOIN roles r ON r.id = u.role_id`
	if !includeBots {
		q += ` WHERE u.is_bot = 0`
	}
	q += ` ORDER BY u.name`
	rows, err := a.DB.Q(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	online := a.Hub.Online()
	for _, u := range out {
		if !online[u.ID] && u.Availability == "online" {
			u.Availability = "offline"
		}
	}
	return out, a.loadTeams(ctx, out...)
}

type UserInput struct {
	Email    string   `json:"email"`
	Name     string   `json:"name"`
	Password string   `json:"password"`
	RoleID   string   `json:"role_id"`
	Locale   string   `json:"locale"`
	Status   string   `json:"status"`
	MaxOpen  int      `json:"max_open"`
	TeamIDs  []string `json:"team_ids"`
}

func validEmail(e string) bool {
	addr, err := mail.ParseAddress(e)
	return err == nil && addr.Address == e
}

// newAgent is a validated agent that hasn't been written yet.
type newAgent struct {
	id, hash string
	in       UserInput
}

func newUser(in UserInput) (*newAgent, error) {
	in.Email = strings.ToLower(strings.TrimSpace(in.Email))
	in.Name = strings.TrimSpace(in.Name)
	if !validEmail(in.Email) {
		return nil, Invalid("Enter a valid email address")
	}
	if in.Name == "" {
		return nil, Invalid("Name is required")
	}
	in.RoleID, in.Locale = orDefault(in.RoleID, "agent"), orDefault(in.Locale, "en")
	n := &newAgent{id: db.NewID(), in: in}
	if in.Password != "" {
		if err := checkPassword(in.Password); err != nil {
			return nil, err
		}
		h, err := bcrypt.GenerateFromPassword([]byte(in.Password), 12)
		if err != nil {
			return nil, err
		}
		n.hash = string(h)
	}
	return n, nil
}

func (n *newAgent) insert(ctx context.Context, tx *db.Tx) error {
	now := db.Now()
	_, err := tx.X(ctx, `INSERT INTO users (id, email, name, password_hash, role_id, locale, max_open, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, n.id, n.in.Email, n.in.Name, n.hash, n.in.RoleID, n.in.Locale, n.in.MaxOpen, now, now)
	if isUnique(err) {
		return Invalid("An agent with this email already exists")
	}
	if err != nil {
		return err
	}
	return setTeams(ctx, tx, n.id, n.in.TeamIDs)
}

func (a *App) CreateUser(ctx context.Context, actor Actor, in UserInput) (*User, error) {
	n, err := newUser(in)
	if err != nil {
		return nil, err
	}
	if err := a.DB.Tx(ctx, func(tx *db.Tx) error { return n.insert(ctx, tx) }); err != nil {
		return nil, err
	}
	a.Audit(ctx, actor, "user.created", "user", n.id, map[string]any{"email": n.in.Email})
	return a.GetUser(ctx, n.id)
}

func setTeams(ctx context.Context, tx *db.Tx, userID string, teams []string) error {
	if teams == nil {
		return nil
	}
	if _, err := tx.X(ctx, `DELETE FROM team_members WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for _, t := range teams {
		if _, err := tx.X(ctx, `INSERT INTO team_members (team_id, user_id) VALUES (?, ?)`, t, userID); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) UpdateUser(ctx context.Context, actor Actor, id string, in UserInput) (*User, error) {
	u, err := a.GetUser(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.Name != "" {
		u.Name = strings.TrimSpace(in.Name)
	}
	if in.Email != "" {
		e := strings.ToLower(strings.TrimSpace(in.Email))
		if !validEmail(e) {
			return nil, Invalid("Enter a valid email address")
		}
		u.Email = e
	}
	if in.RoleID != "" {
		if u.RoleID == "admin" && in.RoleID != "admin" {
			if n, _ := a.countAdmins(ctx); n <= 1 {
				return nil, Invalid("You can't remove the last admin")
			}
		}
		u.RoleID = in.RoleID
	}
	if in.Locale != "" {
		u.Locale = in.Locale
	}
	if in.Status == "active" || in.Status == "disabled" {
		if in.Status == "disabled" && u.RoleID == "admin" {
			if n, _ := a.countAdmins(ctx); n <= 1 {
				return nil, Invalid("You can't disable the last admin")
			}
		}
		u.Status = in.Status
	}
	if in.MaxOpen >= 0 {
		u.MaxOpen = in.MaxOpen
	}
	err = a.DB.Tx(ctx, func(tx *db.Tx) error {
		_, err := tx.X(ctx, `UPDATE users SET name=?, email=?, role_id=?, locale=?, status=?, max_open=?, updated_at=? WHERE id=?`,
			u.Name, u.Email, u.RoleID, u.Locale, u.Status, u.MaxOpen, db.Now(), id)
		if err != nil {
			if isUnique(err) {
				return Invalid("An agent with this email already exists")
			}
			return err
		}
		if in.Password != "" {
			if err := checkPassword(in.Password); err != nil {
				return err
			}
			h, err := bcrypt.GenerateFromPassword([]byte(in.Password), 12)
			if err != nil {
				return err
			}
			if _, err := tx.X(ctx, `UPDATE users SET password_hash=? WHERE id=?`, string(h), id); err != nil {
				return err
			}
			if _, err := tx.X(ctx, `DELETE FROM sessions WHERE user_id=?`, id); err != nil {
				return err
			}
		}
		if u.Status == "disabled" {
			if _, err := tx.X(ctx, `DELETE FROM sessions WHERE user_id=?`, id); err != nil {
				return err
			}
		}
		return setTeams(ctx, tx, id, in.TeamIDs)
	})
	if err != nil {
		return nil, err
	}
	a.Audit(ctx, actor, "user.updated", "user", id, nil)
	return a.GetUser(ctx, id)
}

func (a *App) DeleteUser(ctx context.Context, actor Actor, id string) error {
	u, err := a.GetUser(ctx, id)
	if err != nil {
		return err
	}
	if u.IsBot {
		return Invalid("The AI assistant can't be deleted")
	}
	if u.RoleID == "admin" {
		if n, _ := a.countAdmins(ctx); n <= 1 {
			return Invalid("You can't delete the last admin")
		}
	}
	if _, err := a.DB.X(ctx, `DELETE FROM users WHERE id = ?`, id); err != nil {
		return err
	}
	a.Audit(ctx, actor, "user.deleted", "user", id, map[string]any{"email": u.Email})
	return nil
}

func (a *App) countAdmins(ctx context.Context) (int, error) {
	var n int
	err := a.DB.Row(ctx, `SELECT COUNT(*) FROM users WHERE role_id = 'admin' AND status = 'active' AND is_bot = 0`).Scan(&n)
	return n, err
}

func (a *App) SetAvailability(ctx context.Context, u *User, availability string) error {
	switch availability {
	case "online", "away", "offline":
	default:
		return Invalid("Unknown availability")
	}
	_, err := a.DB.X(ctx, `UPDATE users SET availability = ?, last_seen_at = ? WHERE id = ?`, availability, db.Now(), u.ID)
	if err == nil {
		a.Hub.Publish(Event{Type: "agent.availability", Data: map[string]string{"id": u.ID, "availability": availability}})
		if availability != "online" && a.Assignment().ReassignOnAway {
			a.reassignWaiting(ctx, u)
		}
	}
	return err
}

// UpdateProfile changes a person's own profile. Empty name and locale, and a
// nil avatar, are left as they are.
func (a *App) UpdateProfile(ctx context.Context, u *User, name, locale string, newAvatar *string) error {
	name, locale, avatar := orDefault(strings.TrimSpace(name), u.Name), orDefault(locale, u.Locale), u.Avatar
	if newAvatar != nil {
		if avatar = strings.TrimSpace(*newAvatar); !validAvatar(avatar) && avatar != u.Avatar {
			return Invalid("The avatar must be an https:// image address")
		}
	}
	_, err := a.DB.X(ctx, `UPDATE users SET name=?, locale=?, avatar=?, updated_at=? WHERE id=?`, name, locale, avatar, db.Now(), u.ID)
	return err
}

func checkPassword(p string) error {
	if len(p) < 10 {
		return Invalid("Passwords need at least 10 characters")
	}
	if len(p) > 72 {
		return Invalid("Passwords can be at most 72 characters")
	}
	return nil
}

// BotUser returns the built-in AI assistant identity.
func (a *App) BotUser(ctx context.Context) *User {
	var id string
	_ = a.DB.Row(ctx, `SELECT id FROM users WHERE is_bot = 1 LIMIT 1`).Scan(&id)
	u, _ := a.GetUser(ctx, id)
	if u == nil {
		u = &User{ID: "", Name: "Hollr AI", IsBot: true}
	}
	return u
}

// ---- roles ----

type Role struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Permissions []string `json:"permissions"`
	Builtin     bool     `json:"builtin"`
	Users       int      `json:"users"`
}

func (a *App) ListRoles(ctx context.Context) ([]Role, error) {
	rows, err := a.DB.Q(ctx, `SELECT r.id, r.name, r.description, r.permissions, r.builtin,
		(SELECT COUNT(*) FROM users u WHERE u.role_id = r.id AND u.is_bot = 0) FROM roles r ORDER BY r.builtin DESC, r.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Role{}
	for rows.Next() {
		var r Role
		var perms string
		var builtin int
		if err := rows.Scan(&r.ID, &r.Name, &r.Description, &perms, &builtin, &r.Users); err != nil {
			return nil, err
		}
		r.Builtin = builtin == 1
		r.Permissions = []string{}
		_ = json.Unmarshal([]byte(perms), &r.Permissions)
		out = append(out, r)
	}
	return out, rows.Err()
}

func validPerms(perms []string) []string {
	known := map[string]bool{"*": true}
	for _, p := range Permissions {
		known[p.Key] = true
	}
	out := []string{}
	for _, p := range perms {
		if known[p] && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

func (a *App) SaveRole(ctx context.Context, actor Actor, r Role) (Role, error) {
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" {
		return r, Invalid("Role name is required")
	}
	r.Permissions = validPerms(r.Permissions)
	if r.ID == "admin" {
		return r, Invalid("The admin role always has every permission")
	}
	var err error
	if r.ID == "" {
		r.ID = db.NewID()
		_, err = a.DB.X(ctx, `INSERT INTO roles (id, name, description, permissions, created_at) VALUES (?, ?, ?, ?, ?)`,
			r.ID, r.Name, r.Description, mustJSON(r.Permissions), db.Now())
	} else {
		_, err = a.DB.X(ctx, `UPDATE roles SET name=?, description=?, permissions=? WHERE id=?`, r.Name, r.Description, mustJSON(r.Permissions), r.ID)
	}
	if isUnique(err) {
		return r, Invalid("A role with that name already exists")
	}
	if err == nil {
		a.Audit(ctx, actor, "role.saved", "role", r.ID, map[string]any{"name": r.Name})
	}
	return r, err
}

func (a *App) DeleteRole(ctx context.Context, actor Actor, id string) error {
	var builtin, users int
	if err := a.DB.Row(ctx, `SELECT builtin, (SELECT COUNT(*) FROM users WHERE role_id = ?) FROM roles WHERE id = ?`, id, id).Scan(&builtin, &users); err != nil {
		return ErrNotFound
	}
	if builtin == 1 {
		return Invalid("Built-in roles can't be deleted")
	}
	if users > 0 {
		return Invalid("Move the agents in this role to another role first")
	}
	_, err := a.DB.X(ctx, `DELETE FROM roles WHERE id = ?`, id)
	if err == nil {
		a.Audit(ctx, actor, "role.deleted", "role", id, nil)
	}
	return err
}

// ---- teams ----

type Team struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Emoji      string   `json:"emoji"`
	AutoAssign bool     `json:"auto_assign"`
	MemberIDs  []string `json:"member_ids"`
}

func (a *App) ListTeams(ctx context.Context) ([]Team, error) {
	rows, err := a.DB.Q(ctx, `SELECT id, name, emoji, auto_assign FROM teams ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Team{}
	idx := map[string]int{}
	for rows.Next() {
		var t Team
		var aa int
		if err := rows.Scan(&t.ID, &t.Name, &t.Emoji, &aa); err != nil {
			return nil, err
		}
		t.AutoAssign = aa == 1
		t.MemberIDs = []string{}
		idx[t.ID] = len(out)
		out = append(out, t)
	}
	rows.Close()
	mrows, err := a.DB.Q(ctx, `SELECT team_id, user_id FROM team_members`)
	if err != nil {
		return nil, err
	}
	defer mrows.Close()
	for mrows.Next() {
		var t, u string
		if err := mrows.Scan(&t, &u); err != nil {
			return nil, err
		}
		if i, ok := idx[t]; ok {
			out[i].MemberIDs = append(out[i].MemberIDs, u)
		}
	}
	return out, mrows.Err()
}

func (a *App) SaveTeam(ctx context.Context, actor Actor, t Team) (Team, error) {
	t.Name = strings.TrimSpace(t.Name)
	if t.Name == "" {
		return t, Invalid("Team name is required")
	}
	err := a.DB.Tx(ctx, func(tx *db.Tx) error {
		var err error
		if t.ID == "" {
			t.ID = db.NewID()
			_, err = tx.X(ctx, `INSERT INTO teams (id, name, emoji, auto_assign, created_at) VALUES (?, ?, ?, ?, ?)`,
				t.ID, t.Name, t.Emoji, b2i(t.AutoAssign), db.Now())
		} else {
			_, err = tx.X(ctx, `UPDATE teams SET name=?, emoji=?, auto_assign=? WHERE id=?`, t.Name, t.Emoji, b2i(t.AutoAssign), t.ID)
		}
		if err != nil {
			if isUnique(err) {
				return Invalid("A team with that name already exists")
			}
			return err
		}
		if t.MemberIDs != nil {
			if _, err := tx.X(ctx, `DELETE FROM team_members WHERE team_id = ?`, t.ID); err != nil {
				return err
			}
			for _, u := range t.MemberIDs {
				if _, err := tx.X(ctx, `INSERT INTO team_members (team_id, user_id) VALUES (?, ?)`, t.ID, u); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err == nil {
		a.Audit(ctx, actor, "team.saved", "team", t.ID, map[string]any{"name": t.Name})
	}
	return t, err
}

func (a *App) DeleteTeam(ctx context.Context, actor Actor, id string) error {
	_, err := a.DB.X(ctx, `DELETE FROM teams WHERE id = ?`, id)
	if err == nil {
		a.Audit(ctx, actor, "team.deleted", "team", id, nil)
	}
	return err
}

func isUnique(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "unique") || strings.Contains(s, "duplicate key")
}

// ---- privilege boundaries ----

// PermsWithin reports whether actor already holds every permission in perms.
// Nobody can hand out (or take away) access they don't have themselves.
func PermsWithin(actor *User, perms []string) bool {
	if actor == nil {
		return false
	}
	if actor.Can("*") {
		return true
	}
	for _, p := range perms {
		if p == "*" || !actor.Can(p) {
			return false
		}
	}
	return true
}

func (a *App) rolePerms(ctx context.Context, roleID string) ([]string, error) {
	var raw string
	if err := a.DB.Row(ctx, `SELECT permissions FROM roles WHERE id = ?`, roleID).Scan(&raw); err != nil {
		return nil, Invalid("That role doesn't exist")
	}
	var perms []string
	_ = json.Unmarshal([]byte(raw), &perms)
	return perms, nil
}

// CanGrantRole checks that actor may put someone in roleID.
func (a *App) CanGrantRole(ctx context.Context, actor *User, roleID string) error {
	perms, err := a.rolePerms(ctx, roleID)
	if err != nil {
		return err
	}
	if !PermsWithin(actor, perms) {
		return Invalid("You can't assign a role with more access than your own")
	}
	return nil
}

// CanManageUser checks that actor may edit, disable or delete target.
func (a *App) CanManageUser(actor, target *User) error {
	if target.ID == actor.ID {
		return nil
	}
	if !PermsWithin(actor, target.Permissions) {
		return ErrForbidden
	}
	return nil
}

// CanEditRole checks that actor holds every permission the role has now and
// every permission it would get.
func (a *App) CanEditRole(ctx context.Context, actor *User, roleID string, next []string) error {
	if roleID != "" {
		cur, err := a.rolePerms(ctx, roleID)
		if err != nil {
			return ErrNotFound
		}
		if !PermsWithin(actor, cur) {
			return ErrForbidden
		}
	}
	if !PermsWithin(actor, validPerms(next)) {
		return Invalid("You can't give a role permissions you don't have yourself")
	}
	return nil
}

// CanChangeTeams checks that actor may move people in and out of the teams
// that differ between before and after. Membership decides which
// conversations someone sees, so it follows the same rule as roles: nobody
// hands out access they don't have themselves.
func CanChangeTeams(actor *User, before, after []string) error {
	if actor.Can("conversations:read_all") {
		return nil
	}
	for _, lists := range [][2][]string{{before, after}, {after, before}} {
		for _, t := range lists[0] {
			if !slices.Contains(lists[1], t) && !actor.InTeam(t) {
				return Invalid("You can only change who is in teams you belong to yourself")
			}
		}
	}
	return nil
}
