package catalog_test

import (
	"context"
	"os"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
	"github.com/hegarty/shop_product_portfolio/internal/testenv"
)

func TestMain(m *testing.M) { os.Exit(testenv.Main(m)) }

func ptr[T any](v T) *T { return &v }

func state(states []catalog.LevelState, loc, metric string) catalog.LevelState {
	for _, s := range states {
		if s.LocationID == loc && s.Metric == metric {
			return s
		}
	}
	return catalog.LevelState{}
}

// TestInventory_HistoryMetricsLocationsAndMissingVsZero.
func TestInventory_HistoryMetricsLocationsAndMissingVsZero(t *testing.T) {
	e := harness.New(t)
	ctx := context.Background()
	e.Sync()
	r := e.Reader()

	states, _, err := r.Inventory(ctx, fixtures.ItemBracket)
	if err != nil {
		t.Fatal(err)
	}
	// Warehouse: on_hand 10 vs available 8 — distinct metrics.
	if s := state(states, fixtures.LocWarehouse, "on_hand"); s.State != "reported" || s.Quantity != 10 {
		t.Fatalf("warehouse on_hand %+v", s)
	}
	if s := state(states, fixtures.LocWarehouse, "available"); s.State != "reported" || s.Quantity != 8 {
		t.Fatalf("warehouse available %+v", s)
	}
	// Overflow: a reported zero is a zero.
	if s := state(states, fixtures.LocOverflow, "on_hand"); s.State != "reported" || s.Quantity != 0 {
		t.Fatalf("overflow reported zero %+v", s)
	}
	// Partner location: never observed for this item — no data, not zero.
	if s := state(states, fixtures.LocPartner, "on_hand"); s.State != "no_data" {
		t.Fatalf("partner should be no_data %+v", s)
	}
	// The partner item has a level whose quantities were not reported.
	ps, _, _ := r.Inventory(ctx, fixtures.ItemPartner)
	if s := state(ps, fixtures.LocPartner, "available"); s.State != "no_data" {
		t.Fatalf("unreported quantities must not read as zero: %+v", s)
	}

	// Stock changes at the warehouse; the overflow level disappears upstream.
	e.Shop.Update(func(s *catalog.Snapshot) {
		v := &s.Products[0].Variants[0]
		v.InventoryItem.Levels = []catalog.Level{{LocationID: fixtures.LocWarehouse, Available: ptr(5), OnHand: ptr(7), UpdatedAt: ptr(fixtures.LevelTime)}}
	})
	e.Sync()
	states, hist, err := r.Inventory(ctx, fixtures.ItemBracket)
	if err != nil {
		t.Fatal(err)
	}
	if s := state(states, fixtures.LocOverflow, "on_hand"); s.State != "not_reported" || s.Quantity != 0 || s.LastConfirmed == nil {
		t.Fatalf("stale level must be distinguishable from a current zero: %+v", s)
	}
	if s := state(states, fixtures.LocWarehouse, "available"); s.State != "reported" || s.Quantity != 5 {
		t.Fatalf("updated available %+v", s)
	}
	// History: newest first, one row per change point per metric/location.
	if len(hist) != 6 {
		t.Fatalf("history rows = %d, want 6: %+v", len(hist), hist)
	}
	for i := 1; i < len(hist); i++ {
		if hist[i].FirstObserved.After(hist[i-1].FirstObserved) {
			t.Fatalf("history not newest-first at %d", i)
		}
	}
	if hist[0].Metric == hist[1].Metric && hist[0].LocationID == hist[1].LocationID {
		t.Fatalf("metrics conflated: %+v %+v", hist[0], hist[1])
	}
	if hist[0].Source == "" {
		t.Fatal("observation provenance missing")
	}
}
