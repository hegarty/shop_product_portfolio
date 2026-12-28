package web_test

import (
	"strings"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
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
		`data-testid="sales-unavailable"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("item page missing %q", want)
		}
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
