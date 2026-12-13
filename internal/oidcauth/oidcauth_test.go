package oidcauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/hegarty/shop_product_portfolio/internal/oidcauth/oidctest"
)

type rig struct {
	p     *oidctest.Provider
	c     *Client
	store *MemStore
	now   time.Time
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{p: oidctest.New(t), store: &MemStore{}, now: time.Now()}
	c, err := New(context.Background(), Config{
		Issuer: r.p.Issuer(), ClientID: "devmoto-app", ClientSecret: r.p.Secret,
		BaseURL: "https://app.example.test", SessionKey: []byte(strings.Repeat("k", 32)), Tenant: "devmoto",
		Now: func() time.Time { return r.now },
	}, r.store)
	if err != nil {
		t.Fatal(err)
	}
	r.c = c
	return r
}

// login runs Login and returns the authorization request and flow cookie.
func (r *rig) login(t *testing.T) (url.Values, *http.Cookie) {
	t.Helper()
	w := httptest.NewRecorder()
	r.c.Login(w, httptest.NewRequest("GET", "https://app.example.test/auth/login", nil), "/catalog")
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil || !strings.HasPrefix(loc.String(), r.p.Issuer()+"/auth?") {
		t.Fatalf("login did not redirect to the authorization endpoint: %v", loc)
	}
	var flowCookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == FlowCookie {
			flowCookie = c
		}
	}
	if flowCookie == nil {
		t.Fatal("no flow cookie")
	}
	return loc.Query(), flowCookie
}

// callback simulates the provider redirecting back with a code.
func (r *rig) callback(t *testing.T, q url.Values, flowCookie *http.Cookie, mutate func(url.Values)) (*httptest.ResponseRecorder, string, error) {
	t.Helper()
	code := r.p.Authorize(q.Get("code_challenge"), q.Get("code_challenge_method"), q.Get("nonce"))
	cb := url.Values{"code": {code}, "state": {q.Get("state")}, "iss": {r.p.Issuer()}}
	if mutate != nil {
		mutate(cb)
	}
	req := httptest.NewRequest("GET", "https://app.example.test/auth/callback?"+cb.Encode(), nil)
	if flowCookie != nil {
		req.AddCookie(flowCookie)
	}
	w := httptest.NewRecorder()
	next, _, err := r.c.Callback(w, req)
	return w, next, err
}

func cookie(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestLogin_PKCES256StateNonceAndSealedFlowCookie(t *testing.T) {
	r := newRig(t)
	q, fc := r.login(t)
	for k, want := range map[string]string{"response_type": "code", "client_id": "devmoto-app", "code_challenge_method": "S256",
		"redirect_uri": "https://app.example.test/auth/callback", "scope": "openid profile"} {
		if q.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, q.Get(k), want)
		}
	}
	if len(q.Get("state")) < 40 || len(q.Get("nonce")) < 40 || len(q.Get("code_challenge")) != 43 {
		t.Error("state/nonce/challenge missing or too short")
	}
	if !fc.Secure || !fc.HttpOnly || fc.SameSite != http.SameSiteLaxMode || fc.Path != "/" || fc.Domain != "" {
		t.Errorf("flow cookie attributes: %+v", fc)
	}
	if strings.Contains(fc.Value, q.Get("state")) || strings.Contains(fc.Value, q.Get("nonce")) {
		t.Error("flow cookie is not sealed (state/nonce readable)")
	}
}

func TestCallback_CreatesServerSideSession(t *testing.T) {
	r := newRig(t)
	q, fc := r.login(t)
	w, next, err := r.callback(t, q, fc, nil)
	if err != nil {
		t.Fatal(err)
	}
	if next != "/catalog" {
		t.Errorf("next = %q", next)
	}
	sc := cookie(w, SessionCookie)
	if sc == nil || !sc.Secure || !sc.HttpOnly || sc.SameSite != http.SameSiteLaxMode || sc.Path != "/" || sc.Domain != "" || sc.MaxAge != int((12*time.Hour).Seconds()) {
		t.Fatalf("session cookie attributes: %+v", sc)
	}
	if strings.Count(sc.Value, ".") >= 2 || len(sc.Value) != 43 {
		t.Error("session cookie must be an opaque 256-bit id, not a token")
	}
	if fc2 := cookie(w, FlowCookie); fc2 == nil || fc2.MaxAge >= 0 {
		t.Error("flow cookie not cleared after use")
	}
	req := httptest.NewRequest("GET", "/catalog", nil)
	req.AddCookie(sc)
	sess, ok := r.c.Lookup(req)
	if !ok || sess.Issuer != r.p.Issuer() || sess.Operator.ID != "6f1c2d3e-0000-4000-8000-00000000abcd" || sess.Operator.Name != "Pat Viewer" {
		t.Fatalf("lookup = %+v %v", sess, ok)
	}
	if strings.Join(sess.Operator.Roles, ",") != "viewer" {
		t.Errorf("roles = %v (unknown roles must be dropped)", sess.Operator.Roles)
	}
	if sess.CSRF == "" {
		t.Error("no per-session CSRF token")
	}
}

func TestCallback_Rejections(t *testing.T) {
	cases := map[string]struct {
		setup  func(r *rig)
		mutate func(url.Values)
		noFlow bool
		status int
		detail string // must appear in the internal reason (proves which check fired)
	}{
		"missing flow cookie":    {noFlow: true, status: 400, detail: "expired. Start again"},
		"state mismatch":         {mutate: func(v url.Values) { v.Set("state", "forged") }, status: 400, detail: "state mismatch"},
		"issuer mix-up (iss)":    {mutate: func(v url.Values) { v.Set("iss", "https://evil.example/realms/devmoto") }, status: 400, detail: "iss mismatch"},
		"provider error":         {mutate: func(v url.Values) { v.Set("error", "access_denied") }, status: 403, detail: "access_denied"},
		"PKCE verifier mismatch": {setup: func(r *rig) {}, mutate: func(v url.Values) { v.Set("code", "unknown-code") }, status: 502, detail: "code exchange failed"},
		"nonce mismatch":         {setup: func(r *rig) { r.p.Tamper = func(c *oidctest.Claims) { c.Nonce = "replayed" } }, status: 403, detail: "nonce mismatch"},
		"wrong audience":         {setup: func(r *rig) { r.p.Tamper = func(c *oidctest.Claims) { c.Audience = []string{"other-app"} } }, status: 403, detail: "audience"},
		"wrong issuer in token": {setup: func(r *rig) {
			r.p.Tamper = func(c *oidctest.Claims) { c.Issuer = "https://evil.example/realms/devmoto" }
		}, status: 403, detail: "issued by a different provider"},
		"expired token": {setup: func(r *rig) {
			r.p.Tamper = func(c *oidctest.Claims) { c.Expiry = jwt.NewNumericDate(time.Now().Add(-time.Minute)) }
		}, status: 403, detail: "expired"},
		"signature not from the JWKS": {setup: func(r *rig) { r.p.BadSig = true }, status: 403, detail: "signature"},
		"no id_token":                 {setup: func(r *rig) { r.p.NoToken = true }, status: 502, detail: "no id_token"},
		"no known role":               {setup: func(r *rig) { r.p.Tamper = func(c *oidctest.Claims) { c.Roles = []string{"unrelated"} } }, status: 403, detail: "no access"},
		"multiple audiences, bad azp": {setup: func(r *rig) {
			r.p.Tamper = func(c *oidctest.Claims) { c.Audience = []string{"devmoto-app", "x"}; c.Azp = "x" }
		}, status: 403, detail: "azp mismatch"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			q, fc := r.login(t)
			if tc.setup != nil {
				tc.setup(r)
			}
			if tc.noFlow {
				fc = nil
			}
			w, _, err := r.callback(t, q, fc, tc.mutate)
			ce, ok := err.(*CallbackError)
			if !ok {
				t.Fatalf("err = %v, want *CallbackError", err)
			}
			if ce.Status != tc.status {
				t.Errorf("status = %d, want %d (%v)", ce.Status, tc.status, ce)
			}
			if !strings.Contains(ce.Error(), tc.detail) {
				t.Errorf("rejected for the wrong reason: %v (want %q)", ce, tc.detail)
			}
			if cookie(w, SessionCookie) != nil || r.store.Len() != 0 {
				t.Error("a session was created")
			}
		})
	}
}

func TestCallback_FlowCookieIsSingleUseAndExpires(t *testing.T) {
	r := newRig(t)
	q, fc := r.login(t)
	r.now = r.now.Add(11 * time.Minute)
	if _, _, err := r.callback(t, q, fc, nil); err == nil {
		t.Fatal("expired flow accepted")
	}
}

func TestSession_ExpiresServerSide(t *testing.T) {
	r := newRig(t)
	q, fc := r.login(t)
	w, _, err := r.callback(t, q, fc, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(cookie(w, SessionCookie))
	r.now = r.now.Add(12*time.Hour + time.Second)
	if _, ok := r.c.Lookup(req); ok {
		t.Fatal("session valid after its absolute lifetime")
	}
}

func TestLogout_DeletesSessionAndEndsProviderSession(t *testing.T) {
	r := newRig(t)
	q, fc := r.login(t)
	w, _, err := r.callback(t, q, fc, nil)
	if err != nil {
		t.Fatal(err)
	}
	sc := cookie(w, SessionCookie)
	req := httptest.NewRequest("POST", "/logout", nil)
	req.AddCookie(sc)
	lw := httptest.NewRecorder()
	to, err := url.Parse(r.c.Logout(lw, req))
	if err != nil || !strings.HasPrefix(to.String(), r.p.Issuer()+"/logout?") {
		t.Fatalf("logout redirect = %v", to)
	}
	if to.Query().Get("post_logout_redirect_uri") != "https://app.example.test/auth/logged-out" || to.Query().Get("id_token_hint") == "" || to.Query().Get("client_id") != "devmoto-app" {
		t.Errorf("end-session parameters: %v", to.Query())
	}
	if c := cookie(lw, SessionCookie); c == nil || c.MaxAge >= 0 {
		t.Error("session cookie not cleared")
	}
	again := httptest.NewRequest("GET", "/", nil)
	again.AddCookie(sc)
	if _, ok := r.c.Lookup(again); ok {
		t.Fatal("old session cookie still valid after logout")
	}
}

func TestNew_RequiresS256AndStrongKey(t *testing.T) {
	p := oidctest.New(t)
	if _, err := New(context.Background(), Config{Issuer: p.Issuer(), ClientID: "devmoto-app", ClientSecret: "x",
		BaseURL: "https://app.example.test", SessionKey: []byte("short"), Tenant: "t"}, &MemStore{}); err == nil {
		t.Error("short session key accepted")
	}
	if _, err := New(context.Background(), Config{Issuer: p.Issuer(), ClientID: "devmoto-app", ClientSecret: "x",
		BaseURL: "http://app.example.test", SessionKey: []byte(strings.Repeat("k", 32)), Tenant: "t"}, &MemStore{}); err == nil {
		t.Error("non-https base URL accepted")
	}
	if _, err := New(context.Background(), Config{Issuer: p.Issuer() + "x", ClientID: "devmoto-app", ClientSecret: "x",
		BaseURL: "https://app.example.test", SessionKey: []byte(strings.Repeat("k", 32)), Tenant: "t"}, &MemStore{}); err == nil {
		t.Error("issuer mismatch with discovery accepted")
	}
}
