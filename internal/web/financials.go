package web

import (
	"context"
	"net/http"

	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/costs"
	"github.com/hegarty/shop_product_portfolio/internal/valuation"
)

// Catalog costs (ADR 0010; owner decisions B3, B4): the precedence and
// labels live in internal/valuation. Shown only to finance:read.

// approvedCosts returns the latest current approved cost of each item
// (empty when financial features are off).
func (s *Server) approvedCosts(ctx context.Context, items []string) (map[string]costs.CostRecord, error) {
	if !s.FinanceEnabled || s.Costs == nil || len(items) == 0 {
		return map[string]costs.CostRecord{}, nil
	}
	return s.Costs.Latest(ctx, items...)
}

func (s *Server) itemFinancials(r *http.Request, sess *auth.Session, id string, data map[string]any) error {
	if !s.FinanceEnabled || !sess.Operator.Can(auth.FinanceRead) {
		return nil
	}
	f, err := valuation.Reader{Costs: s.Costs, Catalog: s.Catalog, Suppliers: s.Suppliers}.Item(r.Context(), id)
	if err != nil {
		return err
	}
	data["Financials"] = f
	return nil
}
