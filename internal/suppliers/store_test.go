package suppliers_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"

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
