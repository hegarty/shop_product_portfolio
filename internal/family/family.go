// Package family groups variants into items ("SKU families", ADR 0011):
// everything sold as the same thing in different fitments, colours,
// materials, revisions, sizes or pack quantities. Pegs for the Ultra Bee
// in black and pegs for the Light Bee X in silver are one item, even when
// they are separate Shopify products.
//
// The grouping reads the SKU's structure as the guideline defines it
// (namespace, category, models, item, attributes, pack, kit), so only SKUs
// built that way can be grouped. Legacy, protected (sku-, DM-) and blank
// SKUs are reported as not grouped; they are never guessed at.
package family

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hegarty/shop_product_portfolio/internal/skuguide"
)

// Variation tokens distinguish sellable variants of one item rather than
// the item itself (ADR 0011): colours and materials from the guideline's
// abbreviation list, revisions (V<n>), tooth counts (<n>T) and plain
// numbers (sizes such as 318). Anything else after the models names the
// item. Changing this set regroups items, so it needs an ADR amendment.
var variationCodes = []string{"BK", "SV", "BB", "PK", "CF", "ICF", "TI"}

var (
	revisionRe = regexp.MustCompile(`^V\d+$`)
	teethRe    = regexp.MustCompile(`^\d+T$`)
	numberRe   = regexp.MustCompile(`^\d+$`)
	packRe     = regexp.MustCompile(`^(\d+)PK$`)
	tokenRe    = regexp.MustCompile(`^[A-Z0-9]+$`)
)

// Parts is a SKU read as the guideline builds it.
type Parts struct {
	Key        string // the item: [namespace-]category[-item tokens]
	Namespace  string
	Category   string
	Models     []string
	Item       []string
	Attributes []string // variation attributes, in SKU order
	PackQty    int      // 0 = single unit (1PK is read as single, D3)
	Kit        bool
}

// IsVariation reports whether a token distinguishes variants (see
// variationCodes).
func IsVariation(tok string) bool {
	return slices.Contains(variationCodes, tok) || revisionRe.MatchString(tok) || teethRe.MatchString(tok) || numberRe.MatchString(tok)
}

func isCode(list []skuguide.Code, c string) bool {
	return slices.ContainsFunc(list, func(x skuguide.Code) bool { return x.Code == c })
}

// Parse reads a SKU. ok is false when the SKU is not built to the
// guideline's structure (blank, protected, legacy, lower case, or an
// unknown category), so it cannot be grouped.
func Parse(sku string) (Parts, bool) {
	var p Parts
	if sku == "" || sku != strings.TrimSpace(sku) || skuguide.CheckNotProtected(sku) != "" {
		return p, false
	}
	toks := strings.Split(sku, "-")
	for _, t := range toks {
		if !tokenRe.MatchString(t) {
			return p, false
		}
	}
	if isCode(skuguide.VendorNamespaces, toks[0]) {
		p.Namespace, toks = toks[0], toks[1:]
	}
	if len(toks) == 0 || !isCode(skuguide.Categories, toks[0]) {
		return p, false
	}
	p.Category, toks = toks[0], toks[1:]
	for len(toks) > 0 && isCode(skuguide.Models, toks[0]) {
		p.Models, toks = append(p.Models, toks[0]), toks[1:]
	}
	if n := len(toks); n > 0 && toks[n-1] == "KIT" {
		p.Kit, toks = true, toks[:n-1]
	}
	if n := len(toks); n > 0 {
		if m := packRe.FindStringSubmatch(toks[n-1]); m != nil {
			q, _ := strconv.Atoi(m[1])
			if q > 1 {
				p.PackQty = q
			}
			toks = toks[:n-1]
		}
	}
	for _, t := range toks {
		if IsVariation(t) {
			p.Attributes = append(p.Attributes, t)
		} else {
			p.Item = append(p.Item, t)
		}
	}
	key := []string{}
	if p.Namespace != "" {
		key = append(key, p.Namespace)
	}
	key = append(key, p.Category)
	p.Key = strings.Join(append(key, p.Item...), "-")
	return p, true
}

// ValidKey reports whether s could be an item key (used for URLs).
func ValidKey(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	p, ok := Parse(s)
	return ok && p.Key == s
}

func meaning(list []skuguide.Code, c string) string {
	for _, x := range list {
		if x.Code == c {
			return x.Meaning
		}
	}
	return c
}

// Name is a readable name for an item key: the category, then each item
// token spelled out where the guideline lists it (PEG-BKT → "Foot pegs ·
// Bracket").
func Name(key string) string {
	p, ok := Parse(key)
	if !ok {
		return key
	}
	parts := []string{}
	if p.Namespace != "" {
		parts = append(parts, meaning(skuguide.VendorNamespaces, p.Namespace))
	}
	parts = append(parts, meaning(skuguide.Categories, p.Category))
	for _, t := range p.Item {
		parts = append(parts, meaning(skuguide.Abbreviations, t))
	}
	return strings.Join(parts, " · ")
}

// Fitment spells out the models ("Surron Ultra Bee, Talaria XXX"), or
// "Universal" when there are none.
func (p Parts) Fitment() string {
	if len(p.Models) == 0 {
		return "Universal"
	}
	out := make([]string, len(p.Models))
	for i, m := range p.Models {
		out[i] = meaning(skuguide.Models, m)
	}
	return strings.Join(out, ", ")
}

// Variation spells out the attributes, pack and kit ("Black · 2-pack").
func (p Parts) Variation() string {
	var out []string
	for _, a := range p.Attributes {
		out = append(out, meaning(skuguide.Abbreviations, a))
	}
	if p.PackQty > 1 {
		out = append(out, strconv.Itoa(p.PackQty)+"-pack")
	}
	if p.Kit {
		out = append(out, "kit")
	}
	if len(out) == 0 {
		return "—"
	}
	return strings.Join(out, " · ")
}
