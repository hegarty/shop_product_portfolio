package valuation_test

import (
	"strings"
	"testing"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/costs"
	"github.com/hegarty/shop_product_portfolio/internal/economics"
	"github.com/hegarty/shop_product_portfolio/internal/valuation"
)

// approved is a cost record of 100.00 for 30 units: 3.3333… each.
func approved() *costs.CostRecord {
	return &costs.CostRecord{SupplierName: "Example Alloy", InvoiceNo: "INV-1", EffectiveDate: time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC),
		LineTotal: "100.00", InventoryQty: "30", Currency: "USD", ShopCurrency: "USD"}
}

func usd(v string) economics.Amount { return economics.Amount{Value: v, Currency: "USD"} }

// TestValue_PrecedenceAndLabels (ADR 0010, B3/B4): the approved cost wins
// over Shopify's and is exact (the margin is computed before rounding);
// Shopify's is labelled unverified; none is missing. A margin on an
// approved cost is before freight and duty.
func TestValue_PrecedenceAndLabels(t *testing.T) {
	u, err := valuation.Value(approved(), usd("2.50"), usd("10.00"))
	if err != nil {
		t.Fatal(err)
	}
	if u.Cost.Source != economics.SourceApproved || !strings.HasPrefix(u.Cost.Value, "3.333333333333") {
		t.Errorf("approved: %+v", u.Cost)
	}
	if u.CostLabel != "approved purchase cost from Example Alloy, invoice INV-1 dated 2026-11-03; excludes freight and duty" {
		t.Errorf("label: %q", u.CostLabel)
	}
	if !strings.HasSuffix(u.MarginLabel, valuation.BeforeFreight) || !strings.HasPrefix(u.MarginLabel, "6.67 USD") {
		t.Errorf("margin: %q", u.MarginLabel)
	}
	if valuation.Shown(u.Cost) != "3.3333" || valuation.Display(u.Cost.Value) != "3.3333" {
		t.Errorf("shown: %q", valuation.Shown(u.Cost))
	}

	s, _ := valuation.Value(nil, usd("2.50"), usd("10.00"))
	if s.Cost.Source != economics.SourceShopify || s.CostLabel != "Shopify-entered, unverified" || strings.Contains(s.MarginLabel, "freight") || valuation.Shown(s.Cost) != "2.50" {
		t.Errorf("shopify: %+v", s)
	}
	m, _ := valuation.Value(nil, usd(""), usd("10.00"))
	if m.Cost.Source != economics.SourceMissing || m.CostLabel != "" || m.MarginLabel != "no cost — no trusted cost source for this item" {
		t.Errorf("missing: %+v", m)
	}
	x, _ := valuation.Value(approved(), usd(""), economics.Amount{Value: "10.00", Currency: "EUR"})
	if x.MarginLabel != "not calculated — cost and price are in different currencies" {
		t.Errorf("mismatch: %q", x.MarginLabel)
	}
	if valuation.Display("n/a") != "n/a" {
		t.Error("a non-decimal is shown as given")
	}
}

// TestKit_ComponentsByPrecedence: each component is costed by the
// precedence, shown as the pages show it, and summed into the kit cost.
func TestKit_ComponentsByPrecedence(t *testing.T) {
	comps := []catalog.ComponentDetail{
		{ComponentSKU: "A", InventoryItemID: "a", Quantity: 2, Cost: "9.00", CostCur: "USD"},
		{ComponentSKU: "B", InventoryItemID: "b", Quantity: 1, Cost: "1.25", CostCur: "USD"},
	}
	rec := func(id string) *costs.CostRecord {
		if id == "a" {
			return approved()
		}
		return nil
	}
	out, k, err := valuation.Kit(comps, rec)
	if err != nil {
		t.Fatal(err)
	}
	if out[0].Cost != "3.3333" || out[1].Cost != "1.25" || comps[0].Cost != "9.00" {
		t.Errorf("components: %+v (input %+v)", out, comps)
	}
	if k.Status != economics.OK || k.Total != "7.92" {
		t.Errorf("kit: %+v", k)
	}
}
