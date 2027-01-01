package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/api"
	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
)

// samplePath fills a route's path parameters with IDs the fixtures have.
func samplePath(pattern string) string {
	return strings.NewReplacer("/products/{id}", "/products/"+num(fixtures.ProdBracket),
		"/inventory-items/{id}", "/inventory-items/"+num(fixtures.ItemBracket), "{key}", "PEG").Replace(pattern)
}

// TestAPI_EveryRouteByRole (ADR 0012, K5): every API route, for every
// role: 2xx when the role has the route's permission, a 403 problem when
// not; without a session, a 401 problem. Responses match the spec.
func TestAPI_EveryRouteByRole(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartApp()
	roleOf := map[string]string{harness.Viewer: "viewer", harness.Reserver: "sku_reserver", harness.Editor: "supplier_editor", harness.Admin: "admin",
		harness.FinanceViewer: "finance_viewer", harness.Reviewer: "cost_reviewer", harness.Approver: "cost_approver"}
	anon := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	routes := (&api.Server{}).Routes()
	for _, rt := range routes {
		res, body := call(t, anon, app.URL, rt.Method, samplePath(rt.Pattern), nil)
		problem(t, res, body, http.StatusUnauthorized, "unauthenticated")
	}
	for op, role := range roleOf {
		c := app.Login(t, op)
		can := auth.Operator{Roles: []string{role}}
		for _, rt := range routes {
			res, body := call(t, c.Client, app.URL, rt.Method, samplePath(rt.Pattern), nil)
			if can.Can(rt.Perm) {
				if res.StatusCode != http.StatusOK {
					t.Errorf("%s %s as %s: %d %s", rt.Method, rt.Pattern, role, res.StatusCode, body)
				}
			} else {
				problem(t, res, body, http.StatusForbidden, "forbidden")
			}
		}
	}
}
