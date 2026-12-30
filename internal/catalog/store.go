package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNotFound is returned for unknown IDs.
var ErrNotFound = errors.New("not found")

// Reader serves read-only catalog queries for one tenant.
type Reader struct {
	Pool   *pgxpool.Pool
	Tenant string
}

// ProductRow is one line of the catalog list.
type ProductRow struct {
	ID, Title, Vendor, Status string
	VariantCount              int
	SKUs                      []string // exact values; "" for blank
	HasComposition            bool     // a variant is a kit parent in the authoritative BOM
	KitByName                 bool     // a variant SKU ends in -KIT (naming only; not proof of a BOM)
	Removed                   bool
	// Costs (ADR 0010; shown only to finance roles): variants with a
	// current approved cost, the latest approved cost date, and the
	// preferred suppliers of its variants.
	ApprovedVariants int
	LatestCostDate   *time.Time
	Preferred        []string
}

// Kind classifies a product for display.
func (p ProductRow) Kind() string {
	switch {
	case p.HasComposition:
		return "kit"
	case p.VariantCount > 1:
		return "multi-variant"
	default:
		return "standalone"
	}
}

// ProductFilter narrows the catalog list.
type ProductFilter struct {
	// MissingCost keeps products with an active variant that has no
	// current approved cost.
	MissingCost bool
	// SupplierID keeps products with a variant the supplier has an open
	// relationship with.
	SupplierID int64
}

// currentCost is "this variant's item has a current (not superseded)
// approved cost record".
const currentCost = `EXISTS (SELECT 1 FROM cost_records c WHERE c.tenant_id=v.tenant_id AND c.inventory_item_id=v.inventory_item_id
	AND NOT EXISTS (SELECT 1 FROM cost_records n WHERE n.supersedes_id=c.id))`

// ListProducts returns one page of products ordered by title.
func (r *Reader) ListProducts(ctx context.Context, page, size int) ([]ProductRow, int, error) {
	return r.ListProductsFiltered(ctx, ProductFilter{}, page, size)
}

// ListProductsFiltered returns one page of the products matching f.
func (r *Reader) ListProductsFiltered(ctx context.Context, f ProductFilter, page, size int) ([]ProductRow, int, error) {
	if page < 1 {
		page = 1
	}
	q := r.productQuery(f)
	var total int
	if err := r.Pool.QueryRow(ctx, `SELECT count(*) FROM catalog_products p WHERE `+q.where, q.args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	out, err := r.products(ctx, q, size, (page-1)*size)
	return out, total, err
}

// MaxPage is the most products ProductsAfter returns at once.
const MaxPage = 200

// ErrInvalid is a page size out of range.
var ErrInvalid = errors.New("catalog: invalid page request")

// ProductCursor is the position after a product in the list order (title
// ignoring case, then product ID): the last row's Title and ID.
type ProductCursor struct{ Title, ID string }

// ProductsAfter returns up to limit products matching f after the cursor
// (nil for the first page), in the list order, and the cursor of the next
// page (nil on the last). Paging is by key, not offset, so a product
// added or removed between pages neither repeats nor skips another. limit
// is 1 to MaxPage.
func (r *Reader) ProductsAfter(ctx context.Context, f ProductFilter, after *ProductCursor, limit int) ([]ProductRow, *ProductCursor, error) {
	if limit < 1 || limit > MaxPage {
		return nil, nil, ErrInvalid
	}
	q := r.productQuery(f)
	if after != nil {
		q.where += fmt.Sprintf(` AND (lower(p.title), p.product_id) > (lower(%s), %s)`, q.arg(after.Title), q.arg(after.ID))
	}
	out, err := r.products(ctx, q, limit+1, 0)
	if err != nil || len(out) <= limit {
		return out, nil, err
	}
	out = out[:limit]
	last := out[limit-1]
	return out, &ProductCursor{Title: last.Title, ID: last.ID}, nil
}

// productQuery is a products WHERE clause and its arguments.
type productQuery struct {
	where string
	args  []any
}

// arg adds an argument and returns its placeholder.
func (q *productQuery) arg(v any) string {
	q.args = append(q.args, v)
	return fmt.Sprintf("$%d", len(q.args))
}

func (r *Reader) productQuery(f ProductFilter) productQuery {
	q := productQuery{}
	q.where = `p.tenant_id=` + q.arg(r.Tenant)
	if f.MissingCost {
		q.where += ` AND EXISTS (SELECT 1 FROM catalog_variants v WHERE v.tenant_id=p.tenant_id AND v.product_id=p.product_id AND v.removed_at IS NULL AND NOT ` + currentCost + `)`
	}
	if f.SupplierID != 0 {
		q.where += ` AND EXISTS (SELECT 1 FROM catalog_variants v JOIN supplier_item_relationships sr ON sr.tenant_id=v.tenant_id AND sr.inventory_item_id=v.inventory_item_id
			WHERE v.tenant_id=p.tenant_id AND v.product_id=p.product_id AND sr.effective_to IS NULL AND sr.supplier_id=` + q.arg(f.SupplierID) + `)`
	}
	return q
}

// products runs q in the list order.
func (r *Reader) products(ctx context.Context, q productQuery, limit, offset int) ([]ProductRow, error) {
	lim, off := q.arg(limit), q.arg(offset)
	rows, err := r.Pool.Query(ctx, `SELECT p.product_id, p.title, p.vendor, p.status, p.removed_at IS NOT NULL,
		count(v.variant_id) FILTER (WHERE v.removed_at IS NULL),
		COALESCE(array_agg(COALESCE(v.sku,'') ORDER BY v.position) FILTER (WHERE v.removed_at IS NULL), '{}'),
		EXISTS (SELECT 1 FROM kit_components k JOIN catalog_variants kv ON kv.tenant_id=k.tenant_id AND kv.inventory_item_id=k.kit_inventory_item_id
			WHERE k.tenant_id=p.tenant_id AND kv.product_id=p.product_id),
		bool_or(upper(v.sku) LIKE '%-KIT') FILTER (WHERE v.removed_at IS NULL),
		count(v.variant_id) FILTER (WHERE v.removed_at IS NULL AND `+currentCost+`),
		(SELECT max(c.effective_date)::timestamptz FROM cost_records c JOIN catalog_variants cv ON cv.tenant_id=c.tenant_id AND cv.inventory_item_id=c.inventory_item_id
			WHERE cv.tenant_id=p.tenant_id AND cv.product_id=p.product_id AND NOT EXISTS (SELECT 1 FROM cost_records n WHERE n.supersedes_id=c.id)),
		COALESCE((SELECT array_agg(DISTINCT s.name ORDER BY s.name) FROM supplier_item_relationships sr JOIN suppliers s ON s.id=sr.supplier_id
			JOIN catalog_variants sv ON sv.tenant_id=sr.tenant_id AND sv.inventory_item_id=sr.inventory_item_id
			WHERE sv.tenant_id=p.tenant_id AND sv.product_id=p.product_id AND sr.preferred AND sr.effective_to IS NULL), '{}')
		FROM catalog_products p LEFT JOIN catalog_variants v ON v.tenant_id=p.tenant_id AND v.product_id=p.product_id
		WHERE `+q.where+`
		GROUP BY p.tenant_id, p.product_id
		ORDER BY lower(p.title), p.product_id
		LIMIT `+lim+` OFFSET `+off, q.args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ProductRow, error) {
		var p ProductRow
		var kitName *bool
		err := row.Scan(&p.ID, &p.Title, &p.Vendor, &p.Status, &p.Removed, &p.VariantCount, &p.SKUs, &p.HasComposition, &kitName,
			&p.ApprovedVariants, &p.LatestCostDate, &p.Preferred)
		p.KitByName = kitName != nil && *kitName
		return p, err
	})
}

// PricePoint is one recorded price/Shopify-cost observation (ADR 0010).
type PricePoint struct {
	Price, PriceCur, Cost, CostCur string
	ObservedAt                     time.Time
}

// PriceHistory returns an item's recorded prices, newest first.
func (r *Reader) PriceHistory(ctx context.Context, itemID string) ([]PricePoint, error) {
	rows, err := r.Pool.Query(ctx, `SELECT COALESCE(price::text,''), COALESCE(price_currency,''), COALESCE(unit_cost::text,''), COALESCE(unit_cost_currency,''), observed_at
		FROM catalog_price_history WHERE tenant_id=$1 AND inventory_item_id=$2 ORDER BY observed_at DESC, id DESC`, r.Tenant, itemID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PricePoint, error) {
		var p PricePoint
		return p, row.Scan(&p.Price, &p.PriceCur, &p.Cost, &p.CostCur, &p.ObservedAt)
	})
}

// ItemPricing returns an item's current list price and Shopify cost.
func (r *Reader) ItemPricing(ctx context.Context, itemID string) (price, priceCur, cost, costCur string, err error) {
	err = r.Pool.QueryRow(ctx, `SELECT COALESCE(v.price::text,''), COALESCE(v.price_currency,''), COALESCE(i.unit_cost::text,''), COALESCE(i.unit_cost_currency,'')
		FROM catalog_inventory_items i LEFT JOIN catalog_variants v ON v.tenant_id=i.tenant_id AND v.inventory_item_id=i.inventory_item_id
		WHERE i.tenant_id=$1 AND i.inventory_item_id=$2`, r.Tenant, itemID).Scan(&price, &priceCur, &cost, &costCur)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return
}

// VariantDetail is one variant with its inventory item.
type VariantDetail struct {
	VariantID, Title    string
	Position            int
	Options             []Option
	SKU                 string // exact; "" = blank
	Price, PriceCur     string
	InventoryItemID     string
	Tracked             bool
	Cost, CostCur       string
	CostObservedAt      *time.Time
	Removed             bool
	SKUHistory          []SKUObservation
	Components          []ComponentDetail // only for kit parents with authoritative composition
	CompositionSource   string
	CompositionObserved *time.Time
}

// IsKitByName reports a -KIT naming without implying a BOM exists.
func (v VariantDetail) IsKitByName() bool { return strings.HasSuffix(strings.ToUpper(v.SKU), "-KIT") }

// SKUObservation is one value an item's SKU has had.
type SKUObservation struct {
	SKU                 string
	FirstSeen, LastSeen time.Time
}

// ComponentDetail is one kit component line.
type ComponentDetail struct {
	ComponentSKU    string // as the BOM feed states it
	InventoryItemID string // "" when unresolved
	CurrentSKU      string
	ProductTitle    string
	Quantity        int
	Cost, CostCur   string
}

// ProductDetail is the detail view.
type ProductDetail struct {
	ID, Handle, Title, Vendor, ProductType, Status string
	FirstSeen, LastSeen                            time.Time
	Removed                                        bool
	Variants                                       []VariantDetail
}

// GetProduct loads a product and its variants.
func (r *Reader) GetProduct(ctx context.Context, id string) (ProductDetail, error) {
	var p ProductDetail
	err := r.Pool.QueryRow(ctx, `SELECT product_id, handle, title, vendor, product_type, status, first_seen_at, last_seen_at, removed_at IS NOT NULL
		FROM catalog_products WHERE tenant_id=$1 AND product_id=$2`, r.Tenant, id).
		Scan(&p.ID, &p.Handle, &p.Title, &p.Vendor, &p.ProductType, &p.Status, &p.FirstSeen, &p.LastSeen, &p.Removed)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	rows, err := r.Pool.Query(ctx, `SELECT v.variant_id, v.title, v.position, v.options, COALESCE(v.sku,''), COALESCE(v.price::text,''), COALESCE(v.price_currency,''),
		v.inventory_item_id, i.tracked, COALESCE(i.unit_cost::text,''), COALESCE(i.unit_cost_currency,''), i.cost_observed_at, v.removed_at IS NOT NULL
		FROM catalog_variants v JOIN catalog_inventory_items i ON i.tenant_id=v.tenant_id AND i.inventory_item_id=v.inventory_item_id
		WHERE v.tenant_id=$1 AND v.product_id=$2 ORDER BY v.removed_at NULLS FIRST, v.position`, r.Tenant, id)
	if err != nil {
		return p, err
	}
	p.Variants, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (VariantDetail, error) {
		var v VariantDetail
		var opts []byte
		err := row.Scan(&v.VariantID, &v.Title, &v.Position, &opts, &v.SKU, &v.Price, &v.PriceCur, &v.InventoryItemID, &v.Tracked, &v.Cost, &v.CostCur, &v.CostObservedAt, &v.Removed)
		_ = json.Unmarshal(opts, &v.Options)
		return v, err
	})
	if err != nil {
		return p, err
	}
	for i := range p.Variants {
		v := &p.Variants[i]
		if v.SKUHistory, err = r.skuHistory(ctx, v.InventoryItemID); err != nil {
			return p, err
		}
		if v.Components, v.CompositionSource, v.CompositionObserved, err = r.components(ctx, v.InventoryItemID); err != nil {
			return p, err
		}
	}
	return p, nil
}

func (r *Reader) skuHistory(ctx context.Context, item string) ([]SKUObservation, error) {
	rows, err := r.Pool.Query(ctx, `SELECT COALESCE(sku,''), first_observed_at, last_observed_at FROM catalog_sku_history
		WHERE tenant_id=$1 AND inventory_item_id=$2 ORDER BY first_observed_at DESC, id DESC`, r.Tenant, item)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SKUObservation, error) {
		var o SKUObservation
		return o, row.Scan(&o.SKU, &o.FirstSeen, &o.LastSeen)
	})
}

func (r *Reader) components(ctx context.Context, kit string) ([]ComponentDetail, string, *time.Time, error) {
	rows, err := r.Pool.Query(ctx, `SELECT k.component_sku, COALESCE(k.component_inventory_item_id,''), COALESCE(v.sku,''), COALESCE(p.title,''), k.quantity,
		COALESCE(i.unit_cost::text,''), COALESCE(i.unit_cost_currency,''), k.source, k.observed_at
		FROM kit_components k
		LEFT JOIN catalog_inventory_items i ON i.tenant_id=k.tenant_id AND i.inventory_item_id=k.component_inventory_item_id
		LEFT JOIN catalog_variants v ON v.tenant_id=k.tenant_id AND v.inventory_item_id=k.component_inventory_item_id
		LEFT JOIN catalog_products p ON p.tenant_id=v.tenant_id AND p.product_id=v.product_id
		WHERE k.tenant_id=$1 AND k.kit_inventory_item_id=$2 ORDER BY k.component_sku`, r.Tenant, kit)
	if err != nil {
		return nil, "", nil, err
	}
	defer rows.Close()
	var out []ComponentDetail
	var src string
	var at *time.Time
	for rows.Next() {
		var c ComponentDetail
		var t time.Time
		if err := rows.Scan(&c.ComponentSKU, &c.InventoryItemID, &c.CurrentSKU, &c.ProductTitle, &c.Quantity, &c.Cost, &c.CostCur, &src, &t); err != nil {
			return nil, "", nil, err
		}
		at = &t
		out = append(out, c)
	}
	return out, src, at, rows.Err()
}

// SyncStatus is the latest sync's state.
type SyncStatus struct {
	LastSuccess       *time.Time // start of the last succeeded run
	LastFinished      *time.Time
	LastStatus        string
	LastError         string
	CompositionStatus string
	CompositionSource string
	Source            string
}

// Sync returns the latest run and the latest successful run.
func (r *Reader) Sync(ctx context.Context) (SyncStatus, error) {
	var s SyncStatus
	err := r.Pool.QueryRow(ctx, `SELECT status, finished_at, COALESCE(error,''), source FROM sync_runs WHERE tenant_id=$1 ORDER BY started_at DESC, id DESC LIMIT 1`, r.Tenant).
		Scan(&s.LastStatus, &s.LastFinished, &s.LastError, &s.Source)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return s, err
	}
	err = r.Pool.QueryRow(ctx, `SELECT started_at, composition_status, composition_source FROM sync_runs WHERE tenant_id=$1 AND status='succeeded' ORDER BY started_at DESC, id DESC LIMIT 1`, r.Tenant).
		Scan(&s.LastSuccess, &s.CompositionStatus, &s.CompositionSource)
	if errors.Is(err, pgx.ErrNoRows) {
		s.CompositionStatus = "unavailable"
		return s, nil
	}
	return s, err
}

// ItemSummary identifies an inventory item for pickers and headers.
type ItemSummary struct {
	InventoryItemID, SKU, VariantTitle, ProductID, ProductTitle string
	Removed                                                     bool
}

// Item returns one inventory item's summary.
func (r *Reader) Item(ctx context.Context, id string) (ItemSummary, error) {
	var s ItemSummary
	err := r.Pool.QueryRow(ctx, `SELECT i.inventory_item_id, COALESCE(v.sku,''), COALESCE(v.title,''), COALESCE(v.product_id,''), COALESCE(p.title,''), i.removed_at IS NOT NULL
		FROM catalog_inventory_items i
		LEFT JOIN catalog_variants v ON v.tenant_id=i.tenant_id AND v.inventory_item_id=i.inventory_item_id
		LEFT JOIN catalog_products p ON p.tenant_id=v.tenant_id AND p.product_id=v.product_id
		WHERE i.tenant_id=$1 AND i.inventory_item_id=$2`, r.Tenant, id).
		Scan(&s.InventoryItemID, &s.SKU, &s.VariantTitle, &s.ProductID, &s.ProductTitle, &s.Removed)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrNotFound
	}
	return s, err
}

// ListItems returns a page of active inventory items (for the supplier picker).
func (r *Reader) ListItems(ctx context.Context, page, size int) ([]ItemSummary, int, error) {
	if page < 1 {
		page = 1
	}
	var total int
	if err := r.Pool.QueryRow(ctx, `SELECT count(*) FROM catalog_inventory_items WHERE tenant_id=$1 AND removed_at IS NULL`, r.Tenant).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := r.Pool.Query(ctx, `SELECT i.inventory_item_id, COALESCE(v.sku,''), COALESCE(v.title,''), COALESCE(v.product_id,''), COALESCE(p.title,''), false
		FROM catalog_inventory_items i
		JOIN catalog_variants v ON v.tenant_id=i.tenant_id AND v.inventory_item_id=i.inventory_item_id
		JOIN catalog_products p ON p.tenant_id=v.tenant_id AND p.product_id=v.product_id
		WHERE i.tenant_id=$1 AND i.removed_at IS NULL
		ORDER BY lower(p.title), v.position, i.inventory_item_id LIMIT $2 OFFSET $3`, r.Tenant, size, (page-1)*size)
	if err != nil {
		return nil, 0, err
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ItemSummary, error) {
		var s ItemSummary
		return s, row.Scan(&s.InventoryItemID, &s.SKU, &s.VariantTitle, &s.ProductID, &s.ProductTitle, &s.Removed)
	})
	return out, total, err
}

// Observation is one stored inventory observation (a change point).
type Observation struct {
	LocationID, LocationName, Metric, Source string
	Quantity                                 int
	FirstObserved, LastConfirmed             time.Time
	SourceUpdatedAt                          *time.Time
}

// LevelState is the current state of one metric at one location.
type LevelState struct {
	LocationID, LocationName, Metric string
	// State: "reported" (confirmed by the latest successful sync),
	// "not_reported" (seen before, absent from the latest sync — stale),
	// "no_data" (never observed). A reported 0 is State "reported", Qty 0.
	State         string
	Quantity      int
	LastConfirmed *time.Time
	Source        string
}

// Metrics in display order. on_hand and available are never combined.
var Metrics = []string{"on_hand", "available"}

// Inventory returns current per-location states and the full history for
// an item, history newest first.
func (r *Reader) Inventory(ctx context.Context, item string) ([]LevelState, []Observation, error) {
	sync, err := r.Sync(ctx)
	if err != nil {
		return nil, nil, err
	}
	rows, err := r.Pool.Query(ctx, `SELECT o.location_id, l.name, o.metric, o.source, o.quantity, o.first_observed_at, o.last_confirmed_at, o.source_updated_at
		FROM inventory_observations o JOIN catalog_locations l ON l.tenant_id=o.tenant_id AND l.location_id=o.location_id
		WHERE o.tenant_id=$1 AND o.inventory_item_id=$2
		ORDER BY o.first_observed_at DESC, l.name, o.metric DESC`, r.Tenant, item)
	if err != nil {
		return nil, nil, err
	}
	hist, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Observation, error) {
		var o Observation
		return o, row.Scan(&o.LocationID, &o.LocationName, &o.Metric, &o.Source, &o.Quantity, &o.FirstObserved, &o.LastConfirmed, &o.SourceUpdatedAt)
	})
	if err != nil {
		return nil, nil, err
	}
	lrows, err := r.Pool.Query(ctx, `SELECT location_id, name FROM catalog_locations WHERE tenant_id=$1 ORDER BY name`, r.Tenant)
	if err != nil {
		return nil, nil, err
	}
	type loc struct{ id, name string }
	locs, err := pgx.CollectRows(lrows, func(row pgx.CollectableRow) (loc, error) {
		var l loc
		return l, row.Scan(&l.id, &l.name)
	})
	if err != nil {
		return nil, nil, err
	}
	latest := map[[2]string]Observation{}
	for _, o := range hist { // newest first: first hit per key is the latest
		k := [2]string{o.LocationID, o.Metric}
		if _, ok := latest[k]; !ok {
			latest[k] = o
		}
	}
	var states []LevelState
	for _, l := range locs {
		for _, m := range Metrics {
			st := LevelState{LocationID: l.id, LocationName: l.name, Metric: m, State: "no_data"}
			if o, ok := latest[[2]string{l.id, m}]; ok {
				lc := o.LastConfirmed
				st.Quantity, st.LastConfirmed, st.Source = o.Quantity, &lc, o.Source
				st.State = "not_reported"
				if sync.LastSuccess != nil && !o.LastConfirmed.Before(*sync.LastSuccess) {
					st.State = "reported"
				}
			}
			states = append(states, st)
		}
	}
	return states, hist, nil
}
