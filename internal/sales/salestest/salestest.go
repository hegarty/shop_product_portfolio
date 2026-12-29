// Package salestest creates shop_ingestor's order tables in a test
// database: only the columns this service reads, with the same names,
// types and constraints as the ingestor's migrations 0001, 0002, 0004,
// 0005, 0007 and 0008 (github.com/hegarty/shop_ingestor/migrations).
// Product Portfolio never creates these tables outside tests.
package salestest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const schema = `
CREATE TABLE public.tenants (
    id TEXT PRIMARY KEY, name TEXT NOT NULL, timezone TEXT NOT NULL);
CREATE TABLE public.shopify_stores (
    id BIGSERIAL PRIMARY KEY, tenant_id TEXT NOT NULL REFERENCES public.tenants(id),
    shop_domain TEXT NOT NULL UNIQUE, backfilled_at TIMESTAMPTZ);
CREATE TABLE public.orders (
    id BIGSERIAL PRIMARY KEY, tenant_id TEXT NOT NULL REFERENCES public.tenants(id),
    shopify_order_id TEXT NOT NULL, created_at TIMESTAMPTZ NOT NULL, processed_at TIMESTAMPTZ,
    currency TEXT NOT NULL,
    attribution_channel TEXT NOT NULL DEFAULT 'unknown' CHECK (attribution_channel IN
        ('paid_search', 'paid_social', 'paid_other', 'organic_search', 'organic_social', 'email', 'referral', 'direct', 'unknown')),
    UNIQUE (tenant_id, shopify_order_id));
CREATE TABLE public.order_line_items (
    id BIGSERIAL PRIMARY KEY, order_id BIGINT NOT NULL REFERENCES public.orders(id) ON DELETE CASCADE,
    tenant_id TEXT NOT NULL REFERENCES public.tenants(id), shopify_line_item_id TEXT NOT NULL,
    quantity INT NOT NULL, variant_id TEXT, sku TEXT,
    current_quantity INT NOT NULL DEFAULT 0, net_sales NUMERIC(12,2) NOT NULL DEFAULT 0,
    UNIQUE (order_id, shopify_line_item_id));
`

// Install creates the tables and registers tenant in timezone tz.
func Install(t testing.TB, pool *pgxpool.Pool, tenant, tz string) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, schema); err != nil {
		t.Fatalf("salestest: create tables: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO public.tenants (id, name, timezone) VALUES ($1, $1, $2)`, tenant, tz); err != nil {
		t.Fatalf("salestest: tenant: %v", err)
	}
}

// Backfilled records that the ingestor finished loading the history.
func Backfilled(t testing.TB, pool *pgxpool.Pool, tenant string, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `INSERT INTO public.shopify_stores (tenant_id, shop_domain, backfilled_at)
		VALUES ($1, $1 || '.myshopify.com', $2)`, tenant, at); err != nil {
		t.Fatalf("salestest: backfilled: %v", err)
	}
}

// Line is one order line as the ingestor stores it.
type Line struct {
	VariantID, SKU string // "" = NULL
	Ordered, Kept  int
	Net            string
}

// Order stores one order with its lines.
func Order(t testing.TB, pool *pgxpool.Pool, tenant, id string, at time.Time, currency, channel string, lines ...Line) {
	t.Helper()
	ctx := context.Background()
	var oid int64
	if err := pool.QueryRow(ctx, `INSERT INTO public.orders (tenant_id, shopify_order_id, created_at, processed_at, currency, attribution_channel)
		VALUES ($1, $2, $3, $3, $4, $5) RETURNING id`, tenant, id, at, currency, channel).Scan(&oid); err != nil {
		t.Fatalf("salestest: order %s: %v", id, err)
	}
	null := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	for i, l := range lines {
		if _, err := pool.Exec(ctx, `INSERT INTO public.order_line_items
			(order_id, tenant_id, shopify_line_item_id, quantity, variant_id, sku, current_quantity, net_sales)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, oid, tenant, id+"-"+string(rune('a'+i)), l.Ordered,
			null(l.VariantID), null(l.SKU), l.Kept, l.Net); err != nil {
			t.Fatalf("salestest: line: %v", err)
		}
	}
}
