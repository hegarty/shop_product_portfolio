// Package syncer is the catalog sync: the only writer of the catalog
// projection, inventory observations and kit composition, and the only
// process that reconciles SKU reservations. It is an internal background
// write path (cmd/sync, run as a CronJob), not an operator workflow.
//
// A run reads a complete snapshot from the catalog source, then applies it
// in one transaction, so readers never see a half-applied sync and a failed
// run changes nothing but its own sync_runs row. Re-running with unchanged
// upstream data changes only "last seen/confirmed" timestamps.
package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/skuguide"
)

// Actor is how sync-originated changes appear in the audit trail.
const Actor = "system:catalog-sync"

// Syncer runs catalog syncs for one tenant.
type Syncer struct {
	Pool        *pgxpool.Pool
	Tenant      string
	Source      catalog.Source
	Composition catalog.CompositionSource
	Now         func() time.Time
}

// Result summarizes a run.
type Result struct {
	RunID                  int64
	Products, Variants     int
	ObservationsInserted   int
	ObservationsConfirmed  int
	CompositionStatus      string
	ReservationsMatched    int
	ReservationsConflicted int
}

// Run performs one sync.
func (s *Syncer) Run(ctx context.Context) (Result, error) {
	if s.Tenant == "" {
		return Result{}, errors.New("syncer: tenant is required")
	}
	start := s.Now().UTC()
	comp := s.Composition
	if comp == nil {
		return Result{}, errors.New("syncer: composition source is required (use composition.None)")
	}
	var runID int64
	if err := s.Pool.QueryRow(ctx, `INSERT INTO sync_runs (tenant_id, source, started_at, status, composition_source)
		VALUES ($1, $2, $3, 'running', $4) RETURNING id`, s.Tenant, s.Source.Name(), start, comp.Name()).Scan(&runID); err != nil {
		return Result{}, fmt.Errorf("syncer: start run: %w", err)
	}
	res, err := s.run(ctx, runID)
	res.RunID = runID
	fin := s.Now().UTC()
	if err != nil {
		_, _ = s.Pool.Exec(context.WithoutCancel(ctx), `UPDATE sync_runs SET status='failed', finished_at=$2, error=$3 WHERE id=$1`,
			runID, fin, truncate(err.Error(), 2000))
		return res, err
	}
	_, err = s.Pool.Exec(ctx, `UPDATE sync_runs SET status='succeeded', finished_at=$2, products_seen=$3, variants_seen=$4,
		composition_status=$5, reservations_matched=$6, reservations_conflicted=$7 WHERE id=$1`,
		runID, fin, res.Products, res.Variants, res.CompositionStatus, res.ReservationsMatched, res.ReservationsConflicted)
	return res, err
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (s *Syncer) run(ctx context.Context, runID int64) (Result, error) {
	var res Result
	snap, err := s.Source.Fetch(ctx)
	if err != nil {
		return res, fmt.Errorf("syncer: fetch: %w", err)
	}
	if len(snap.Products) == 0 {
		// An empty catalog is far more likely an upstream fault than truth;
		// refusing protects every row from being marked removed.
		return res, errors.New("syncer: source returned an empty catalog; refusing to apply")
	}
	var bom []catalog.KitComponent
	res.CompositionStatus = "unavailable"
	if s.Composition.Available() {
		bom, err = s.Composition.Fetch(ctx)
		if err != nil {
			return res, fmt.Errorf("syncer: composition: %w", err)
		}
		res.CompositionStatus = "available"
	}

	at := s.Now().UTC()
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	// Serialize with operator reservations on the same tenant: reconciliation
	// and reserve both take this lock (see reservations.Store).
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('sku:' || $1))`, s.Tenant); err != nil {
		return res, err
	}

	if err := s.applyCatalog(ctx, tx, snap, at, &res); err != nil {
		return res, err
	}
	if err := s.applyObservations(ctx, tx, snap, at, runID, &res); err != nil {
		return res, err
	}
	if err := s.applyComposition(ctx, tx, bom, at); err != nil {
		return res, err
	}
	if err := s.reconcile(ctx, tx, at, &res); err != nil {
		return res, err
	}
	return res, tx.Commit(ctx)
}

func (s *Syncer) applyCatalog(ctx context.Context, tx pgx.Tx, snap *catalog.Snapshot, at time.Time, res *Result) error {
	t := s.Tenant
	for _, l := range snap.Locations {
		if _, err := tx.Exec(ctx, `INSERT INTO catalog_locations (tenant_id, location_id, name, is_active, first_seen_at, last_seen_at)
			VALUES ($1,$2,$3,$4,$5,$5)
			ON CONFLICT (tenant_id, location_id) DO UPDATE SET name=EXCLUDED.name, is_active=EXCLUDED.is_active, last_seen_at=EXCLUDED.last_seen_at`,
			t, l.ID, l.Name, l.IsActive, at); err != nil {
			return fmt.Errorf("syncer: location %s: %w", l.ID, err)
		}
	}
	for _, p := range snap.Products {
		res.Products++
		if _, err := tx.Exec(ctx, `INSERT INTO catalog_products (tenant_id, product_id, handle, title, vendor, product_type, status, first_seen_at, last_seen_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$8)
			ON CONFLICT (tenant_id, product_id) DO UPDATE SET handle=EXCLUDED.handle, title=EXCLUDED.title, vendor=EXCLUDED.vendor,
				product_type=EXCLUDED.product_type, status=EXCLUDED.status, last_seen_at=EXCLUDED.last_seen_at, removed_at=NULL`,
			t, p.ID, p.Handle, p.Title, p.Vendor, p.ProductType, p.Status, at); err != nil {
			return fmt.Errorf("syncer: product %s: %w", p.ID, err)
		}
		for _, v := range p.Variants {
			res.Variants++
			ii := v.InventoryItem
			var cost, cur *string
			var costAt *time.Time
			if ii.UnitCost != nil {
				cost, cur, costAt = &ii.UnitCost.Amount, &ii.UnitCost.Currency, &at
			}
			if _, err := tx.Exec(ctx, `INSERT INTO catalog_inventory_items (tenant_id, inventory_item_id, tracked, unit_cost, unit_cost_currency, cost_observed_at, first_seen_at, last_seen_at)
				VALUES ($1,$2,$3,$4::numeric,$5,$6,$7,$7)
				ON CONFLICT (tenant_id, inventory_item_id) DO UPDATE SET tracked=EXCLUDED.tracked, unit_cost=EXCLUDED.unit_cost,
					unit_cost_currency=EXCLUDED.unit_cost_currency, cost_observed_at=EXCLUDED.cost_observed_at, last_seen_at=EXCLUDED.last_seen_at, removed_at=NULL`,
				t, ii.ID, ii.Tracked, cost, cur, costAt, at); err != nil {
				return fmt.Errorf("syncer: inventory item %s: %w", ii.ID, err)
			}
			opts, _ := json.Marshal(v.Options)
			var key *string
			if v.SKU != nil {
				k := skuguide.Key(*v.SKU)
				key = &k
			}
			var price, priceCur *string
			if v.Price != "" {
				price, priceCur = &v.Price, &snap.ShopCurrency
			}
			if _, err := tx.Exec(ctx, `INSERT INTO catalog_variants (tenant_id, variant_id, product_id, inventory_item_id, title, position, options, sku, sku_key, price, price_currency, first_seen_at, last_seen_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::numeric,$11,$12,$12)
				ON CONFLICT (tenant_id, variant_id) DO UPDATE SET product_id=EXCLUDED.product_id, inventory_item_id=EXCLUDED.inventory_item_id,
					title=EXCLUDED.title, position=EXCLUDED.position, options=EXCLUDED.options, sku=EXCLUDED.sku, sku_key=EXCLUDED.sku_key,
					price=EXCLUDED.price, price_currency=EXCLUDED.price_currency, last_seen_at=EXCLUDED.last_seen_at, removed_at=NULL`,
				t, v.ID, p.ID, ii.ID, v.Title, v.Position, opts, v.SKU, key, price, priceCur, at); err != nil {
				return fmt.Errorf("syncer: variant %s: %w", v.ID, err)
			}
			if err := recordSKU(ctx, tx, t, ii.ID, v.SKU, at); err != nil {
				return err
			}
			// Price history (ADR 0010): a row whenever the list price or
			// Shopify's unitCost differs (numerically) from the last row.
			if _, err := tx.Exec(ctx, `INSERT INTO catalog_price_history (tenant_id, variant_id, inventory_item_id, price, price_currency, unit_cost, unit_cost_currency, observed_at)
				SELECT $1,$2,$3,$4::numeric,$5,$6::numeric,$7,$8
				WHERE NOT EXISTS (SELECT 1 FROM (SELECT price, price_currency, unit_cost, unit_cost_currency FROM catalog_price_history
						WHERE tenant_id=$1 AND variant_id=$2 ORDER BY observed_at DESC, id DESC LIMIT 1) l
					WHERE l.price IS NOT DISTINCT FROM $4::numeric AND l.price_currency IS NOT DISTINCT FROM $5
						AND l.unit_cost IS NOT DISTINCT FROM $6::numeric AND l.unit_cost_currency IS NOT DISTINCT FROM $7)`,
				t, v.ID, ii.ID, price, priceCur, cost, cur, at); err != nil {
				return fmt.Errorf("syncer: price history %s: %w", v.ID, err)
			}
		}
	}
	// Anything not seen in this complete snapshot is marked removed (never
	// deleted: supplier links and history keep pointing at it).
	for _, q := range []string{
		`UPDATE catalog_variants SET removed_at=$2 WHERE tenant_id=$1 AND last_seen_at < $2 AND removed_at IS NULL`,
		`UPDATE catalog_inventory_items SET removed_at=$2 WHERE tenant_id=$1 AND last_seen_at < $2 AND removed_at IS NULL`,
		`UPDATE catalog_products SET removed_at=$2 WHERE tenant_id=$1 AND last_seen_at < $2 AND removed_at IS NULL`,
	} {
		if _, err := tx.Exec(ctx, q, t, at); err != nil {
			return fmt.Errorf("syncer: mark removed: %w", err)
		}
	}
	return nil
}

func recordSKU(ctx context.Context, tx pgx.Tx, tenant, item string, sku *string, at time.Time) error {
	var id int64
	var last *string
	err := tx.QueryRow(ctx, `SELECT id, sku FROM catalog_sku_history WHERE tenant_id=$1 AND inventory_item_id=$2
		ORDER BY first_observed_at DESC, id DESC LIMIT 1`, tenant, item).Scan(&id, &last)
	switch {
	case err == nil && equalPtr(last, sku):
		_, err = tx.Exec(ctx, `UPDATE catalog_sku_history SET last_observed_at=$2 WHERE id=$1`, id, at)
	case err == nil || errors.Is(err, pgx.ErrNoRows):
		var key *string
		if sku != nil {
			k := skuguide.Key(*sku)
			key = &k
		}
		_, err = tx.Exec(ctx, `INSERT INTO catalog_sku_history (tenant_id, inventory_item_id, sku, sku_key, first_observed_at, last_observed_at) VALUES ($1,$2,$3,$4,$5,$5)`,
			tenant, item, sku, key, at)
	}
	if err != nil {
		return fmt.Errorf("syncer: sku history %s: %w", item, err)
	}
	return nil
}

func equalPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (s *Syncer) applyObservations(ctx context.Context, tx pgx.Tx, snap *catalog.Snapshot, at time.Time, runID int64, res *Result) error {
	src := s.Source.Name()
	for _, p := range snap.Products {
		for _, v := range p.Variants {
			for _, l := range v.InventoryItem.Levels {
				for _, m := range []struct {
					metric string
					qty    *int
				}{{"on_hand", l.OnHand}, {"available", l.Available}} {
					if m.qty == nil {
						continue // not reported: leave missing, never record as zero
					}
					var id int64
					var last int
					err := tx.QueryRow(ctx, `SELECT id, quantity FROM inventory_observations
						WHERE tenant_id=$1 AND inventory_item_id=$2 AND location_id=$3 AND metric=$4 AND source=$5
						ORDER BY first_observed_at DESC LIMIT 1`, s.Tenant, v.InventoryItem.ID, l.LocationID, m.metric, src).Scan(&id, &last)
					switch {
					case err == nil && last == *m.qty:
						_, err = tx.Exec(ctx, `UPDATE inventory_observations SET last_confirmed_at=GREATEST(last_confirmed_at,$2), source_updated_at=$3 WHERE id=$1`, id, at, l.UpdatedAt)
						res.ObservationsConfirmed++
					case err == nil || errors.Is(err, pgx.ErrNoRows):
						_, err = tx.Exec(ctx, `INSERT INTO inventory_observations (tenant_id, inventory_item_id, location_id, metric, quantity, source, source_updated_at, first_observed_at, last_confirmed_at, sync_run_id)
							VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$8,$9)
							ON CONFLICT (tenant_id, inventory_item_id, location_id, metric, source, first_observed_at) DO NOTHING`,
							s.Tenant, v.InventoryItem.ID, l.LocationID, m.metric, *m.qty, src, l.UpdatedAt, at, runID)
						res.ObservationsInserted++
					}
					if err != nil {
						return fmt.Errorf("syncer: observation %s@%s: %w", v.InventoryItem.ID, l.LocationID, err)
					}
				}
			}
		}
	}
	return nil
}

// resolveSKU finds the single active inventory item whose SKU matches by the
// guideline's comparison key. Ambiguous or missing → "".
func resolveSKU(ctx context.Context, tx pgx.Tx, tenant, sku string) (string, error) {
	rows, err := tx.Query(ctx, `SELECT inventory_item_id FROM catalog_variants WHERE tenant_id=$1 AND sku_key=$2 AND removed_at IS NULL LIMIT 2`, tenant, skuguide.Key(sku))
	if err != nil {
		return "", err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) != 1 {
		return "", err
	}
	return ids[0], nil
}

func (s *Syncer) applyComposition(ctx context.Context, tx pgx.Tx, bom []catalog.KitComponent, at time.Time) error {
	// Composition is replaced wholesale: rows from a feed that is no longer
	// configured must not linger and be shown as current.
	if _, err := tx.Exec(ctx, `DELETE FROM kit_components WHERE tenant_id=$1`, s.Tenant); err != nil {
		return err
	}
	for _, c := range bom {
		kit, err := resolveSKU(ctx, tx, s.Tenant, c.KitSKU)
		if err != nil {
			return err
		}
		if kit == "" {
			continue // kit not (uniquely) in the catalog; nothing to attach it to
		}
		comp, err := resolveSKU(ctx, tx, s.Tenant, c.ComponentSKU)
		if err != nil {
			return err
		}
		var compID *string
		if comp != "" {
			compID = &comp
		}
		if _, err := tx.Exec(ctx, `INSERT INTO kit_components (tenant_id, kit_inventory_item_id, component_sku, component_inventory_item_id, quantity, source, observed_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`, s.Tenant, kit, c.ComponentSKU, compID, c.Quantity, s.Composition.Name(), at); err != nil {
			return fmt.Errorf("syncer: kit component: %w", err)
		}
	}
	return nil
}

type candidate struct {
	VariantID       string `json:"variant_id"`
	InventoryItemID string `json:"inventory_item_id"`
	ProductTitle    string `json:"product_title"`
	SKU             string `json:"sku"`
}

// reconcile attaches reservations to the stable identity of the variant
// that now carries their SKU in Shopify — only when exactly one does.
func (s *Syncer) reconcile(ctx context.Context, tx pgx.Tx, at time.Time, res *Result) error {
	rows, err := tx.Query(ctx, `SELECT id, sku_key, status FROM sku_reservations WHERE tenant_id=$1 AND status IN ('reserved','conflict') ORDER BY id FOR UPDATE`, s.Tenant)
	if err != nil {
		return err
	}
	type pending struct {
		id     int64
		key    string
		status string
	}
	ps, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (pending, error) {
		var p pending
		return p, r.Scan(&p.id, &p.key, &p.status)
	})
	if err != nil {
		return err
	}
	for _, p := range ps {
		crows, err := tx.Query(ctx, `SELECT v.variant_id, v.inventory_item_id, p.title, v.sku FROM catalog_variants v
			JOIN catalog_products p ON p.tenant_id=v.tenant_id AND p.product_id=v.product_id
			WHERE v.tenant_id=$1 AND v.sku_key=$2 AND v.removed_at IS NULL ORDER BY v.variant_id`, s.Tenant, p.key)
		if err != nil {
			return err
		}
		cands, err := pgx.CollectRows(crows, func(r pgx.CollectableRow) (candidate, error) {
			var c candidate
			return c, r.Scan(&c.VariantID, &c.InventoryItemID, &c.ProductTitle, &c.SKU)
		})
		if err != nil {
			return err
		}
		var action string
		var detail any
		switch {
		case len(cands) == 1:
			c := cands[0]
			_, err = tx.Exec(ctx, `UPDATE sku_reservations SET status='matched', matched_variant_id=$2, matched_inventory_item_id=$3, matched_at=$4,
				conflict_candidates=NULL, status_changed_at=$4 WHERE id=$1`, p.id, c.VariantID, c.InventoryItemID, at)
			action, detail = "sku.reconcile.matched", c
			res.ReservationsMatched++
		case len(cands) > 1:
			b, _ := json.Marshal(cands)
			_, err = tx.Exec(ctx, `UPDATE sku_reservations SET status='conflict', conflict_candidates=$2, status_changed_at=CASE WHEN status='conflict' THEN status_changed_at ELSE $3 END WHERE id=$1`, p.id, b, at)
			if p.status != "conflict" {
				action, detail = "sku.reconcile.conflict", cands
			}
			res.ReservationsConflicted++
		case p.status == "conflict":
			_, err = tx.Exec(ctx, `UPDATE sku_reservations SET status='reserved', conflict_candidates=NULL, status_changed_at=$2 WHERE id=$1`, p.id, at)
			action, detail = "sku.reconcile.cleared", map[string]any{}
		}
		if err != nil {
			return fmt.Errorf("syncer: reconcile %d: %w", p.id, err)
		}
		if action != "" {
			d, _ := json.Marshal(detail)
			if _, err := tx.Exec(ctx, `INSERT INTO audit_events (tenant_id, actor, action, entity_type, entity_id, detail, occurred_at)
				VALUES ($1,$2,$3,'sku_reservation',$4,$5,$6)`, s.Tenant, Actor, action, fmt.Sprint(p.id), d, at); err != nil {
				return err
			}
		}
	}
	return nil
}
