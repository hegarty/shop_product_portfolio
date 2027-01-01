package api_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/api"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
	"github.com/hegarty/shop_product_portfolio/internal/sales/salestest"
)

// TestAPI_ItemsAndSales (ADR 0012, K4; ADR 0011): items page in the list
// order and filter by q; an item carries its variants, stock and, for
// finance only, costs and stock value; its sales (a separate request)
// match the item page: units for everyone, net sales and the gross margin
// for finance only. Without the ingestor's tables, sales are unavailable.
func TestAPI_ItemsAndSales(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartApp()
	viewer, fin := app.Login(t, harness.Viewer), app.Login(t, harness.FinanceViewer)
	get := func(c *harness.Client, path string) (reply, []byte) {
		return call(t, c.Client, app.URL, "GET", path, nil)
	}

	res, body := get(viewer, "/api/v1/items?limit=200")
	all := decode[api.ItemPage](t, res, body)
	if len(all.Items) < 3 || all.NextCursor != nil {
		t.Fatalf("items: %s", body)
	}
	var want, got []string
	for _, it := range all.Items {
		want = append(want, it.Key)
	}
	path := "/api/v1/items?limit=2"
	for range 50 {
		res, body = get(viewer, path)
		page := decode[api.ItemPage](t, res, body)
		for _, it := range page.Items {
			got = append(got, it.Key)
		}
		if page.NextCursor == nil {
			break
		}
		path = "/api/v1/items?limit=2&cursor=" + url.QueryEscape(*page.NextCursor)
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("paged items %v, want %v", got, want)
	}
	res, body = get(viewer, "/api/v1/items?q=peg-ub-sv")
	if page := decode[api.ItemPage](t, res, body); len(page.Items) != 1 || page.Items[0].Key != "PEG" {
		t.Errorf("q by SKU: %s", body)
	}
	res, body = get(viewer, "/api/v1/items?q=no-such-thing")
	if page := decode[api.ItemPage](t, res, body); len(page.Items) != 0 {
		t.Errorf("q without a match: %s", body)
	}

	res, body = get(viewer, "/api/v1/items/PEG")
	peg := decode[api.Item](t, res, body)
	noFinance(t, "an item", body)
	if len(peg.Variants) < 2 || peg.Totals.Stock.OnHand == nil || peg.Totals.MinPrice == nil {
		t.Errorf("viewer item: %s", body)
	}
	res, body = get(fin, "/api/v1/items/PEG")
	peg = decode[api.Item](t, res, body)
	var black *api.ItemVariant
	for i, v := range peg.Variants {
		if v.Sku == "PEG-UB-BK" {
			black = &peg.Variants[i]
		}
	}
	if black == nil || black.UnitCost == nil || black.UnitCost.Source != api.UnitCostSourceShopifyUnverified || black.UnitCost.Cost.Amount != "31.2500" ||
		peg.Totals.Uncosted == nil || peg.Totals.CostSources == nil {
		t.Errorf("finance item: %s", body)
	}

	// No ingestor tables yet: sales are unavailable, and nothing else is said.
	res, body = get(viewer, "/api/v1/items/PEG/sales")
	if s := decode[api.ItemSales](t, res, body); s.Available || s.Units != nil {
		t.Errorf("sales without a source: %s", body)
	}

	salestest.Install(t, e.Pool, harness.Tenant, "America/New_York")
	at := func(m time.Month, d int) time.Time { return time.Date(2026, m, d, 12, 0, 0, 0, time.UTC) }
	salestest.Order(t, e.Pool, harness.Tenant, "o1", at(10, 5), "USD", "organic_search",
		salestest.Line{VariantID: fixtures.VarPegBlack, SKU: "PEG-UB-BK", Ordered: 3, Kept: 2, Net: "160.00"})
	salestest.Order(t, e.Pool, harness.Tenant, "o2", at(11, 9), "USD", "paid_social",
		salestest.Line{VariantID: fixtures.VarPegSilv, SKU: "PEG-UB-SV", Ordered: 1, Kept: 1, Net: "80.10"},
		salestest.Line{SKU: "PEG-UB-CF", Ordered: 1, Kept: 1, Net: "95.50"})

	res, body = get(fin, "/api/v1/items/PEG/sales")
	s := decode[api.ItemSales](t, res, body)
	if !s.Available || s.Loading == nil || !*s.Loading || *s.Units != 4 || *s.RemovedUnits != 1 || s.Net == nil || s.Net.Amount != "335.60" {
		t.Errorf("finance sales totals: %s", body)
	}
	months := map[string]api.MonthSales{}
	for _, m := range *s.Months {
		months[m.Month] = m
	}
	if m := months["2026-10"]; m.Units != 2 || m.RemovedUnits != 1 || m.Net == nil || m.Net.Amount != "160.00" {
		t.Errorf("October: %+v", m)
	}
	rollups := map[string]api.ChannelSales{}
	for _, r := range *s.Rollups {
		rollups[r.Code] = r
	}
	if r := rollups["search"]; r.Units != 2 || r.Share != "50%" {
		t.Errorf("search roll-up: %+v", r)
	}
	if rt := *s.Retired; len(rt) != 1 || rt[0].Sku != "PEG-UB-CF" || rt[0].InactiveVariant || rt[0].Units != 1 {
		t.Errorf("retired: %+v", rt)
	}
	if m := s.GrossMargin; m == nil || m.Amount.Amount != "97.50" || m.Percent == nil || *m.Percent != "60.9" || m.Cost.Amount != "62.50" || m.UncostedUnits != 2 {
		t.Errorf("gross margin: %+v", s.GrossMargin)
	}

	res, body = get(viewer, "/api/v1/items/PEG/sales")
	if s := decode[api.ItemSales](t, res, body); *s.Units != 4 || strings.Contains(string(body), `"net"`) || strings.Contains(string(body), "grossMargin") {
		t.Errorf("viewer sales show net amounts: %s", body)
	}

	for _, p := range []string{"/api/v1/items/NOPE", "/api/v1/items/not a key", "/api/v1/items/NOPE/sales"} {
		res, body = get(viewer, strings.ReplaceAll(p, " ", "%20"))
		problem(t, res, body, http.StatusNotFound, "not_found")
	}
	res, body = get(viewer, "/api/v1/items?limit=500")
	problem(t, res, body, http.StatusBadRequest, "invalid_page")
}
