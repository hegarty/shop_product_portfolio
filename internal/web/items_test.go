package web_test

import (
	"strings"
	"testing"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
	"github.com/hegarty/shop_product_portfolio/internal/sales/salestest"
)

// TestItems_GroupVariantsBySKUFamilyAcrossProducts (ADR 0011): pegs sold
// as two Shopify products (Ultra Bee, Light Bee X) are one item; the page
// lists each variation with fitment, colour, price and stock, totals stock
// across variants and locations, and values the stock at cost for finance
// roles only. Legacy and protected SKUs are listed as not grouped. Sales
// are marked as having no source yet.
func TestItems_GroupVariantsBySKUFamilyAcrossProducts(t *testing.T) {
	e := harness.New(t)
	e.Shop.Update(func(s *catalog.Snapshot) {
		sku := "PEG-LBX-SV-2PK"
		six, five := 6, 5
		s.Products = append(s.Products, catalog.Product{
			ID: "gid://shopify/Product/1099", Handle: "lbx-pegs", Title: "Light Bee X Foot Pegs", Vendor: "DevMoto", Status: "ACTIVE",
			Variants: []catalog.Variant{{ID: "gid://shopify/ProductVariant/2099", Title: "Silver / 2-pack", Position: 1, SKU: &sku, Price: "149.00",
				Options: []catalog.Option{{Name: "Color", Value: "Silver"}},
				InventoryItem: catalog.InventoryItem{ID: "gid://shopify/InventoryItem/3099", Tracked: true,
					UnitCost: &catalog.Money{Amount: "50.00", Currency: "USD"},
					Levels:   []catalog.Level{{LocationID: s.Locations[0].ID, Available: &five, OnHand: &six}}}}},
		})
	})
	e.Sync()
	app := e.StartApp()
	fin := app.Login(t, harness.FinanceViewer)
	viewer := app.Login(t, harness.Viewer)

	_, page := get(t, viewer, "/items")
	// Items are named by the words their product titles share, fitment
	// names left out; one product keeps its title.
	for _, want := range []string{`data-testid="item-title">Foot Pegs<`, `data-testid="item-title">Ultra Bee Caliper Bracket<`, `data-key="PEG"`, `data-key="BRK-CAL-BKT"`, `data-key="MXW-SHL"`, "UB-TI-BB-KIT", "DM-KEYCH-BK", "sku-7f3a9c", "(blank)"} {
		if !strings.Contains(page, want) {
			t.Errorf("items list missing %q", want)
		}
	}
	if strings.Contains(page, `data-key="UB"`) || strings.Contains(page, `data-key="DM`) {
		t.Errorf("legacy or protected SKUs were grouped")
	}

	_, page = get(t, fin, "/items/PEG")
	for _, want := range []string{
		`data-testid="item-name">Foot Pegs<`, "Foot pegs · item",
		"Ultra Bee Foot Pegs", "Light Bee X Foot Pegs",
		`data-sku="PEG-UB-BK"`, `data-sku="PEG-UB-SV"`, `data-sku="PEG-LBX-SV-2PK"`,
		`data-testid="fitment">Surron Light Bee X<`, `data-testid="variation">Silver · 2-pack<`,
		// 5 (UB black) + 0 (UB silver) + 6 (LBX) on hand; 4 − 2 + 5 available.
		`data-testid="item-on-hand"><strong>11</strong>`, `data-testid="item-available">7<`,
		`data-testid="item-price">89.00–149.00 USD`,
		// 5 × 31.25 + 6 × 50.00; the UB silver variant has no stock on hand.
		`data-testid="item-value">456.25 USD`,
		// Unit cost range over the costed variants (UB black 31.25, LBX 50.00).
		`data-testid="item-unit-cost">31.25–50.00 USD`,
		`data-testid="sales-unavailable"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("item page missing %q", want)
		}
	}
	if !strings.Contains(page, "all Shopify locations") {
		t.Errorf("stock scope not stated")
	}
	if strings.Contains(page, "item-gross-margin") {
		t.Errorf("gross margin shown without a sales source")
	}
	_, page = get(t, viewer, "/items/PEG")
	if strings.Contains(page, "item-value") || strings.Contains(page, "variant-cost") {
		t.Errorf("costs shown without finance:read")
	}

	// The variant pages link to their item.
	_, page = get(t, viewer, "/inventory-items/3099")
	if !strings.Contains(page, `href="/items/PEG">Foot pegs</a>`) {
		t.Errorf("inventory item page does not link to its item")
	}
	for _, p := range []string{"/items/PEG-UB", "/items/peg", "/items/ACC-NONE"} {
		if code, _ := get(t, viewer, p); code != 404 {
			t.Errorf("GET %s = %d, want 404", p, code)
		}
	}
}

// TestItems_StockFromTheConfiguredLocationOnly (ADR 0011 J5): with
// STOCK_LOCATION set, on hand and available (and stock value) count that
// Shopify location only, matched case-insensitively; the page names it. A
// name that matches no location counts nothing and says so, listing the
// real names.
func TestItems_StockFromTheConfiguredLocationOnly(t *testing.T) {
	e := harness.New(t)
	e.Shop.Update(func(s *catalog.Snapshot) {
		v := &s.Products[1].Variants[0] // PEG-UB-BK: 5 on hand at Main Warehouse
		seven, three := 7, 3
		v.InventoryItem.Levels = append(v.InventoryItem.Levels, catalog.Level{LocationID: s.Locations[1].ID, Available: &three, OnHand: &seven})
	})
	e.Sync()
	all := e.StartApp().Login(t, harness.FinanceViewer)
	_, page := get(t, all, "/items/PEG")
	if !strings.Contains(page, `data-testid="item-on-hand"><strong>12</strong>`) {
		t.Fatalf("all locations: want 5 + 7 on hand")
	}

	e.StockLocation = "main warehouse"
	one := e.StartApp().Login(t, harness.FinanceViewer)
	_, page = get(t, one, "/items/PEG")
	for _, want := range []string{"Shopify location <strong>main warehouse</strong> only",
		`data-testid="item-on-hand"><strong>5</strong>`, `data-testid="item-available">2<`, // 4 − 2
		`data-testid="item-value">156.25 USD`} { // 5 × 31.25
		if !strings.Contains(page, want) {
			t.Errorf("one location: missing %q", want)
		}
	}
	_, page = get(t, one, "/items")
	if !strings.Contains(page, `data-key="PEG"`) || !strings.Contains(page, "main warehouse</strong> only") {
		t.Errorf("list does not state the location")
	}

	e.StockLocation = "NJ Warehouse"
	none := e.StartApp().Login(t, harness.FinanceViewer)
	_, page = get(t, none, "/items/PEG")
	for _, want := range []string{`data-testid="stock-location-missing"`, "Main Warehouse, Overflow Shelf, Partner Fulfilment",
		`data-testid="item-on-hand"><span class="muted">no data`} {
		if !strings.Contains(page, want) {
			t.Errorf("unknown location: missing %q", want)
		}
	}
}

// TestItems_SalesFromTheIngestor (ADR 0011 step 4): with shop_ingestor's
// orders in the database, the item page shows units sold to date and by
// month, the last-visit channel mix with the search / organic / paid /
// social roll-ups, and units per variation; net sales only with
// finance:read. Until the ingestor's backfill has finished, the page says
// the totals may be partial.
func TestItems_SalesFromTheIngestor(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	salestest.Install(t, e.Pool, harness.Tenant, "America/New_York")
	at := func(m time.Month, d int) time.Time { return time.Date(2026, m, d, 12, 0, 0, 0, time.UTC) }
	salestest.Order(t, e.Pool, harness.Tenant, "o1", at(10, 5), "USD", "organic_search",
		salestest.Line{VariantID: fixtures.VarPegBlack, SKU: "PEG-UB-BK", Ordered: 3, Kept: 2, Net: "160.00"})
	salestest.Order(t, e.Pool, harness.Tenant, "o2", at(11, 9), "USD", "paid_social",
		salestest.Line{VariantID: fixtures.VarPegSilv, SKU: "PEG-UB-SV", Ordered: 1, Kept: 1, Net: "80.10"},
		salestest.Line{SKU: "PEG-UB-CF", Ordered: 1, Kept: 1, Net: "95.50"})
	app := e.StartApp()
	fin := app.Login(t, harness.FinanceViewer)
	viewer := app.Login(t, harness.Viewer)

	_, page := get(t, fin, "/items/PEG")
	for _, want := range []string{
		`data-testid="sales-loading"`,
		`data-testid="sales-units"><strong>4</strong> <span class="muted">(1 more ordered, then refunded or removed)`,
		`data-testid="sales-net">335.60 USD`,
		`data-month="Oct 2026"><td>Oct 2026</td><td>2 <span class="muted">(−1)`,
		`data-month="Nov 2026"><td>Nov 2026</td><td>2<`,
		`data-month="Dec 2026"><td>Dec 2026</td><td>0<`,
		`data-channel="organic_search"><td>Organic search</td><td>2</td><td>50%`,
		`data-channel="paid_social"><td>Paid social</td><td>2</td><td>50%`,
		`data-rollup="search">Search (organic and paid): 2 (50%)`,
		`data-rollup="paid">Paid / CPC (search, social, other): 2 (50%)`,
		`data-rollup="social">Social (organic and paid): 2 (50%)`,
		`data-testid="variant-sold">2<`, `data-testid="variant-net">160.00<`,
		`data-testid="sales-retired"`, `<code>PEG-UB-CF</code></td><td>1</td>`,
		// Unit cost: only PEG-UB-BK has one (Shopify's, 31.25).
		`data-testid="item-unit-cost">31.25 USD <span class="muted">(Shopify, unverified)`,
		// 160.00 − 2 × 31.25 = 97.50 on costed net sales of 160.00 (60.9%);
		// the silver and the retired CF unit have no cost and are left out.
		`data-testid="item-gross-margin"><strong>97.50 USD</strong> (60.9%)`,
		"net sales 160.00 − units sold × unit cost 62.50",
		`data-testid="item-margin-uncosted">excludes 2 units sold without a unit cost`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("finance item page missing %q", want)
		}
	}
	if strings.Contains(page, `data-testid="sales-unavailable"`) {
		t.Error("sales marked unavailable with the ingestor's tables present")
	}

	_, page = get(t, viewer, "/items/PEG")
	if !strings.Contains(page, `data-testid="sales-units"><strong>4</strong>`) || !strings.Contains(page, `data-testid="variant-sold">`) {
		t.Error("units not shown to catalog:read")
	}
	for _, hidden := range []string{"sales-net", "variant-net", "335.60", "160.00", "item-unit-cost", "item-gross-margin"} {
		if strings.Contains(page, hidden) {
			t.Errorf("net sales shown without finance:read: %q", hidden)
		}
	}

	salestest.Backfilled(t, e.Pool, harness.Tenant, at(11, 30))
	_, page = get(t, viewer, "/items/PEG")
	if strings.Contains(page, `data-testid="sales-loading"`) || !strings.Contains(page, "Full order history loaded 30 Nov 2026") {
		t.Error("backfill completion not reflected")
	}
	_, page = get(t, viewer, "/items/MXW-SHL")
	if !strings.Contains(page, `data-testid="sales-none"`) {
		t.Error("an item without sales should say so")
	}
}
