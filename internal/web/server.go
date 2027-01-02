// Package web is Product Portfolio's operator UI: server-rendered HTML, no
// client framework. Every route is declared in Routes() with the permission
// it needs and whether it writes operator data; the acceptance suite checks
// that table against the allowed mutation surface (AllowedOperatorWrites in
// surface_test.go; each workflow is added by ADR).
package web

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hegarty/shop_product_portfolio/internal/api"
	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/costs"
	"github.com/hegarty/shop_product_portfolio/internal/dbx"
	"github.com/hegarty/shop_product_portfolio/internal/documents"
	"github.com/hegarty/shop_product_portfolio/internal/oidcauth"
	"github.com/hegarty/shop_product_portfolio/internal/operators"
	"github.com/hegarty/shop_product_portfolio/internal/reservations"
	"github.com/hegarty/shop_product_portfolio/internal/sales"
	"github.com/hegarty/shop_product_portfolio/internal/suppliers"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// Server holds the UI's dependencies.
type Server struct {
	Auth *auth.Authenticator
	// Names shows operator IDs as names (nil: configured operators only).
	Names        *operators.Directory
	Catalog      *catalog.Reader
	Reservations *reservations.Store
	Suppliers    *suppliers.Store
	Pool         *pgxpool.Pool
	Now          func() time.Time
	Log          *slog.Logger
	// StaleAfter marks catalog data stale when the last successful sync is
	// older than this.
	StaleAfter time.Duration
	PageSize   int
	// AllowedHosts are extra Host names (besides localhost) operator pages
	// answer to — e.g. a future ingress hostname.
	AllowedHosts []string
	// OIDC is set in AUTH_MODE=oidc (ADR 0008): sign-in through the platform
	// identity provider; Auth is then auth.NewExternal(OIDC).
	OIDC *oidcauth.Client
	// FinanceEnabled serves the financial-document routes (FINANCE_ENABLED,
	// docs/adr/0009); Documents must then be set.
	FinanceEnabled bool
	// StockLocation (STOCK_LOCATION) is the Shopify location whose on hand
	// and available the item pages total; "" totals all locations.
	StockLocation string
	Documents     *documents.Store
	// Costs resolves, approves and reads costs (ADR 0010); set with
	// FinanceEnabled.
	Costs *costs.Store
	// ExtractionModels are the models a document can be re-extracted with
	// (EXTRACTION_MODELS), the default first; empty hides re-extraction.
	ExtractionModels []string
	// Sales reads shop_ingestor's order tables for the item pages (ADR 0011
	// step 4), read-only; nil shows no sales source.
	Sales *sales.Reader
	// API is the JSON API under /api/v1 (ADR 0012), served through this
	// route table; nil leaves it off (API_ENABLED).
	API *api.Server

	pages map[string]*template.Template
}

// Write classifies what a route may change.
type Write string

// Write classes. Only WriteOperator routes may change operator data.
const (
	ReadOnly      Write = ""
	WriteSession  Write = "session"  // sign in/out: changes only the cookie
	WriteOperator Write = "operator" // one of the operator write workflows (AllowedOperatorWrites)
)

// Route is one HTTP endpoint.
type Route struct {
	Method, Pattern string
	Public          bool
	Perm            auth.Permission
	Write           Write
	Workflow        string // for WriteOperator routes: which workflow
	MaxBody         int64  // request body limit (uploads); default net/http's
	// API marks a JSON API route (ADR 0012): failures are RFC 9457
	// problems, and a request without a session is a 401, not a redirect.
	API    bool
	handle func(w http.ResponseWriter, r *http.Request, s *auth.Session)
}

// Routes is the complete HTTP surface.
func (s *Server) Routes() []Route {
	routes := []Route{
		{Method: "GET", Pattern: "/healthz", Public: true, handle: s.healthz},
		{Method: "GET", Pattern: "/readyz", Public: true, handle: s.readyz},
		{Method: "GET", Pattern: "/static/", Public: true, handle: s.static},
	}
	switch {
	case s.OIDC != nil:
		// OIDC sign-in (ADR 0008). The callback writes only the session
		// table; /auth/me is the signed-in user's own identity.
		routes = append(routes,
			Route{Method: "GET", Pattern: "/auth/login", Public: true, handle: s.oidcLogin},
			Route{Method: "GET", Pattern: "/auth/callback", Public: true, Write: WriteSession, handle: s.oidcCallback},
			Route{Method: "GET", Pattern: "/auth/logged-out", Public: true, handle: s.oidcLoggedOut},
			Route{Method: "GET", Pattern: "/auth/me", Perm: auth.CatalogRead, handle: s.oidcMe},
			Route{Method: "POST", Pattern: "/logout", Perm: auth.CatalogRead, Write: WriteSession, handle: s.oidcLogout},
		)
	// Password sign-in routes exist only in operators mode (ADR 0003).
	case s.Auth == nil || !s.Auth.SingleOperator():
		routes = append(routes,
			Route{Method: "GET", Pattern: "/login", Public: true, handle: s.loginForm},
			Route{Method: "POST", Pattern: "/login", Public: true, Write: WriteSession, handle: s.login},
			Route{Method: "POST", Pattern: "/logout", Perm: auth.CatalogRead, Write: WriteSession, handle: s.logout},
		)
	}
	return append(append(routes, []Route{
		{Method: "GET", Pattern: "/{$}", Perm: auth.CatalogRead, handle: s.home},
		{Method: "GET", Pattern: "/catalog", Perm: auth.CatalogRead, handle: s.catalogList},
		{Method: "GET", Pattern: "/catalog/products/{id}", Perm: auth.CatalogRead, handle: s.productDetail},
		{Method: "GET", Pattern: "/inventory-items/{id}", Perm: auth.CatalogRead, handle: s.itemDetail},
		{Method: "GET", Pattern: "/items", Perm: auth.CatalogRead, handle: s.itemList},
		{Method: "GET", Pattern: "/items/{key}", Perm: auth.CatalogRead, handle: s.itemPage},
		{Method: "GET", Pattern: "/skus", Perm: auth.CatalogRead, handle: s.skuList},
		{Method: "GET", Pattern: "/skus/new", Perm: auth.SKUReserve, handle: s.skuForm},
		{Method: "POST", Pattern: "/skus/preview", Perm: auth.SKUReserve, handle: s.skuPreview},
		{Method: "POST", Pattern: "/skus", Perm: auth.SKUReserve, Write: WriteOperator, Workflow: "reserve-sku", handle: s.skuReserve},
		{Method: "GET", Pattern: "/skus/{id}", Perm: auth.CatalogRead, handle: s.skuDetail},
		{Method: "GET", Pattern: "/suppliers", Perm: auth.CatalogRead, handle: s.supplierList},
		{Method: "GET", Pattern: "/suppliers/new", Perm: auth.SupplierWrite, handle: s.supplierForm},
		{Method: "POST", Pattern: "/suppliers", Perm: auth.SupplierWrite, Write: WriteOperator, Workflow: "supplier", handle: s.supplierCreate},
		{Method: "GET", Pattern: "/suppliers/{id}", Perm: auth.CatalogRead, handle: s.supplierDetail},
		{Method: "POST", Pattern: "/suppliers/{id}/items", Perm: auth.SupplierWrite, Write: WriteOperator, Workflow: "supplier", handle: s.supplierAttach},
	}...), append(append(s.documentRoutes(), s.supplierRelationshipRoutes()...), s.apiRoutes()...)...)
}

// apiRoutes are the JSON API's operations, when it is on.
func (s *Server) apiRoutes() []Route {
	if s.API == nil {
		return nil
	}
	var out []Route
	for _, a := range s.API.Routes() {
		rt := Route{Method: a.Method, Pattern: a.Pattern, Perm: a.Perm, Workflow: a.Workflow, API: true, handle: a.Handle}
		if a.Workflow != "" {
			rt.Write = WriteOperator
		}
		out = append(out, rt)
	}
	return out
}

// Handler builds the HTTP handler.
func (s *Server) Handler() (http.Handler, error) {
	if err := s.parse(); err != nil {
		return nil, err
	}
	if s.PageSize == 0 {
		s.PageSize = 25
	}
	if s.StaleAfter == 0 {
		s.StaleAfter = 2 * time.Hour
	}
	mux := http.NewServeMux()
	for _, rt := range s.Routes() {
		// API writes need the CSRF header check, which arrives with the
		// first one (plan step 9); until then the API serves only reads.
		if rt.API && rt.Method != http.MethodGet {
			return nil, fmt.Errorf("api route %s %s: only GET is served yet", rt.Method, rt.Pattern)
		}
		mux.Handle(rt.Method+" "+rt.Pattern, s.wrap(rt))
	}
	if s.API != nil {
		// Any other /api/v1 path is a problem too, not the plain-text 404.
		mux.HandleFunc(api.Prefix+"/", func(w http.ResponseWriter, r *http.Request) {
			if !s.allowedHost(r.Host) {
				api.WriteProblem(w, r, http.StatusMisdirectedRequest, "unknown_host", "")
				return
			}
			api.WriteProblem(w, r, http.StatusNotFound, "not_found", "No such API resource.")
		})
	}
	formAction := "'self'"
	if s.OIDC != nil {
		// The logout form's response redirects to the provider's
		// end_session_endpoint; browsers apply form-action to that redirect.
		formAction += " " + s.OIDC.IssuerOrigin()
	}
	return securityHeaders(mux, formAction), nil
}

func securityHeaders(next http.Handler, formAction string) http.Handler {
	csp := "default-src 'self'; frame-ancestors 'none'; form-action " + formAction + "; base-uri 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) wrap(rt Route) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && !sameOrigin(r) {
			s.fail(w, r, nil, http.StatusForbidden, "Cross-origin form submissions are not accepted.")
			return
		}
		if rt.Public {
			rt.handle(w, r, nil)
			return
		}
		// Operator pages answer only to hosts the operator uses, which stops
		// DNS rebinding (a web page re-pointing its own hostname at the
		// port-forward). Probes are public routes and use the pod IP.
		if !s.allowedHost(r.Host) {
			if rt.API {
				api.WriteProblem(w, r, http.StatusMisdirectedRequest, "unknown_host", "")
				return
			}
			http.Error(w, "unknown host", http.StatusMisdirectedRequest)
			return
		}
		sess, ok := s.Auth.FromRequest(r)
		if rt.API {
			switch {
			case !ok:
				api.WriteProblem(w, r, http.StatusUnauthorized, "unauthenticated", "Sign in to use the API.")
			case !sess.Operator.Can(rt.Perm):
				api.WriteProblem(w, r, http.StatusForbidden, "forbidden", "Your role does not allow this; it needs "+string(rt.Perm)+".")
			default:
				rt.handle(w, r, &sess)
			}
			return
		}
		if !ok {
			if r.Method == http.MethodGet {
				http.Redirect(w, r, s.Auth.LoginPath()+"?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
				return
			}
			s.fail(w, r, nil, http.StatusUnauthorized, "Your session has ended. Sign in again.")
			return
		}
		if !sess.Operator.Can(rt.Perm) {
			s.fail(w, r, &sess, http.StatusForbidden, "Your role does not allow this action.")
			return
		}
		if r.Method == http.MethodPost {
			// Every POST body is bounded: 1 MB for forms, MaxBody for
			// upload routes. Only upload routes accept multipart; ParseForm
			// leaves a multipart body unread (and PostForm set), so uploads
			// are parsed explicitly.
			limit := int64(1 << 20)
			if rt.MaxBody > 0 {
				limit = rt.MaxBody
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			var err error
			if rt.MaxBody > 0 && strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
				err = r.ParseMultipartForm(32 << 20) //nolint:gosec // G120: the body is bounded by MaxBytesReader above
			} else {
				err = r.ParseForm()
			}
			if tooBig := (*http.MaxBytesError)(nil); errors.As(err, &tooBig) {
				s.fail(w, r, &sess, http.StatusRequestEntityTooLarge, fmt.Sprintf("The upload is larger than %d MB.", tooBig.Limit>>20))
				return
			}
			if err != nil || !sess.ValidCSRF(r.PostFormValue("csrf")) {
				s.fail(w, r, &sess, http.StatusForbidden, "This form has expired. Reload the page and try again.")
				return
			}
		}
		rt.handle(w, r, &sess)
	})
}

// allowedHost accepts localhost names (any port) and AllowedHosts.
func (s *Server) allowedHost(hostport string) bool {
	h := hostport
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		h = host
	}
	h = strings.Trim(strings.ToLower(h), "[]")
	// With a public sign-in (OIDC) the app answers only to its configured
	// hostnames; localhost stays allowed for port-forward access otherwise.
	if (h == "localhost" || h == "127.0.0.1" || h == "::1") && (s.OIDC == nil || len(s.AllowedHosts) == 0) {
		return true
	}
	for _, a := range s.AllowedHosts {
		if strings.EqualFold(a, h) {
			return true
		}
	}
	return false
}

// sameOrigin rejects POSTs whose Origin (when sent) is another site.
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" || o == "null" {
		return o == ""
	}
	u, err := url.Parse(o)
	return err == nil && u.Host == r.Host
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request, _ *auth.Session) {
	_, _ = w.Write([]byte("ok\n"))
}

// readyz: the database answers and the schema is at this binary's version.
func (s *Server) readyz(w http.ResponseWriter, r *http.Request, _ *auth.Session) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	want, err := dbx.LatestVersion()
	if err == nil {
		var got int
		got, err = dbx.CurrentVersion(ctx, s.Pool)
		if err == nil && got < want {
			err = errors.New("schema behind binary")
		}
	}
	if err != nil {
		s.Log.Warn("not ready", "error", err)
		http.Error(w, "not ready\n", http.StatusServiceUnavailable)
		return
	}
	_, _ = w.Write([]byte("ready\n"))
}

func (s *Server) static(w http.ResponseWriter, r *http.Request, _ *auth.Session) {
	sub, _ := fs.Sub(staticFS, "static")
	w.Header().Set("Cache-Control", "public, max-age=300")
	http.StripPrefix("/static/", http.FileServer(http.FS(sub))).ServeHTTP(w, r)
}

func (s *Server) home(w http.ResponseWriter, r *http.Request, _ *auth.Session) {
	http.Redirect(w, r, "/catalog", http.StatusSeeOther)
}

func (s *Server) loginForm(w http.ResponseWriter, r *http.Request, _ *auth.Session) {
	if _, ok := s.Auth.FromRequest(r); ok {
		http.Redirect(w, r, "/catalog", http.StatusSeeOther)
		return
	}
	s.render(w, r, nil, http.StatusOK, "login", map[string]any{"Next": safeNext(r.URL.Query().Get("next"))})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request, _ *auth.Session) {
	_ = r.ParseForm()
	o, ok := s.Auth.Login(strings.TrimSpace(r.PostFormValue("operator")), r.PostFormValue("password"))
	if !ok {
		s.Log.Info("login failed")
		s.render(w, r, nil, http.StatusUnauthorized, "login", map[string]any{"Error": "Unknown operator or wrong password.", "Next": safeNext(r.PostFormValue("next"))})
		return
	}
	s.Auth.IssueCookie(w, o)
	s.Log.Info("login", "operator", o.ID)
	http.Redirect(w, r, safeNext(r.PostFormValue("next")), http.StatusSeeOther) //nolint:gosec // safeNext allows only same-site paths (TestSafeNext)
}

// safeNext only allows same-site absolute paths. Browsers strip tabs and
// newlines from URLs ("/\t/evil" becomes "//evil"), so any control
// character or whitespace is refused, as is a second character of '/' or
// '\\', and anything that parses with a scheme or host.
func safeNext(n string) string {
	const fallback = "/catalog"
	if len(n) == 0 || n[0] != '/' || (len(n) > 1 && (n[1] == '/' || n[1] == '\\')) {
		return fallback
	}
	for _, r := range n {
		if r < 0x21 || r == 0x7f || r == '\\' {
			return fallback
		}
	}
	if u, err := url.Parse(n); err != nil || u.Scheme != "" || u.Host != "" {
		return fallback
	}
	return n
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, _ *auth.Session) {
	s.Auth.ClearCookie(w)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}
