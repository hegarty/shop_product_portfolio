package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/api"
	"github.com/hegarty/shop_product_portfolio/internal/costs"
	"github.com/hegarty/shop_product_portfolio/internal/extraction/extractiontest"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
)

func num(gid string) string { return gid[strings.LastIndex(gid, "/")+1:] }

// approveBracket approves an invoice costing the bracket at 5.00 and the
// black pegs and keychain, as the HTML catalog test does.
func approveBracket(t *testing.T, e *harness.Env) costs.Invoice {
	t.Helper()
	st, ctx := e.Costs(), context.Background()
	doc := e.Extracted(extractiontest.ApprovableInvoice("FIN-1"), "invoice")
	rv, _ := st.Review(ctx, doc)
	if err := st.Resolve(ctx, costs.ResolveRequest{DocumentID: doc, ExtractionID: rv.Extraction.ID, Actor: harness.Approver,
		Supplier: &costs.SupplierChoice{CreateName: "Example Alloy Parts"},
		Lines: map[int]costs.LineChoice{
			0: {Disposition: costs.Matched, ItemID: fixtures.ItemPegBlack, Num: 1, Den: 1},
			1: {Disposition: costs.Matched, ItemID: fixtures.ItemBracket, Num: 1, Den: 1},
			2: {Disposition: costs.Matched, ItemID: fixtures.ItemKeychn, Num: 10, Den: 1},
			3: {Disposition: costs.Excluded, Reason: "sample"},
		}}); err != nil {
		t.Fatal(err)
	}
	rv, _ = st.Review(ctx, doc)
	inv, _, err := st.Approve(ctx, costs.ApproveRequest{DocumentID: doc, ExtractionID: rv.Extraction.ID, Version: rv.Version, IdempotencyKey: "fin", Actor: harness.Approver})
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func decode[T any](t *testing.T, res reply, body []byte) T {
	t.Helper()
	var v T
	if res.StatusCode != 200 {
		t.Fatalf("HTTP %d: %s", res.StatusCode, body)
	}
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// noFinance fails when a response carries a cost field: without
// finance:read they are left out, never null (ADR 0012).
func noFinance(t *testing.T, what string, body []byte) {
	t.Helper()
	for _, k := range []string{`"approvedVariants"`, `"latestCostDate"`, `"preferredSuppliers"`, `"unitCost"`, `"margin"`, `"kitCost"`, `"financials"`, `"cost"`} {
		if strings.Contains(string(body), k) {
			t.Errorf("%s shows %s without finance:read", what, k)
		}
	}
}

// TestAPI_CatalogReads (ADR 0012, K4): products page by key in the list
// order with the cost filters for finance only; a product and an
// inventory item carry the costs, margins, kit cost and financials the
// pages show, and only to finance:read; history and sync status; bad
// limits, cursors and filters are 400s; unknown IDs 404s. Every response
// matches the spec.
func TestAPI_CatalogReads(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	inv := approveBracket(t, e)
	app := e.StartApp()
	viewer, fin := app.Login(t, harness.Viewer), app.Login(t, harness.FinanceViewer)
	get := func(c *harness.Client, path string) (reply, []byte) {
		return call(t, c.Client, app.URL, "GET", path, nil)
	}

	// Paging: every limit walks the same list, with no cost fields for a viewer.
	all, _, _ := e.Reader().ListProducts(context.Background(), 1, 1000)
	var want []string
	for _, p := range all {
		want = append(want, num(p.ID))
	}
	for _, limit := range []int{1, 3, 200} {
		var got []string
		path := fmt.Sprintf("/api/v1/products?limit=%d", limit)
		for range 100 {
			res, body := get(viewer, path)
			page := decode[api.ProductPage](t, res, body)
			noFinance(t, "the product list", body)
			for _, p := range page.Items {
				got = append(got, p.Id)
			}
			if page.NextCursor == nil {
				break
			}
			path = fmt.Sprintf("/api/v1/products?limit=%d&cursor=%s", limit, *page.NextCursor)
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("limit %d: %v, want %v", limit, got, want)
		}
	}

	// Filters reveal costs: finance only, and only known values.
	res, body := get(viewer, "/api/v1/products?cost=missing")
	problem(t, res, body, http.StatusForbidden, "finance_filter")
	res, body = get(fin, "/api/v1/products?cost=missing")
	missing := decode[api.ProductPage](t, res, body)
	if len(missing.Items) == 0 || len(missing.Items) >= len(want) {
		t.Errorf("missing-cost filter: %d of %d", len(missing.Items), len(want))
	}
	res, body = get(fin, fmt.Sprintf("/api/v1/products?supplier=%d", inv.SupplierID))
	if bySupplier := decode[api.ProductPage](t, res, body); len(bySupplier.Items) != 3 {
		t.Errorf("supplier filter: %+v", bySupplier.Items)
	}
	for path, code := range map[string]string{"/api/v1/products?cost=cheap": "invalid_filter", "/api/v1/products?limit=0": "invalid_page",
		"/api/v1/products?limit=201": "invalid_page", "/api/v1/products?cursor=not-ours": "invalid_cursor", "/api/v1/products?supplier=x": "bad_request"} {
		res, body = get(fin, path)
		problem(t, res, body, http.StatusBadRequest, code)
	}

	// The bracket: approved cost and margin for finance; nothing for a viewer.
	res, body = get(viewer, "/api/v1/products/"+num(fixtures.ProdBracket))
	if p := decode[api.Product](t, res, body); len(p.Variants) != 1 || p.Variants[0].Sku == "" || p.Variants[0].Item == nil {
		t.Errorf("viewer product: %s", body)
	}
	noFinance(t, "a product", body)
	res, body = get(fin, "/api/v1/products/"+num(fixtures.ProdBracket))
	v := decode[api.Product](t, res, body).Variants[0]
	if v.UnitCost == nil || v.UnitCost.Source != api.UnitCostSourceApproved || v.UnitCost.Cost == nil || v.UnitCost.Cost.Amount != "5.0000" ||
		!strings.Contains(*v.UnitCost.Label, "invoice FIN-1 dated 2026-11-03") {
		t.Errorf("bracket cost: %+v", v.UnitCost)
	}
	if v.Margin == nil || v.Margin.Status != api.Ok || v.Margin.GrossProfit.Amount != "44.99" || v.Margin.Label != "44.99 USD (90.0%) — before freight and duty" {
		t.Errorf("bracket margin: %+v", v.Margin)
	}

	// The kit: components and the kit cost for finance.
	res, body = get(fin, "/api/v1/products/"+num(fixtures.ProdKit))
	kit := decode[api.Product](t, res, body).Variants[0]
	if kit.Components == nil || len(*kit.Components) == 0 || kit.KitCost == nil {
		t.Errorf("kit: %s", body)
	}
	res, body = get(viewer, "/api/v1/products/"+num(fixtures.ProdKit))
	if k := decode[api.Product](t, res, body).Variants[0]; k.Components == nil || len(*k.Components) == 0 {
		t.Errorf("a viewer sees the kit composition, without costs: %s", body)
	}
	noFinance(t, "a kit", body)

	// The bracket's inventory item: levels (no data is not zero) and financials.
	item := "/api/v1/inventory-items/" + num(fixtures.ItemBracket)
	res, body = get(viewer, item)
	it := decode[api.InventoryItem](t, res, body)
	noFinance(t, "an inventory item", body)
	levels := map[string]api.Level{}
	for _, l := range it.Levels {
		levels[l.LocationId+"/"+string(l.Metric)] = l
	}
	if l := levels[num(fixtures.LocWarehouse)+"/on_hand"]; l.State != api.Reported || l.Quantity == nil || *l.Quantity != 10 {
		t.Errorf("warehouse on hand: %+v", l)
	}
	if l := levels[num(fixtures.LocPartner)+"/on_hand"]; l.State != api.NoData || l.Quantity != nil {
		t.Errorf("no data must not read as a quantity: %+v", l)
	}
	res, body = get(fin, item)
	f := decode[api.InventoryItem](t, res, body).Financials
	if f == nil || f.UnitCost.Source != api.UnitCostSourceApproved || f.CurrentCostRecordId == nil || len(f.CostHistory) != 1 ||
		f.CostHistory[0].Supplier.Name != "Example Alloy Parts" || f.CostHistory[0].EffectiveDate.String() != "2026-11-03" || len(f.Relationships) == 0 {
		t.Errorf("financials: %s", body)
	}

	res, body = get(viewer, item+"/history")
	if h := decode[api.InventoryHistory](t, res, body); len(h.Items) == 0 {
		t.Errorf("history: %s", body)
	}
	res, body = get(viewer, "/api/v1/sync-status")
	if s := decode[api.SyncStatus](t, res, body); s.Stale || s.LastSuccessAt == nil || s.CompositionStatus == "" {
		t.Errorf("sync status: %s", body)
	}

	for _, path := range []string{"/api/v1/products/999999", "/api/v1/inventory-items/999999", "/api/v1/inventory-items/999999/history"} {
		res, body = get(viewer, path)
		problem(t, res, body, http.StatusNotFound, "not_found")
	}
}
