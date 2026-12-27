package suppliers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hegarty/shop_product_portfolio/internal/matching"
)

// Errors for aliases and relationships.
var (
	ErrAliasTaken       = errors.New("this name is already an alias of another supplier")
	ErrNoRelationship   = errors.New("this supplier has no open relationship with the item")
	ErrUnknownAction    = errors.New("unknown relationship action")
	ErrAlreadyPreferred = errors.New("this supplier is already the preferred supplier for the item")
)

// Alias is one name that resolves to a supplier.
type Alias struct {
	Alias, Key       string
	SourceDocumentID *int64
	CreatedBy        string
	CreatedAt        time.Time
}

// Relationship is one effective-dated supplier ↔ item row.
type Relationship struct {
	ID              int64
	SupplierID      int64
	SupplierName    string
	InventoryItemID string
	SKU             string
	ProductTitle    string
	VariantTitle    string
	Preferred       bool
	EffectiveFrom   time.Time
	EffectiveTo     *time.Time // nil = open
	SourceInvoiceID *int64
	CreatedBy       string
	CreatedAt       time.Time
	ClosedBy        *string
}

// Open reports an open relationship.
func (r Relationship) Open() bool { return r.EffectiveTo == nil }

// InsertAlias records alias → supplier inside tx when the alias key is new.
// A key already resolving to this supplier is left alone (false); one
// resolving to another supplier is ErrAliasTaken.
func InsertAlias(ctx context.Context, tx pgx.Tx, tenant string, supplierID int64, alias string, sourceDoc *int64, actor string, at time.Time) (bool, error) {
	alias = strings.Join(strings.Fields(alias), " ")
	key := matching.AliasKey(alias)
	if key == "" || len(alias) > 300 {
		return false, fmt.Errorf("%w: alias must be a name of at most 300 characters", ErrInvalid)
	}
	tag, err := tx.Exec(ctx, `INSERT INTO supplier_aliases (tenant_id, alias_key, alias, supplier_id, source_document_id, created_by, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`, tenant, key, alias, supplierID, sourceDoc, actor, at)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 1 {
		return true, nil
	}
	var owner int64
	if err := tx.QueryRow(ctx, `SELECT supplier_id FROM supplier_aliases WHERE tenant_id=$1 AND alias_key=$2`, tenant, key).Scan(&owner); err != nil {
		return false, err
	}
	if owner != supplierID {
		return false, ErrAliasTaken
	}
	return false, nil
}

// OpenRelationship opens a non-preferred relationship from a date inside
// tx, unless the pair already has an open one (false).
func OpenRelationship(ctx context.Context, tx pgx.Tx, tenant string, supplierID int64, itemID string, from time.Time, sourceInvoice *int64, actor string, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `INSERT INTO supplier_item_relationships (tenant_id, supplier_id, inventory_item_id, preferred, effective_from, source_invoice_id, created_by, created_at)
		SELECT $1,$2,$3,false,$4,$5,$6,$7
		WHERE NOT EXISTS (SELECT 1 FROM supplier_item_relationships WHERE tenant_id=$1 AND supplier_id=$2 AND inventory_item_id=$3 AND effective_to IS NULL)
		ON CONFLICT DO NOTHING`, tenant, supplierID, itemID, from, sourceInvoice, actor, at)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// AddAlias records a name for a supplier (workflow 2, supplier:write).
func (s *Store) AddAlias(ctx context.Context, supplierID int64, alias, actor string) (bool, error) {
	if actor == "" {
		return false, errors.New("suppliers: actor is required")
	}
	now := s.Now().UTC()
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := s.getTx(ctx, tx, supplierID); err != nil {
		return false, err
	}
	added, err := InsertAlias(ctx, tx, s.Tenant, supplierID, alias, nil, actor, now)
	if err != nil || !added {
		return false, err
	}
	if err := audit(ctx, tx, s.Tenant, actor, "supplier.alias", supplierID, map[string]any{"alias_key": matching.AliasKey(alias)}, now); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func (s *Store) getTx(ctx context.Context, tx pgx.Tx, id int64) (int64, error) {
	var got int64
	err := tx.QueryRow(ctx, `SELECT id FROM suppliers WHERE tenant_id=$1 AND id=$2 FOR SHARE`, s.Tenant, id).Scan(&got)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return got, err
}

// Relationship actions.
const (
	Prefer   = "prefer"   // make this supplier the item's preferred supplier
	Unprefer = "unprefer" // keep the relationship, not preferred
	End      = "end"      // end the relationship
)

// SetRelationship changes a supplier ↔ item relationship from today. Rows
// are never edited: the open row is closed and a successor inserted.
// Preferring a supplier un-prefers the item's current preferred supplier
// (keeping that relationship open), and opens one for this supplier if
// none is open.
func (s *Store) SetRelationship(ctx context.Context, supplierID int64, itemID, action, actor string) error {
	if actor == "" {
		return errors.New("suppliers: actor is required")
	}
	if action != Prefer && action != Unprefer && action != End {
		return ErrUnknownAction
	}
	now := s.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := s.getTx(ctx, tx, supplierID); err != nil {
		return err
	}
	// Serialise changes to one item's relationships.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, s.Tenant+"|relationship|"+itemID); err != nil {
		return err
	}
	var known bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM catalog_inventory_items WHERE tenant_id=$1 AND inventory_item_id=$2)`, s.Tenant, itemID).Scan(&known); err != nil {
		return err
	}
	if !known {
		return ErrUnknownItems
	}
	type open struct {
		id        int64
		preferred bool
	}
	var cur *open
	var o open
	err = tx.QueryRow(ctx, `SELECT id, preferred FROM supplier_item_relationships
		WHERE tenant_id=$1 AND supplier_id=$2 AND inventory_item_id=$3 AND effective_to IS NULL`, s.Tenant, supplierID, itemID).Scan(&o.id, &o.preferred)
	if err == nil {
		cur = &o
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	closeRow := func(id int64) error {
		_, err := tx.Exec(ctx, `UPDATE supplier_item_relationships SET effective_to=$2, closed_by=$3, closed_at=$4 WHERE id=$1`, id, today, actor, now)
		return err
	}
	insert := func(supplier int64, preferred bool) error {
		_, err := tx.Exec(ctx, `INSERT INTO supplier_item_relationships (tenant_id, supplier_id, inventory_item_id, preferred, effective_from, created_by, created_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`, s.Tenant, supplier, itemID, preferred, today, actor, now)
		return err
	}
	switch action {
	case Prefer:
		if cur != nil && cur.preferred {
			return ErrAlreadyPreferred
		}
		var otherID, otherSupplier int64
		err := tx.QueryRow(ctx, `SELECT id, supplier_id FROM supplier_item_relationships
			WHERE tenant_id=$1 AND inventory_item_id=$2 AND preferred AND effective_to IS NULL`, s.Tenant, itemID).Scan(&otherID, &otherSupplier)
		switch {
		case err == nil:
			if err := closeRow(otherID); err != nil {
				return err
			}
			if err := insert(otherSupplier, false); err != nil {
				return err
			}
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		if cur != nil {
			if err := closeRow(cur.id); err != nil {
				return err
			}
		}
		if err := insert(supplierID, true); err != nil {
			return err
		}
	case Unprefer, End:
		if cur == nil || (action == Unprefer && !cur.preferred) {
			return ErrNoRelationship
		}
		if err := closeRow(cur.id); err != nil {
			return err
		}
		if action == Unprefer {
			if err := insert(supplierID, false); err != nil {
				return err
			}
		}
	}
	if err := audit(ctx, tx, s.Tenant, actor, "supplier.relationship."+action, supplierID, map[string]any{"inventory_item_id": itemID}, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Aliases returns a supplier's aliases.
func (s *Store) Aliases(ctx context.Context, supplierID int64) ([]Alias, error) {
	rows, err := s.Pool.Query(ctx, `SELECT alias, alias_key, source_document_id, created_by, created_at FROM supplier_aliases
		WHERE tenant_id=$1 AND supplier_id=$2 ORDER BY created_at, alias_key`, s.Tenant, supplierID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Alias, error) {
		var a Alias
		return a, r.Scan(&a.Alias, &a.Key, &a.SourceDocumentID, &a.CreatedBy, &a.CreatedAt)
	})
}

const selectRelationship = `SELECT r.id, r.supplier_id, s.name, r.inventory_item_id, COALESCE(v.sku,''), COALESCE(p.title,''), COALESCE(v.title,''),
	r.preferred, r.effective_from, r.effective_to, r.source_invoice_id, r.created_by, r.created_at, r.closed_by
	FROM supplier_item_relationships r JOIN suppliers s ON s.id=r.supplier_id
	LEFT JOIN catalog_variants v ON v.tenant_id=r.tenant_id AND v.inventory_item_id=r.inventory_item_id
	LEFT JOIN catalog_products p ON p.tenant_id=v.tenant_id AND p.product_id=v.product_id`

func (s *Store) relationships(ctx context.Context, where string, args ...any) ([]Relationship, error) {
	rows, err := s.Pool.Query(ctx, selectRelationship+` WHERE r.tenant_id=$1 AND `+where+
		` ORDER BY r.effective_to IS NOT NULL, r.preferred DESC, s.name_key, p.title, r.effective_from DESC, r.id DESC`, append([]any{s.Tenant}, args...)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Relationship, error) {
		var x Relationship
		return x, r.Scan(&x.ID, &x.SupplierID, &x.SupplierName, &x.InventoryItemID, &x.SKU, &x.ProductTitle, &x.VariantTitle,
			&x.Preferred, &x.EffectiveFrom, &x.EffectiveTo, &x.SourceInvoiceID, &x.CreatedBy, &x.CreatedAt, &x.ClosedBy)
	})
}

// Relationships returns a supplier's relationships, open first, with history.
func (s *Store) Relationships(ctx context.Context, supplierID int64) ([]Relationship, error) {
	return s.relationships(ctx, `r.supplier_id=$2`, supplierID)
}

// ItemRelationships returns an item's relationships, open first, with history.
func (s *Store) ItemRelationships(ctx context.Context, itemID string) ([]Relationship, error) {
	return s.relationships(ctx, `r.inventory_item_id=$2`, itemID)
}
