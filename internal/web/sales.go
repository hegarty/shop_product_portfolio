package web

import (
	"net/http"

	"github.com/hegarty/shop_product_portfolio/internal/items"
	"github.com/hegarty/shop_product_portfolio/internal/sales"
)

// Item sales (ADR 0011 step 4), read-only from shop_ingestor's tables.
// Units and attribution are shown under catalog:read; net sales amounts
// only with finance:read, like the stock value at cost. The roll-ups live
// in internal/sales (Summarize).

// itemSales reads an item's sales and attaches them to the group's
// variants. A failure to read is an error, never shown as zero.
func (s *Server) itemSales(r *http.Request, g *items.Group) (*sales.Summary, error) {
	if s.Sales == nil {
		return &sales.Summary{}, nil
	}
	it, err := s.Sales.ItemSales(r.Context(), g.Key, s.Now())
	if err != nil {
		return nil, err
	}
	if !it.Available {
		return &sales.Summary{Available: false}, nil
	}
	g.AttachSales(it)
	return sales.Summarize(it, g.VariantIDs()), nil
}
