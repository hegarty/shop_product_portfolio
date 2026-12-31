package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/api"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
	"github.com/hegarty/shop_product_portfolio/internal/testenv"
)

func TestMain(m *testing.M) { os.Exit(testenv.Main(m)) }

// reply is a read response: the body is already read and closed.
type reply struct {
	StatusCode int
	Header     http.Header
}

// call sends a request to the API, checks the response against the spec
// and that no CORS header is ever set, and returns its status, headers and
// body.
func call(t *testing.T, c *http.Client, base, method, path string, header http.Header) (reply, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	for k := range res.Header {
		if strings.HasPrefix(k, "Access-Control-") {
			t.Errorf("%s %s sets %s: the API never allows other origins", method, path, k)
		}
	}
	if res.StatusCode != http.StatusMisdirectedRequest { // the host check answers before the API
		validate(t, base, req, res, body)
	}
	return reply{res.StatusCode, res.Header}, body
}

func problem(t *testing.T, res reply, body []byte, status int, code string) {
	t.Helper()
	var p api.Problem
	if res.StatusCode != status || res.Header.Get("Content-Type") != "application/problem+json" || json.Unmarshal(body, &p) != nil ||
		p.Code != code || p.Status != status || p.Type != api.ProblemType+code {
		t.Errorf("want a %d %s problem, got %d %s: %s", status, code, res.StatusCode, res.Header.Get("Content-Type"), body)
	}
}

// TestAPI_Session (ADR 0012, K2): GET /api/v1/session returns the operator,
// their roles and the permissions those give, when the session ends and
// its CSRF token. Without a session it is a 401 problem, never a redirect
// to sign-in; an unknown host is refused; no response allows another
// origin; in single-operator mode the session has no end.
func TestAPI_Session(t *testing.T) {
	e := harness.New(t)
	app := e.StartApp()
	now := e.Clock.Now()

	admin := app.Login(t, harness.Admin)
	res, body := call(t, admin.Client, app.URL, "GET", "/api/v1/session", http.Header{"Origin": {"https://evil.example"}})
	var s api.Session
	if res.StatusCode != 200 || json.Unmarshal(body, &s) != nil {
		t.Fatalf("admin session: %d %s", res.StatusCode, body)
	}
	if s.Operator.Id != harness.Admin || s.Operator.Name != "Admin" || strings.Join(s.Roles, ",") != "admin" || s.CsrfToken != admin.CSRF || s.CsrfToken == "" {
		t.Errorf("admin session: %+v", s)
	}
	if got := strings.Join(s.Permissions, ","); got != "catalog:read,cost:approve,cost:review,document:upload,finance:read,sku:reserve,supplier:write" {
		t.Errorf("admin permissions: %s", got)
	}
	if s.ExpiresAt == nil || !s.ExpiresAt.After(now) || s.ExpiresAt.After(now.Add(13*time.Hour)) || s.ExpiresAt.Location() != time.UTC {
		t.Errorf("expiresAt %v, signed in at %v", s.ExpiresAt, now)
	}

	viewer := app.Login(t, harness.Viewer)
	_, body = call(t, viewer.Client, app.URL, "GET", "/api/v1/session", nil)
	if err := json.Unmarshal(body, &s); err != nil || strings.Join(s.Permissions, ",") != "catalog:read" || s.Operator.Id != harness.Viewer {
		t.Errorf("viewer session: %s", body)
	}

	anon := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, body = call(t, anon, app.URL, "GET", "/api/v1/session", nil)
	problem(t, res, body, http.StatusUnauthorized, "unauthenticated")
	if res.Header.Get("Location") != "" {
		t.Errorf("an API request without a session was redirected to %s", res.Header.Get("Location"))
	}

	req, _ := http.NewRequest("GET", app.URL+"/api/v1/session", nil)
	req.Host = "evil.example"
	if r, err := admin.Do(req); err != nil || r.StatusCode != http.StatusMisdirectedRequest || r.Header.Get("Content-Type") != "application/problem+json" {
		t.Errorf("unknown host: %v %v", r, err)
	} else {
		_ = r.Body.Close()
	}

	single := e.StartSingleOperatorApp()
	_, body = call(t, single.Open(t).Client, single.URL, "GET", "/api/v1/session", nil)
	var so api.Session
	if err := json.Unmarshal(body, &so); err != nil || so.ExpiresAt != nil || so.Operator.Id != harness.SoleOperator || so.CsrfToken == "" {
		t.Errorf("single-operator session: %s", body)
	}
}
