package web

import (
	"context"
	"fmt"
	"net/http"

	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/costs"
	"github.com/hegarty/shop_product_portfolio/internal/economics"
)

// Catalog costs (ADR 0010; owner decisions B3, B4): the latest approved
// purchase cost when one exists, else Shopify's cost labelled unverified,
// else missing. Shown only to finance:read.

// approvedCosts returns the latest current approved cost of each item
// (empty when financial features are off).
func (s *Server) approvedCosts(ctx context.Context, items []string) (map[string]costs.CostRecord, error) {
	if !s.FinanceEnabled || s.Costs == nil || len(items) == 0 {
		return map[string]costs.CostRecord{}, nil
	}
	return s.Costs.Latest(ctx, items...)
}

// pickCost applies the precedence for one item. The approved amount is the
// exact unit cost (finite decimals kept; others to 12 places), so margins
// are computed before any rounding.
func pickCost(rec *costs.CostRecord, shopify economics.Amount) (economics.UnitCost, string) {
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

// display renders a cost amount to 4 places.
func display(v string) string {
	r, err := economics.Decimal(v)
	if err != nil {
		return v
	}
	return economics.Format(r, 4)
}

func (s *Server) itemFinancials(r *http.Request, sess *auth.Session, id string, data map[string]any) error {
	if !s.FinanceEnabled || !sess.Operator.Can(auth.FinanceRead) {
		return nil
	}
	ctx := r.Context()
	hist, err := s.Costs.ItemHistory(ctx, id)
	if err != nil {
		return err
	}
	latest, err := s.Costs.Latest(ctx, id)
	if err != nil {
		return err
	}
	price, priceCur, cost, costCur, err := s.Catalog.ItemPricing(ctx, id)
	if err != nil {
		return err
	}
	var rec *costs.CostRecord
	if c, ok := latest[id]; ok {
		rec = &c
	}
	u, label := pickCost(rec, economics.Amount{Value: cost, Currency: costCur})
	m, err := economics.UnitMargin(economics.Amount{Value: price, Currency: priceCur}, u.Amount)
	if err != nil {
		return err
	}
	ml := marginLabel(m)
	if u.Source == economics.SourceApproved && m.Status == economics.OK {
		ml += " — before freight and duty"
	}
	rels, err := s.Suppliers.ItemRelationships(ctx, id)
	if err != nil {
		return err
	}
	prices, err := s.Catalog.PriceHistory(ctx, id)
	if err != nil {
		return err
	}
	data["Financials"] = map[string]any{"Cost": u, "CostDisplay": display(u.Value), "CostLabel": label, "Current": rec,
		"MarginLabel": ml, "History": hist, "Relationships": rels, "Prices": prices, "Price": price, "PriceCur": priceCur}
	return nil
}
