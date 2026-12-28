package web

import (
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/family"
)

// TestItemTitle_SharedWordsWithoutFitment (ADR 0011 amendment): an item is
// named by the words all its product titles share, the item's fitment
// names left out; one product keeps its title; nothing shared falls back
// to the first title and "+N more".
func TestItemTitle_SharedWordsWithoutFitment(t *testing.T) {
	group := func(skus []string, titles ...string) *itemGroup {
		g := &itemGroup{Name: "Foot pegs"}
		for i, title := range titles {
			p, _ := family.Parse(skus[i])
			g.Variants = append(g.Variants, itemVariant{Parts: p})
			g.Products = append(g.Products, productRef{ID: title, Title: title})
		}
		return g
	}
	cases := []struct {
		g    *itemGroup
		want string
	}{
		{group([]string{"PEG-UB-BK", "PEG-LBX-SV"}, "Ultra Bee Foot Pegs", "Light Bee X Foot Pegs"), "Foot Pegs"},
		{group([]string{"PEG-UB-BK"}, "Ultra Bee Foot Pegs"), "Ultra Bee Foot Pegs"},
		{group([]string{"PEG-UB-BK", "PEG-XXX-BK", "PEG-LBX-BK"}, "Ultra Bee Wide Foot Pegs V2", "Talaria XXX wide foot pegs", "Light Bee X Wide Foot Pegs"), "Wide Foot Pegs"},
		{group([]string{"PEG-UB-BK", "PEG-LBX-SV"}, "Ultra Bee Rests", "Light Bee X Platforms"), "Light Bee X Platforms +1 more"},
	}
	for _, c := range cases {
		if got := itemTitle(c.g); got != c.want {
			t.Errorf("%v: got %q, want %q", c.g.Products, got, c.want)
		}
	}
}
