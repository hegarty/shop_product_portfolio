package web

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/oidcauth"
)

// OIDC sign-in handlers (ADR 0008). The flow itself lives in
// internal/oidcauth; these only render outcomes.

func (s *Server) oidcLogin(w http.ResponseWriter, r *http.Request, _ *auth.Session) {
	s.OIDC.Login(w, r, safeNext(r.URL.Query().Get("next")))
}

func (s *Server) oidcCallback(w http.ResponseWriter, r *http.Request, _ *auth.Session) {
	next, sess, err := s.OIDC.Callback(w, r)
	if err != nil {
		var ce *oidcauth.CallbackError
		if errors.As(err, &ce) {
			s.Log.Warn("sign-in failed", "reason", ce.Error())
			s.fail(w, r, nil, ce.Status, ce.Msg)
			return
		}
		s.internal(w, r, nil, err)
		return
	}
	s.Log.Info("sign-in", "issuer", sess.Issuer, "subject", sess.Operator.ID, "roles", sess.Operator.Roles)
	http.Redirect(w, r, safeNext(next), http.StatusSeeOther) //nolint:gosec // safeNext allows only same-site absolute paths (no scheme, host, "//" or "\\")
}

func (s *Server) oidcLogout(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	s.Log.Info("sign-out", "subject", sess.Operator.ID)
	http.Redirect(w, r, s.OIDC.Logout(w, r), http.StatusSeeOther) //nolint:gosec // provider end_session_endpoint from discovery, or our own /auth/logged-out
}

func (s *Server) oidcLoggedOut(w http.ResponseWriter, r *http.Request, _ *auth.Session) {
	s.render(w, r, nil, http.StatusOK, "error", map[string]any{"Status": "Signed out", "Message": "You are signed out.", "SignInLink": "/auth/login"})
}

// oidcMe returns the signed-in user's own identity (issuer, subject, name,
// roles) as JSON. No tokens.
func (s *Server) oidcMe(w http.ResponseWriter, _ *http.Request, sess *auth.Session) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"issuer": sess.Issuer, "subject": sess.Operator.ID, "name": sess.Operator.Name, "roles": sess.Operator.Roles,
	})
}
