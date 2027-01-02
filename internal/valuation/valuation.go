// Package valuation applies the unit cost precedence (ADR 0010; owner
// decisions B3, B4) and labels the cost and the unit margin, for a
// product's variants and kit components, an inventory item, or an item's
// variants. The latest approved purchase cost wins; else Shopify's cost,
// labelled unverified; else the cost is missing. Callers show it only to
// finance:read. The HTML handlers and the API both call it.
package valuation

import (
	"context"
	"fmt"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/costs"
	"github.com/hegarty/shop_product_portfolio/internal/economics"
	"github.com/hegarty/shop_product_portfolio/internal/suppliers"
)

// BeforeFreight is added to a margin computed from an approved purchase
// cost, which excludes freight and duty.
const BeforeFreight = " — before freight and duty"

// Cost applies the precedence for one item: rec is its latest approved
// cost record (nil when none), shopify the cost Shopify reports. The
// approved amount is the exact unit cost (finite decimals kept; others to
// 12 places), so margins are computed before any rounding. The label says
// where the cost came from.
func Cost(rec *costs.CostRecord, shopify economics.Amount) (economics.UnitCost, string) {
	var ap economics.Amount
	if rec != nil {
		if r, err := rec.Exact(); err == nil {
			ap = economics.Amount{Value: costs.Stored(r), Currency: rec.ShopCurrency}
		}
	}
	u := economics.ChooseUnitCost(ap, shopify)
	switch u.Source {
	case economics.SourceApproved:
		return u, fmt.Sprintf("approved purchase cost from %s, invoice %s dated %s; excludes freight and duty",
			rec.SupplierName, rec.InvoiceNo, rec.EffectiveDate.Format("2006-01-02"))
	case economics.SourceShopify:
		return u, "Shopify-entered, unverified"
	}
	return u, ""
}

// Display renders a cost amount to 4 places (as given when it is not a
// decimal).
func Display(v string) string {
	r, err := economics.Decimal(v)
	if err != nil {
		return v
	}
	return economics.Format(r, 4)
}

// Shown is a unit cost as the pages show it: an approved cost to 4
// places, Shopify's as Shopify reports it.
func Shown(u economics.UnitCost) string {
	if u.Source == economics.SourceApproved {
		return Display(u.Value)
	}
	return u.Value
}

// MarginLabel describes a unit margin.
func MarginLabel(m economics.Margin) string {
	switch m.Status {
	case economics.OK:
		return fmt.Sprintf("%s %s (%s%%)", m.GrossProfit, m.Currency, m.MarginPct)
	case economics.MissingCost:
		return "no cost — no trusted cost source for this item"
	case economics.MissingPrice:
		return "no price"
	case economics.CurrencyMismatch:
		return "not calculated — cost and price are in different currencies"
	case economics.ZeroPrice:
		return "price is zero"
	}
	return string(m.Status)
}

// Unit is one item's unit cost and its margin at a price.
type Unit struct {
	Cost      economics.UnitCost
	CostLabel string
	Margin    economics.Margin
	// MarginLabel describes Margin; a margin on an approved cost says it
	// is before freight and duty.
	MarginLabel string
}

// Value applies the precedence and computes the unit margin at price.
func Value(rec *costs.CostRecord, shopify, price economics.Amount) (Unit, error) {
	u, label := Cost(rec, shopify)
	m, err := economics.UnitMargin(price, u.Amount)
	if err != nil {
		return Unit{}, err
	}
	ml := MarginLabel(m)
	if u.Source == economics.SourceApproved && m.Status == economics.OK {
		ml += BeforeFreight
	}
	return Unit{Cost: u, CostLabel: label, Margin: m, MarginLabel: ml}, nil
}

// Reader reads what an inventory item's financials are made of.
type Reader struct {
	Costs interface {
		ItemHistory(ctx context.Context, itemID string) ([]costs.CostRecord, error)
		Latest(ctx context.Context, itemIDs ...string) (map[string]costs.CostRecord, error)
	}
	Catalog interface {
		ItemPricing(ctx context.Context, itemID string) (price, priceCur, cost, costCur string, err error)
		PriceHistory(ctx context.Context, itemID string) ([]catalog.PricePoint, error)
	}
	Suppliers interface {
		ItemRelationships(ctx context.Context, itemID string) ([]suppliers.Relationship, error)
	}
}

// Item is an inventory item's financials (finance:read only).
type Item struct {
	Cost          economics.UnitCost
	CostDisplay   string // 4 places
	CostLabel     string
	Current       *costs.CostRecord // the approved cost in use, nil when none
	Margin        economics.Margin
	MarginLabel   string
	History       []costs.CostRecord
	Relationships []suppliers.Relationship
	Prices        []catalog.PricePoint
	Price         string
	PriceCur      string
}

// Item reads an inventory item's cost history, current cost, price and
// supplier relationships, and values it.
func (r Reader) Item(ctx context.Context, id string) (*Item, error) {
	hist, err := r.Costs.ItemHistory(ctx, id)
	if err != nil {
		return nil, err
	}
	latest, err := r.Costs.Latest(ctx, id)
	if err != nil {
		return nil, err
	}
	price, priceCur, cost, costCur, err := r.Catalog.ItemPricing(ctx, id)
	if err != nil {
		return nil, err
	}
	var rec *costs.CostRecord
	if c, ok := latest[id]; ok {
		rec = &c
	}
	u, err := Value(rec, economics.Amount{Value: cost, Currency: costCur}, economics.Amount{Value: price, Currency: priceCur})
	if err != nil {
		return nil, err
	}
	rels, err := r.Suppliers.ItemRelationships(ctx, id)
	if err != nil {
		return nil, err
	}
	prices, err := r.Catalog.PriceHistory(ctx, id)
	if err != nil {
		return nil, err
	}
	return &Item{Cost: u.Cost, CostDisplay: Display(u.Cost.Value), CostLabel: u.CostLabel, Current: rec, Margin: u.Margin, MarginLabel: u.MarginLabel,
		History: hist, Relationships: rels, Prices: prices, Price: price, PriceCur: priceCur}, nil
}

// Kit values a kit's components with the precedence and sums them. It
// returns a copy of the components with each cost as the pages show it
// (approved to 4 places), and the kit cost. rec gives a component's
// latest approved cost record (nil when none).
func Kit(comps []catalog.ComponentDetail, rec func(itemID string) *costs.CostRecord) ([]catalog.ComponentDetail, economics.KitCost, error) {
	out := append([]catalog.ComponentDetail(nil), comps...)
	parts := make([]economics.Component, 0, len(comps))
	for i, c := range out {
		cu, _ := Cost(rec(c.InventoryItemID), economics.Amount{Value: c.Cost, Currency: c.CostCur})
		parts = append(parts, economics.Component{SKU: c.ComponentSKU, Quantity: c.Quantity, Cost: cu.Amount, Resolved: c.InventoryItemID != ""})
		out[i].Cost, out[i].CostCur = Shown(cu), cu.Currency
	}
	k, err := economics.SumKit(parts, true)
	return out, k, err
}
