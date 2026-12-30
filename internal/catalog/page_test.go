package catalog_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
)

func product(n int, title string) catalog.Product {
	return catalog.Product{
		ID: fmt.Sprintf("gid://shopify/Product/%d", 9000+n), Handle: fmt.Sprintf("paging-%d", n), Title: title, Vendor: "Example", Status: "ACTIVE",
		Variants: []catalog.Variant{{
			ID: fmt.Sprintf("gid://shopify/ProductVariant/%d", 9000+n), Title: "Default Title", Position: 1, SKU: ptr(fmt.Sprintf("PAGE-%d", n)), Price: "1.00",
			Options:       []catalog.Option{{Name: "Title", Value: "Default Title"}},
			InventoryItem: catalog.InventoryItem{ID: fmt.Sprintf("gid://shopify/InventoryItem/%d", 9000+n), Tracked: true},
		}},
	}
}

func productPages(t *testing.T, r *catalog.Reader, f catalog.ProductFilter, limit int, between func()) []string {
	t.Helper()
	var ids []string
	var after *catalog.ProductCursor
	for range 50 {
		page, next, err := r.ProductsAfter(context.Background(), f, after, limit)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) > limit {
			t.Fatalf("page of %d, limit %d", len(page), limit)
		}
		for _, p := range page {
			ids = append(ids, p.ID)
		}
		if next == nil {
			return ids
		}
		if between != nil {
			between()
		}
		after = next
	}
	t.Fatal("paging did not end")
	return nil
}

func productIDs(rows []catalog.ProductRow) []string {
	var ids []string
	for _, p := range rows {
		ids = append(ids, p.ID)
	}
	return ids
}

// TestProductsAfter_KeysetMatchesListOrder: keyset pages follow the
// catalog list order (title ignoring case, then product ID, so titles
// that differ only in case are both listed once), with or without a
// filter; a product synced between pages does not shift them; a bad
// limit is refused.
func TestProductsAfter_KeysetMatchesListOrder(t *testing.T) {
	e := harness.New(t)
	ctx := context.Background()
	e.Shop.Update(func(s *catalog.Snapshot) {
		s.Products = append(s.Products, product(1, "Paging Bracket"), product(2, "paging bracket"), product(3, "Paging Bracket"), product(4, "Zz Last"))
	})
	e.Sync()
	r := e.Reader()

	for _, f := range []catalog.ProductFilter{{}, {MissingCost: true}} {
		rows, total, err := r.ListProductsFiltered(ctx, f, 1, 1000)
		if err != nil || total != len(rows) || len(rows) < 5 {
			t.Fatalf("%+v: list %d of %d, %v", f, len(rows), total, err)
		}
		want := fmt.Sprint(productIDs(rows))
		for _, limit := range []int{1, 2, 3, catalog.MaxPage} {
			if got := fmt.Sprint(productPages(t, r, f, limit, nil)); got != want {
				t.Errorf("%+v limit %d:\n got %s\nwant %s", f, limit, got, want)
			}
		}
	}

	rows, _, _ := r.ListProducts(ctx, 1, 1000)
	want := fmt.Sprint(productIDs(rows))
	n := 0
	got := productPages(t, r, catalog.ProductFilter{}, 2, func() {
		n++
		e.Shop.Update(func(s *catalog.Snapshot) { s.Products = append(s.Products, product(100+n, "Aaa first")) })
		e.Sync()
	})
	if fmt.Sprint(got) != want {
		t.Errorf("with products synced between pages:\n got %v\nwant %s", got, want)
	}

	for _, bad := range []int{0, -1, catalog.MaxPage + 1} {
		if _, _, err := r.ProductsAfter(ctx, catalog.ProductFilter{}, nil, bad); !errors.Is(err, catalog.ErrInvalid) {
			t.Errorf("limit %d: %v", bad, err)
		}
	}
}
