// Package oidcauth signs operators in through the platform identity
// provider (Keycloak, shop_docs ADR-0019) with OpenID Connect Authorization
// Code + PKCE (S256), and keeps their sessions server-side
// (docs/adr/0008-oidc-sign-in.md).
//
//   - Login: state, nonce and the PKCE verifier are generated per attempt and
//     kept in a short-lived, AES-GCM-sealed, __Host- cookie bound to this
//     browser. The authorization request carries only state, nonce and the
//     S256 challenge.
//   - Callback: the sealed cookie must be present and its state must match;
//     the code is exchanged with the verifier and the client secret; the ID
//     token's signature (issuer JWKS), issuer, audience, expiry and nonce are
//     verified with coreos/go-oidc. Users are identified by (issuer, subject).
//   - Session: a random 256-bit id in a __Host- cookie (Secure, HttpOnly,
//     SameSite=Lax, Path=/); the database stores only its SHA-256 with the
//     identity, roles, a per-session CSRF token and the ID token (kept only as
//     the logout hint). Tokens never reach the browser after the callback.
//   - Logout: deletes the session row, clears the cookie and sends the
//     browser to the provider's end_session_endpoint (RP-initiated logout).
//
// Authorization stays on the server: roles come from the ID token's "roles"
// claim (devmoto-app client roles), are filtered to the roles this service
// knows, and every route still declares the permission it needs.
package oidcauth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/hegarty/shop_product_portfolio/internal/auth"
)

// Cookie names. The __Host- prefix makes browsers refuse them unless they
// are Secure, Path=/ and host-only (no Domain), so no other devmoto.us host
// can set or overwrite them.
const (
	SessionCookie = "__Host-pp_session"
	FlowCookie    = "__Host-pp_auth"

	flowTTL = 10 * time.Minute
)

// Config is the OIDC client configuration. ClientSecret and SessionKey are
// secrets (read from Secrets Manager by the caller, never logged).
type Config struct {
	Issuer       string // exact issuer, e.g. https://auth.devmoto.us/realms/devmoto
	ClientID     string
	ClientSecret string
	BaseURL      string // the app's own origin, e.g. https://app.devmoto.us
	SessionKey   []byte // >= 32 random bytes; seals the sign-in flow cookie
	Tenant       string
	TTL          time.Duration // absolute session lifetime (default 12 h)
	HTTPClient   *http.Client  // for discovery, JWKS and the token endpoint
	Now          func() time.Time
	// InsecureCookies drops Secure and the __Host- requirement for local
	// plain-HTTP development only (never set in a deployment).
	InsecureCookies bool
}

// Stored is one server-side session.
type Stored struct {
	IDHash                []byte
	Issuer, Subject, Name string
	Roles                 []string
	CSRF, IDToken, SID    string
	CreatedAt, ExpiresAt  time.Time
}

// Store persists sessions (PGStore in production).
type Store interface {
	Create(ctx context.Context, s Stored) error
	// Get returns an unexpired session.
	Get(ctx context.Context, idHash []byte, now time.Time) (Stored, bool, error)
	// Delete removes a session and returns what it held.
	Delete(ctx context.Context, idHash []byte) (Stored, bool, error)
}

// Client is the app's OIDC relying party.
type Client struct {
	cfg        Config
	provider   *oidc.Provider
	verifier   *oidc.IDTokenVerifier
	oauth      oauth2.Config
	aead       cipher.AEAD
	store      Store
	endSession string
}

// New discovers the provider (the discovery document's issuer must equal
// cfg.Issuer exactly) and validates the configuration.
func New(ctx context.Context, cfg Config, store Store) (*Client, error) {
	if len(cfg.SessionKey) < 32 {
		return nil, errors.New("oidcauth: session key must be at least 32 bytes")
	}
	if cfg.ClientID == "" || cfg.ClientSecret == "" || cfg.Issuer == "" || cfg.Tenant == "" {
		return nil, errors.New("oidcauth: issuer, client id, client secret and tenant are required")
	}
	base, err := url.Parse(cfg.BaseURL)
	if err != nil || base.Host == "" || base.Path != "" && base.Path != "/" {
		return nil, errors.New("oidcauth: BaseURL must be an origin like https://app.devmoto.us")
	}
	if base.Scheme != "https" && !cfg.InsecureCookies {
		return nil, errors.New("oidcauth: BaseURL must be https")
	}
	if cfg.TTL == 0 {
		cfg.TTL = 12 * time.Hour
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, cfg.HTTPClient), cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("oidcauth: discovery: %w", err)
	}
	var meta struct {
		EndSession string   `json:"end_session_endpoint"`
		PKCE       []string `json:"code_challenge_methods_supported"`
	}
	if err := provider.Claims(&meta); err != nil {
		return nil, err
	}
	if !slices.Contains(meta.PKCE, "S256") {
		return nil, errors.New("oidcauth: provider does not advertise PKCE S256")
	}
	key := hmac.New(sha256.New, cfg.SessionKey)
	key.Write([]byte("shop_product_portfolio oidc flow cookie v1"))
	block, err := aes.NewCipher(key.Sum(nil))
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Client{
		cfg:      cfg,
		provider: provider,
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID, Now: cfg.Now}),
		oauth: oauth2.Config{
			ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret,
			Endpoint:    provider.Endpoint(),
			RedirectURL: cfg.BaseURL + "/auth/callback",
			Scopes:      []string{oidc.ScopeOpenID, "profile"},
		},
		aead:       aead,
		store:      store,
		endSession: meta.EndSession,
	}, nil
}

// Issuer returns the configured issuer.
func (c *Client) Issuer() string { return c.cfg.Issuer }

// IssuerOrigin is the provider's origin (for the CSP form-action list: the
// logout form's response redirects there).
func (c *Client) IssuerOrigin() string {
	u, _ := url.Parse(c.cfg.Issuer)
	return u.Scheme + "://" + u.Host
}

// ---- sign-in ----------------------------------------------------------------

type flow struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Next     string `json:"x"`
	Expires  int64  `json:"e"`
}

// Login starts an Authorization Code + PKCE S256 flow. next must already be
// a safe same-site path.
func (c *Client) Login(w http.ResponseWriter, r *http.Request, next string) {
	f := flow{State: token(), Nonce: token(), Verifier: oauth2.GenerateVerifier(), Next: next, Expires: c.cfg.Now().Add(flowTTL).Unix()}
	sealed, err := c.seal(f)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	c.setCookie(w, FlowCookie, sealed, flowTTL)
	http.Redirect(w, r, c.oauth.AuthCodeURL(f.State, oidc.Nonce(f.Nonce), oauth2.S256ChallengeOption(f.Verifier)), http.StatusSeeOther)
}

// CallbackError is a sign-in failure with a message safe to show the user.
type CallbackError struct {
	Status int
	Msg    string
	Err    error // internal detail for the log (never shown, never a token)
}

func (e *CallbackError) Error() string {
	if e.Err != nil {
		return e.Msg + ": " + e.Err.Error()
	}
	return e.Msg
}

// Callback completes the flow and creates the session. It returns the path
// to continue to.
func (c *Client) Callback(w http.ResponseWriter, r *http.Request) (string, *auth.Session, error) {
	fc, err := r.Cookie(c.cookieName(FlowCookie))
	c.clearCookie(w, FlowCookie)
	if err != nil {
		return "", nil, &CallbackError{Status: http.StatusBadRequest, Msg: "This sign-in link has expired. Start again from the app."}
	}
	var f flow
	if err := c.open(fc.Value, &f); err != nil || c.cfg.Now().Unix() > f.Expires {
		return "", nil, &CallbackError{Status: http.StatusBadRequest, Msg: "This sign-in link has expired. Start again from the app.", Err: err}
	}
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		return "", nil, &CallbackError{Status: http.StatusForbidden, Msg: "Sign-in was not completed.", Err: errors.New("provider error " + e)}
	}
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(f.State)) != 1 {
		return "", nil, &CallbackError{Status: http.StatusBadRequest, Msg: "Sign-in could not be verified. Start again from the app.", Err: errors.New("state mismatch")}
	}
	// RFC 9207: reject a response from a different issuer (mix-up attacks).
	if iss := q.Get("iss"); iss != "" && iss != c.cfg.Issuer {
		return "", nil, &CallbackError{Status: http.StatusBadRequest, Msg: "Sign-in could not be verified.", Err: errors.New("iss mismatch")}
	}
	ctx := oidc.ClientContext(r.Context(), c.cfg.HTTPClient)
	tok, err := c.oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(f.Verifier))
	if err != nil {
		return "", nil, &CallbackError{Status: http.StatusBadGateway, Msg: "Sign-in could not be completed. Try again.", Err: errors.New("code exchange failed")}
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return "", nil, &CallbackError{Status: http.StatusBadGateway, Msg: "Sign-in could not be completed.", Err: errors.New("no id_token in token response")}
	}
	idt, err := c.verifier.Verify(ctx, raw) // signature (JWKS), iss, aud, exp
	if err != nil {
		return "", nil, &CallbackError{Status: http.StatusForbidden, Msg: "Sign-in could not be verified.", Err: fmt.Errorf("id token: %w", err)}
	}
	var claims struct {
		Nonce             string   `json:"nonce"`
		Azp               string   `json:"azp"`
		Name              string   `json:"name"`
		PreferredUsername string   `json:"preferred_username"`
		Roles             []string `json:"roles"`
		SID               string   `json:"sid"`
	}
	if err := idt.Claims(&claims); err != nil {
		return "", nil, &CallbackError{Status: http.StatusForbidden, Msg: "Sign-in could not be verified.", Err: err}
	}
	if subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(f.Nonce)) != 1 {
		return "", nil, &CallbackError{Status: http.StatusForbidden, Msg: "Sign-in could not be verified.", Err: errors.New("nonce mismatch")}
	}
	if len(idt.Audience) > 1 && claims.Azp != c.cfg.ClientID {
		return "", nil, &CallbackError{Status: http.StatusForbidden, Msg: "Sign-in could not be verified.", Err: errors.New("azp mismatch")}
	}
	if idt.Subject == "" || strings.ContainsAny(idt.Subject, " :") {
		return "", nil, &CallbackError{Status: http.StatusForbidden, Msg: "Sign-in could not be verified.", Err: errors.New("unusable subject")}
	}
	var roles []string
	for _, role := range claims.Roles {
		if _, known := auth.Roles[role]; known && !slices.Contains(roles, role) {
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)
	if len(roles) == 0 {
		return "", nil, &CallbackError{Status: http.StatusForbidden, Msg: "Your account has no access to Product Portfolio. Ask an administrator to add you to a DevMoto group."}
	}
	name := claims.Name
	if name == "" {
		name = claims.PreferredUsername
	}
	// A new session id on every sign-in (no fixation); an earlier session
	// in this browser is ended.
	if old, err := r.Cookie(c.cookieName(SessionCookie)); err == nil {
		if h, ok := hashID(old.Value); ok {
			_, _, _ = c.store.Delete(r.Context(), h)
		}
	}
	id := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(id)
	now := c.cfg.Now()
	s := Stored{
		IDHash: sum[:], Issuer: idt.Issuer, Subject: idt.Subject, Name: name, Roles: roles,
		CSRF: token(), IDToken: raw, SID: claims.SID, CreatedAt: now, ExpiresAt: now.Add(c.cfg.TTL),
	}
	if err := c.store.Create(r.Context(), s); err != nil {
		return "", nil, err
	}
	c.setCookie(w, SessionCookie, base64.RawURLEncoding.EncodeToString(id), c.cfg.TTL)
	sess := toSession(s)
	return f.Next, &sess, nil
}

// ---- sessions -----------------------------------------------------------------

// Lookup implements auth.SessionSource.
func (c *Client) Lookup(r *http.Request) (auth.Session, bool) {
	ck, err := r.Cookie(c.cookieName(SessionCookie))
	if err != nil {
		return auth.Session{}, false
	}
	h, ok := hashID(ck.Value)
	if !ok {
		return auth.Session{}, false
	}
	s, ok, err := c.store.Get(r.Context(), h, c.cfg.Now())
	if err != nil || !ok || s.Issuer != c.cfg.Issuer {
		return auth.Session{}, false
	}
	return toSession(s), true
}

// Logout ends the session server-side, clears the cookie and returns the
// provider URL that ends the Keycloak SSO session too.
func (c *Client) Logout(w http.ResponseWriter, r *http.Request) string {
	hint := ""
	if ck, err := r.Cookie(c.cookieName(SessionCookie)); err == nil {
		if h, ok := hashID(ck.Value); ok {
			if s, found, err := c.store.Delete(r.Context(), h); err == nil && found {
				hint = s.IDToken
			}
		}
	}
	c.clearCookie(w, SessionCookie)
	loggedOut := c.cfg.BaseURL + "/auth/logged-out"
	if c.endSession == "" {
		return loggedOut
	}
	v := url.Values{"client_id": {c.cfg.ClientID}, "post_logout_redirect_uri": {loggedOut}}
	if hint != "" {
		v.Set("id_token_hint", hint)
	}
	return c.endSession + "?" + v.Encode()
}

func toSession(s Stored) auth.Session {
	return auth.Session{
		Operator: auth.Operator{ID: s.Subject, Name: s.Name, Roles: s.Roles},
		CSRF:     s.CSRF,
		Issuer:   s.Issuer,
		Expires:  s.ExpiresAt,
	}
}

func hashID(v string) ([]byte, bool) {
	id, err := base64.RawURLEncoding.DecodeString(v)
	if err != nil || len(id) != 32 {
		return nil, false
	}
	sum := sha256.Sum256(id)
	return sum[:], true
}

// ---- cookies --------------------------------------------------------------------

func (c *Client) cookieName(n string) string {
	if c.cfg.InsecureCookies {
		return strings.TrimPrefix(n, "__Host-")
	}
	return n
}

// SameSite=Lax, not Strict: the sign-in returns through a cross-site-
// initiated redirect chain (e.g. a link in an email -> app -> Keycloak ->
// app), and Strict cookies are withheld for the whole chain, which loops
// back to sign-in. State-changing requests are protected separately (CSRF
// token on every form, cross-origin POSTs refused).
func (c *Client) setCookie(w http.ResponseWriter, name, value string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure unless InsecureCookies (local development only)
		Name: c.cookieName(name), Value: value, Path: "/", MaxAge: int(ttl.Seconds()),
		HttpOnly: true, Secure: !c.cfg.InsecureCookies, SameSite: http.SameSiteLaxMode,
	})
}

func (c *Client) clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // as setCookie
		Name: c.cookieName(name), Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: !c.cfg.InsecureCookies, SameSite: http.SameSiteLaxMode,
	})
}

// SessionCookieName is the effective session cookie name.
func (c *Client) SessionCookieName() string { return c.cookieName(SessionCookie) }

func (c *Client) seal(f flow) (string, error) {
	b, err := json.Marshal(f)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(c.aead.Seal(nonce, nonce, b, []byte(FlowCookie))), nil
}

func (c *Client) open(v string, f *flow) error {
	b, err := base64.RawURLEncoding.DecodeString(v)
	if err != nil || len(b) < c.aead.NonceSize() {
		return errors.New("malformed flow cookie")
	}
	plain, err := c.aead.Open(nil, b[:c.aead.NonceSize()], b[c.aead.NonceSize():], []byte(FlowCookie))
	if err != nil {
		return errors.New("flow cookie failed authentication")
	}
	return json.Unmarshal(plain, f)
}

func token() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
