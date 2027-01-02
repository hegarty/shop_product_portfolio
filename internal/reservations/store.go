// Package reservations is write workflow 1: create and reserve a new SKU.
//
// A reservation is a local record that a guideline-conforming SKU has been
// claimed for a product an operator is about to create in Shopify. It does
// not — cannot — reserve anything in Shopify, which accepts SKUs
// independently; the catalog sync later reconciles the reservation to the
// stable identity of the variant that carries it (internal/syncer).
package reservations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hegarty/shop_product_portfolio/internal/skuguide"
)

// Errors returned by Reserve.
var (
	ErrNotReservable       = errors.New("the SKU does not satisfy the guideline")
	ErrAlreadyInShopify    = errors.New("the SKU already exists (or existed) in the Shopify catalog")
	ErrAlreadyReserved     = errors.New("the SKU is already reserved")
	ErrIdempotencyMismatch = errors.New("this form was already submitted with different values; reload and try again")
	ErrNotFound            = errors.New("reservation not found")
	// ErrInvalidPage is a page size out of range.
	ErrInvalidPage = errors.New("reservations: invalid page request")
)

// MaxPage is the largest page ListAfter returns.
const MaxPage = 200

// Reservation is a stored reservation.
type Reservation struct {
	ID                     int64
	SKU                    string
	GuidelineVersion       string
	Input                  skuguide.Input
	Note                   string
	Status                 string // reserved | matched | conflict
	ReservedBy             string
	ReservedAt             time.Time
	MatchedVariantID       string
	MatchedInventoryItemID string
	MatchedAt              *time.Time
	Conflicts              []Candidate
	// CurrentSKU is the matched item's SKU now (it may have changed in Shopify since).
	CurrentSKU string
	// MatchedTitle is the matched product's current title.
	MatchedTitle string
}

// Candidate is a variant that carries a reservation's SKU.
type Candidate struct {
	VariantID       string `json:"variant_id"`
	InventoryItemID string `json:"inventory_item_id"`
	ProductTitle    string `json:"product_title"`
	SKU             string `json:"sku"`
}

// Store persists reservations for one tenant.
type Store struct {
	Pool   *pgxpool.Pool
	Tenant string
	Now    func() time.Time
}

// Request is an operator's reservation request.
type Request struct {
	Input          skuguide.Input
	Note           string
	IdempotencyKey string
	Actor          string
}

// Conflict describes what an SKU collides with.
type Conflict struct {
	Err      error
	Existing []string // exact existing values it collides with
}

func (c *Conflict) Error() string { return c.Err.Error() }
func (c *Conflict) Unwrap() error { return c.Err }

// Preview builds and checks a SKU without writing anything.
func (s *Store) Preview(ctx context.Context, in skuguide.Input) (skuguide.Result, *Conflict, error) {
	r := skuguide.Build(in)
	if r.SKU == "" {
		return r, nil, nil
	}
	c, err := s.collisions(ctx, s.Pool, skuguide.Key(r.SKU))
	return r, c, err
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// collisions checks the comparison key against every SKU any catalog item
// has carried and against every local reservation.
func (s *Store) collisions(ctx context.Context, q querier, key string) (*Conflict, error) {
	rows, err := q.Query(ctx, `SELECT DISTINCT sku FROM catalog_sku_history WHERE tenant_id=$1 AND sku_key=$2 ORDER BY sku`, s.Tenant, key)
	if err != nil {
		return nil, err
	}
	shop, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if len(shop) > 0 {
		return &Conflict{Err: ErrAlreadyInShopify, Existing: shop}, nil
	}
	rows, err = q.Query(ctx, `SELECT sku FROM sku_reservations WHERE tenant_id=$1 AND sku_key=$2`, s.Tenant, key)
	if err != nil {
		return nil, err
	}
	res, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if len(res) > 0 {
		return &Conflict{Err: ErrAlreadyReserved, Existing: res}, nil
	}
	return nil, nil
}

// Reserve validates and stores a reservation. Duplicate submissions of the
// same form (same idempotency key, same SKU) return the existing
// reservation with created=false. Concurrent requests for the same SKU are
// serialized; exactly one wins.
func (s *Store) Reserve(ctx context.Context, req Request) (Reservation, bool, error) {
	if req.IdempotencyKey == "" || req.Actor == "" {
		return Reservation{}, false, errors.New("reservations: idempotency key and actor are required")
	}
	r := skuguide.Build(req.Input)
	if !r.Reservable() {
		return Reservation{}, false, ErrNotReservable
	}
	key := skuguide.Key(r.SKU)
	now := s.Now().UTC()

	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Reservation{}, false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// Same lock the catalog sync takes: a reservation and a reconciliation
	// never interleave, and concurrent reservations queue here.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('sku:' || $1))`, s.Tenant); err != nil {
		return Reservation{}, false, err
	}

	var existingID int64
	var existingKey string
	err = tx.QueryRow(ctx, `SELECT id, sku_key FROM sku_reservations WHERE tenant_id=$1 AND idempotency_key=$2`, s.Tenant, req.IdempotencyKey).Scan(&existingID, &existingKey)
	switch {
	case err == nil && existingKey == key:
		_ = tx.Rollback(ctx)
		got, err := s.Get(ctx, existingID)
		return got, false, err
	case err == nil:
		return Reservation{}, false, ErrIdempotencyMismatch
	case !errors.Is(err, pgx.ErrNoRows):
		return Reservation{}, false, err
	}

	if c, err := s.collisions(ctx, tx, key); err != nil {
		return Reservation{}, false, err
	} else if c != nil {
		return Reservation{}, false, c
	}

	inputs, _ := json.Marshal(r.Input)
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO sku_reservations (tenant_id, sku, sku_key, guideline_version, inputs, note, status, reserved_by, reserved_at, idempotency_key, status_changed_at)
		VALUES ($1,$2,$3,$4,$5,$6,'reserved',$7,$8,$9,$8) RETURNING id`,
		s.Tenant, r.SKU, key, r.Version, inputs, req.Note, req.Actor, now, req.IdempotencyKey).Scan(&id)
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return Reservation{}, false, &Conflict{Err: ErrAlreadyReserved, Existing: []string{r.SKU}}
		}
		return Reservation{}, false, err
	}
	detail, _ := json.Marshal(map[string]any{"sku": r.SKU, "guideline_version": r.Version, "inputs": r.Input})
	if _, err := tx.Exec(ctx, `INSERT INTO audit_events (tenant_id, actor, action, entity_type, entity_id, detail, occurred_at)
		VALUES ($1,$2,'sku.reserve','sku_reservation',$3,$4,$5)`, s.Tenant, req.Actor, fmt.Sprint(id), detail, now); err != nil {
		return Reservation{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Reservation{}, false, err
	}
	got, err := s.Get(ctx, id)
	return got, true, err
}

const selectReservation = `SELECT r.id, r.sku, r.guideline_version, r.inputs, r.note, r.status, r.reserved_by, r.reserved_at,
	COALESCE(r.matched_variant_id,''), COALESCE(r.matched_inventory_item_id,''), r.matched_at, r.conflict_candidates,
	COALESCE(v.sku,''), COALESCE(p.title,'')
	FROM sku_reservations r
	LEFT JOIN catalog_variants v ON v.tenant_id=r.tenant_id AND v.inventory_item_id=r.matched_inventory_item_id
	LEFT JOIN catalog_products p ON p.tenant_id=v.tenant_id AND p.product_id=v.product_id`

func scan(row pgx.Row) (Reservation, error) {
	var r Reservation
	var inputs, conflicts []byte
	if err := row.Scan(&r.ID, &r.SKU, &r.GuidelineVersion, &inputs, &r.Note, &r.Status, &r.ReservedBy, &r.ReservedAt,
		&r.MatchedVariantID, &r.MatchedInventoryItemID, &r.MatchedAt, &conflicts, &r.CurrentSKU, &r.MatchedTitle); err != nil {
		return r, err
	}
	_ = json.Unmarshal(inputs, &r.Input)
	if len(conflicts) > 0 {
		_ = json.Unmarshal(conflicts, &r.Conflicts)
	}
	return r, nil
}

// Get returns one reservation, or ErrNotFound.
func (s *Store) Get(ctx context.Context, id int64) (Reservation, error) {
	r, err := scan(s.Pool.QueryRow(ctx, selectReservation+` WHERE r.tenant_id=$1 AND r.id=$2`, s.Tenant, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// Cursor is the position after a reservation in the list order (newest
// first): the last row's ReservedAt and ID.
type Cursor struct {
	At time.Time
	ID int64
}

// ListAfter returns up to limit reservations after the cursor (nil for the
// first page), newest first, and the next page's cursor (nil on the last).
// Paging is by key, so a reservation made between pages neither repeats
// nor skips another. limit is 1 to MaxPage.
func (s *Store) ListAfter(ctx context.Context, after *Cursor, limit int) ([]Reservation, *Cursor, error) {
	if limit < 1 || limit > MaxPage {
		return nil, nil, ErrInvalidPage
	}
	where, args := ` WHERE r.tenant_id=$1`, []any{s.Tenant, limit + 1}
	if after != nil {
		where += ` AND (r.reserved_at, r.id) < ($3, $4)`
		args = append(args, after.At, after.ID)
	}
	out, err := s.query(ctx, selectReservation+where+` ORDER BY r.reserved_at DESC, r.id DESC LIMIT $2`, args...)
	if err != nil || len(out) <= limit {
		return out, nil, err
	}
	out = out[:limit]
	last := out[limit-1]
	return out, &Cursor{At: last.ReservedAt, ID: last.ID}, nil
}

// List returns reservations, newest first.
func (s *Store) List(ctx context.Context, limit int) ([]Reservation, error) {
	return s.query(ctx, selectReservation+` WHERE r.tenant_id=$1 ORDER BY r.reserved_at DESC, r.id DESC LIMIT $2`, s.Tenant, limit)
}

func (s *Store) query(ctx context.Context, sql string, args ...any) ([]Reservation, error) {
	rows, err := s.Pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Reservation
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
