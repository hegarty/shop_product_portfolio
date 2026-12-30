package suppliers_test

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
	"github.com/hegarty/shop_product_portfolio/internal/shopify/shopifyfake"
	"github.com/hegarty/shop_product_portfolio/internal/suppliers"
	"github.com/hegarty/shop_product_portfolio/internal/testenv"
)

func TestMain(m *testing.M) { os.Exit(testenv.Main(m)) }

func ptr[T any](v T) *T { return &v }

func setup(t *testing.T) (*harness.Env, *suppliers.Store) {
	e := harness.New(t)
	e.Sync()
	return e, &suppliers.Store{Pool: e.Pool, Tenant: harness.Tenant, Now: e.Clock.Now}
}

func TestSuppliers_CreateValidatesAndIsIdempotent(t *testing.T) {
	_, st := setup(t)
	ctx := context.Background()
	if _, _, err := st.Create(ctx, suppliers.CreateRequest{Name: "  ", IdempotencyKey: "a", Actor: "op"}); !errors.Is(err, suppliers.ErrInvalid) {
		t.Fatalf("blank name: %v", err)
	}
	for _, req := range []suppliers.CreateRequest{{Name: "X", Actor: "op"}, {Name: "X", IdempotencyKey: "a"}} {
		if _, _, err := st.Create(ctx, req); !errors.Is(err, suppliers.ErrMissingKey) {
			t.Errorf("no key or actor %+v: %v, want ErrMissingKey", req, err)
		}
	}
	if _, _, err := st.Create(ctx, suppliers.CreateRequest{Name: "X", ContactEmail: "not-an-email", IdempotencyKey: "a", Actor: "op"}); !errors.Is(err, suppliers.ErrInvalid) {
		t.Fatalf("bad email: %v", err)
	}
	a, c1, err := st.Create(ctx, suppliers.CreateRequest{Name: "Acme  Machining", ContactEmail: "orders@acme.example", IdempotencyKey: "k", Actor: "op"})
	if err != nil || !c1 || a.Name != "Acme Machining" {
		t.Fatalf("%v %+v", err, a)
	}
	b, c2, err := st.Create(ctx, suppliers.CreateRequest{Name: "Acme Machining", IdempotencyKey: "k", Actor: "op"})
	if err != nil || c2 || b.ID != a.ID {
		t.Fatalf("retry: %v created=%v", err, c2)
	}
	if _, _, err := st.Create(ctx, suppliers.CreateRequest{Name: "ACME machining", IdempotencyKey: "k2", Actor: "op"}); !errors.Is(err, suppliers.ErrDuplicateName) {
		t.Fatalf("duplicate name: %v", err)
	}
}

// TestSuppliers_AttachManyToManyNoDuplicates: two items on one supplier, one
// item on two suppliers, repeated and concurrent attaches create no
// duplicate links, unknown IDs are rejected.
func TestSuppliers_AttachManyToManyNoDuplicates(t *testing.T) {
	e, st := setup(t)
	ctx := context.Background()
	s1, _, _ := st.Create(ctx, suppliers.CreateRequest{Name: "Acme", IdempotencyKey: "1", Actor: "op"})
	s2, _, _ := st.Create(ctx, suppliers.CreateRequest{Name: "Bolt Co", IdempotencyKey: "2", Actor: "op"})
	items := []string{fixtures.ItemBracket, fixtures.ItemPegBlack}
	att, already, err := st.Attach(ctx, s1.ID, items, "op")
	if err != nil || len(att) != 2 || len(already) != 0 {
		t.Fatalf("attach: %v %v %v", err, att, already)
	}
	att, already, err = st.Attach(ctx, s1.ID, append(items, fixtures.ItemBracket), "op")
	if err != nil || len(att) != 0 || len(already) != 2 {
		t.Fatalf("repeat: %v %v %v", err, att, already)
	}
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := st.Attach(ctx, s2.ID, []string{fixtures.ItemBracket}, fmt.Sprint("op", i)); err != nil {
				t.Errorf("concurrent attach: %v", err)
			}
		}()
	}
	wg.Wait()
	if n := testenv.Count(t, e.Pool, "supplier_inventory_items"); n != 3 {
		t.Fatalf("links = %d, want 3", n)
	}
	sups, _ := st.ForItem(ctx, fixtures.ItemBracket)
	if len(sups) != 2 {
		t.Fatalf("bracket suppliers %d", len(sups))
	}
	if _, _, err := st.Attach(ctx, s1.ID, []string{"gid://shopify/InventoryItem/404"}, "op"); !errors.Is(err, suppliers.ErrUnknownItems) {
		t.Fatalf("unknown item: %v", err)
	}
	if _, _, err := st.Attach(ctx, 99999, items, "op"); !errors.Is(err, suppliers.ErrNotFound) {
		t.Fatalf("unknown supplier: %v", err)
	}
	var audits int
	_ = e.Pool.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE action='supplier.attach_items'`).Scan(&audits)
	if audits != 2 { // s1 first attach + exactly one winning concurrent attach on s2
		t.Fatalf("attach audit events = %d, want 2", audits)
	}
}

// TestSuppliers_LinkSurvivesSKUAndTitleChange.
func TestSuppliers_LinkSurvivesSKUAndTitleChange(t *testing.T) {
	e, st := setup(t)
	ctx := context.Background()
	s, _, _ := st.Create(ctx, suppliers.CreateRequest{Name: "Acme", IdempotencyKey: "1", Actor: "op"})
	if _, _, err := st.Attach(ctx, s.ID, []string{fixtures.ItemPegBlack}, "op"); err != nil {
		t.Fatal(err)
	}
	e.Shop.Update(func(snap *catalog.Snapshot) {
		shopifyfake.FindProduct(snap, fixtures.ProdPegs).Title = "Foot Pegs (Gen 2)"
		shopifyfake.FindVariant(snap, "PEG-UB-BK").SKU = ptr("PEG-UB-BK-V2")
	})
	e.Sync()
	items, err := st.Items(ctx, s.ID)
	if err != nil || len(items) != 1 {
		t.Fatalf("%v %+v", err, items)
	}
	if items[0].InventoryItemID != fixtures.ItemPegBlack || items[0].SKU != "PEG-UB-BK-V2" || items[0].ProductTitle != "Foot Pegs (Gen 2)" {
		t.Fatalf("link did not follow the stable ID: %+v", items[0])
	}
}

// TestRelationships_PreferSwitchKeepsHistory: attaching opens a
// relationship; preferring a supplier un-prefers the previous one without
// ending it; every change closes a row and inserts a successor, so the
// full history stays; at most one preferred supplier per item.
func TestRelationships_PreferSwitchKeepsHistory(t *testing.T) {
	e, st := setup(t)
	ctx := context.Background()
	a, _, _ := st.Create(ctx, suppliers.CreateRequest{Name: "Supplier A", IdempotencyKey: "a", Actor: "op"})
	b, _, _ := st.Create(ctx, suppliers.CreateRequest{Name: "Supplier B", IdempotencyKey: "b", Actor: "op"})
	if _, _, err := st.Attach(ctx, a.ID, []string{fixtures.ItemBracket}, "op"); err != nil {
		t.Fatal(err)
	}
	rels, _ := st.ItemRelationships(ctx, fixtures.ItemBracket)
	if len(rels) != 1 || !rels[0].Open() || rels[0].Preferred {
		t.Fatalf("attach should open a non-preferred relationship: %+v", rels)
	}
	if err := st.SetRelationship(ctx, a.ID, fixtures.ItemBracket, suppliers.Prefer, "op"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRelationship(ctx, a.ID, fixtures.ItemBracket, suppliers.Prefer, "op"); !errors.Is(err, suppliers.ErrAlreadyPreferred) {
		t.Errorf("prefer twice: %v", err)
	}
	e.Clock.Advance(48 * time.Hour)
	if err := st.SetRelationship(ctx, b.ID, fixtures.ItemBracket, suppliers.Prefer, "op"); err != nil {
		t.Fatal(err)
	}
	rels, _ = st.ItemRelationships(ctx, fixtures.ItemBracket)
	var openPreferred, openA, closed int
	for _, r := range rels {
		switch {
		case r.Open() && r.Preferred:
			openPreferred++
			if r.SupplierID != b.ID {
				t.Errorf("preferred supplier = %d, want B", r.SupplierID)
			}
		case r.Open() && r.SupplierID == a.ID:
			openA++
		case !r.Open():
			closed++
		}
	}
	if openPreferred != 1 || openA != 1 || closed != 2 {
		t.Errorf("open preferred=%d, open A=%d, closed=%d (want 1, 1, 2): %+v", openPreferred, openA, closed, rels)
	}
	if err := st.SetRelationship(ctx, a.ID, fixtures.ItemBracket, suppliers.End, "op"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRelationship(ctx, a.ID, fixtures.ItemBracket, suppliers.End, "op"); !errors.Is(err, suppliers.ErrNoRelationship) {
		t.Errorf("end twice: %v", err)
	}
	if err := st.SetRelationship(ctx, a.ID, "gid://shopify/InventoryItem/404", suppliers.Prefer, "op"); !errors.Is(err, suppliers.ErrUnknownItems) {
		t.Errorf("unknown item: %v", err)
	}
	// Aliases: one name, one supplier.
	if added, err := st.AddAlias(ctx, a.ID, "Supplier A Co., Ltd.", "op"); err != nil || !added {
		t.Fatalf("alias: %v %v", added, err)
	}
	if _, err := st.AddAlias(ctx, b.ID, "SUPPLIER A CO LTD", "op"); !errors.Is(err, suppliers.ErrAliasTaken) {
		t.Errorf("alias of another supplier: %v", err)
	}
	if added, _ := st.AddAlias(ctx, a.ID, "supplier a", "op"); added {
		t.Error("an existing alias was added again")
	}
}
