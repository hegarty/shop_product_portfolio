package catalog

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// VariantRow is one active variant with what the item pages (ADR 0011)
// show about it.
type VariantRow struct {
	VariantID, Title, SKU   string // SKU exact; "" = blank
	ProductID, ProductTitle string
	Price, PriceCur         string
	InventoryItemID         string
	Tracked                 bool
	Cost, CostCur           string // Shopify's cost
	Stock                   Stock
}

// Stock totals one item's current levels across locations. A metric's
// total sums the locations whose latest observation the last successful
// sync confirmed; Stale counts locations whose latest value was not
// re-confirmed (shown, not summed). Reported is false when no location
// reported the metric at all, which is "no data", not zero.
type Stock struct {
	OnHand, Available                 int
	OnHandReported, AvailableReported bool
	Stale                             int
}

// StockScope says which locations the stock totals cover.
type StockScope struct {
	// Location is the configured location name; "" means all locations.
	Location string
	// Found is false when Location matches no Shopify location; then
	// nothing is counted (no data, not zero).
	Found bool
	// Known lists the location names, for the not-found warning.
	Known []string
}

// ActiveVariants returns every variant still in Shopify, with its stock
// at the named location (case-insensitive), or at all locations when
// location is "".
func (r *Reader) ActiveVariants(ctx context.Context, location string) ([]VariantRow, StockScope, error) {
	scope := StockScope{Location: location, Found: location == ""}
	sync, err := r.Sync(ctx)
	if err != nil {
		return nil, scope, err
	}
	lrows, err := r.Pool.Query(ctx, `SELECT name FROM catalog_locations WHERE tenant_id=$1 ORDER BY name`, r.Tenant)
	if err != nil {
		return nil, scope, err
	}
	if scope.Known, err = pgx.CollectRows(lrows, pgx.RowTo[string]); err != nil {
		return nil, scope, err
	}
	for _, n := range scope.Known {
		if location != "" && strings.EqualFold(n, location) {
			scope.Found = true
		}
	}
	rows, err := r.Pool.Query(ctx, `SELECT v.variant_id, v.title, COALESCE(v.sku,''), p.product_id, p.title,
		COALESCE(v.price::text,''), COALESCE(v.price_currency,''), v.inventory_item_id, i.tracked,
		COALESCE(i.unit_cost::text,''), COALESCE(i.unit_cost_currency,'')
		FROM catalog_variants v
		JOIN catalog_products p ON p.tenant_id=v.tenant_id AND p.product_id=v.product_id
		JOIN catalog_inventory_items i ON i.tenant_id=v.tenant_id AND i.inventory_item_id=v.inventory_item_id
		WHERE v.tenant_id=$1 AND v.removed_at IS NULL AND p.removed_at IS NULL
		ORDER BY lower(p.title), v.position, v.variant_id`, r.Tenant)
	if err != nil {
		return nil, scope, err
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (VariantRow, error) {
		var v VariantRow
		return v, row.Scan(&v.VariantID, &v.Title, &v.SKU, &v.ProductID, &v.ProductTitle, &v.Price, &v.PriceCur,
			&v.InventoryItemID, &v.Tracked, &v.Cost, &v.CostCur)
	})
	if err != nil {
		return nil, scope, err
	}
	// The latest observation per (item, location, metric), as Inventory
	// computes it for one item.
	srows, err := r.Pool.Query(ctx, `SELECT DISTINCT ON (o.inventory_item_id, o.location_id, o.metric)
		o.inventory_item_id, o.metric, o.quantity, o.last_confirmed_at
		FROM inventory_observations o JOIN catalog_locations l ON l.tenant_id=o.tenant_id AND l.location_id=o.location_id
		WHERE o.tenant_id=$1 AND ($2='' OR lower(l.name)=lower($2))
		ORDER BY o.inventory_item_id, o.location_id, o.metric, o.first_observed_at DESC`, r.Tenant, location)
	if err != nil {
		return nil, scope, err
	}
	stock := map[string]*Stock{}
	for srows.Next() {
		var item, metric string
		var qty int
		var confirmed time.Time
		if err := srows.Scan(&item, &metric, &qty, &confirmed); err != nil {
			srows.Close()
			return nil, scope, err
		}
		s := stock[item]
		if s == nil {
			s = &Stock{}
			stock[item] = s
		}
		if sync.LastSuccess == nil || confirmed.Before(*sync.LastSuccess) {
			s.Stale++
			continue
		}
		switch metric {
		case "on_hand":
			s.OnHand += qty
			s.OnHandReported = true
		case "available":
			s.Available += qty
			s.AvailableReported = true
		}
	}
	srows.Close()
	if err := srows.Err(); err != nil {
		return nil, scope, err
	}
	for i := range out {
		if s := stock[out[i].InventoryItemID]; s != nil {
			out[i].Stock = *s
		}
	}
	return out, scope, nil
}
