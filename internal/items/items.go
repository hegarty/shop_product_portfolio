// Package items groups catalog variants into items by SKU family (ADR
// 0011), names them, totals their stock, and (finance only) values them
// and computes their gross margin on sales to date. Read-only.
package items

import (
	"math/big"
	"sort"
	"strconv"
	"strings"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/costs"
	"github.com/hegarty/shop_product_portfolio/internal/economics"
	"github.com/hegarty/shop_product_portfolio/internal/family"
	"github.com/hegarty/shop_product_portfolio/internal/sales"
	"github.com/hegarty/shop_product_portfolio/internal/skuguide"
	"github.com/hegarty/shop_product_portfolio/internal/valuation"
)

// Title names an item from its Shopify product titles: one product's
// title as is; for several, the words every title shares, in order,
// after dropping the words of the item's own fitment names ("Ultra Bee
// Foot Pegs" and "Light Bee X Foot Pegs" give "Foot Pegs"). When they
// share nothing, the first title and "+N more".
func Title(g *Group) string {
	titles := make([]string, 0, len(g.Products))
	for _, p := range g.Products {
		titles = append(titles, p.Title)
	}
	sort.Strings(titles)
	if len(titles) == 0 {
		return g.Name
	}
	if len(titles) == 1 {
		return titles[0]
	}
	fit := map[string]bool{}
	for _, v := range g.Variants {
		for _, m := range v.Parts.Models {
			fit[strings.ToLower(m)] = true
			for _, c := range skuguide.Models {
				if c.Code == m {
					for _, w := range strings.Fields(c.Meaning) {
						fit[strings.ToLower(w)] = true
					}
				}
			}
		}
	}
	words := func(t string) []string {
		var out []string
		for _, w := range strings.Fields(t) {
			if !fit[strings.ToLower(w)] {
				out = append(out, w)
			}
		}
		return out
	}
	common := words(titles[0])
	for _, t := range titles[1:] {
		common = commonWords(common, words(t))
	}
	if len(common) == 0 {
		return titles[0] + " +" + strconv.Itoa(len(titles)-1) + " more"
	}
	return strings.Join(common, " ")
}

// commonWords is the longest common subsequence of two word lists
// (case-insensitive), keeping a's spelling.
func commonWords(a, b []string) []string {
	n, m := len(a), len(b)
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if strings.EqualFold(a[i], b[j]) {
				dp[i][j] = dp[i+1][j+1] + 1
			} else {
				dp[i][j] = max(dp[i+1][j], dp[i][j+1])
			}
		}
	}
	var out []string
	for i, j := 0, 0; i < n && j < m; {
		switch {
		case strings.EqualFold(a[i], b[j]):
			out = append(out, a[i])
			i++
			j++
		case dp[i+1][j] >= dp[i][j+1]:
			i++
		default:
			j++
		}
	}
	return out
}

// Items (ADR 0011): variants grouped by SKU family, across Shopify
// products. Read-only.

// Variant is one variant row on an item page.
type Variant struct {
	catalog.VariantRow
	Parts       family.Parts
	Cost        string // display
	CostCur     string
	CostStatus  string
	CostLabel   string
	MarginLabel string
	// Sales to date (ADR 0011 step 4): units kept and, for finance, net sales.
	SalesReported bool
	Sold          int
	SoldNet       string

	// Exact values for the gross margin (finance only): the unit cost the
	// precedence chose, and net sales to date in the item's sales currency.
	unitCost   *big.Rat
	soldNetRat *big.Rat
	soldNetCur string
	soldNetMix bool
}

// Totals sums an item's variants.
type Totals struct {
	Variants, Products                int
	OnHand, Available                 int
	OnHandReported, AvailableReported bool
	Stale                             int
	// Stock value at cost (finance only): on hand × unit cost over the
	// variants that have both; Uncosted counts variants with stock on hand
	// and no cost.
	Value, ValueCur string
	Uncosted        int
	MixedCurrency   bool
	// Unit cost range over the variants that have one (finance only).
	MinCost, MaxCost, CostCur string
	CostSources               []string // e.g. "approved", "Shopify, unverified"
	// Gross margin on sales to date (finance only): see GrossMargin.
	Margin   *GrossMargin
	MinPrice string
	MaxPrice string
	PriceCur string
}

type Group struct {
	Key, Name string // Name: the category and item segments spelled out
	Title     string // what the item is called: see Title
	Variants  []Variant
	Products  []ProductRef
	Totals    Totals
}

type ProductRef struct{ ID, Title string }

// GroupVariants splits variants into items and the ones that cannot be
// grouped (blank, protected or legacy SKUs).
func GroupVariants(vs []catalog.VariantRow) (map[string]*Group, []catalog.VariantRow) {
	groups := map[string]*Group{}
	var loose []catalog.VariantRow
	for _, v := range vs {
		p, ok := family.Parse(v.SKU)
		if !ok {
			loose = append(loose, v)
			continue
		}
		g := groups[p.Key]
		if g == nil {
			g = &Group{Key: p.Key, Name: family.Name(p.Key)}
			groups[p.Key] = g
		}
		g.Variants = append(g.Variants, Variant{VariantRow: v, Parts: p})
	}
	for _, g := range groups {
		sort.SliceStable(g.Variants, func(i, j int) bool {
			a, b := g.Variants[i].Parts, g.Variants[j].Parts
			if a.Fitment() != b.Fitment() {
				return a.Fitment() < b.Fitment()
			}
			return g.Variants[i].SKU < g.Variants[j].SKU
		})
		seen := map[string]bool{}
		t := &g.Totals
		var lo, hi *big.Rat
		for _, v := range g.Variants {
			t.Variants++
			if !seen[v.ProductID] {
				seen[v.ProductID] = true
				g.Products = append(g.Products, ProductRef{v.ProductID, v.ProductTitle})
			}
			t.OnHand += v.Stock.OnHand
			t.Available += v.Stock.Available
			t.OnHandReported = t.OnHandReported || v.Stock.OnHandReported
			t.AvailableReported = t.AvailableReported || v.Stock.AvailableReported
			t.Stale += v.Stock.Stale
			if p, err := economics.Decimal(v.Price); err == nil && v.Price != "" {
				if t.PriceCur == "" {
					t.PriceCur = v.PriceCur
				}
				if lo == nil || p.Cmp(lo) < 0 {
					lo = p
				}
				if hi == nil || p.Cmp(hi) > 0 {
					hi = p
				}
			}
		}
		t.Products = len(g.Products)
		g.Title = Title(g)
		if lo != nil {
			t.MinPrice, t.MaxPrice = economics.Format(lo, 2), economics.Format(hi, 2)
		}
	}
	return groups, loose
}

// costRange widens the item's unit cost range (one currency: the first
// seen; a cost in another currency marks MixedCurrency) and notes each
// cost source once.
func costRange(t *Totals, c *big.Rat, cur, source string) {
	if t.CostCur == "" {
		t.CostCur = cur
	}
	if cur != t.CostCur {
		t.MixedCurrency = true
		return
	}
	f := economics.Format(c, 2)
	if lo, err := economics.Decimal(t.MinCost); t.MinCost == "" || (err == nil && c.Cmp(lo) < 0) {
		t.MinCost = f
	}
	if hi, err := economics.Decimal(t.MaxCost); t.MaxCost == "" || (err == nil && c.Cmp(hi) > 0) {
		t.MaxCost = f
	}
	label := "Shopify, unverified"
	if source == economics.SourceApproved {
		label = "approved"
	}
	for _, s := range t.CostSources {
		if s == label {
			return
		}
	}
	t.CostSources = append(t.CostSources, label)
}

// GrossMargin is an item's gross margin on its sales to date (finance
// only): net sales minus units kept × the variant's current unit cost (the
// ADR 0010 precedence: latest approved purchase cost, else Shopify's,
// unverified). Only variants with both a cost and sales in the sales
// currency count; units sold without a cost are reported, never costed at
// zero. Current cost, not the cost at the time of each sale, and before
// freight and duty.
type GrossMargin struct {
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

// GrossMarginOf computes g's gross margin on sales to date, after
// ApplyCosts and AttachSales have filled the variants. retiredUnits are units sold
// under variants that are no longer active (no cost known). Nil when the
// item has no sales.
func GrossMarginOf(g *Group, salesCur string, retiredUnits int) *GrossMargin {
	net, cost := new(big.Rat), new(big.Rat)
	m := &GrossMargin{Currency: salesCur, Uncosted: retiredUnits}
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

// ApplyCosts applies the cost precedence (ADR 0010, internal/valuation)
// to the group's variants, given each inventory item's latest approved
// cost, and totals the stock value and the unit cost range. Finance only.
func (g *Group) ApplyCosts(approved map[string]costs.CostRecord) error {
	total := new(big.Rat)
	costed := false
	for i := range g.Variants {
		v := &g.Variants[i]
		var rec *costs.CostRecord
		if c, ok := approved[v.InventoryItemID]; ok {
			rec = &c
		}
		u, err := valuation.Value(rec, economics.Amount{Value: v.VariantRow.Cost, Currency: v.VariantRow.CostCur}, economics.Amount{Value: v.Price, Currency: v.PriceCur})
		if err != nil {
			return err
		}
		v.CostStatus, v.CostLabel, v.CostCur = u.Cost.Source, u.CostLabel, u.Cost.Currency
		v.Cost = valuation.Shown(u.Cost)
		v.MarginLabel = u.MarginLabel
		if c, err := economics.Decimal(u.Cost.Value); u.Cost.Value != "" && err == nil {
			v.unitCost = c
			costRange(&g.Totals, c, u.Cost.Currency, v.CostStatus)
		}
		if !v.Stock.OnHandReported || v.Stock.OnHand <= 0 {
			continue
		}
		c, err := economics.Decimal(u.Cost.Value)
		if u.Cost.Value == "" || err != nil {
			g.Totals.Uncosted++
			continue
		}
		if g.Totals.ValueCur == "" {
			g.Totals.ValueCur = u.Cost.Currency
		} else if g.Totals.ValueCur != u.Cost.Currency {
			g.Totals.MixedCurrency = true
			continue
		}
		total.Add(total, new(big.Rat).Mul(c, big.NewRat(int64(v.Stock.OnHand), 1)))
		costed = true
	}
	if costed {
		g.Totals.Value = economics.Format(total, 2)
	}
	return nil
}

// AttachSales records each variant's sales to date from the item's sales
// (units for everyone; net sales and the exact amounts for the margin).
func (g *Group) AttachSales(it sales.Item) {
	for i := range g.Variants {
		gv := &g.Variants[i]
		t, ok := it.ByVariant[gv.VariantID]
		gv.SalesReported = true
		if ok {
			gv.Sold, gv.SoldNet = t.Units, sales.Money(t.Net)
			gv.soldNetRat, gv.soldNetCur, gv.soldNetMix = t.Net, it.Currency, t.Mixed
		} else {
			gv.SoldNet = sales.Money(nil)
		}
	}
}

// VariantIDs are the group's (active) variant IDs.
func (g *Group) VariantIDs() []string {
	out := make([]string, len(g.Variants))
	for i, v := range g.Variants {
		out[i] = v.VariantID
	}
	return out
}

// Matches reports whether q (case-insensitive) is in the item's key, name
// or title, or in one of its variants' SKUs; "" matches every item.
func (g *Group) Matches(q string) bool {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return true
	}
	for _, s := range []string{g.Key, g.Name, g.Title} {
		if strings.Contains(strings.ToLower(s), q) {
			return true
		}
	}
	for _, v := range g.Variants {
		if strings.Contains(strings.ToLower(v.SKU), q) {
			return true
		}
	}
	return false
}

// Sorted lists groups by title (case-insensitive), then key.
func Sorted(groups map[string]*Group) []*Group {
	list := make([]*Group, 0, len(groups))
	for _, g := range groups {
		list = append(list, g)
	}
	sort.Slice(list, func(i, j int) bool {
		if a, b := strings.ToLower(list[i].Title), strings.ToLower(list[j].Title); a != b {
			return a < b
		}
		return list[i].Key < list[j].Key
	})
	return list
}
