package web

import (
	"net/http"

	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/family"
	"github.com/hegarty/shop_product_portfolio/internal/items"
)

// Items (ADR 0011): variants grouped by SKU family, across Shopify
// products. Read-only. Grouping, titles, totals, costs and the gross
// margin live in internal/items.

// costItems values a group's variants (finance:read only).
func (s *Server) costItems(r *http.Request, g *items.Group) error {
	ids := make([]string, len(g.Variants))
	for i, v := range g.Variants {
		ids[i] = v.InventoryItemID
	}
	approved, err := s.approvedCosts(r.Context(), ids)
	if err != nil {
		return err
	}
	return g.ApplyCosts(approved)
}

func (s *Server) itemList(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	vs, scope, err := s.Catalog.ActiveVariants(r.Context(), s.StockLocation)
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	groups, loose := items.GroupVariants(vs)
	list := items.Sorted(groups)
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
	groups, _ := items.GroupVariants(vs)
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
		g.Totals.Margin = items.GrossMarginOf(g, sv.Currency, sv.RetiredUnits)
	}
	s.render(w, r, sess, http.StatusOK, "items_detail", map[string]any{"Item": g, "Finance": fin, "Scope": scope, "Sales": sv})
}
