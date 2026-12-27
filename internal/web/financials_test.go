package web_test

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/costs"
	"github.com/hegarty/shop_product_portfolio/internal/extraction/extractiontest"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
)

// TestCatalog_ApprovedCostPrecedenceAndFinancials (ADR 0010, B3/B4):
// Shopify's cost shows as unverified until an invoice is approved; then the
// approved purchase cost wins, labelled with supplier, invoice and date,
// and the margin is "before freight and duty". The catalog list shows
// approved-cost coverage and filters by missing cost and by supplier; the
// item page's Financials section expands the inputs and the history. None
// of it is shown to roles without finance:read.
func TestCatalog_ApprovedCostPrecedenceAndFinancials(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartApp()
	fin := app.Login(t, harness.FinanceViewer)
	bracket := "/catalog/products/" + strings.TrimPrefix(fixtures.ProdBracket, "gid://shopify/Product/")
	item := "/inventory-items/" + strings.TrimPrefix(fixtures.ItemBracket, "gid://shopify/InventoryItem/")

	_, page := get(t, fin, bracket)
	if !strings.Contains(page, `data-source="shopify_unverified"`) || !strings.Contains(page, "12.50 USD") || !strings.Contains(page, "Shopify-entered, unverified") {
		t.Fatalf("before approval the Shopify cost should show, labelled unverified")
	}
	_, page = get(t, fin, "/catalog?cost=missing")
	missingBefore := total(t, page)

	// Approve an invoice costing the bracket at 5.00.
	st := e.Costs()
	doc := e.Extracted(extractiontest.ApprovableInvoice("FIN-1"), "invoice")
	ctx := context.Background()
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

	_, page = get(t, fin, bracket)
	for _, want := range []string{`data-source="approved"`, "5.0000 USD", "approved purchase cost from Example Alloy Parts, invoice FIN-1 dated 2026-11-03",
		"44.99 USD (90.0%) — before freight and duty"} {
		if !strings.Contains(page, want) {
			t.Errorf("product page after approval missing %q", want)
		}
	}
	_, page = get(t, fin, "/catalog?cost=missing")
	// The bracket and keychain are fully costed now; the pegs still miss
	// their silver variant's cost.
	if after := total(t, page); after != missingBefore-2 {
		t.Errorf("missing-cost filter: %d products before, %d after", missingBefore, after)
	}
	_, page = get(t, fin, "/catalog?supplier="+itoa(inv.SupplierID))
	if n := strings.Count(page, `data-testid="product-row"`); n != 3 {
		t.Errorf("supplier filter: %d products, want 3 (bracket, pegs, keychain)", n)
	}
	if !regexp.MustCompile(`1 of 1 approved`).MatchString(page) || !strings.Contains(page, "1 of 2 approved") {
		t.Errorf("approved-cost coverage not shown on the list")
	}

	_, page = get(t, fin, item)
	for _, want := range []string{`data-testid="financials"`, "50 USD ÷ (10 × 1/1 = 10 units) = 5.0000 USD", "method purchase-v1",
		`data-testid="cost-history-row" data-current="true"`, "Example Alloy Parts", `data-testid="price-history"`, "49.99 USD"} {
		if !strings.Contains(page, want) {
			t.Errorf("item Financials missing %q", want)
		}
	}

	// A correction becomes the current cost; the original stays in history.
	ap := app.Login(t, harness.Approver)
	latest, _ := st.Latest(ctx, fixtures.ItemBracket)
	res := ap.Post(t, "/cost-records/"+itoa(latest[fixtures.ItemBracket].ID)+"/correct", url.Values{"document_id": {itoa(doc)}, "line_total": {"60"}, "reason": {"supplier corrected the price"}})
	_ = res.Body.Close()
	_, page = get(t, fin, item)
	if !strings.Contains(page, "6.0000 USD") || strings.Count(page, `data-testid="cost-history-row"`) != 2 {
		t.Errorf("correction not current, or original lost from history")
	}

	// Without finance:read, none of it.
	v := app.Login(t, harness.Viewer)
	for _, p := range []string{item, "/catalog", "/catalog?cost=missing"} {
		code, page := get(t, v, p)
		if code != http.StatusOK || strings.Contains(page, `data-testid="financials"`) || strings.Contains(page, `data-testid="approved-costs"`) ||
			strings.Contains(page, `data-testid="catalog-filter"`) || strings.Contains(page, "5.0000") {
			t.Errorf("viewer sees cost data on %s", p)
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

var totalRe = regexp.MustCompile(`\((\d+) total\)`)

// total reads the pager's total from a list page.
func total(t *testing.T, page string) int {
	t.Helper()
	m := totalRe.FindStringSubmatch(page)
	if m == nil {
		t.Fatal("no pager total on the page")
	}
	n, _ := strconv.Atoi(m[1])
	return n
}
