package web

import (
	"math/big"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/economics"
	"github.com/hegarty/shop_product_portfolio/internal/family"
	"github.com/hegarty/shop_product_portfolio/internal/skuguide"
)

// itemTitle names an item from its Shopify product titles: one product's
// title as is; for several, the words every title shares, in order,
// after dropping the words of the item's own fitment names ("Ultra Bee
// Foot Pegs" and "Light Bee X Foot Pegs" give "Foot Pegs"). When they
// share nothing, the first title and "+N more".
func itemTitle(g *itemGroup) string {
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

// itemVariant is one variant row on an item page.
type itemVariant struct {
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

// itemTotals sums an item's variants.
type itemTotals struct {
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
	// Gross margin on sales to date (finance only): see grossMargin.
	Margin   *grossMargin
	MinPrice string
	MaxPrice string
	PriceCur string
}

type itemGroup struct {
	Key, Name string // Name: the category and item segments spelled out
	Title     string // what the item is called: see itemTitle
	Variants  []itemVariant
	Products  []productRef
	Totals    itemTotals
}

type productRef struct{ ID, Title string }

// groupItems splits variants into items and the ones that cannot be
// grouped (blank, protected or legacy SKUs).
func groupItems(vs []catalog.VariantRow) (map[string]*itemGroup, []catalog.VariantRow) {
	groups := map[string]*itemGroup{}
	var loose []catalog.VariantRow
	for _, v := range vs {
		p, ok := family.Parse(v.SKU)
		if !ok {
			loose = append(loose, v)
			continue
		}
		g := groups[p.Key]
		if g == nil {
			g = &itemGroup{Key: p.Key, Name: family.Name(p.Key)}
			groups[p.Key] = g
		}
		g.Variants = append(g.Variants, itemVariant{VariantRow: v, Parts: p})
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
				g.Products = append(g.Products, productRef{v.ProductID, v.ProductTitle})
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
		g.Title = itemTitle(g)
		if lo != nil {
			t.MinPrice, t.MaxPrice = economics.Format(lo, 2), economics.Format(hi, 2)
		}
	}
	return groups, loose
}

// costItems applies the cost precedence (ADR 0010) to a group's variants
// and totals the stock value. Only called for finance:read.
func (s *Server) costItems(r *http.Request, g *itemGroup) error {
	ids := make([]string, len(g.Variants))
	for i, v := range g.Variants {
		ids[i] = v.InventoryItemID
	}
	approved, err := s.approvedCosts(r.Context(), ids)
	if err != nil {
		return err
	}
	total := new(big.Rat)
	costed := false
	for i := range g.Variants {
		v := &g.Variants[i]
		rec := approved[v.InventoryItemID]
		recp := &rec
		if _, ok := approved[v.InventoryItemID]; !ok {
			recp = nil
		}
		u, label := pickCost(recp, economics.Amount{Value: v.VariantRow.Cost, Currency: v.VariantRow.CostCur})
		v.CostStatus, v.CostLabel, v.CostCur = u.Source, label, u.Currency
		v.Cost = u.Value
		if u.Source == economics.SourceApproved {
			v.Cost = display(u.Value)
		}
		m, err := economics.UnitMargin(economics.Amount{Value: v.Price, Currency: v.PriceCur}, u.Amount)
		if err != nil {
			return err
		}
		v.MarginLabel = marginLabel(m)
		if u.Source == economics.SourceApproved && m.Status == economics.OK {
			v.MarginLabel += " — before freight and duty"
		}
		if c, err := economics.Decimal(u.Value); u.Value != "" && err == nil {
			v.unitCost = c
			costRange(&g.Totals, c, u.Currency, v.CostStatus)
		}
		if !v.Stock.OnHandReported || v.Stock.OnHand <= 0 {
			continue
		}
		c, err := economics.Decimal(u.Value)
		if u.Value == "" || err != nil {
			g.Totals.Uncosted++
			continue
		}
		if g.Totals.ValueCur == "" {
			g.Totals.ValueCur = u.Currency
		} else if g.Totals.ValueCur != u.Currency {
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

func (s *Server) itemList(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	vs, scope, err := s.Catalog.ActiveVariants(r.Context(), s.StockLocation)
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	groups, loose := groupItems(vs)
	list := make([]*itemGroup, 0, len(groups))
	for _, g := range groups {
		list = append(list, g)
	}
	sort.Slice(list, func(i, j int) bool {
		if a, b := strings.ToLower(list[i].Title), strings.ToLower(list[j].Title); a != b {
			return a < b
		}
		return list[i].Key < list[j].Key
	})
	s.render(w, r, sess, http.StatusOK, "items", map[string]any{"Items": list, "Loose": loose, "Grouped": len(vs) - len(loose), "Total": len(vs), "Scope": scope})
}

func (s *Server) itemPage(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	key := r.PathValue("key")
	if !family.ValidKey(key) {
		s.fail(w, r, sess, http.StatusNotFound, "No such item.")
		return
	}
	vs, scope, err := s.Catalog.ActiveVariants(r.Context(), s.StockLocation)
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	groups, _ := groupItems(vs)
	g := groups[key]
	if g == nil {
		s.fail(w, r, sess, http.StatusNotFound, "No active variants belong to item "+key+".")
		return
	}
	fin := s.FinanceEnabled && sess.Operator.Can(auth.FinanceRead)
	if fin {
		if err := s.costItems(r, g); err != nil {
			s.internal(w, r, sess, err)
			return
		}
	}
	sv, err := s.itemSales(r, g)
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	if fin && sv.Available {
		g.Totals.Margin = marginFor(g, sv.Currency, sv.RetiredUnits)
	}
	s.render(w, r, sess, http.StatusOK, "items_detail", map[string]any{"Item": g, "Finance": fin, "Scope": scope, "Sales": sv})
}

// costRange widens the item's unit cost range (one currency: the first
// seen; a cost in another currency marks MixedCurrency) and notes each
// cost source once.
func costRange(t *itemTotals, c *big.Rat, cur, source string) {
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
