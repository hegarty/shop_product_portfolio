package web

import (
	"math/big"

	"github.com/hegarty/shop_product_portfolio/internal/economics"
)

// grossMargin is an item's gross margin on its sales to date (finance
// only): net sales minus units kept × the variant's current unit cost (the
// ADR 0010 precedence: latest approved purchase cost, else Shopify's,
// unverified). Only variants with both a cost and sales in the sales
// currency count; units sold without a cost are reported, never costed at
// zero. Current cost, not the cost at the time of each sale, and before
// freight and duty.
type grossMargin struct {
	Amount   string // margin, 2 places
	Percent  string // of the costed net sales, 1 place; "" when that is zero
	Net      string // costed net sales
	Cost     string // units × unit cost
	Currency string
	Costed   int // units sold that have a unit cost: the margin covers these
	Uncosted int // units sold with no unit cost (incl. variants no longer active)
	Partial  bool
	Mixed    bool // a unit cost or a sale in another currency was left out
}

// marginFor computes g's gross margin on sales to date, after costItems
// and itemSales have filled the variants. retiredUnits are units sold
// under variants that are no longer active (no cost known). Nil when the
// item has no sales.
func marginFor(g *itemGroup, salesCur string, retiredUnits int) *grossMargin {
	net, cost := new(big.Rat), new(big.Rat)
	m := &grossMargin{Currency: salesCur, Uncosted: retiredUnits}
	sold := retiredUnits
	for _, v := range g.Variants {
		sold += v.Sold
		if v.Sold == 0 && (v.soldNetRat == nil || v.soldNetRat.Sign() == 0) {
			continue
		}
		if v.unitCost == nil {
			m.Uncosted += v.Sold
			continue
		}
		if v.CostCur != salesCur || v.soldNetMix {
			m.Mixed = true
			m.Uncosted += v.Sold
			continue
		}
		if v.soldNetRat != nil {
			net.Add(net, v.soldNetRat)
		}
		cost.Add(cost, new(big.Rat).Mul(v.unitCost, big.NewRat(int64(v.Sold), 1)))
		m.Costed += v.Sold
	}
	if sold == 0 {
		return nil
	}
	m.Partial = m.Uncosted > 0
	margin := new(big.Rat).Sub(net, cost)
	m.Amount, m.Net, m.Cost = economics.Format(margin, 2), economics.Format(net, 2), economics.Format(cost, 2)
	if net.Sign() != 0 {
		m.Percent = economics.Format(new(big.Rat).Mul(new(big.Rat).Quo(margin, net), big.NewRat(100, 1)), 1)
	}
	return m
}
