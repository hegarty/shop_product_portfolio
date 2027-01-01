package items

import (
	"math/big"
	"testing"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/costs"
	"github.com/hegarty/shop_product_portfolio/internal/economics"
	"github.com/hegarty/shop_product_portfolio/internal/sales"
)

func variant(id, sku, product, price, cost string, onHand int) catalog.VariantRow {
	return catalog.VariantRow{VariantID: id, SKU: sku, ProductID: product, ProductTitle: product, Price: price, PriceCur: "USD",
		InventoryItemID: "inv-" + id, Cost: cost, CostCur: "USD", Stock: catalog.Stock{OnHand: onHand, OnHandReported: true}}
}

func pegs() (map[string]*Group, []catalog.VariantRow) {
	return GroupVariants([]catalog.VariantRow{
		variant("1", "PEG-UB-BK", "Ultra Bee Foot Pegs", "40.00", "", 10),
		variant("2", "PEG-UB-SV", "Ultra Bee Foot Pegs", "42.00", "12.00", 5),
		variant("3", "PEG-LBX-BK", "Light Bee X Foot Pegs", "39.00", "", 4),
		variant("4", "", "Sticker", "3.00", "", 1),
	})
}

// TestGroupVariants_TotalsAndLoose: variants group by SKU family across
// products, with stock and price totals; ungroupable SKUs are loose.
func TestGroupVariants_TotalsAndLoose(t *testing.T) {
	groups, loose := pegs()
	if len(groups) != 1 || len(loose) != 1 || loose[0].VariantID != "4" {
		t.Fatalf("groups %d, loose %+v", len(groups), loose)
	}
	var g *Group
	for _, x := range groups {
		g = x
	}
	tt := g.Totals
	if tt.Variants != 3 || tt.Products != 2 || tt.OnHand != 19 || !tt.OnHandReported || tt.MinPrice != "39.00" || tt.MaxPrice != "42.00" {
		t.Errorf("totals: %+v", tt)
	}
	if g.Title != "Foot Pegs" {
		t.Errorf("title: %q", g.Title)
	}
	if l := Sorted(groups); len(l) != 1 || l[0] != g {
		t.Errorf("sorted: %v", l)
	}
	for q, want := range map[string]bool{"": true, "peg": true, "foot": true, "ub-sv": true, "  LBX  ": true, "brake": false} {
		if g.Matches(q) != want {
			t.Errorf("Matches(%q) = %v", q, !want)
		}
	}
}

// TestApplyCosts_ValueRangeAndMargin: the precedence per variant (an
// approved cost over Shopify's), the stock value over the variants that
// have a cost, the uncosted ones counted, the cost range and its sources,
// and the gross margin on sales to date.
func TestApplyCosts_ValueRangeAndMargin(t *testing.T) {
	groups, _ := pegs()
	g := groups[func() string {
		for k := range groups {
			return k
		}
		return ""
	}()]
	rec := costs.CostRecord{SupplierName: "Example Alloy", InvoiceNo: "INV-1", EffectiveDate: time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC),
		LineTotal: "100.00", InventoryQty: "10", ShopCurrency: "USD"}
	if err := g.ApplyCosts(map[string]costs.CostRecord{"inv-1": rec}); err != nil {
		t.Fatal(err)
	}
	byID := map[string]Variant{}
	for _, v := range g.Variants {
		byID[v.VariantID] = v
	}
	if v := byID["1"]; v.CostStatus != economics.SourceApproved || v.Cost != "10.0000" || v.MarginLabel != "30.00 USD (75.0%) — before freight and duty" {
		t.Errorf("approved variant: %+v", v)
	}
	if v := byID["2"]; v.CostStatus != economics.SourceShopify || v.Cost != "12.00" || v.CostLabel != "Shopify-entered, unverified" {
		t.Errorf("shopify variant: %+v", v)
	}
	if v := byID["3"]; v.CostStatus != economics.SourceMissing || v.unitCost != nil {
		t.Errorf("missing variant: %+v", v)
	}
	tt := g.Totals
	// 10 × 10.00 + 5 × 12.00; variant 3 has stock and no cost.
	if tt.Value != "160.00" || tt.ValueCur != "USD" || tt.Uncosted != 1 || tt.MixedCurrency {
		t.Errorf("stock value: %+v", tt)
	}
	if tt.MinCost != "10.00" || tt.MaxCost != "12.00" || len(tt.CostSources) != 2 || tt.CostSources[0] != "approved" {
		t.Errorf("cost range: %+v", tt)
	}

	if m := GrossMarginOf(g, "USD", 0); m != nil {
		t.Errorf("no sales, no margin: %+v", m)
	}
	g.AttachSales(sales.Item{Available: true, Currency: "USD", ByVariant: map[string]sales.Totals{
		"inv-x": {Units: 99},
		"1":     {Units: 3, Net: big.NewRat(120, 1)},
		"3":     {Units: 2, Net: big.NewRat(78, 1)},
	}})
	if v := g.Variants[0]; !v.SalesReported {
		t.Errorf("sales not attached: %+v", v)
	}
	m := GrossMarginOf(g, "USD", 1)
	// Costed: variant 1, 3 units: 120 − 3 × 10 = 90 of 120. Uncosted:
	// variant 3's 2 units and 1 retired unit.
	if m == nil || m.Amount != "90.00" || m.Net != "120.00" || m.Cost != "30.00" || m.Percent != "75.0" || m.Costed != 3 || m.Uncosted != 3 || !m.Partial {
		t.Errorf("margin: %+v", m)
	}
}
