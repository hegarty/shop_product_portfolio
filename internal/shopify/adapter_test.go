package shopify_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/shopify"
	"github.com/hegarty/shop_product_portfolio/internal/shopify/shopifyfake"
)

func TestQueries_AreReadOnly(t *testing.T) {
	for _, q := range shopify.Queries {
		if !shopify.IsReadOnly(q) {
			t.Errorf("declared document is not read-only:\n%s", q)
		}
	}
	for _, bad := range []string{
		`mutation { productUpdate(input: {}) { userErrors { message } } }`,
		"  # leading comment\nmutation M { x }",
		`query Q { a } mutation M { b }`,
		`subscription S { x }`,
		`{ a } mutation { b }`,
	} {
		if shopify.IsReadOnly(bad) {
			t.Errorf("accepted a mutating document: %q", bad)
		}
	}
	if !shopify.IsReadOnly(`query Q { products(query: "title:mutation") { nodes { id } } }`) {
		t.Error("the word inside a string argument is not an operation")
	}
}

type recorder struct {
	n    int
	base http.RoundTripper
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	r.n++
	return r.base.RoundTrip(req)
}

// TestAdapter_NeverMutates: Query refuses a mutation before any request is
// sent, and a full fetch against the fake sends only declared queries.
func TestAdapter_NeverMutates(t *testing.T) {
	fake := shopifyfake.New(fixtures.Catalog())
	defer fake.Close()
	rec := &recorder{base: fake.Client().Transport}
	c, err := shopify.NewWithEndpoint(fake.GraphQLURL(), shopifyfake.Token, &http.Client{Transport: rec})
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := c.Query(context.Background(), `mutation { inventoryAdjustQuantities(input: {}) { userErrors { message } } }`, nil, &out); !errors.Is(err, shopify.ErrNotReadOnly) {
		t.Fatalf("mutation not refused: %v", err)
	}
	if rec.n != 0 {
		t.Fatalf("a refused mutation still reached the network (%d requests)", rec.n)
	}
	snap, err := (&shopify.Source{Client: c}).Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Products) != 8+fixtures.FillerCount || snap.ShopCurrency != "USD" {
		t.Fatalf("fetched %d products, %q", len(snap.Products), snap.ShopCurrency)
	}
	declared := map[string]bool{}
	for _, q := range shopify.Queries {
		declared[q] = true
	}
	for _, q := range fake.Requests() {
		if !declared[q] {
			t.Errorf("undeclared document sent: %s", q)
		}
	}
	if v := fake.Violations(); len(v) != 0 {
		t.Fatalf("violations: %v", v)
	}
}

func TestScopes_RequireReadsAndRejectWrites(t *testing.T) {
	if err := shopify.CheckScopes("read_products,read_inventory,read_locations"); err != nil {
		t.Fatal(err)
	}
	if err := shopify.CheckScopes("read_products,read_inventory"); err == nil || !strings.Contains(err.Error(), "read_locations") {
		t.Fatalf("missing scope: %v", err)
	}
	if err := shopify.CheckScopes("read_products,read_inventory,read_locations,write_products"); err == nil || !strings.Contains(err.Error(), "write_products") {
		t.Fatalf("write scope must be refused: %v", err)
	}
	fake := shopifyfake.New(fixtures.Catalog())
	defer fake.Close()
	fake.GrantedScopes = "read_products,read_inventory,read_locations,write_inventory"
	if _, err := shopify.ExchangeAt(context.Background(), fake.TokenURL(), "id", "secret", fake.Client()); err == nil {
		t.Fatal("token exchange must fail when the app holds a write scope")
	}
	fake.GrantedScopes = "read_products,read_inventory,read_locations"
	tok, err := shopify.ExchangeAt(context.Background(), fake.TokenURL(), "id", "secret", fake.Client())
	if err != nil || tok != shopifyfake.Token {
		t.Fatalf("exchange: %v", err)
	}
}
