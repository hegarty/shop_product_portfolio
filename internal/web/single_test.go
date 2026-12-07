package web_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/harness"
	"github.com/hegarty/shop_product_portfolio/internal/testenv"
	"github.com/hegarty/shop_product_portfolio/internal/web"
)

// TestSingleOperator_NoSignInButProtected: the deployed default mode needs
// no sign-in, has no sign-in routes, still enforces CSRF and same-origin,
// answers operator pages only on localhost hosts (DNS rebinding), keeps
// probes reachable on any host, and audits writes as the configured operator.
func TestSingleOperator_NoSignInButProtected(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartSingleOperatorApp()
	c := app.Open(t)
	if c.CSRF == "" {
		t.Fatal("no CSRF token on pages")
	}
	if code, body := get(t, c, "/catalog"); code != http.StatusOK || strings.Contains(body, "Sign out") {
		t.Fatalf("catalog without sign-in: %d", code)
	}
	for _, rt := range app.Server.Routes() {
		if strings.Contains(rt.Pattern, "login") || strings.Contains(rt.Pattern, "logout") {
			t.Errorf("sign-in route %s %s exists in single-operator mode", rt.Method, rt.Pattern)
		}
		if rt.Write == web.WriteOperator && AllowedOperatorWrites[rt.Method+" "+rt.Pattern] == "" {
			t.Errorf("unexpected write route %s %s", rt.Method, rt.Pattern)
		}
	}
	if code, _ := get(t, c, "/login"); code != http.StatusNotFound {
		t.Errorf("/login = %d, want 404", code)
	}

	form := url.Values{"category": {"BRK"}, "models": {"UB"}, "item": {"RTR"}, "attributes": {"220"}, "idempotency_key": {"k"}}
	res := c.Post(t, "/skus", url.Values{"csrf": {"wrong"}, "category": {"BRK"}, "idempotency_key": {"x"}})
	_ = res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("bad CSRF = %d", res.StatusCode)
	}
	req, _ := http.NewRequest("POST", app.URL+"/skus", strings.NewReader(url.Values{"csrf": {c.CSRF}, "category": {"BRK"}, "idempotency_key": {"y"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	res, _ = c.Do(req)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("cross-origin = %d", res.StatusCode)
	}
	// DNS rebinding: same socket, attacker-controlled Host name.
	req, _ = http.NewRequest("GET", app.URL+"/catalog", nil)
	req.Host = "rebind.evil.example"
	res, _ = c.Do(req)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusMisdirectedRequest {
		t.Errorf("foreign Host = %d, want 421", res.StatusCode)
	}
	req, _ = http.NewRequest("GET", app.URL+"/readyz", nil)
	req.Host = "10.244.1.7:8080" // kubelet probes use the pod IP
	res, _ = c.Do(req)
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("probe on pod IP = %d %s", res.StatusCode, b)
	}

	res = c.Post(t, "/skus", form)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("reserve = %d", res.StatusCode)
	}
	var actor string
	if err := e.Pool.QueryRow(context.Background(), `SELECT actor FROM audit_events WHERE action='sku.reserve'`).Scan(&actor); err != nil || actor != harness.SoleOperator {
		t.Fatalf("audit actor %q (%v)", actor, err)
	}
	if n := testenv.Count(t, e.Pool, "sku_reservations"); n != 1 {
		t.Fatalf("reservations %d", n)
	}
}
