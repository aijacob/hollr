package server

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aijacob/hollr/internal/core"
)

func (s *Server) getSetup(w http.ResponseWriter, r *http.Request) {
	g := s.app.General()
	writeJSON(w, 200, map[string]any{"needs_setup": s.app.NeedsSetup(r.Context()), "workspace": g.Name, "accent": g.Accent, "logo": g.Logo,
		"version": core.Version})
}

func (s *Server) postSetup(w http.ResponseWriter, r *http.Request) {
	var in struct{ Token, Workspace, Name, Email, Password string }
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	res, err := s.app.Setup(r.Context(), in.Token, in.Workspace, in.Name, in.Email, in.Password, clientIP(r), r.UserAgent())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	setCookie(w, r, sessionCookie, res.Token, core.SessionTTL, "/")
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if s.app.SSO().DisablePassword {
		writeJSON(w, 403, map[string]string{"error": "Password sign-in is turned off. Use single sign-on."})
		return
	}
	var in struct{ Email, Password string }
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	res, err := s.app.Login(r.Context(), in.Email, in.Password, clientIP(r), r.UserAgent())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ttl := core.SessionTTL
	if res.NeedsTOTP {
		ttl = 10 * time.Minute
	}
	setCookie(w, r, sessionCookie, res.Token, ttl, "/")
	writeJSON(w, 200, map[string]any{"needs_totp": res.NeedsTOTP})
}

func (s *Server) verifyTOTP(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		s.fail(w, r, core.ErrUnauthorized)
		return
	}
	var in struct{ Code string }
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := s.app.VerifyTOTP(r.Context(), c.Value, in.Code, clientIP(r)); err != nil {
		s.fail(w, r, err)
		return
	}
	setCookie(w, r, sessionCookie, c.Value, core.SessionTTL, "/")
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		if u, _, err := s.app.SessionUser(r.Context(), c.Value, true); err == nil {
			s.app.Audit(r.Context(), core.UserActor(u, clientIP(r)), "auth.logout", "user", u.ID, nil)
		}
		s.app.Logout(r.Context(), c.Value)
	}
	setCookie(w, r, sessionCookie, "", -1, "/")
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) ssoProviders(w http.ResponseWriter, r *http.Request) {
	sso := s.app.SSO()
	out := []map[string]string{}
	for _, p := range sso.Providers {
		if p.Enabled {
			out = append(out, map[string]string{"id": p.ID, "name": p.Name, "url": "/auth/sso/" + p.ID + "/start"})
		}
	}
	res := map[string]any{"providers": out, "password_disabled": sso.DisablePassword}
	// A failed SSO sign-in leaves its message in a cookie only this origin
	// can set, so a crafted link can't put words on the login page.
	if c, err := r.Cookie(ssoErrorCookie); err == nil {
		if msg, err := url.QueryUnescape(c.Value); err == nil && msg != "" {
			res["sso_error"] = msg
		}
		setCookie(w, r, ssoErrorCookie, "", -1, "/")
	}
	writeJSON(w, 200, res)
}

const ssoErrorCookie = "hollr_sso_error"

func ssoFail(w http.ResponseWriter, r *http.Request, msg string) {
	setCookie(w, r, ssoErrorCookie, url.QueryEscape(msg), 5*time.Minute, "/")
	http.Redirect(w, r, "/?sso_error=1", http.StatusFound)
}

func (s *Server) ssoStart(w http.ResponseWriter, r *http.Request) {
	state := randState()
	u, err := s.app.SSOStart(r.Context(), r.PathValue("id"), state)
	if err != nil {
		s.log.Warn("sso start", "err", err)
		ssoFail(w, r, "Single sign-on isn't configured correctly")
		return
	}
	setCookie(w, r, "hollr_sso_state", state, 10*time.Minute, "/auth/sso/")
	http.Redirect(w, r, u, http.StatusFound)
}

func (s *Server) ssoCallback(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie("hollr_sso_state")
	if err != nil || c.Value == "" || c.Value != r.URL.Query().Get("state") {
		ssoFail(w, r, "Sign-in expired. Try again.")
		return
	}
	setCookie(w, r, "hollr_sso_state", "", -1, "/auth/sso/")
	if e := r.URL.Query().Get("error"); e != "" {
		s.log.Warn("sso provider error", "error", e, "description", r.URL.Query().Get("error_description"))
		ssoFail(w, r, "Your identity provider didn't complete the sign-in")
		return
	}
	res, err := s.app.SSOFinish(r.Context(), r.PathValue("id"), r.URL.Query().Get("code"), clientIP(r), r.UserAgent())
	if err != nil {
		msg := "Sign-in failed"
		if ve, ok := err.(core.ValidationError); ok {
			msg = ve.Msg
		}
		s.log.Warn("sso callback", "err", err)
		ssoFail(w, r, msg)
		return
	}
	ttl := core.SessionTTL
	if res.NeedsTOTP {
		ttl = 10 * time.Minute
	}
	setCookie(w, r, sessionCookie, res.Token, ttl, "/")
	dest := "/"
	if res.NeedsTOTP {
		dest = "/?totp=1"
	}
	http.Redirect(w, r, dest, http.StatusFound)
}

// ---- me ----

func (s *Server) updateMe(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name            string  `json:"name"`
		Locale          string  `json:"locale"`
		Avatar          *string `json:"avatar"`
		Password        string  `json:"password"`
		CurrentPassword string  `json:"current_password"`
	}
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	u := userFrom(r)
	// Confirm the current password before saving anything, so a failed
	// password change leaves the profile untouched too.
	if in.Password != "" {
		if err := s.app.CheckPassword(r.Context(), u, in.CurrentPassword); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	if err := s.app.UpdateProfile(r.Context(), u, in.Name, in.Locale, in.Avatar); err != nil {
		s.fail(w, r, err)
		return
	}
	if in.Password != "" {
		if _, err := s.app.UpdateUser(r.Context(), actor(r), u.ID, core.UserInput{Password: in.Password, MaxOpen: -1}); err != nil {
			s.fail(w, r, err)
			return
		}
		// Changing the password signs out every session, including this one.
		writeJSON(w, 200, map[string]any{"ok": true, "signed_out": true})
		return
	}
	fresh, _ := s.app.GetUser(r.Context(), u.ID)
	writeJSON(w, 200, fresh)
}

func (s *Server) setAvailability(w http.ResponseWriter, r *http.Request) {
	var in struct{ Availability string }
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.app.SetAvailability(r.Context(), userFrom(r), in.Availability); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// reauth asks for the password (and a code, with two-step verification on)
// before changes that outlive the session.
func (s *Server) reauth(r *http.Request, password, code string) error {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return core.ErrUnauthorized
	}
	return s.app.Reauth(r.Context(), userFrom(r), password, code, s.app.SessionStarted(r.Context(), c.Value))
}

func (s *Server) totpSetup(w http.ResponseWriter, r *http.Request) {
	var in struct{ Password, Code string }
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.reauth(r, in.Password, in.Code); err != nil {
		s.fail(w, r, err)
		return
	}
	secret, uri, qr, err := s.app.TOTPSetup(r.Context(), userFrom(r))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]string{"secret": secret, "uri": uri, "qr": qr})
}

func (s *Server) totpEnable(w http.ResponseWriter, r *http.Request) {
	var in struct{ Code string }
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	u, _ := s.app.GetUser(r.Context(), userFrom(r).ID)
	if err := s.app.TOTPEnable(r.Context(), u, in.Code, clientIP(r)); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) totpDisableMe(w http.ResponseWriter, r *http.Request) {
	var in struct{ Password, Code string }
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	u := userFrom(r)
	if err := s.reauth(r, in.Password, in.Code); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.app.TOTPDisable(r.Context(), actor(r), u.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) myAPIKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.app.ListAPIKeys(r.Context(), userFrom(r).ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, keys)
}

func (s *Server) createAPIKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name        string   `json:"name"`
		Password    string   `json:"password"`
		Code        string   `json:"code"`
		Permissions []string `json:"permissions"`
		ExpiresDays int      `json:"expires_days"`
	}
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if in.ExpiresDays < 0 || in.ExpiresDays > 3650 {
		s.fail(w, r, core.Invalid("Pick when the key expires"))
		return
	}
	if err := s.reauth(r, in.Password, in.Code); err != nil {
		s.fail(w, r, err)
		return
	}
	k, err := s.app.CreateAPIKey(r.Context(), actor(r), userFrom(r), in.Name,
		core.KeyLimits{Permissions: in.Permissions, ValidFor: time.Duration(in.ExpiresDays) * 24 * time.Hour})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 201, k)
}

func (s *Server) deleteMyAPIKey(w http.ResponseWriter, r *http.Request) {
	if err := s.app.DeleteAPIKey(r.Context(), actor(r), r.PathValue("id"), userFrom(r).ID); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) allAPIKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.app.ListAPIKeys(r.Context(), "")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, keys)
}

func (s *Server) deleteAnyAPIKey(w http.ResponseWriter, r *http.Request) {
	if err := s.app.DeleteAPIKey(r.Context(), actor(r), r.PathValue("id"), ""); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) notifications(w http.ResponseWriter, r *http.Request) {
	list, unread, err := s.app.ListNotifications(r.Context(), userFrom(r).ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": list, "unread": unread})
}

func (s *Server) readNotifications(w http.ResponseWriter, r *http.Request) {
	_ = s.app.MarkNotificationsRead(r.Context(), userFrom(r).ID)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func randState() string {
	return strings.ReplaceAll(core.NewToken(), "-", "")
}
