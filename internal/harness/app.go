package harness

import (
	"bytes"
	"encoding/base64"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/hegarty/shop_product_portfolio/internal/api"
	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/operators"
	"github.com/hegarty/shop_product_portfolio/internal/reservations"
	"github.com/hegarty/shop_product_portfolio/internal/sales"
	"github.com/hegarty/shop_product_portfolio/internal/suppliers"
	"github.com/hegarty/shop_product_portfolio/internal/web"
)

// Password is every synthetic operator's password (test-only).
const Password = "synthetic-test-password"

// Operator IDs, one per role.
const (
	Viewer   = "viewer"
	Reserver = "reserver"
	Editor   = "editor"
	Admin    = "admin"
	// Finance roles (M2).
	FinanceViewer = "finviewer"
	Reviewer      = "reviewer"
	// Approver approves invoices into costs (M3).
	Approver = "approver"
)

// AuthConfig returns synthetic operators.
func AuthConfig(t testing.TB) auth.Config {
	h, err := bcrypt.GenerateFromPassword([]byte(Password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	op := func(id, role string) auth.Operator {
		return auth.Operator{ID: id, Name: strings.ToUpper(id[:1]) + id[1:], PasswordHash: string(h), Roles: []string{role}}
	}
	return auth.Config{
		SessionKey: base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")),
		Operators: []auth.Operator{op(Viewer, "viewer"), op(Reserver, "sku_reserver"), op(Editor, "supplier_editor"), op(Admin, "admin"),
			op(FinanceViewer, "finance_viewer"), op(Reviewer, "cost_reviewer"), op(Approver, "cost_approver")},
	}
}

// App is a running UI.
type App struct {
	URL    string // http://localhost:<port>
	Server *web.Server
	env    *Env
}

// SoleOperator is the operator ID in single-operator mode tests.
const SoleOperator = "owner"

// StartApp serves the real handler over HTTP on localhost in operators
// (sign-in) mode.
func (e *Env) StartApp() *App {
	a, err := auth.New(AuthConfig(e.T), e.Clock.Now)
	if err != nil {
		e.T.Fatal(err)
	}
	return e.start(a)
}

// StartSingleOperatorApp serves the handler in single-operator mode (the
// deployed default): no sign-in; every request acts as SoleOperator.
func (e *Env) StartSingleOperatorApp() *App {
	a, err := auth.NewSingleOperator(SoleOperator, "Owner")
	if err != nil {
		e.T.Fatal(err)
	}
	return e.start(a)
}

func (e *Env) start(a *auth.Authenticator) *App {
	t := e.T
	srv := &web.Server{
		Auth: a, Catalog: e.Reader(), Pool: e.Pool, Now: e.Clock.Now,
		Names:          &operators.Directory{Pool: e.Pool, Tenant: Tenant},
		Reservations:   &reservations.Store{Pool: e.Pool, Tenant: Tenant, Now: e.Clock.Now},
		Suppliers:      &suppliers.Store{Pool: e.Pool, Tenant: Tenant, Now: e.Clock.Now},
		Log:            slog.New(slog.NewJSONHandler(io.Discard, nil)),
		FinanceEnabled: true, Documents: e.Docs(), Costs: e.Costs(),
		StockLocation: e.StockLocation,
		Sales:         &sales.Reader{Pool: e.Pool, Tenant: Tenant},
		// The fake's model first (the default), and one other.
		ExtractionModels: []string{"fake-model", "other-model"},
	}
	srv.API = &api.Server{Now: e.Clock.Now, Log: srv.Log, Catalog: srv.Catalog, Costs: srv.Costs, Suppliers: srv.Suppliers, Finance: true,
		StockLocation: srv.StockLocation, Sales: srv.Sales, Reservations: srv.Reservations, ExtractionModels: srv.ExtractionModels}
	h, err := srv.Handler()
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(ts.URL, "http://"))
	return &App{URL: "http://localhost:" + port, Server: srv, env: e}
}

var csrfRe = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// Client is an HTTP client signed in as an operator (for API-level setup
// and replaying form submissions).
type Client struct {
	*http.Client
	Base string
	CSRF string
}

// Login signs in over HTTP.
func (a *App) Login(t testing.TB, operator string) *Client {
	c := &Client{Client: &http.Client{Jar: &hostJar{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, Base: a.URL}
	res, err := c.PostForm(a.URL+"/login", url.Values{"operator": {operator}, "password": {Password}})
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("login %s: HTTP %d", operator, res.StatusCode)
	}
	res, err = c.Get(a.URL + "/catalog")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if m := csrfRe.FindSubmatch(b); m != nil {
		c.CSRF = string(m[1])
	}
	return c
}

// Open returns a client with no sign-in (single-operator mode), carrying
// the page's CSRF token.
func (a *App) Open(t testing.TB) *Client {
	c := &Client{Client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, Base: a.URL}
	res, err := c.Get(a.URL + "/catalog")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if m := csrfRe.FindSubmatch(b); m != nil {
		c.CSRF = string(m[1])
	}
	return c
}

// Upload posts a multipart document upload with the session's CSRF token.
func (c *Client) Upload(t testing.TB, filename string, b []byte, declared, key string) *http.Response {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("csrf", c.CSRF)
	_ = mw.WriteField("declared_type", declared)
	_ = mw.WriteField("idempotency_key", key)
	fw, _ := mw.CreateFormFile("file", filename)
	_, _ = fw.Write(b)
	_ = mw.Close()
	res, err := c.Client.Post(c.Base+"/documents", mw.FormDataContentType(), &body)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// Post submits a form with the session's CSRF token.
func (c *Client) Post(t testing.TB, path string, v url.Values) *http.Response {
	t.Helper()
	if v.Get("csrf") == "" {
		v.Set("csrf", c.CSRF)
	}
	res, err := c.PostForm(c.Base+path, v)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// hostJar keeps cookies for the single test host, including Secure ones
// over plain HTTP (net/http/cookiejar rightly refuses those; the browser
// accepts them on localhost, as it does through a production port-forward).
type hostJar struct {
	mu sync.Mutex
	c  map[string]*http.Cookie
}

func (j *hostJar) SetCookies(_ *url.URL, cs []*http.Cookie) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.c == nil {
		j.c = map[string]*http.Cookie{}
	}
	for _, c := range cs {
		if c.MaxAge < 0 || c.Value == "" {
			delete(j.c, c.Name)
			continue
		}
		j.c[c.Name] = &http.Cookie{Name: c.Name, Value: c.Value} //nolint:gosec // client-side test jar, never sent by a server
	}
}

func (j *hostJar) Cookies(*url.URL) []*http.Cookie {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []*http.Cookie
	for _, c := range j.c {
		out = append(out, c)
	}
	return out
}
