// Package matching suggests which inventory item an invoice line is
// (docs/adr/0010-invoice-approval-and-costs.md, "Matching ladder"). It is
// deterministic and pure: the same catalog, mappings and line always give
// the same suggestion. It only suggests; a reviewer confirms every match,
// and a conflict it finds blocks approval.
package matching

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/hegarty/shop_product_portfolio/internal/skuguide"
)

// Rungs, in order.
const (
	RungSKU     = 1 // printed DevMoto SKU equals a current or historical SKU
	RungMapping = 2 // an approved supplier SKU mapping
	RungText    = 3 // description and attributes against catalog text
)

// Match methods recorded on an approved line.
const (
	MethodSKU     = "sku"
	MethodMapping = "mapping"
	MethodManual  = "manual"
)

// Item is one catalog inventory item as matching sees it.
type Item struct {
	ID             string
	SKU            string   // current; "" when blank
	HistoricalSKUs []string // every SKU it has had, current included
	ProductTitle   string
	VariantTitle   string
	Options        map[string]string // option name → value, as Shopify reports
	Removed        bool
}

// Mapping is a live (not retired) supplier SKU mapping.
type Mapping struct {
	ID          int64
	SupplierID  int64
	MatchKey    string // "part:<key>" or "desc:<key>"
	Signature   string
	ItemID      string
	Numerator   int
	Denominator int
}

// Line is the part of a draft line matching reads.
type Line struct {
	PartNo, SKU, Description, Color, Fitment, Size string
}

// Candidate is one suggested item.
type Candidate struct {
	ItemID      string
	Rung        int
	Method      string
	Score       int    // rung 3 only: shared tokens
	Numerator   int    // from a mapping; 0 when none
	Denominator int    // from a mapping; 0 when none
	MappingID   int64  // rung 2
	Reason      string // why it is a candidate, for the reviewer
}

// Suggestion is the ladder's answer for one line.
type Suggestion struct {
	Candidates  []Candidate
	Preselected *Candidate // nil when nothing may be preselected
	Conflicts   []string   // facts that contradict the preselected or printed match
}

// Index is the catalog and one supplier's mappings, ready to match against.
type Index struct {
	items    map[string]Item
	order    []string            // item IDs, stable
	bySKUKey map[string][]string // comparison key → item IDs (current or historical)
	mappings map[string]Mapping  // supplier|match key|signature → mapping
}

// NewIndex builds an index. Mappings of every supplier may be passed; each
// lookup is scoped to one supplier.
func NewIndex(items []Item, mappings []Mapping) *Index {
	ix := &Index{items: map[string]Item{}, bySKUKey: map[string][]string{}, mappings: map[string]Mapping{}}
	for _, it := range items {
		ix.items[it.ID] = it
		ix.order = append(ix.order, it.ID)
		seen := map[string]bool{}
		for _, s := range append([]string{it.SKU}, it.HistoricalSKUs...) {
			if k := skuguide.Key(s); k != "" && !seen[k] {
				seen[k] = true
				ix.bySKUKey[k] = append(ix.bySKUKey[k], it.ID)
			}
		}
	}
	sort.Strings(ix.order)
	for _, m := range mappings {
		ix.mappings[mapKey(m.SupplierID, m.MatchKey, m.Signature)] = m
	}
	return ix
}

func mapKey(supplier int64, key, sig string) string {
	return fmt.Sprintf("%d|%s|%s", supplier, key, sig)
}

// Item returns an indexed item.
func (ix *Index) Item(id string) (Item, bool) {
	it, ok := ix.items[id]
	return it, ok
}

// Items returns every indexed item, ordered by product title, variant
// title and ID.
func (ix *Index) Items() []Item {
	out := make([]Item, 0, len(ix.order))
	for _, id := range ix.order {
		out = append(out, ix.items[id])
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.ProductTitle != b.ProductTitle {
			return strings.ToLower(a.ProductTitle) < strings.ToLower(b.ProductTitle)
		}
		return a.VariantTitle < b.VariantTitle
	})
	return out
}

// ByCurrentSKU returns the active items whose current SKU has this
// comparison key (what a reviewer types to pick an item).
func (ix *Index) ByCurrentSKU(sku string) []string {
	var out []string
	for _, id := range ix.bySKUKey[skuguide.Key(sku)] {
		if it := ix.items[id]; skuguide.Key(it.SKU) == skuguide.Key(sku) && !it.Removed {
			out = append(out, id)
		}
	}
	return out
}

// BySKU returns the items whose current or historical SKU has this
// comparison key.
func (ix *Index) BySKU(sku string) []string { return ix.bySKUKey[skuguide.Key(sku)] }

// MatchKey is the mapping key of a line: its supplier part number when
// printed, otherwise its description. "" when it has neither.
func MatchKey(l Line) string {
	if k := strings.ReplaceAll(Key(l.PartNo), " ", ""); k != "" {
		// Part numbers compare without any separators: "P-9", "P 9" and
		// "p9" are one part.
		return "part:" + k
	}
	if k := Key(l.Description); k != "" {
		return "desc:" + k
	}
	return ""
}

// Signature distinguishes variants a supplier sells under one part number:
// the line's colour, normalised. "" when none is printed.
func Signature(l Line) string {
	if c := ColorCode(l.Color); c != "" {
		return "color=" + c
	}
	return ""
}

// Mapping returns the live mapping for a line from this supplier.
func (ix *Index) Mapping(supplierID int64, l Line) (Mapping, bool) {
	k := MatchKey(l)
	if k == "" || supplierID == 0 {
		return Mapping{}, false
	}
	m, ok := ix.mappings[mapKey(supplierID, k, Signature(l))]
	return m, ok
}

// ItemMapping returns this supplier's newest live mapping to an item, so a
// line matched to that item can inherit the conversion last approved for it.
func (ix *Index) ItemMapping(supplierID int64, itemID string) (Mapping, bool) {
	var best Mapping
	found := false
	for _, m := range ix.mappings {
		if m.SupplierID == supplierID && m.ItemID == itemID && supplierID != 0 && (!found || m.ID > best.ID) {
			best, found = m, true
		}
	}
	return best, found
}

// Suggest runs the ladder for one line. supplierID 0 means the supplier is
// not resolved yet (no mapping lookup).
func (ix *Index) Suggest(supplierID int64, l Line) Suggestion {
	var s Suggestion
	// Rung 1: printed SKU.
	var skuItem string
	if l.SKU != "" {
		ids := ix.BySKU(l.SKU)
		for _, id := range ids {
			it := ix.items[id]
			s.Candidates = append(s.Candidates, Candidate{ItemID: id, Rung: RungSKU, Method: MethodSKU,
				Reason: fmt.Sprintf("printed SKU %s is %s", strings.TrimSpace(l.SKU), skuWord(it, l.SKU))})
		}
		switch {
		case len(ids) == 1 && ix.items[ids[0]].Removed:
			s.Conflicts = append(s.Conflicts, fmt.Sprintf("printed SKU %s belongs to an item removed upstream", l.SKU))
		case len(ids) == 1:
			skuItem = ids[0]
		case len(ids) > 1:
			s.Conflicts = append(s.Conflicts, fmt.Sprintf("printed SKU %s has belonged to %d items", l.SKU, len(ids)))
		}
	}
	// Rung 2: approved mapping.
	if m, ok := ix.Mapping(supplierID, l); ok {
		c := Candidate{ItemID: m.ItemID, Rung: RungMapping, Method: MethodMapping, Numerator: m.Numerator, Denominator: m.Denominator,
			MappingID: m.ID, Reason: fmt.Sprintf("approved mapping for this supplier's %s", strings.TrimPrefix(strings.TrimPrefix(m.MatchKey, "part:"), "desc:"))}
		switch {
		case skuItem != "" && m.ItemID != skuItem:
			s.Conflicts = append(s.Conflicts, "the printed SKU and this supplier's approved mapping name different items")
			s.Candidates = append(s.Candidates, c)
			return s
		case skuItem == m.ItemID:
			// Same item on both rungs: carry the conversion onto the SKU candidate.
			for i := range s.Candidates {
				if s.Candidates[i].ItemID == m.ItemID {
					s.Candidates[i].Numerator, s.Candidates[i].Denominator, s.Candidates[i].MappingID = m.Numerator, m.Denominator, m.ID
				}
			}
		default:
			s.Candidates = append(s.Candidates, c)
			if skuItem == "" && len(s.Conflicts) == 0 {
				skuItem = m.ItemID
			}
		}
	}
	if skuItem != "" {
		s.Conflicts = append(s.Conflicts, ix.Conflicts(skuItem, l)...)
		if len(s.Conflicts) == 0 {
			for i := range s.Candidates {
				if s.Candidates[i].ItemID == skuItem {
					c := s.Candidates[i]
					s.Preselected = &c
					break
				}
			}
		}
		return s
	}
	// Rung 3: text candidates, never preselected.
	if len(s.Candidates) == 0 {
		s.Candidates = ix.text(l)
	}
	return s
}

func skuWord(it Item, printed string) string {
	if skuguide.Key(it.SKU) == skuguide.Key(printed) {
		return "this item's SKU"
	}
	return "a former SKU of this item"
}

// Conflicts lists attributes of the line that contradict an item: a
// printed colour that the item's colour option or SKU colour code
// disagrees with, a removed item, or a printed SKU naming another item.
func (ix *Index) Conflicts(itemID string, l Line) []string {
	it, ok := ix.items[itemID]
	if !ok {
		return []string{"the item is not in the catalog"}
	}
	var out []string
	if it.Removed {
		out = append(out, "the item has been removed upstream")
	}
	if l.SKU != "" {
		if ids := ix.BySKU(l.SKU); len(ids) > 0 && !slices.Contains(ids, itemID) {
			out = append(out, fmt.Sprintf("printed SKU %s belongs to a different item", l.SKU))
		}
	}
	if lc := ColorCode(l.Color); lc != "" {
		if ic := itemColors(it); len(ic) > 0 && !slices.Contains(ic, lc) {
			out = append(out, fmt.Sprintf("printed colour %q does not match the item (%s)", l.Color, strings.Join(ic, ", ")))
		}
	}
	return out
}

// itemColors are the colour codes an item carries: its colour option and
// any colour code segment of its SKU.
func itemColors(it Item) []string {
	var out []string
	for name, v := range it.Options {
		if n := strings.ToLower(name); n == "color" || n == "colour" {
			if c := ColorCode(v); c != "" {
				out = append(out, c)
			}
		}
	}
	for _, seg := range strings.Split(skuguide.Key(it.SKU), "-") {
		if _, ok := codeColors[seg]; ok && !slices.Contains(out, seg) {
			out = append(out, seg)
		}
	}
	sort.Strings(out)
	return out
}

// Colour words and the guideline's colour codes (skuguide §5/§12 BK, SV,
// BB, PK). Other colours normalise to their lower-case word.
var colorWords = map[string]string{
	"black": "BK", "blk": "BK", "bk": "BK", "silver": "SV", "sv": "SV", "slv": "SV",
	"burnt blue": "BB", "burnt-blue": "BB", "bb": "BB", "pink": "PK", "pk": "PK",
}

var codeColors = map[string]bool{"BK": true, "SV": true, "BB": true, "PK": true}

// ColorCode normalises a printed colour: a guideline code when one fits,
// otherwise the lower-cased word(s). "" when empty.
func ColorCode(s string) string {
	t := strings.ToLower(strings.Join(strings.Fields(s), " "))
	if t == "" {
		return ""
	}
	if c, ok := colorWords[t]; ok {
		return c
	}
	return t
}

// Key folds case, punctuation and whitespace: the comparison form for part
// numbers, descriptions and invoice numbers.
func Key(s string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
		default:
			space = true
		}
	}
	return b.String()
}

// companySuffixes are trailing legal-form words dropped from alias keys.
var companySuffixes = [][]string{
	{"company", "limited"}, {"co", "ltd"}, {"co", "limited"}, {"company", "ltd"}, {"ltd"}, {"limited"},
	{"inc"}, {"llc"}, {"corp"}, {"corporation"}, {"firm"},
}

// AliasKey is the comparison form of a supplier name: Key, with one
// trailing legal form ("Co., Ltd.", "Company Limited", …) dropped.
func AliasKey(name string) string {
	words := strings.Fields(Key(name))
	for _, suf := range companySuffixes {
		if len(words) > len(suf) && slices.Equal(words[len(words)-len(suf):], suf) {
			words = words[:len(words)-len(suf)]
			break
		}
	}
	return strings.Join(words, " ")
}

// text is rung 3: catalog items sharing words with the line's description,
// colour, fitment and size, best first. At most five; ties by item ID.
func (ix *Index) text(l Line) []Candidate {
	want := tokens(strings.Join([]string{l.Description, l.Fitment, l.Size}, " "))
	color := ColorCode(l.Color)
	if len(want) == 0 {
		return nil
	}
	var out []Candidate
	for _, id := range ix.order {
		it := ix.items[id]
		if it.Removed {
			continue
		}
		have := tokens(strings.Join([]string{it.ProductTitle, it.VariantTitle, strings.ReplaceAll(it.SKU, "-", " ")}, " "))
		score := 0
		for t := range want {
			if have[t] {
				score++
			}
		}
		if score == 0 {
			continue
		}
		if color != "" && slices.Contains(itemColors(it), color) {
			score++
		}
		out = append(out, Candidate{ItemID: id, Rung: RungText, Method: MethodManual, Score: score,
			Reason: fmt.Sprintf("%d word(s) in common with the catalog title", score)})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	if len(out) > 5 {
		out = out[:5]
	}
	return out
}

func tokens(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(Key(s)) {
		if len(w) >= 3 && !stop[w] {
			out[w] = true
		}
	}
	return out
}

var stop = map[string]bool{"the": true, "and": true, "for": true, "with": true, "pcs": true, "set": true, "default": true, "title": true}
