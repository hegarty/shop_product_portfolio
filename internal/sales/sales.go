// Package sales reads what shop_ingestor stores about orders (its tables in
// the public schema: orders, order_line_items, tenants, shopify_stores) to
// give each item its units sold, net sales and last-visit attribution
// (ADR 0011, step 4). This service never writes those tables: every read
// runs in a READ ONLY transaction, so a write would be refused by Postgres.
//
// A line belongs to an item by its variant's current SKU in the catalog
// projection, or, when the catalog doesn't know the variant (deleted in
// Shopify, or never synced), by the SKU it was sold under. Items follow
// Shopify's current SKUs, so re-SKUing a variant moves its history too.
package sales

import (
	"context"
	"fmt"
	"math/big"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hegarty/shop_product_portfolio/internal/economics"
	"github.com/hegarty/shop_product_portfolio/internal/family"
)

// Channels are shop_ingestor's last-visit attribution channels
// (attribution_version 1, shop_docs ADR-0021), in display order.
var Channels = []struct{ Code, Label, Group string }{
	{"organic_search", "Organic search", "Search"},
	{"paid_search", "Paid search (CPC)", "Search"},
	{"organic_social", "Organic social", "Social"},
	{"paid_social", "Paid social", "Social"},
	{"paid_other", "Other paid", "Other paid"},
	{"email", "Email", "Email"},
	{"referral", "Referral", "Referral"},
	{"direct", "Direct", "Direct"},
	{"unknown", "Unknown (no recorded visit)", "Unknown"},
}

// Reader reads shop_ingestor's tables. Tenant must be the same tenant ID
// the ingestor runs with.
type Reader struct {
	Pool   *pgxpool.Pool
	Tenant string
}

// Totals is units and net sales over a set of lines.
type Totals struct {
	Units   int // kept: refunded and removed units excluded
	Ordered int // as ordered
	Net     *big.Rat
	Mixed   bool // lines in more than one currency; only Currency summed
}

// Month is one calendar month (tenant time zone).
type Month struct {
	Start time.Time
	Totals
}

// Channel is one attribution channel's share.
type Channel struct {
	Code, Label, Group string
	Totals
	UnitShare float64 // of the item's units, 0..1
}

// Item is everything known about one item's sales.
type Item struct {
	// Available is false when shop_ingestor's tables aren't in this
	// database (e.g. an environment without the ingestor).
	Available bool
	// Backfilled is when the ingestor finished loading the store's whole
	// history; nil = not yet (totals may be partial) or unknown.
	Backfilled *time.Time
	Currency   string
	Total      Totals
	First      *time.Time
	Last       *time.Time
	Months     []Month // first sale's month to the current month, gaps included
	Channels   []Channel
	// ByVariant totals per catalog variant ID, and BySKU for lines whose
	// variant the catalog doesn't know (keyed by the SKU sold).
	ByVariant map[string]Totals
	BySKU     map[string]Totals
	// VariantSKU is each ByVariant variant's SKU in the catalog.
	VariantSKU map[string]string
}

type row struct {
	variantID, effSKU, soldSKU string
	known                      bool
	month                      time.Time
	channel, currency          string
	units, ordered             int
	net                        string
	first, last                time.Time
}

// ItemSales returns the sales of item key (a family key), counted up to now.
func (r *Reader) ItemSales(ctx context.Context, key string, now time.Time) (Item, error) {
	out := Item{ByVariant: map[string]Totals{}, BySKU: map[string]Totals{}, VariantSKU: map[string]string{}}
	tx, err := r.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, fmt.Errorf("sales: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var present bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('public.order_line_items') IS NOT NULL
		AND to_regclass('public.orders') IS NOT NULL AND to_regclass('public.tenants') IS NOT NULL`).Scan(&present); err != nil {
		return out, fmt.Errorf("sales: check tables: %w", err)
	}
	if !present {
		return out, nil
	}
	out.Available = true

	var hasBackfill bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
		WHERE table_schema='public' AND table_name='shopify_stores' AND column_name='backfilled_at')`).Scan(&hasBackfill); err != nil {
		return out, fmt.Errorf("sales: check backfill: %w", err)
	}
	if hasBackfill {
		var at *time.Time
		if err := tx.QueryRow(ctx, `SELECT max(backfilled_at) FROM public.shopify_stores WHERE tenant_id=$1`, r.Tenant).Scan(&at); err != nil {
			return out, fmt.Errorf("sales: backfill state: %w", err)
		}
		out.Backfilled = at
	}

	var tz string
	if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT timezone FROM public.tenants WHERE id=$1), 'UTC')`, r.Tenant).Scan(&tz); err != nil {
		return out, fmt.Errorf("sales: tenant time zone: %w", err)
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.UTC
	}

	// One row per variant, SKU, month, channel and currency, over the
	// tenant's whole history; filtered to the item below, because the
	// family of a SKU is computed in Go (internal/family), as on the
	// item pages.
	rows, err := tx.Query(ctx, `SELECT COALESCE(l.variant_id,''), COALESCE(v.sku, l.sku, ''), COALESCE(l.sku,''), v.variant_id IS NOT NULL,
			date_trunc('month', COALESCE(o.processed_at, o.created_at) AT TIME ZONE $2)::date,
			o.attribution_channel, o.currency,
			sum(l.current_quantity)::int, sum(l.quantity)::int, sum(l.net_sales)::text,
			min(COALESCE(o.processed_at, o.created_at)), max(COALESCE(o.processed_at, o.created_at))
		FROM public.order_line_items l
		JOIN public.orders o ON o.id = l.order_id AND o.tenant_id = l.tenant_id
		LEFT JOIN catalog_variants v ON v.tenant_id = l.tenant_id AND v.variant_id = l.variant_id
		WHERE l.tenant_id = $1
		GROUP BY 1, 2, 3, 4, 5, 6, 7`, r.Tenant, tz)
	if err != nil {
		return out, fmt.Errorf("sales: lines: %w", err)
	}
	var mine []row
	for rows.Next() {
		var x row
		var month time.Time
		if err := rows.Scan(&x.variantID, &x.effSKU, &x.soldSKU, &x.known, &month, &x.channel, &x.currency,
			&x.units, &x.ordered, &x.net, &x.first, &x.last); err != nil {
			rows.Close()
			return out, fmt.Errorf("sales: scan: %w", err)
		}
		if p, ok := family.Parse(x.effSKU); !ok || p.Key != key {
			continue
		}
		x.month = time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, loc)
		mine = append(mine, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("sales: lines: %w", err)
	}
	if len(mine) == 0 {
		return out, nil
	}

	// The item's currency is the one most of its net sales were in.
	count := map[string]int{}
	for _, x := range mine {
		count[x.currency] += x.ordered
	}
	for c, n := range count {
		if out.Currency == "" || n > count[out.Currency] || (n == count[out.Currency] && c < out.Currency) {
			out.Currency = c
		}
	}

	add := func(t *Totals, x row) error {
		t.Units += x.units
		t.Ordered += x.ordered
		if t.Net == nil {
			t.Net = new(big.Rat)
		}
		if x.currency != out.Currency {
			t.Mixed = true
			return nil
		}
		n, err := economics.Decimal(x.net)
		if err != nil {
			return fmt.Errorf("sales: net sales %q: %w", x.net, err)
		}
		t.Net.Add(t.Net, n)
		return nil
	}
	months := map[time.Time]*Totals{}
	chans := map[string]*Totals{}
	for _, x := range mine {
		if err := add(&out.Total, x); err != nil {
			return out, err
		}
		if months[x.month] == nil {
			months[x.month] = &Totals{}
		}
		if err := add(months[x.month], x); err != nil {
			return out, err
		}
		if chans[x.channel] == nil {
			chans[x.channel] = &Totals{}
		}
		if err := add(chans[x.channel], x); err != nil {
			return out, err
		}
		if x.known {
			t := out.ByVariant[x.variantID]
			if err := add(&t, x); err != nil {
				return out, err
			}
			out.ByVariant[x.variantID] = t
			out.VariantSKU[x.variantID] = x.effSKU
		} else {
			t := out.BySKU[x.soldSKU]
			if err := add(&t, x); err != nil {
				return out, err
			}
			out.BySKU[x.soldSKU] = t
		}
		f, l := x.first.In(loc), x.last.In(loc)
		if out.First == nil || f.Before(*out.First) {
			out.First = &f
		}
		if out.Last == nil || l.After(*out.Last) {
			out.Last = &l
		}
	}

	// Every month from the first sale to now, so gaps show as zero.
	var keys []time.Time
	for m := range months {
		keys = append(keys, m)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Before(keys[j]) })
	end := time.Date(now.In(loc).Year(), now.In(loc).Month(), 1, 0, 0, 0, 0, loc)
	if keys[len(keys)-1].After(end) {
		end = keys[len(keys)-1]
	}
	for m := keys[0]; !m.After(end); m = m.AddDate(0, 1, 0) {
		t := Totals{Net: new(big.Rat)}
		if v := months[m]; v != nil {
			t = *v
		}
		out.Months = append(out.Months, Month{Start: m, Totals: t})
	}

	for _, c := range Channels {
		ch := Channel{Code: c.Code, Label: c.Label, Group: c.Group, Totals: Totals{Net: new(big.Rat)}}
		if v := chans[c.Code]; v != nil {
			ch.Totals = *v
		}
		if out.Total.Units > 0 {
			ch.UnitShare = float64(ch.Units) / float64(out.Total.Units)
		}
		out.Channels = append(out.Channels, ch)
	}
	return out, nil
}
