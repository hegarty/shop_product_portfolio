package web

import (
	"math/big"
	"net/http"
	"sort"

	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/economics"
	"github.com/hegarty/shop_product_portfolio/internal/family"
)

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
	MinPrice        string
	MaxPrice        string
	PriceCur        string
}

type itemGroup struct {
	Key, Name string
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
	vs, err := s.Catalog.ActiveVariants(r.Context())
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	groups, loose := groupItems(vs)
	list := make([]*itemGroup, 0, len(groups))
	for _, g := range groups {
		list = append(list, g)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Key < list[j].Key })
	s.render(w, r, sess, http.StatusOK, "items", map[string]any{"Items": list, "Loose": loose, "Grouped": len(vs) - len(loose), "Total": len(vs)})
}

func (s *Server) itemPage(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	key := r.PathValue("key")
	if !family.ValidKey(key) {
		s.fail(w, r, sess, http.StatusNotFound, "No such item.")
		return
	}
	vs, err := s.Catalog.ActiveVariants(r.Context())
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
	s.render(w, r, sess, http.StatusOK, "items_detail", map[string]any{"Item": g, "Finance": fin})
}
