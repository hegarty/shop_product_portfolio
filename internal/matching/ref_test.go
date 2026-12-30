package matching_test

import (
	"errors"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/matching"
)

// TestLookup_ItemReferences: a reviewer names an item by its current SKU
// (active items only) or id:<n>; none, one or several items are told
// apart by typed errors, and Ref round-trips through Lookup.
func TestLookup_ItemReferences(t *testing.T) {
	const g = "gid://shopify/InventoryItem/"
	ix := matching.NewIndex([]matching.Item{
		{ID: g + "1", SKU: "PEG-UB-BK", ProductTitle: "Foot Pegs", VariantTitle: "Black", Options: map[string]string{"Colour": "Black"}},
		{ID: g + "2", ProductTitle: "Sticker", VariantTitle: "Default Title"},
		{ID: g + "3", SKU: "DUP", ProductTitle: "A"},
		{ID: g + "4", SKU: "DUP", ProductTitle: "B"},
		{ID: g + "5", SKU: "OLD-1", ProductTitle: "Lever", Removed: true},
	}, nil)

	cases := []struct {
		ref, want string
		err       error
	}{
		{" peg-ub-bk ", g + "1", nil},
		{"id:2", g + "2", nil},
		{"id:5", g + "5", nil}, // a removed item is still named by its ID
		{"OLD-1", "", matching.ErrNoSuchSKU},
		{"NOPE", "", matching.ErrNoSuchSKU},
		{"id:99", "", matching.ErrNoSuchItem},
		{"id:abc", "", matching.ErrNoSuchItem},
	}
	for _, c := range cases {
		got, err := ix.Lookup(c.ref)
		if got != c.want || !errors.Is(err, c.err) {
			t.Errorf("Lookup(%q) = %q, %v; want %q, %v", c.ref, got, err, c.want, c.err)
		}
	}
	_, err := ix.Lookup("DUP")
	var amb *matching.AmbiguousSKUError
	if !errors.As(err, &amb) || amb.Items != 2 || err.Error() != `SKU "DUP" names 2 items; use id:<number>` {
		t.Errorf("ambiguous: %v", err)
	}
	if err := matching.ErrNoSuchSKU.Error(); err != "no active item has that SKU" {
		t.Errorf("message: %s", err)
	}

	for _, id := range []string{g + "1", g + "2"} {
		it, _ := ix.Item(id)
		if back, err := ix.Lookup(it.Ref()); back != id || err != nil {
			t.Errorf("Ref %q does not round-trip: %q, %v", it.Ref(), back, err)
		}
	}
	peg, _ := ix.Item(g + "1")
	sticker, _ := ix.Item(g + "2")
	lever, _ := ix.Item(g + "5")
	if peg.Label() != "Foot Pegs — Black" || sticker.Label() != "Sticker" || lever.Label() != "Lever (removed)" {
		t.Errorf("labels: %q %q %q", peg.Label(), sticker.Label(), lever.Label())
	}
	if sticker.Ref() != "id:2" || peg.Color() != "Black" || sticker.Color() != "" {
		t.Errorf("ref %q, colors %q %q", sticker.Ref(), peg.Color(), sticker.Color())
	}
}
