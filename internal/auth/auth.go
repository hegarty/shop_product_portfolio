// Package auth authenticates operators and authorizes the two write
// workflows.
//
// The platform has no identity system yet (shop_docs ADR-0007 defers it), so
// this service uses the smallest model that keeps writes attributable:
// named operators with bcrypt password hashes and roles, held in one
// Secrets Manager secret (never in Git or an env var), a signed session
// cookie, and a CSRF token on every form. Every operator write records the
// operator ID in audit_events. Replace with the platform identity system
// when one exists (docs/adr/0003).
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// Permission is an action a route requires.
type Permission string

// Permissions.
const (
	CatalogRead   Permission = "catalog:read"
	SKUReserve    Permission = "sku:reserve"
	SupplierWrite Permission = "supplier:write"
	// FinanceRead shows costs, margins and financial documents (shop_docs
	// ADR-0020, owner decision B5: viewers no longer see costs).
	FinanceRead Permission = "finance:read"
	// DocumentUpload uploads financial documents and retries extraction.
	DocumentUpload Permission = "document:upload"
	// CostReview corrects extraction drafts and resolves them (supplier,
	// line matches, terms). It creates no financial record.
	CostReview Permission = "cost:review"
	// CostApprove approves a reviewed draft into cost records, rejects it,
	// and corrects approved costs (ADR 0010).
	CostApprove Permission = "cost:approve"
)

// Roles map to permissions. Every role can read the catalog.
var Roles = map[string][]Permission{
	"viewer":          {CatalogRead},
	"sku_reserver":    {CatalogRead, SKUReserve},
	"supplier_editor": {CatalogRead, SupplierWrite},
	"finance_viewer":  {CatalogRead, FinanceRead},
	"cost_reviewer":   {CatalogRead, FinanceRead, DocumentUpload, CostReview},
	"cost_approver":   {CatalogRead, FinanceRead, DocumentUpload, CostReview, CostApprove, SupplierWrite},
	"admin":           {CatalogRead, SKUReserve, SupplierWrite, FinanceRead, DocumentUpload, CostReview, CostApprove},
}

// Operator is one person who can sign in.
type Operator struct {
	ID           string   `json:"id"` // stable, recorded in audit events
	Name         string   `json:"name"`
	PasswordHash string   `json:"password_hash"` // bcrypt
	Roles        []string `json:"roles"`
}

// Can reports whether the operator holds a permission.
func (o Operator) Can(p Permission) bool {
	for _, r := range o.Roles {
		if slices.Contains(Roles[r], p) {
			return true
		}
	}
	return false
}

// Config is the operators secret document.
type Config struct {
	// SessionKey signs session cookies: base64, at least 32 bytes. Rotating
	// it signs everyone out.
	SessionKey string     `json:"session_key"`
	Operators  []Operator `json:"operators"`
}

// SessionSource resolves a request to a session held elsewhere - the OIDC
// mode's server-side session store (internal/oidcauth, ADR 0008).
type SessionSource interface {
	Lookup(r *http.Request) (Session, bool)
}

// Authenticator verifies credentials and sessions.
type Authenticator struct {
	key       []byte
	operators map[string]Operator
	now       func() time.Time
	// single is set in single-operator mode: no sign-in; every request acts
	// as this operator. csrf is then a per-process form token.
	single *Operator
	csrf   string
	// external is set in OIDC mode: sessions come from the identity
	// provider sign-in (internal/oidcauth), never from a password.
	external SessionSource
	// SecureCookie sets the cookie's Secure attribute (on by default;
	// browsers treat http://localhost — the port-forward — as secure).
	SecureCookie bool
	TTL          time.Duration
}

// CookieName is the session cookie.
const CookieName = "pp_session"

// dummyHash equalizes timing for unknown operator IDs.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("not-a-real-password"), bcrypt.MinCost)

// New validates the configuration.
func New(cfg Config, now func() time.Time) (*Authenticator, error) {
	key, err := base64.StdEncoding.DecodeString(cfg.SessionKey)
	if err != nil || len(key) < 32 {
		return nil, errors.New("auth: session_key must be base64 of at least 32 bytes")
	}
	ops := map[string]Operator{}
	for _, o := range cfg.Operators {
		switch {
		case o.ID == "" || strings.ContainsAny(o.ID, " :"):
			return nil, fmt.Errorf("auth: invalid operator id %q", o.ID)
		case ops[o.ID].ID != "":
			return nil, fmt.Errorf("auth: duplicate operator %q", o.ID)
		case !strings.HasPrefix(o.PasswordHash, "$2"):
			return nil, fmt.Errorf("auth: operator %q: password_hash must be a bcrypt hash", o.ID)
		}
		for _, r := range o.Roles {
			if _, ok := Roles[r]; !ok {
				return nil, fmt.Errorf("auth: operator %q: unknown role %q", o.ID, r)
			}
		}
		ops[o.ID] = o
	}
	if len(ops) == 0 {
		return nil, errors.New("auth: no operators configured")
	}
	return &Authenticator{key: key, operators: ops, now: now, SecureCookie: true, TTL: 12 * time.Hour}, nil
}

// NewSingleOperator returns an authenticator for single-operator mode
// (ADR 0003): no sign-in, no operators secret. It is for a deployment whose
// only route in is `kubectl port-forward` and whose only cluster user is the
// operator, so reaching the app already proves identity. Every request acts
// as this operator with all roles; writes are still audited under id, and
// forms still carry a CSRF token (a web page can reach a localhost port).
func NewSingleOperator(id, name string) (*Authenticator, error) {
	if id == "" || strings.ContainsAny(id, " :") {
		return nil, fmt.Errorf("auth: invalid operator id %q", id)
	}
	if name == "" {
		name = id
	}
	tok := make([]byte, 24)
	if _, err := rand.Read(tok); err != nil {
		return nil, err
	}
	return &Authenticator{
		single: &Operator{ID: id, Name: name, Roles: []string{"admin"}},
		csrf:   base64.RawURLEncoding.EncodeToString(tok),
		now:    time.Now, SecureCookie: true, TTL: 12 * time.Hour,
	}, nil
}

// NewExternal returns an authenticator for OIDC mode (ADR 0008): there are
// no passwords; sessions are created by the OIDC callback and looked up in
// src.
func NewExternal(src SessionSource) *Authenticator {
	return &Authenticator{external: src, now: time.Now, SecureCookie: true, TTL: 12 * time.Hour}
}

// Names are the configured operators' display names by ID (password and
// single-operator modes); OIDC operators are named at sign-in instead.
func (a *Authenticator) Names() map[string]string {
	m := map[string]string{}
	if a == nil {
		return m
	}
	for id, o := range a.operators {
		if o.Name != "" {
			m[id] = o.Name
		}
	}
	if a.single != nil && a.single.Name != "" {
		m[a.single.ID] = a.single.Name
	}
	return m
}

// SingleOperator reports whether sign-in is disabled.
func (a *Authenticator) SingleOperator() bool { return a.single != nil }

// External reports whether sessions come from the OIDC sign-in.
func (a *Authenticator) External() bool { return a.external != nil }

// LoginPath is where an unauthenticated browser is sent to sign in.
func (a *Authenticator) LoginPath() string {
	if a != nil && a.external != nil {
		return "/auth/login"
	}
	return "/login"
}

// HashPassword produces a bcrypt hash for the operators secret.
func HashPassword(pw string) (string, error) {
	if len(pw) < 12 {
		return "", errors.New("auth: passwords must be at least 12 characters")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), 12)
	return string(h), err
}

// Login verifies credentials.
func (a *Authenticator) Login(id, password string) (Operator, bool) {
	if a.single != nil || a.external != nil {
		return Operator{}, false
	}
	o, ok := a.operators[id]
	hash := []byte(o.PasswordHash)
	if !ok {
		hash = dummyHash
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(password)) != nil || !ok {
		return Operator{}, false
	}
	return o, true
}

type session struct {
	Operator string `json:"o"`
	Expires  int64  `json:"e"`
	CSRF     string `json:"c"`
}

func (a *Authenticator) sign(b []byte) string {
	m := hmac.New(sha256.New, a.key)
	m.Write(b)
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// IssueCookie starts a session for an operator.
func (a *Authenticator) IssueCookie(w http.ResponseWriter, o Operator) {
	tok := make([]byte, 24)
	_, _ = rand.Read(tok)
	exp := a.now().Add(a.TTL)
	payload, _ := json.Marshal(session{Operator: o.ID, Expires: exp.Unix(), CSRF: base64.RawURLEncoding.EncodeToString(tok)})
	enc := base64.RawURLEncoding.EncodeToString(payload)
	// Max-Age (relative), not Expires: a browser whose clock differs from
	// the server's must not discard the cookie. Expiry is enforced
	// server-side from the signed payload.
	// Secure defaults to true; only local plain-HTTP development turns it off.
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure is a.SecureCookie (true in every deployment)
		Name: CookieName, Value: enc + "." + a.sign([]byte(enc)), Path: "/", MaxAge: int(a.TTL.Seconds()),
		HttpOnly: true, Secure: a.SecureCookie, SameSite: http.SameSiteStrictMode,
	})
}

// ClearCookie ends the browser's session.
func (a *Authenticator) ClearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "", Path: "/", MaxAge: -1, //nolint:gosec // as IssueCookie
		HttpOnly: true, Secure: a.SecureCookie, SameSite: http.SameSiteStrictMode})
}

// Session is an authenticated request's identity.
type Session struct {
	Operator Operator
	CSRF     string
	// Issuer is set for OIDC sessions: users are identified by (Issuer,
	// Operator.ID = the token's subject).
	Issuer string
	// Expires is when the session ends; zero when it does not
	// (single-operator mode).
	Expires time.Time
}

// FromRequest validates the session cookie. The operator must still exist
// in the current configuration (removing an operator revokes access).
func (a *Authenticator) FromRequest(r *http.Request) (Session, bool) {
	if a.single != nil {
		return Session{Operator: *a.single, CSRF: a.csrf}, true
	}
	if a.external != nil {
		return a.external.Lookup(r)
	}
	c, err := r.Cookie(CookieName)
	if err != nil {
		return Session{}, false
	}
	enc, sig, ok := strings.Cut(c.Value, ".")
	if !ok || subtle.ConstantTimeCompare([]byte(sig), []byte(a.sign([]byte(enc)))) != 1 {
		return Session{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return Session{}, false
	}
	var s session
	if json.Unmarshal(raw, &s) != nil || a.now().Unix() >= s.Expires {
		return Session{}, false
	}
	o, ok := a.operators[s.Operator]
	if !ok {
		return Session{}, false
	}
	return Session{Operator: o, CSRF: s.CSRF, Expires: time.Unix(s.Expires, 0)}, true
}

// ValidCSRF checks a submitted form token against the session.
func (s Session) ValidCSRF(token string) bool {
	return token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(s.CSRF)) == 1
}
