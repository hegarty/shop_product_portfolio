package costs

import (
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/extraction"
	"github.com/hegarty/shop_product_portfolio/internal/matching"
)

func v(s string) extraction.Value {
	t := s
	return extraction.Value{Text: &t, Presence: "explicit", Confidence: "high"}
}

func line(kv ...string) map[string]extraction.Value {
	l := map[string]extraction.Value{}
	for _, f := range extraction.LineFields {
		l[f] = extraction.Missing()
	}
	for i := 0; i+1 < len(kv); i += 2 {
		l[kv[i]] = v(kv[i+1])
	}
	return l
}

func field(lv LineView, name string) LineField {
	for _, f := range lv.Fields {
		if f.Name == name {
			return f
		}
	}
	return LineField{}
}

const gid = "gid://shopify/InventoryItem/"

func linesReview() *Review {
	ix := matching.NewIndex([]matching.Item{
		{ID: gid + "1", SKU: "PEG-BK", HistoricalSKUs: []string{"PEG-BK"}, ProductTitle: "Foot Pegs", VariantTitle: "Black", Options: map[string]string{"Color": "Black"}},
		{ID: gid + "2", SKU: "LVR", HistoricalSKUs: []string{"LVR"}, ProductTitle: "Lever", VariantTitle: "Default Title"},
	}, []matching.Mapping{{ID: 9, SupplierID: 4, MatchKey: "part:p9", ItemID: gid + "2", Numerator: 1, Denominator: 2}})
	r := &Review{
		Draft: extraction.Draft{Header: map[string]extraction.Value{"currency": v("USD")}, Lines: []map[string]extraction.Value{
			// 0: matched automatically by its printed SKU; colour and
			// description from the catalog; quantity corrected.
			line("devmoto_sku", "PEG-BK", "quantity", "10", "line_total", "87.00"),
			// 1: saved by a reviewer to a SKU not synced yet.
			line("description", "New grip", "color", "Red", "quantity", "2", "line_total", "10"),
			// 2: nothing saved; printed SKU, no catalog item.
			line("devmoto_sku", "NOT-SYNCED", "description", "Bar end red", "color", "red", "quantity", "1"),
			// 3: nothing saved; a pack, so no default conversion.
			line("description", "Keychains", "quantity", "3", "unit_of_measure", "packs"),
			// 4: excluded.
			line("description", "Sample", "quantity", "1", "line_total", "0"),
			// 5: matched with a conversion entered; the colour tidied.
			line("description", "Lever", "color", "Black", "quantity", "4", "line_total", "10.00"),
		}},
		Changed: map[string]bool{"lines[0].quantity": true},
		Tidied:  map[string]string{"lines[5].color": "Black x4"},
		Resolutions: Resolutions{Lines: map[int]LineChoice{
			0: {Disposition: Matched, ItemID: gid + "1", Num: 1, Den: 1, ConvSource: ConvDefault, Auto: "printed SKU PEG-BK"},
			1: {Disposition: Matched, SKU: "GRP-RD", Num: 1, Den: 1, ConvSource: ConvDefault},
			4: {Disposition: Excluded, Reason: "sample"},
			5: {Disposition: Matched, ItemID: gid + "2", SKU: "LVR", Num: 2, Den: 1},
		}},
		SupplierID: 4,
		index:      ix,
	}
	r.Suggestions = make([]matching.Suggestion, len(r.Draft.Lines))
	for i, l := range r.Draft.Lines {
		r.Suggestions[i] = ix.Suggest(r.SupplierID, LineOf(l))
	}
	return r
}

// TestLines_WhatTheReviewerSees: per line, the SKU and why it is filled,
// automatic and pending matches, the conversion and where it came from
// (entered, approved mapping, default, none for a pack), where each value
// came from, and the unit cost approval would record.
func TestLines_WhatTheReviewerSees(t *testing.T) {
	ls := linesReview().Lines()
	if len(ls) != 6 {
		t.Fatalf("%d lines", len(ls))
	}

	auto := ls[0]
	if !auto.Auto || auto.SKUSource != "matched automatically: printed SKU PEG-BK" || auto.SKU != "PEG-BK" ||
		auto.ItemRef != "PEG-BK" || auto.ItemLabel != "Foot Pegs — Black" || auto.Pending || auto.Resolved == nil {
		t.Errorf("auto: %+v", auto)
	}
	if auto.Conv != "1" || auto.ConvSource != ConvDefault || auto.Preview != "8.7000" {
		t.Errorf("auto conversion/preview: %q %q %q", auto.Conv, auto.ConvSource, auto.Preview)
	}
	if f := field(auto, "description"); f.Shown != "Foot Pegs — Black" || f.Source != "catalog" {
		t.Errorf("catalog description: %+v", f)
	}
	if f := field(auto, "color"); f.Shown != "Black" || f.Source != "catalog" {
		t.Errorf("catalog color: %+v", f)
	}
	if f := field(auto, "quantity"); f.Shown != "10" || f.Source != "corrected" {
		t.Errorf("corrected: %+v", f)
	}
	if f := field(auto, "unit_price"); f.Shown != "" || f.Source != "" {
		t.Errorf("missing: %+v", f)
	}
	if auto.Summary != "PEG-BK" {
		t.Errorf("summary: %q", auto.Summary)
	}

	pending := ls[1]
	if !pending.Pending || pending.ItemRef != "GRP-RD" || pending.SKU != "GRP-RD" || pending.Auto || pending.Preview != "5.0000" {
		t.Errorf("pending: %+v", pending)
	}
	if pending.Summary != "New grip · Red" {
		t.Errorf("summary with colour: %q", pending.Summary)
	}

	printed := ls[2]
	if printed.Resolved != nil || printed.SKU != "NOT-SYNCED" || printed.SKUSource != "printed on the invoice" ||
		printed.Disposition != Matched || printed.Conv != "1" || printed.ConvSource != ConvDefault || printed.Preview != "" {
		t.Errorf("unsaved printed SKU: %+v", printed)
	}
	if printed.Summary != "NOT-SYNCED · Bar end red" {
		t.Errorf("summary, colour in the description: %q", printed.Summary)
	}

	if pack := ls[3]; pack.Conv != "" || pack.ConvSource != "" {
		t.Errorf("pack: conversion %q %q, want none", pack.Conv, pack.ConvSource)
	}

	ex := ls[4]
	if ex.Disposition != Excluded || ex.Conv != "" || ex.SKU != "" || ex.Preview != "" {
		t.Errorf("excluded: %+v", ex)
	}

	entered := ls[5]
	if entered.Conv != "2" || entered.ConvSource != "" || entered.ItemLabel != "Lever" || entered.Preview != "1.2500" {
		t.Errorf("entered: %+v", entered)
	}
	if f := field(entered, "color"); f.Source != "printed as “Black x4”, quantity removed" {
		t.Errorf("tidied: %+v", f)
	}
}

// TestLines_PreselectionAndMapping: an unsaved line the ladder preselects
// by this supplier's mapping takes the mapping's item and conversion; a
// saved match with no conversion uses the supplier's last approved one.
func TestLines_PreselectionAndMapping(t *testing.T) {
	r := linesReview()
	r.Draft.Lines = []map[string]extraction.Value{line("supplier_part_no", "P9", "quantity", "1")}
	r.Resolutions.Lines = map[int]LineChoice{}
	r.Suggestions = []matching.Suggestion{r.index.Suggest(4, LineOf(r.Draft.Lines[0]))}
	if r.Suggestions[0].Preselected == nil {
		t.Fatalf("fixture: mapping not preselected: %+v", r.Suggestions[0])
	}
	l := r.Lines()[0]
	if l.SKU != "LVR" || l.SKUSource != "from your approved match for this supplier" || l.Conv != "1/2" ||
		l.ConvSource != "from your approved match" || l.ItemRef != "LVR" {
		t.Errorf("preselected by mapping: %+v", l)
	}

	r.Resolutions.Lines = map[int]LineChoice{0: {Disposition: Matched, ItemID: gid + "2"}}
	if l := r.Lines()[0]; l.Conv != "1/2" || l.ConvSource != ConvInherited {
		t.Errorf("saved without a conversion: %q %q, want the mapping's", l.Conv, l.ConvSource)
	}
}

// TestLines_PreviewNeedsARate: a line priced in another currency has no
// preview until the exchange rate is entered.
func TestLines_PreviewNeedsARate(t *testing.T) {
	r := linesReview()
	r.Draft.Header["currency"] = v("EUR")
	if p := r.Lines()[0].Preview; p != "needs an exchange rate" {
		t.Errorf("no rate: %q", p)
	}
	r.Resolutions.Terms.FXRate = "1.10"
	if p := r.Lines()[0].Preview; p != "9.5700" {
		t.Errorf("with rate: %q", p)
	}
}

func TestBlockedError_CountsBlocking(t *testing.T) {
	e := &BlockedError{Checks: []extraction.Check{{Severity: extraction.Blocking}, {Severity: extraction.Warning}, {Severity: extraction.Blocking}}}
	if e.Blocking() != 2 {
		t.Errorf("%d", e.Blocking())
	}
}

func TestConversion_Input(t *testing.T) {
	for c, want := range map[Conversion]string{{1, 1}: "1", {10, 1}: "10", {1, 2}: "1/2"} {
		if got := c.Input(); got != want {
			t.Errorf("%v: %q, want %q", c, got, want)
		}
	}
}
