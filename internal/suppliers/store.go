// Package suppliers is write workflow 2: create a supplier, attach
// existing inventory items to it, record its aliases and manage its
// effective-dated relationships with items (ADR 0010).
//
// No suppliers table existed anywhere on the platform (checked 2026-12-06),
// so Product Portfolio owns this one. Links reference Shopify's stable
// inventory item IDs — never a SKU string or a title — so they survive both
// changing in Shopify. Many suppliers per item and many items per supplier.
package suppliers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Errors.
var (
	ErrInvalid             = errors.New("invalid supplier")
	ErrDuplicateName       = errors.New("a supplier with this name already exists")
	ErrIdempotencyMismatch = errors.New("this form was already submitted with different values; reload and try again")
	ErrNotFound            = errors.New("supplier not found")
	ErrUnknownItems        = errors.New("one or more inventory items are not in the catalog")
	// ErrMissingKey: a create without an idempotency key or an actor (the
	// form expired or was not the app's).
	ErrMissingKey = errors.New("suppliers: idempotency key and actor are required")
)

// Supplier is a stored supplier.
type Supplier struct {
	ID           int64
	Name         string
	ContactEmail string
	Notes        string
	CreatedBy    string
	CreatedAt    time.Time
	ItemCount    int
}

// LinkedItem is an inventory item attached to a supplier, shown with the
// catalog's *current* SKU and title.
type LinkedItem struct {
	InventoryItemID string
	SKU             string
	VariantTitle    string
	ProductID       string
	ProductTitle    string
	Removed         bool
	LinkedBy        string
	LinkedAt        time.Time
}

// Store persists suppliers for one tenant.
type Store struct {
	Pool   *pgxpool.Pool
	Tenant string
	Now    func() time.Time
}

// CreateRequest is an operator's create-supplier form.
type CreateRequest struct {
	Name           string
	ContactEmail   string
	Notes          string
	IdempotencyKey string
	Actor          string
}

// NameKey is the uniqueness key for supplier names (case and internal
// whitespace folded).
func NameKey(name string) string { return strings.ToLower(strings.Join(strings.Fields(name), " ")) }

// Create stores a supplier. A repeated submission of the same form returns
// the existing supplier with created=false.
func (s *Store) Create(ctx context.Context, req CreateRequest) (Supplier, bool, error) {
	name := strings.Join(strings.Fields(req.Name), " ")
	email := strings.TrimSpace(req.ContactEmail)
	switch {
	case name == "":
		return Supplier{}, false, fmt.Errorf("%w: name is required", ErrInvalid)
	case len(name) > 200:
		return Supplier{}, false, fmt.Errorf("%w: name is longer than 200 characters", ErrInvalid)
	case req.IdempotencyKey == "" || req.Actor == "":
		return Supplier{}, false, ErrMissingKey
	}
	if email != "" {
		if a, err := mail.ParseAddress(email); err != nil || a.Address != email {
			return Supplier{}, false, fmt.Errorf("%w: contact email is not a valid address", ErrInvalid)
		}
	}
	key, now := NameKey(name), s.Now().UTC()

	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Supplier{}, false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO suppliers (tenant_id, name, name_key, contact_email, notes, created_by, created_at, idempotency_key)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT DO NOTHING RETURNING id`,
		s.Tenant, name, key, email, strings.TrimSpace(req.Notes), req.Actor, now, req.IdempotencyKey).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		// Conflict on idempotency key or name: tell them apart.
		var prevID int64
		var prevKey string
		e := tx.QueryRow(ctx, `SELECT id, name_key FROM suppliers WHERE tenant_id=$1 AND idempotency_key=$2`, s.Tenant, req.IdempotencyKey).Scan(&prevID, &prevKey)
		switch {
		case e == nil && prevKey == key:
			_ = tx.Rollback(ctx)
			sup, err := s.Get(ctx, prevID)
			return sup, false, err
		case e == nil:
			return Supplier{}, false, ErrIdempotencyMismatch
		case errors.Is(e, pgx.ErrNoRows):
			return Supplier{}, false, ErrDuplicateName
		default:
			return Supplier{}, false, e
		}
	}
	if err != nil {
		return Supplier{}, false, err
	}
	if err := audit(ctx, tx, s.Tenant, req.Actor, "supplier.create", id, map[string]any{"name": name}, now); err != nil {
		return Supplier{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Supplier{}, false, err
	}
	sup, err := s.Get(ctx, id)
	return sup, true, err
}

// Attach links inventory items to a supplier. Already-linked items are
// left as they are (retries and concurrent submissions cannot duplicate a
// link); it reports which items were newly attached.
func (s *Store) Attach(ctx context.Context, supplierID int64, itemIDs []string, actor string) (attached, already []string, err error) {
	if actor == "" {
		return nil, nil, errors.New("suppliers: actor is required")
	}
	ids := dedupe(itemIDs)
	if len(ids) == 0 {
		return nil, nil, fmt.Errorf("%w: choose at least one inventory item", ErrInvalid)
	}
	now := s.Now().UTC()
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM suppliers WHERE tenant_id=$1 AND id=$2)`, s.Tenant, supplierID).Scan(&exists); err != nil {
		return nil, nil, err
	}
	if !exists {
		return nil, nil, ErrNotFound
	}
	var known int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM catalog_inventory_items WHERE tenant_id=$1 AND inventory_item_id = ANY($2) AND removed_at IS NULL`, s.Tenant, ids).Scan(&known); err != nil {
		return nil, nil, err
	}
	if known != len(ids) {
		return nil, nil, ErrUnknownItems
	}
	for _, id := range ids {
		tag, err := tx.Exec(ctx, `INSERT INTO supplier_inventory_items (tenant_id, supplier_id, inventory_item_id, created_by, created_at)
			VALUES ($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, s.Tenant, supplierID, id, actor, now)
		if err != nil {
			var pe *pgconn.PgError
			if errors.As(err, &pe) && pe.Code == "23503" {
				return nil, nil, ErrUnknownItems
			}
			return nil, nil, err
		}
		if tag.RowsAffected() == 1 {
			attached = append(attached, id)
		} else {
			already = append(already, id)
		}
		// One source of truth for "who supplies what" (ADR 0010): an
		// attach also opens a non-preferred relationship from today.
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		if _, err := OpenRelationship(ctx, tx, s.Tenant, supplierID, id, today, nil, actor, now); err != nil {
			return nil, nil, err
		}
	}
	if len(attached) > 0 {
		if err := audit(ctx, tx, s.Tenant, actor, "supplier.attach_items", supplierID, map[string]any{"inventory_item_ids": attached}, now); err != nil {
			return nil, nil, err
		}
	}
	return attached, already, tx.Commit(ctx)
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func audit(ctx context.Context, tx pgx.Tx, tenant, actor, action string, id int64, detail map[string]any, at time.Time) error {
	d, _ := json.Marshal(detail)
	_, err := tx.Exec(ctx, `INSERT INTO audit_events (tenant_id, actor, action, entity_type, entity_id, detail, occurred_at)
		VALUES ($1,$2,$3,'supplier',$4,$5,$6)`, tenant, actor, action, fmt.Sprint(id), d, at)
	return err
}

const selectSupplier = `SELECT s.id, s.name, s.contact_email, s.notes, s.created_by, s.created_at,
	(SELECT count(*) FROM supplier_inventory_items l WHERE l.tenant_id=s.tenant_id AND l.supplier_id=s.id)
	FROM suppliers s`

func scanSupplier(row pgx.Row) (Supplier, error) {
	var s Supplier
	err := row.Scan(&s.ID, &s.Name, &s.ContactEmail, &s.Notes, &s.CreatedBy, &s.CreatedAt, &s.ItemCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrNotFound
	}
	return s, err
}

// Get returns one supplier.
func (s *Store) Get(ctx context.Context, id int64) (Supplier, error) {
	return scanSupplier(s.Pool.QueryRow(ctx, selectSupplier+` WHERE s.tenant_id=$1 AND s.id=$2`, s.Tenant, id))
}

// List returns all suppliers by name.
func (s *Store) List(ctx context.Context) ([]Supplier, error) {
	rows, err := s.Pool.Query(ctx, selectSupplier+` WHERE s.tenant_id=$1 ORDER BY s.name_key`, s.Tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Supplier
	for rows.Next() {
		sup, err := scanSupplier(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sup)
	}
	return out, rows.Err()
}

// Items returns a supplier's linked items with the catalog's current values.
func (s *Store) Items(ctx context.Context, supplierID int64) ([]LinkedItem, error) {
	rows, err := s.Pool.Query(ctx, `SELECT l.inventory_item_id, COALESCE(v.sku,''), COALESCE(v.title,''), COALESCE(p.product_id,''), COALESCE(p.title,''),
		i.removed_at IS NOT NULL, l.created_by, l.created_at
		FROM supplier_inventory_items l
		JOIN catalog_inventory_items i ON i.tenant_id=l.tenant_id AND i.inventory_item_id=l.inventory_item_id
		LEFT JOIN catalog_variants v ON v.tenant_id=l.tenant_id AND v.inventory_item_id=l.inventory_item_id
		LEFT JOIN catalog_products p ON p.tenant_id=v.tenant_id AND p.product_id=v.product_id
		WHERE l.tenant_id=$1 AND l.supplier_id=$2 ORDER BY p.title, v.position`, s.Tenant, supplierID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (LinkedItem, error) {
		var li LinkedItem
		return li, r.Scan(&li.InventoryItemID, &li.SKU, &li.VariantTitle, &li.ProductID, &li.ProductTitle, &li.Removed, &li.LinkedBy, &li.LinkedAt)
	})
}

// ForItem returns the suppliers linked to an inventory item.
func (s *Store) ForItem(ctx context.Context, itemID string) ([]Supplier, error) {
	rows, err := s.Pool.Query(ctx, selectSupplier+` JOIN supplier_inventory_items l ON l.tenant_id=s.tenant_id AND l.supplier_id=s.id
		WHERE s.tenant_id=$1 AND l.inventory_item_id=$2 ORDER BY s.name_key`, s.Tenant, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Supplier
	for rows.Next() {
		sup, err := scanSupplier(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sup)
	}
	return out, rows.Err()
}
