package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aijacob/hollr/internal/core"
	"github.com/aijacob/hollr/internal/db"
)

// ---- users, teams, roles ----

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	list, err := s.app.ListUsers(r.Context(), r.URL.Query().Get("bots") == "1")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, list)
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request) {
	var in core.UserInput
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.app.CanGrantRole(r.Context(), userFrom(r), orDefault(in.RoleID, "agent")); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := core.CanChangeTeams(userFrom(r), nil, in.TeamIDs); err != nil {
		s.fail(w, r, err)
		return
	}
	u, err := s.app.CreateUser(r.Context(), actor(r), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 201, u)
}

func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) {
	in := core.UserInput{MaxOpen: -1}
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.guardUser(r, r.PathValue("id")); err != nil {
		s.fail(w, r, err)
		return
	}
	if in.RoleID != "" {
		if err := s.app.CanGrantRole(r.Context(), userFrom(r), in.RoleID); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	if in.TeamIDs != nil {
		target, err := s.app.GetUser(r.Context(), r.PathValue("id"))
		if err == nil {
			err = core.CanChangeTeams(userFrom(r), target.TeamIDs, in.TeamIDs)
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
	}
	u, err := s.app.UpdateUser(r.Context(), actor(r), r.PathValue("id"), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, u)
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") == userFrom(r).ID {
		s.fail(w, r, core.Invalid("You can't delete your own account"))
		return
	}
	if err := s.guardUser(r, r.PathValue("id")); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.app.DeleteUser(r.Context(), actor(r), r.PathValue("id")); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) disableUser2FA(w http.ResponseWriter, r *http.Request) {
	if err := s.guardUser(r, r.PathValue("id")); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.app.TOTPDisable(r.Context(), actor(r), r.PathValue("id")); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// guardUser stops agents managing someone with more access than they have.
func (s *Server) guardUser(r *http.Request, id string) error {
	target, err := s.app.GetUser(r.Context(), id)
	if err != nil {
		return err
	}
	return s.app.CanManageUser(userFrom(r), target)
}

func (s *Server) listTeams(w http.ResponseWriter, r *http.Request) {
	list, err := s.app.ListTeams(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, list)
}

func (s *Server) saveTeam(w http.ResponseWriter, r *http.Request) {
	var t core.Team
	if err := decode(r, &t); err != nil {
		s.fail(w, r, err)
		return
	}
	t.ID = r.PathValue("id")
	if t.ID != "" && t.MemberIDs != nil {
		if err := s.guardTeam(r, t); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	out, err := s.app.SaveTeam(r.Context(), actor(r), t)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, out)
}

// guardTeam applies the rule for handing out team access to an existing
// team's member list.
func (s *Server) guardTeam(r *http.Request, t core.Team) error {
	teams, err := s.app.ListTeams(r.Context())
	if err != nil {
		return err
	}
	for _, cur := range teams {
		if cur.ID != t.ID {
			continue
		}
		was, now := slices.Sorted(slices.Values(cur.MemberIDs)), slices.Sorted(slices.Values(t.MemberIDs))
		if slices.Equal(was, now) {
			return nil
		}
		return core.CanChangeTeams(userFrom(r), nil, []string{t.ID})
	}
	return core.ErrNotFound
}

func (s *Server) deleteTeam(w http.ResponseWriter, r *http.Request) {
	if err := s.app.DeleteTeam(r.Context(), actor(r), r.PathValue("id")); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) listRoles(w http.ResponseWriter, r *http.Request) {
	list, err := s.app.ListRoles(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, list)
}

func (s *Server) saveRole(w http.ResponseWriter, r *http.Request) {
	var role core.Role
	if err := decode(r, &role); err != nil {
		s.fail(w, r, err)
		return
	}
	role.ID = r.PathValue("id")
	if err := s.app.CanEditRole(r.Context(), userFrom(r), role.ID, role.Permissions); err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := s.app.SaveRole(r.Context(), actor(r), role)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) deleteRole(w http.ResponseWriter, r *http.Request) {
	if err := s.app.CanEditRole(r.Context(), userFrom(r), r.PathValue("id"), nil); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.app.DeleteRole(r.Context(), actor(r), r.PathValue("id")); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---- inboxes ----

func (s *Server) listInboxes(w http.ResponseWriter, r *http.Request) {
	list, err := s.app.ListInboxes(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	u := userFrom(r)
	out := []*core.Inbox{}
	for _, in := range list {
		p := s.app.PublicInbox(in)
		if !u.Can("settings:inboxes") {
			p.Config, p.WebhookURL = map[string]any{}, ""
		} else {
			h := s.app.Health(r.Context(), in.ID)
			p.Health = &h
		}
		out = append(out, p)
	}
	writeJSON(w, 200, out)
}

func (s *Server) saveInbox(w http.ResponseWriter, r *http.Request) {
	var in core.Inbox
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	in.ID = r.PathValue("id")
	out, err := s.app.SaveInbox(r.Context(), actor(r), in)
	if err != nil && out == nil {
		s.fail(w, r, err)
		return
	}
	if err != nil {
		body := map[string]any{"inbox": out, "warning": err.Error()}
		var ve core.ValidationError
		if errors.As(err, &ve) {
			body["warning_key"], body["warning_args"] = ve.Key, ve.Args
		}
		writeJSON(w, 200, body)
		return
	}
	writeJSON(w, 200, map[string]any{"inbox": out})
}

func (s *Server) checkInbox(w http.ResponseWriter, r *http.Request) {
	list, err := s.app.CheckInbox(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, list)
}

func (s *Server) deleteInbox(w http.ResponseWriter, r *http.Request) {
	if err := s.app.DeleteInbox(r.Context(), actor(r), r.PathValue("id")); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---- config items ----

func (s *Server) configPerm(r *http.Request, kind string, write bool) bool {
	perm, ok := core.ConfigKinds[kind]
	if !ok {
		return false
	}
	u := userFrom(r)
	if !write && (kind == "macro" || kind == "status" || kind == "attribute") {
		return true // agents need these to work
	}
	return u.Can(perm)
}

func (s *Server) listConfig(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if !s.configPerm(r, kind, false) {
		s.fail(w, r, core.ErrForbidden)
		return
	}
	list := []core.ConfigItem{}
	var err error
	if kind == "macro" {
		// Shared macros and the caller's own: a colleague's personal macros
		// stay personal, for macro managers too.
		list, err = s.app.MacrosFor(r.Context(), userFrom(r))
	} else {
		list, err = s.app.ListConfig(r.Context(), kind)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	for i := range list {
		list[i] = core.PublicConfig(list[i])
	}
	writeJSON(w, 200, list)
}

func (s *Server) saveConfig(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	var item core.ConfigItem
	if err := decode(r, &item); err != nil {
		s.fail(w, r, err)
		return
	}
	item.Kind, item.ID = kind, r.PathValue("id")
	if err := s.guardConfig(r, kind, item.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	// Agents may keep personal macros without macros:write, and a personal
	// macro always belongs to whoever saves it.
	if kind == "macro" {
		var m core.Macro
		_ = json.Unmarshal(item.Data, &m)
		if (m.Visibility == "user" && m.UserID != userFrom(r).ID) || (m.Visibility != "user" && !userFrom(r).Can("macros:write")) {
			s.fail(w, r, core.ErrForbidden)
			return
		}
	}
	out, err := s.app.SaveConfig(r.Context(), actor(r), item)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, core.PublicConfig(*out))
}

// guardConfig checks that the caller may change a configuration item (or,
// with no id, add one).
func (s *Server) guardConfig(r *http.Request, kind, id string) error {
	u := userFrom(r)
	if kind != "macro" {
		if !s.configPerm(r, kind, true) {
			return core.ErrForbidden
		}
		return nil
	}
	if id == "" {
		return nil
	}
	old, err := s.app.GetConfig(r.Context(), id)
	if err != nil {
		return err
	}
	var m core.Macro
	_ = json.Unmarshal(old.Data, &m)
	if old.Kind != "macro" || (m.Visibility == "user" && m.UserID != u.ID) {
		return core.ErrNotFound // someone else's personal macro
	}
	if m.Visibility != "user" && !u.Can("macros:write") {
		return core.ErrForbidden
	}
	return nil
}

func (s *Server) deleteConfig(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if err := s.guardConfig(r, kind, r.PathValue("id")); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.app.DeleteConfig(r.Context(), actor(r), kind, r.PathValue("id")); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---- tags ----

type tagRow struct {
	Name  string `json:"name"`
	Color string `json:"color"`
	Count int    `json:"count"`
}

func (s *Server) listTagsData(r *http.Request) ([]tagRow, error) {
	rows, err := s.app.DB.Q(r.Context(), `SELECT t.name, t.color, (SELECT COUNT(*) FROM conversation_tags c WHERE c.tag = t.name) FROM tags t ORDER BY t.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []tagRow{}
	for rows.Next() {
		var t tagRow
		if rows.Scan(&t.Name, &t.Color, &t.Count) == nil {
			out = append(out, t)
		}
	}
	return out, rows.Err()
}

func (s *Server) listTags(w http.ResponseWriter, r *http.Request) {
	list, err := s.listTagsData(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, list)
}

func (s *Server) saveTag(w http.ResponseWriter, r *http.Request) {
	var in struct{ Name, Color, Rename string }
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	name := strings.ToLower(strings.Join(strings.Fields(in.Name), "-"))
	if name == "" {
		s.fail(w, r, core.Invalid("Name the tag"))
		return
	}
	if in.Color == "" {
		in.Color = "#64748b"
	}
	ctx := r.Context()
	_, err := s.app.DB.X(ctx, `INSERT INTO tags (name, color, created_at) VALUES (?, ?, ?) ON CONFLICT (name) DO UPDATE SET color = excluded.color`,
		name, in.Color, db.Now())
	if err == nil && in.Rename != "" && in.Rename != name {
		_, _ = s.app.DB.X(ctx, `UPDATE conversation_tags SET tag = ? WHERE tag = ? AND conversation_id NOT IN (SELECT conversation_id FROM conversation_tags WHERE tag = ?)`, name, in.Rename, name)
		_, _ = s.app.DB.X(ctx, `DELETE FROM conversation_tags WHERE tag = ?`, in.Rename)
		_, _ = s.app.DB.X(ctx, `DELETE FROM tags WHERE name = ?`, in.Rename)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.app.Audit(ctx, actor(r), "tag.saved", "tag", name, nil)
	writeJSON(w, 200, map[string]string{"name": name, "color": in.Color})
}

func (s *Server) deleteTag(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	_, _ = s.app.DB.X(r.Context(), `DELETE FROM conversation_tags WHERE tag = ?`, name)
	_, err := s.app.DB.X(r.Context(), `DELETE FROM tags WHERE name = ?`, name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.app.Audit(r.Context(), actor(r), "tag.deleted", "tag", name, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---- settings ----

var settingPerms = map[string]string{
	"general":    "settings:general",
	"smtp":       "settings:general",
	"portal":     "settings:general",
	"ai":         "settings:ai",
	"assignment": "settings:automations",
	"sso":        "settings:integrations",
}

const masked = core.Masked

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	perm, ok := settingPerms[key]
	if !ok {
		s.fail(w, r, core.ErrNotFound)
		return
	}
	if key != "general" && !userFrom(r).Can(perm) {
		s.fail(w, r, core.ErrForbidden)
		return
	}
	switch key {
	case "general":
		writeJSON(w, 200, s.app.General())
	case "ai":
		writeJSON(w, 200, s.app.AI().Public())
	case "assignment":
		writeJSON(w, 200, s.app.Assignment())
	case "portal":
		writeJSON(w, 200, s.app.Portal())
	case "sso":
		sso := s.app.SSO()
		for i := range sso.Providers {
			if sso.Providers[i].ClientSecret != "" {
				sso.Providers[i].ClientSecret = masked
			}
		}
		writeJSON(w, 200, map[string]any{"providers": sso.Providers, "disable_password": sso.DisablePassword,
			"callback_base": s.app.PublicURL() + "/auth/sso/"})
	case "smtp":
		var sm core.SMTPSettings
		s.app.Setting("smtp", &sm)
		if sm.Password != "" {
			sm.Password = masked
		}
		writeJSON(w, 200, sm)
	}
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	perm, ok := settingPerms[key]
	if !ok {
		s.fail(w, r, core.ErrNotFound)
		return
	}
	if !userFrom(r).Can(perm) {
		s.fail(w, r, core.ErrForbidden)
		return
	}
	ctx := r.Context()
	var err error
	switch key {
	case "general":
		var g core.General
		if err = decode(r, &g); err == nil {
			g.SetupDone = true
			g.BaseURL = strings.TrimRight(strings.TrimSpace(g.BaseURL), "/")
			if g.BaseURL != "" && !strings.HasPrefix(g.BaseURL, "http://") && !strings.HasPrefix(g.BaseURL, "https://") {
				err = core.Invalid("The public URL must start with https://")
				break
			}
			// Sign-in links in emails are built from this address, so whoever
			// sets it could collect them.
			if g.BaseURL != s.app.General().BaseURL && !userFrom(r).Can("*") {
				err = core.Invalid("Only an administrator can change the public URL")
				break
			}
			if _, lerr := time.LoadLocation(g.Timezone); lerr != nil {
				err = core.Invalid("Unknown timezone")
				break
			}
			err = s.app.SaveSetting(ctx, key, g)
		}
	case "ai":
		var in core.AISettings
		if err = decode(r, &in); err == nil {
			if in, err = s.app.CheckAI(in); err == nil {
				err = s.app.SaveSetting(ctx, key, in)
			}
		}
	case "assignment":
		var in core.AssignmentSettings
		if err = decode(r, &in); err == nil {
			err = s.app.SaveSetting(ctx, key, in)
		}
	case "portal":
		var in core.PortalSettings
		if err = decode(r, &in); err == nil {
			err = s.app.SaveSetting(ctx, key, in)
		}
	case "sso":
		// An identity provider can sign anyone in as any account, so only a
		// full administrator may change it.
		if !userFrom(r).Can("*") {
			err = core.Invalid("Only an administrator can change single sign-on")
			break
		}
		var in core.SSOSettings
		if err = decode(r, &in); err == nil {
			old := s.app.SSO()
			for i := range in.Providers {
				p := &in.Providers[i]
				if p.ID == "" {
					p.ID = strings.ToLower(strings.Trim(strings.Map(func(r rune) rune {
						if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
							return r
						}
						return '-'
					}, strings.ToLower(p.Name)), "-"))
				}
				if p.ClientSecret == masked {
					p.ClientSecret = ""
					for _, o := range old.Providers {
						if o.ID != p.ID {
							continue
						}
						if o.ClientSecret != "" && strings.TrimRight(o.Issuer, "/") != strings.TrimRight(p.Issuer, "/") {
							err = core.ErrSecretMoved
						}
						p.ClientSecret = o.ClientSecret
					}
				}
			}
			if err != nil {
				break
			}
			for _, p := range in.Providers {
				if p.DefaultRole == "" {
					continue
				}
				if gerr := s.app.CanGrantRole(ctx, userFrom(r), p.DefaultRole); gerr != nil {
					err = gerr
					break
				}
			}
			if err != nil {
				break
			}
			if in.DisablePassword {
				enabled := false
				for _, p := range in.Providers {
					enabled = enabled || p.Enabled
				}
				if !enabled {
					err = core.Invalid("Turn on at least one SSO provider before disabling passwords")
					break
				}
			}
			err = s.app.SaveSetting(ctx, key, in)
		}
	case "smtp":
		// Portal sign-in links go out through this server.
		if !userFrom(r).Can("*") {
			err = core.Invalid("Only an administrator can change email delivery")
			break
		}
		var in core.SMTPSettings
		if err = decode(r, &in); err == nil {
			if in.Password == masked {
				var old core.SMTPSettings
				s.app.Setting("smtp", &old)
				if old.Password != "" && (in.Host != old.Host || in.Port != old.Port || in.Security != old.Security) {
					err = core.ErrSecretMoved
					break
				}
				in.Password = old.Password
			}
			err = s.app.SaveSetting(ctx, key, in)
		}
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.app.Audit(ctx, actor(r), "settings."+key+".updated", "settings", key, nil)
	s.getSettings(w, r)
}

// ---- reports & audit ----

func (s *Server) reports(w http.ResponseWriter, r *http.Request) {
	rep, err := s.app.Report(r.Context(), core.ReportFilter{From: qint64(r, "from"), To: qint64(r, "to"),
		InboxID: r.URL.Query().Get("inbox"), TeamID: r.URL.Query().Get("team")})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, rep)
}

func (s *Server) audit(w http.ResponseWriter, r *http.Request) {
	list, err := s.app.ListAudit(r.Context(), core.AuditFilter{Action: r.URL.Query().Get("action"), ActorID: r.URL.Query().Get("actor"),
		Before: qint64(r, "before"), Limit: qint(r, "limit", 100)})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, list)
}

// ---- help center admin ----

func (s *Server) hcCollections(w http.ResponseWriter, r *http.Request) {
	list, err := s.app.ListCollections(r.Context(), r.URL.Query().Get("locale"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, list)
}

func (s *Server) hcSaveCollection(w http.ResponseWriter, r *http.Request) {
	var c core.Collection
	if err := decode(r, &c); err != nil {
		s.fail(w, r, err)
		return
	}
	c.ID = r.PathValue("id")
	out, err := s.app.SaveCollection(r.Context(), actor(r), c)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) hcDeleteCollection(w http.ResponseWriter, r *http.Request) {
	if err := s.app.DeleteCollection(r.Context(), actor(r), r.PathValue("id")); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// visibleArticles is the status an agent's article lists are limited to:
// drafts are for the people who write them.
func visibleArticles(u *core.User) string {
	if u.Can("helpcenter:write") {
		return ""
	}
	return "published"
}

func (s *Server) hcArticles(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list, err := s.app.ListArticles(r.Context(), core.ArticleFilter{Locale: q.Get("locale"), CollectionID: q.Get("collection"),
		Status: orDefault(visibleArticles(userFrom(r)), q.Get("status")), Query: q.Get("q")})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, list)
}

func (s *Server) hcArticle(w http.ResponseWriter, r *http.Request) {
	x, err := s.app.GetArticle(r.Context(), r.PathValue("id"), userFrom(r).Can("helpcenter:write"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, x)
}

func (s *Server) hcSaveArticle(w http.ResponseWriter, r *http.Request) {
	var x core.Article
	if err := decode(r, &x); err != nil {
		s.fail(w, r, err)
		return
	}
	x.ID = r.PathValue("id")
	out, err := s.app.SaveArticle(r.Context(), actor(r), x)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) hcDeleteArticle(w http.ResponseWriter, r *http.Request) {
	if err := s.app.DeleteArticle(r.Context(), actor(r), r.PathValue("id")); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
