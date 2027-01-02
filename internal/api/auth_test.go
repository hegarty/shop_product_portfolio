package api_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/api"
	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
	"github.com/hegarty/shop_product_portfolio/internal/reservations"
	"github.com/hegarty/shop_product_portfolio/internal/skuguide"
	"github.com/hegarty/shop_product_portfolio/internal/suppliers"
)

// samplePath fills a route's path parameters with IDs that exist: the
// fixtures' products, a supplier and a reservation.
func samplePath(pattern string, supplier, reservation int64) string {
	return strings.NewReplacer("/products/{id}", "/products/"+num(fixtures.ProdBracket),
		"/inventory-items/{id}", "/inventory-items/"+num(fixtures.ItemBracket), "{key}", "PEG",
		"/suppliers/{id}", fmt.Sprintf("/suppliers/%d", supplier), "/sku-reservations/{id}", fmt.Sprintf("/sku-reservations/%d", reservation)).Replace(pattern)
}

// TestAPI_EveryRouteByRole (ADR 0012, K5): every API route, for every
// role: 2xx when the role has the route's permission, a 403 problem when
// not; without a session, a 401 problem. Responses match the spec.
func TestAPI_EveryRouteByRole(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartApp()
	sup, _, err := app.Server.Suppliers.Create(context.Background(), suppliers.CreateRequest{Name: "Sample", IdempotencyKey: "s", Actor: harness.Editor})
	if err != nil {
		t.Fatal(err)
	}
	res, _, err := app.Server.Reservations.Reserve(context.Background(), reservations.Request{
		Input: skuguide.Input{Category: "BRK", Models: []string{"UB"}, Item: []string{"RTR"}, Attributes: []string{"220"}}, IdempotencyKey: "r", Actor: harness.Reserver})
	if err != nil {
		t.Fatal(err)
	}
	path := func(p string) string { return samplePath(p, sup.ID, res.ID) }
	roleOf := map[string]string{harness.Viewer: "viewer", harness.Reserver: "sku_reserver", harness.Editor: "supplier_editor", harness.Admin: "admin",
		harness.FinanceViewer: "finance_viewer", harness.Reviewer: "cost_reviewer", harness.Approver: "cost_approver"}
	anon := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	routes := (&api.Server{}).Routes()
	for _, rt := range routes {
		res, body := call(t, anon, app.URL, rt.Method, path(rt.Pattern), nil)
		problem(t, res, body, http.StatusUnauthorized, "unauthenticated")
	}
	for op, role := range roleOf {
		c := app.Login(t, op)
		can := auth.Operator{Roles: []string{role}}
		for _, rt := range routes {
			res, body := call(t, c.Client, app.URL, rt.Method, path(rt.Pattern), nil)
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
