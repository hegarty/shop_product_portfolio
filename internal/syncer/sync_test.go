package syncer_test

import (
	"context"
	"os"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/composition"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
	"github.com/hegarty/shop_product_portfolio/internal/shopify/shopifyfake"
	"github.com/hegarty/shop_product_portfolio/internal/testenv"
)

func TestMain(m *testing.M) { os.Exit(testenv.Main(m)) }

func ptr[T any](v T) *T { return &v }

// TestSync_ImportCatalog: the fixture imports with standalone, multi-variant
// and kit products classified, exact SKUs preserved, and kit composition
// keyed on stable inventory item IDs.
func TestSync_ImportCatalog(t *testing.T) {
	e := harness.New(t)
	r := e.Sync()
	wantProducts := 8 + fixtures.FillerCount
	if r.Products != wantProducts || r.Variants != wantProducts+1 {
		t.Fatalf("result %+v", r)
	}
	if r.CompositionStatus != "available" {
		t.Fatalf("composition = %s", r.CompositionStatus)
	}
	rows, total, err := e.Reader().ListProducts(context.Background(), 1, 100)
	if err != nil || total != wantProducts {
		t.Fatalf("list: %v total=%d", err, total)
	}
	kinds := map[string]string{}
	for _, p := range rows {
		kinds[p.ID] = p.Kind()
	}
	if kinds[fixtures.ProdBracket] != "standalone" || kinds[fixtures.ProdPegs] != "multi-variant" || kinds[fixtures.ProdKit] != "kit" {
		t.Fatalf("kinds %v", kinds)
	}
	p, err := e.Reader().GetProduct(context.Background(), fixtures.ProdKit)
	if err != nil {
		t.Fatal(err)
	}
	comps := p.Variants[0].Components
	if len(comps) != 3 {
		t.Fatalf("components %+v", comps)
	}
	byS := map[string]catalog.ComponentDetail{}
	for _, c := range comps {
		byS[c.ComponentSKU] = c
	}
	if byS["PEG-UB-BK"].InventoryItemID != fixtures.ItemPegBlack || byS["PEG-UB-BK"].Quantity != 2 {
		t.Fatalf("PEG component %+v", byS["PEG-UB-BK"])
	}
	if byS["SPR-TI-BB-4PK"].InventoryItemID != "" {
		t.Fatal("unresolvable component must stay unresolved, not guessed")
	}
	partner, _ := e.Reader().GetProduct(context.Background(), fixtures.ProdPartner)
	if partner.Variants[0].SKU != "sku-7f3a9c" {
		t.Fatalf("protected SKU altered: %q", partner.Variants[0].SKU)
	}
	blank, _ := e.Reader().GetProduct(context.Background(), fixtures.ProdBlank)
	if blank.Variants[0].SKU != "" {
		t.Fatal("blank SKU must stay blank")
	}
	// The adapter only ever sent declared read-only queries.
	if len(e.Shop.Requests()) == 0 || len(e.Shop.Violations()) != 0 {
		t.Fatalf("requests=%d violations=%v", len(e.Shop.Requests()), e.Shop.Violations())
	}
}

// TestSync_ReimportIsStable: a second import of unchanged data creates no
// new rows, and identities are unchanged.
func TestSync_ReimportIsStable(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	tables := []string{"catalog_products", "catalog_variants", "catalog_inventory_items", "catalog_sku_history", "inventory_observations", "kit_components"}
	before := map[string]int{}
	for _, tb := range tables {
		before[tb] = testenv.Count(t, e.Pool, tb)
	}
	r := e.Sync()
	for _, tb := range tables {
		if n := testenv.Count(t, e.Pool, tb); n != before[tb] {
			t.Errorf("%s: %d rows after re-import, want %d", tb, n, before[tb])
		}
	}
	if r.ObservationsInserted != 0 || r.ObservationsConfirmed == 0 {
		t.Errorf("re-import should only confirm observations: %+v", r)
	}
}

// TestSync_TitleAndSKUChangeKeepIdentity: renaming a product and changing a
// variant's SKU in Shopify updates the same rows (stable GIDs) and records
// the SKU history; the old SKU stays known.
func TestSync_TitleAndSKUChangeKeepIdentity(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	e.Shop.Update(func(s *catalog.Snapshot) {
		shopifyfake.FindProduct(s, fixtures.ProdBracket).Title = "Renamed Bracket"
		shopifyfake.FindVariant(s, "BRK-UB-CAL-BKT-SV").SKU = ptr("BRK-UB-CAL-BKT-SV-V2")
	})
	e.Sync()
	p, err := e.Reader().GetProduct(context.Background(), fixtures.ProdBracket)
	if err != nil {
		t.Fatal(err)
	}
	v := p.Variants[0]
	if p.Title != "Renamed Bracket" || v.SKU != "BRK-UB-CAL-BKT-SV-V2" || v.InventoryItemID != fixtures.ItemBracket {
		t.Fatalf("got %+v / %+v", p.Title, v)
	}
	if len(v.SKUHistory) != 2 || v.SKUHistory[1].SKU != "BRK-UB-CAL-BKT-SV" {
		t.Fatalf("history %+v", v.SKUHistory)
	}
	if n := testenv.Count(t, e.Pool, "catalog_products"); n != 8+fixtures.FillerCount {
		t.Fatalf("product rows = %d (rename must not create a product)", n)
	}
}

// TestSync_RemovedProductsAreMarkedNotDeleted and an empty upstream catalog
// is refused rather than marking everything removed.
func TestSync_RemovalAndEmptyCatalog(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	e.Shop.Update(func(s *catalog.Snapshot) { s.Products = s.Products[1:] })
	e.Sync()
	p, _ := e.Reader().GetProduct(context.Background(), fixtures.ProdBracket)
	if !p.Removed || !p.Variants[0].Removed {
		t.Fatal("missing product should be marked removed")
	}
	e.Shop.Update(func(s *catalog.Snapshot) { s.Products = nil })
	e.Clock.Advance(60e9)
	if _, err := e.Syncer.Run(context.Background()); err == nil {
		t.Fatal("empty catalog must be refused")
	}
	pegs, _ := e.Reader().GetProduct(context.Background(), fixtures.ProdPegs)
	if pegs.Removed {
		t.Fatal("a refused sync must not mark products removed")
	}
	var status string
	_ = e.Pool.QueryRow(context.Background(), `SELECT status FROM sync_runs ORDER BY id DESC LIMIT 1`).Scan(&status)
	if status != "failed" {
		t.Fatalf("last run status %q", status)
	}
}

// TestSync_TransientUpstreamFailureRetries: a 5xx from Shopify is retried.
func TestSync_TransientUpstreamFailureRetries(t *testing.T) {
	e := harness.New(t)
	e.Shop.Update(func(*catalog.Snapshot) {})
	e.Shop.FailNext = 1
	e.Sync()
}

// TestSync_NoCompositionFeed: without an authoritative BOM feed, composition
// is "unavailable" and stale composition rows are cleared.
func TestSync_NoCompositionFeed(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	e.Syncer.Composition = composition.None{}
	r := e.Sync()
	if r.CompositionStatus != "unavailable" || testenv.Count(t, e.Pool, "kit_components") != 0 {
		t.Fatalf("composition %s, rows %d", r.CompositionStatus, testenv.Count(t, e.Pool, "kit_components"))
	}
	rows, _, _ := e.Reader().ListProducts(context.Background(), 1, 100)
	for _, p := range rows {
		if p.ID == fixtures.ProdKit && (p.Kind() == "kit" || !p.KitByName) {
			t.Fatalf("kit without feed: kind=%s byName=%v", p.Kind(), p.KitByName)
		}
	}
}

// TestSync_RecordsPriceHistory (ADR 0010): the first sync records each
// variant's price and Shopify cost; a re-sync with nothing changed adds
// nothing; a price or cost change adds one row for that variant only.
func TestSync_RecordsPriceHistory(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	first := testenv.Count(t, e.Pool, "catalog_price_history")
	if first != 9+fixtures.FillerCount {
		t.Fatalf("first sync recorded %d price rows, want one per variant (%d)", first, 9+fixtures.FillerCount)
	}
	e.Sync()
	if n := testenv.Count(t, e.Pool, "catalog_price_history"); n != first {
		t.Fatalf("unchanged re-sync added %d rows", n-first)
	}
	e.Shop.Update(func(s *catalog.Snapshot) {
		v := shopifyfake.FindVariant(s, "BRK-UB-CAL-BKT-SV")
		v.Price = "54.99"
		v.InventoryItem.UnitCost = &catalog.Money{Amount: "12.5", Currency: "USD"} // same cost, other spelling
	})
	e.Sync()
	if n := testenv.Count(t, e.Pool, "catalog_price_history"); n != first+1 {
		t.Fatalf("one price change added %d rows, want 1", n-first)
	}
	var price string
	if err := e.Pool.QueryRow(context.Background(), `SELECT price::text FROM catalog_price_history WHERE inventory_item_id=$1 ORDER BY id DESC LIMIT 1`,
		fixtures.ItemBracket).Scan(&price); err != nil || price != "54.99" {
		t.Fatalf("latest price %q (%v)", price, err)
	}
}
