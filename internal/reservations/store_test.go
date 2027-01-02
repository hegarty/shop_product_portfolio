package reservations_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
	"github.com/hegarty/shop_product_portfolio/internal/reservations"
	"github.com/hegarty/shop_product_portfolio/internal/skuguide"
	"github.com/hegarty/shop_product_portfolio/internal/testenv"
)

func TestMain(m *testing.M) { os.Exit(testenv.Main(m)) }

func ptr[T any](v T) *T { return &v }

func store(e *harness.Env) *reservations.Store {
	return &reservations.Store{Pool: e.Pool, Tenant: harness.Tenant, Now: e.Clock.Now}
}

var rotor = skuguide.Input{Category: "BRK", Models: []string{"UB"}, Item: []string{"RTR"}, Attributes: []string{"220"}}

func TestReserve_RecordsVersionAndAudit(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	r, created, err := store(e).Reserve(context.Background(), reservations.Request{Input: rotor, IdempotencyKey: "k1", Actor: "op@test"})
	if err != nil || !created {
		t.Fatalf("reserve: %v created=%v", err, created)
	}
	if r.SKU != "BRK-UB-RTR-220" || r.GuidelineVersion != skuguide.Version || r.Status != "reserved" {
		t.Fatalf("%+v", r)
	}
	var action string
	if err := e.Pool.QueryRow(context.Background(), `SELECT action FROM audit_events WHERE entity_id=$1`, fmt.Sprint(r.ID)).Scan(&action); err != nil || action != "sku.reserve" {
		t.Fatalf("audit: %v %q", err, action)
	}
}

// TestReserve_RejectsExistingShopifySKU — including case/whitespace variants
// and SKUs an item carried in the past.
func TestReserve_RejectsExistingShopifySKU(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	st := store(e)
	_, _, err := st.Reserve(context.Background(), reservations.Request{
		Input: skuguide.Input{Category: "brk", Models: []string{"ub"}, Item: []string{"cal", "bkt"}, Attributes: []string{"sv"}}, IdempotencyKey: "a", Actor: "op"})
	var c *reservations.Conflict
	if !errors.As(err, &c) || !errors.Is(err, reservations.ErrAlreadyInShopify) || c.Existing[0] != "BRK-UB-CAL-BKT-SV" {
		t.Fatalf("want in-Shopify conflict, got %v", err)
	}
	// Retire the SKU in Shopify; it stays taken.
	e.Shop.Update(func(s *catalog.Snapshot) {
		v := s.Products[0].Variants[0]
		v.SKU = ptr("BRK-UB-CAL-BKT-SV-V2")
		s.Products[0].Variants[0] = v
	})
	e.Sync()
	_, _, err = st.Reserve(context.Background(), reservations.Request{
		Input: skuguide.Input{Category: "BRK", Models: []string{"UB"}, Item: []string{"CAL", "BKT"}, Attributes: []string{"SV"}}, IdempotencyKey: "b", Actor: "op"})
	if !errors.Is(err, reservations.ErrAlreadyInShopify) {
		t.Fatalf("a previously used SKU must not be repurposed: %v", err)
	}
}

func TestReserve_InvalidInputsRejected(t *testing.T) {
	e := harness.New(t)
	for _, in := range []skuguide.Input{
		{Category: "KIT", Item: []string{"X"}},                                  // §11
		{Category: "PEG", Models: []string{"ER", "LBX"}, Item: []string{"BKT"}}, // D2: not in §4 order
	} {
		if _, _, err := store(e).Reserve(context.Background(), reservations.Request{Input: in, IdempotencyKey: "x" + in.Category, Actor: "op"}); !errors.Is(err, reservations.ErrNotReservable) {
			t.Fatalf("%+v: %v", in, err)
		}
	}
	if n := testenv.Count(t, e.Pool, "sku_reservations"); n != 0 {
		t.Fatalf("rows %d", n)
	}
}

func TestReserve_DuplicateSubmissionIsIdempotent(t *testing.T) {
	e := harness.New(t)
	st := store(e)
	a, c1, err := st.Reserve(context.Background(), reservations.Request{Input: rotor, IdempotencyKey: "same", Actor: "op"})
	if err != nil {
		t.Fatal(err)
	}
	b, c2, err := st.Reserve(context.Background(), reservations.Request{Input: rotor, IdempotencyKey: "same", Actor: "op"})
	if err != nil || !c1 || c2 || a.ID != b.ID {
		t.Fatalf("retry: %v created=%v/%v ids=%d/%d", err, c1, c2, a.ID, b.ID)
	}
	_, _, err = st.Reserve(context.Background(), reservations.Request{Input: skuguide.Input{Category: "BRK", Item: []string{"LVR"}, Attributes: []string{"SV"}}, IdempotencyKey: "same", Actor: "op"})
	if !errors.Is(err, reservations.ErrIdempotencyMismatch) {
		t.Fatalf("reused key with other values: %v", err)
	}
	_, _, err = st.Reserve(context.Background(), reservations.Request{Input: rotor, IdempotencyKey: "other", Actor: "op2"})
	if !errors.Is(err, reservations.ErrAlreadyReserved) {
		t.Fatalf("second operator, same SKU: %v", err)
	}
}

// TestReserve_ConcurrentRequestsExactlyOneWins: 20 operators reserve the
// same SKU at once; one succeeds, the rest get a conflict, one row exists.
func TestReserve_ConcurrentRequestsExactlyOneWins(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	st := store(e)
	const n = 20
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, errs[i] = st.Reserve(context.Background(), reservations.Request{Input: rotor, IdempotencyKey: fmt.Sprint("k", i), Actor: fmt.Sprint("op", i)})
		}()
	}
	wg.Wait()
	wins := 0
	for _, err := range errs {
		switch {
		case err == nil:
			wins++
		case errors.Is(err, reservations.ErrAlreadyReserved):
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if wins != 1 || testenv.Count(t, e.Pool, "sku_reservations") != 1 {
		t.Fatalf("wins=%d rows=%d", wins, testenv.Count(t, e.Pool, "sku_reservations"))
	}
}

// TestReconcile_MatchesUnambiguousAndSurfacesConflicts.
func TestReconcile_MatchesUnambiguousAndSurfacesConflicts(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	st := store(e)
	ok, _, _ := st.Reserve(context.Background(), reservations.Request{Input: rotor, IdempotencyKey: "1", Actor: "op"})
	amb, _, _ := st.Reserve(context.Background(), reservations.Request{Input: skuguide.Input{Category: "BRK", Models: []string{"UB"}, Item: []string{"LVR"}, Attributes: []string{"SV"}}, IdempotencyKey: "2", Actor: "op"})

	// An operator creates the rotor in Shopify with the reserved SKU (lower
	// case — the comparison key still matches) and, by mistake, two variants
	// carrying the lever SKU.
	e.Shop.Update(func(s *catalog.Snapshot) {
		s.Products = append(s.Products,
			catalog.Product{ID: "gid://shopify/Product/8001", Handle: "rotor", Title: "Ultra Bee Rotor", Vendor: "DevMoto", Status: "DRAFT", Variants: []catalog.Variant{
				{ID: "gid://shopify/ProductVariant/8101", Title: "Default Title", Position: 1, SKU: ptr("brk-ub-rtr-220"), Price: "60.00", InventoryItem: catalog.InventoryItem{ID: "gid://shopify/InventoryItem/8201"}}}},
			catalog.Product{ID: "gid://shopify/Product/8002", Handle: "lever", Title: "Lever", Vendor: "DevMoto", Status: "DRAFT", Variants: []catalog.Variant{
				{ID: "gid://shopify/ProductVariant/8102", Title: "A", Position: 1, SKU: ptr("BRK-UB-LVR-SV"), InventoryItem: catalog.InventoryItem{ID: "gid://shopify/InventoryItem/8202"}},
				{ID: "gid://shopify/ProductVariant/8103", Title: "B", Position: 2, SKU: ptr("BRK-UB-LVR-SV"), InventoryItem: catalog.InventoryItem{ID: "gid://shopify/InventoryItem/8203"}}}},
		)
	})
	r := e.Sync()
	if r.ReservationsMatched != 1 || r.ReservationsConflicted != 1 {
		t.Fatalf("result %+v", r)
	}
	got, _ := st.Get(context.Background(), ok.ID)
	if got.Status != "matched" || got.MatchedInventoryItemID != "gid://shopify/InventoryItem/8201" || got.CurrentSKU != "brk-ub-rtr-220" {
		t.Fatalf("matched %+v", got)
	}
	bad, _ := st.Get(context.Background(), amb.ID)
	if bad.Status != "conflict" || bad.MatchedInventoryItemID != "" || len(bad.Conflicts) != 2 {
		t.Fatalf("ambiguous must not attach: %+v", bad)
	}

	// The match holds on to the stable identity when the SKU later changes.
	e.Shop.Update(func(s *catalog.Snapshot) {
		for pi := range s.Products {
			if s.Products[pi].ID == "gid://shopify/Product/8001" {
				s.Products[pi].Variants[0].SKU = ptr("BRK-UB-RTR-220-X")
			}
			if s.Products[pi].ID == "gid://shopify/Product/8002" {
				s.Products[pi].Variants = s.Products[pi].Variants[:1] // the operator fixes the duplicate
			}
		}
	})
	e.Sync()
	got, _ = st.Get(context.Background(), ok.ID)
	if got.MatchedInventoryItemID != "gid://shopify/InventoryItem/8201" || got.CurrentSKU != "BRK-UB-RTR-220-X" {
		t.Fatalf("identity lost after SKU change: %+v", got)
	}
	bad, _ = st.Get(context.Background(), amb.ID)
	if bad.Status != "matched" || bad.MatchedInventoryItemID != "gid://shopify/InventoryItem/8202" {
		t.Fatalf("conflict should resolve once unambiguous: %+v", bad)
	}
	_ = fixtures.ProdKit
}

// TestListAfter_PagesNewestFirst: reservations page by (reserved_at, id),
// newest first, including ties on the time; each appears exactly once, and
// one made between pages does not shift the next page.
func TestListAfter_PagesNewestFirst(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	st, ctx := store(e), context.Background()
	var want []int64
	for i, attr := range []string{"200", "203", "210", "220", "230"} {
		r, _, err := st.Reserve(ctx, reservations.Request{Input: skuguide.Input{Category: "BRK", Models: []string{"UB"}, Item: []string{"RTR"}, Attributes: []string{attr}},
			IdempotencyKey: attr, Actor: "op"})
		if err != nil {
			t.Fatal(err)
		}
		want = append([]int64{r.ID}, want...)
		if i%2 == 1 { // two at each instant: the ID breaks the tie
			e.Clock.Advance(time.Minute)
		}
	}
	page, next, err := st.ListAfter(ctx, nil, 2)
	if err != nil || next == nil || len(page) != 2 {
		t.Fatalf("first page: %v %v %d", err, next, len(page))
	}
	if _, _, err := st.Reserve(ctx, reservations.Request{Input: skuguide.Input{Category: "BRK", Models: []string{"UB"}, Item: []string{"RTR"}, Attributes: []string{"240"}},
		IdempotencyKey: "late", Actor: "op"}); err != nil {
		t.Fatal(err)
	}
	var got []int64
	for _, r := range page {
		got = append(got, r.ID)
	}
	for next != nil {
		if page, next, err = st.ListAfter(ctx, next, 2); err != nil {
			t.Fatal(err)
		}
		for _, r := range page {
			got = append(got, r.ID)
		}
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("pages %v, want %v", got, want)
	}
	if _, _, err := st.ListAfter(ctx, nil, 0); !errors.Is(err, reservations.ErrInvalidPage) {
		t.Fatalf("limit 0: %v", err)
	}
	if _, err := st.Get(ctx, 999999); !errors.Is(err, reservations.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}
