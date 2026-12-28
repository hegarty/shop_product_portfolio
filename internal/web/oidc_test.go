package web_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
	"github.com/hegarty/shop_product_portfolio/internal/oidcauth"
	"github.com/hegarty/shop_product_portfolio/internal/oidcauth/oidctest"
	"github.com/hegarty/shop_product_portfolio/internal/operators"
	"github.com/hegarty/shop_product_portfolio/internal/reservations"
	"github.com/hegarty/shop_product_portfolio/internal/suppliers"
	"github.com/hegarty/shop_product_portfolio/internal/testenv"
	"github.com/hegarty/shop_product_portfolio/internal/web"
)

// TestOIDC_SignInAuthorizeLogout drives the real handler in AUTH_MODE=oidc
// against a fake provider and the real database session store: anonymous
// redirect, Authorization Code + PKCE sign-in, server-side session, role-
// based allow/deny, CSRF-protected logout that ends the session and hands
// the browser to the provider's end-session endpoint. ADR 0008.
func TestOIDC_SignInAuthorizeLogout(t *testing.T) {
	e := harness.New(t)
	p := oidctest.New(t)

	var h http.Handler
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(ts.URL, "http://"))
	base := "http://localhost:" + port

	oc, err := oidcauth.New(context.Background(), oidcauth.Config{
		Issuer: p.Issuer(), ClientID: "devmoto-app", ClientSecret: p.Secret, BaseURL: base,
		SessionKey: []byte(strings.Repeat("s", 32)), Tenant: harness.Tenant, InsecureCookies: true,
		Now: time.Now,
	}, &oidcauth.PGStore{Pool: e.Pool, Tenant: harness.Tenant})
	if err != nil {
		t.Fatal(err)
	}
	srv := &web.Server{
		Auth: auth.NewExternal(oc), OIDC: oc, AllowedHosts: []string{"localhost"},
		Catalog: e.Reader(), Pool: e.Pool, Now: e.Clock.Now,
		Reservations: &reservations.Store{Pool: e.Pool, Tenant: harness.Tenant, Now: e.Clock.Now},
		Suppliers:    &suppliers.Store{Pool: e.Pool, Tenant: harness.Tenant, Now: e.Clock.Now},
		Log:          slog.New(slog.NewJSONHandler(io.Discard, nil)),
	}
	if h, err = srv.Handler(); err != nil {
		t.Fatal(err)
	}

	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path string) fetched {
		t.Helper()
		res, err := c.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		return readAll(t, res)
	}

	// Anonymous: protected pages send the browser to sign in.
	res := get("/catalog")
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/auth/login?next=%2Fcatalog" {
		t.Fatalf("anonymous /catalog = %d %q", res.StatusCode, res.Header.Get("Location"))
	}
	if res := get("/auth/me"); res.StatusCode == http.StatusOK {
		t.Fatal("anonymous /auth/me returned 200")
	}
	if csp := res.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self' "+strings.TrimSuffix(p.Issuer(), "/realms/devmoto")) {
		t.Errorf("CSP form-action lacks the issuer origin: %s", csp)
	}

	// Sign in.
	res = get("/auth/login?next=%2Fcatalog")
	authURL, _ := url.Parse(res.Header.Get("Location"))
	q := authURL.Query()
	if !strings.HasPrefix(authURL.String(), p.Issuer()+"/auth?") || q.Get("code_challenge_method") != "S256" {
		t.Fatalf("login redirect = %s", authURL)
	}
	code := p.Authorize(q.Get("code_challenge"), q.Get("code_challenge_method"), q.Get("nonce"))
	res = get("/auth/callback?" + url.Values{"code": {code}, "state": {q.Get("state")}, "iss": {p.Issuer()}}.Encode())
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/catalog" {
		t.Fatalf("callback = %d %q %s", res.StatusCode, res.Header.Get("Location"), res.Body)
	}
	if n := testenv.Count(t, e.Pool, "oidc_sessions"); n != 1 {
		t.Fatalf("oidc_sessions rows = %d, want 1", n)
	}
	var sessionCookie *http.Cookie
	for _, ck := range jar.Cookies(mustURL(base)) {
		if ck.Name == "pp_session" {
			sessionCookie = ck
		}
	}
	if sessionCookie == nil {
		t.Fatal("no session cookie")
	}

	// Identity: issuer + subject, roles from the token (unknown ones dropped).
	res = get("/auth/me")
	var me struct {
		Issuer, Subject string
		Roles           []string
	}
	if err := json.Unmarshal(res.Body, &me); err != nil || me.Issuer != p.Issuer() || me.Subject == "" || strings.Join(me.Roles, ",") != "viewer" {
		t.Fatalf("/auth/me = %+v %v", me, err)
	}
	// Sign-in records the operator's name for pages (migration 0006): the
	// audit trail keeps the subject, pages show "Pat Viewer".
	if got := (&operators.Directory{Pool: e.Pool, Tenant: harness.Tenant}).Name(me.Subject); got != "Pat Viewer" {
		t.Errorf("operator name for %s = %q, want Pat Viewer", me.Subject, got)
	}

	// Authorization on the server: viewer may read, may not reserve SKUs.
	if res := get("/catalog"); res.StatusCode != http.StatusOK {
		t.Fatalf("viewer /catalog = %d", res.StatusCode)
	}
	if res := get("/skus/new"); res.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer /skus/new = %d, want 403", res.StatusCode)
	}

	// Logout: CSRF required.
	page := get("/catalog").Body
	m := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindSubmatch(page)
	if m == nil || !strings.Contains(string(page), `action="/logout"`) {
		t.Fatal("no logout form with a CSRF token")
	}
	if res := postForm(t, c, base+"/logout", base, url.Values{"csrf": {"wrong"}}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("logout without a valid CSRF token = %d, want 403", res.StatusCode)
	}
	res = postForm(t, c, base+"/logout", base, url.Values{"csrf": {string(m[1])}})
	end, _ := url.Parse(res.Header.Get("Location"))
	if res.StatusCode != http.StatusSeeOther || !strings.HasPrefix(end.String(), p.Issuer()+"/logout?") ||
		end.Query().Get("post_logout_redirect_uri") != base+"/auth/logged-out" || end.Query().Get("id_token_hint") == "" {
		t.Fatalf("logout = %d %s", res.StatusCode, end)
	}
	if n := testenv.Count(t, e.Pool, "oidc_sessions"); n != 0 {
		t.Fatalf("oidc_sessions rows after logout = %d", n)
	}

	// The old session cookie no longer works.
	old := &http.Client{CheckRedirect: c.CheckRedirect}
	req, _ := http.NewRequest("GET", base+"/catalog", nil)
	req.AddCookie(sessionCookie)
	oldRes, err := old.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res = readAll(t, oldRes)
	_ = oldRes.Body.Close()
	if res.StatusCode != http.StatusSeeOther || !strings.HasPrefix(res.Header.Get("Location"), "/auth/login") {
		t.Fatalf("old session after logout = %d %q", res.StatusCode, res.Header.Get("Location"))
	}
	if res := get("/auth/logged-out"); res.StatusCode != http.StatusOK {
		t.Fatalf("/auth/logged-out = %d", res.StatusCode)
	}
}

func postForm(t *testing.T, c *http.Client, target, origin string, v url.Values) fetched {
	t.Helper()
	req, _ := http.NewRequest("POST", target, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	return readAll(t, res)
}

// fetched is a response whose body has been read (callers close it).
type fetched struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

func readAll(t *testing.T, res *http.Response) fetched {
	t.Helper()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return fetched{StatusCode: res.StatusCode, Header: res.Header, Body: b}
}

func mustURL(s string) *url.URL {
	u, _ := url.Parse(s)
	return u
}
