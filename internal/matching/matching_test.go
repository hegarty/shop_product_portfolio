package matching_test

import (
	"strings"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/matching"
)

func index(mappings ...matching.Mapping) *matching.Index {
	return matching.NewIndex([]matching.Item{
		{ID: "peg-bk", SKU: "PEG-UB-BK", HistoricalSKUs: []string{"PEG-UB-BK", "PEG-OLD-BK"}, ProductTitle: "Ultra Bee Foot Pegs", VariantTitle: "Black",
			Options: map[string]string{"Color": "Black"}},
		{ID: "peg-sv", SKU: "PEG-UB-SV", HistoricalSKUs: []string{"PEG-UB-SV"}, ProductTitle: "Ultra Bee Foot Pegs", VariantTitle: "Silver",
			Options: map[string]string{"Color": "Silver"}},
		{ID: "lever", SKU: "BRK-UB-LVR-BK", HistoricalSKUs: []string{"BRK-UB-LVR-BK"}, ProductTitle: "Brake Lever", VariantTitle: "Default Title"},
		{ID: "gone", SKU: "OLD-1", HistoricalSKUs: []string{"OLD-1"}, ProductTitle: "Discontinued Lever", Removed: true},
		{ID: "reuse-a", SKU: "NEW-A", HistoricalSKUs: []string{"NEW-A", "DUP-1"}, ProductTitle: "A"},
		{ID: "reuse-b", SKU: "NEW-B", HistoricalSKUs: []string{"NEW-B", "DUP-1"}, ProductTitle: "B"},
	}, mappings)
}

// TestLadder_RungsConflictsAndAmbiguity: rung 1 preselects an exact
// current or historical SKU unless an attribute contradicts it; rung 2
// preselects an approved mapping with its conversion; a mapping naming a
// different item than the printed SKU is a conflict; ambiguous and
// removed matches are never preselected; rung 3 only lists candidates.
func TestLadder_RungsConflictsAndAmbiguity(t *testing.T) {
	ix := index(matching.Mapping{ID: 7, SupplierID: 1, MatchKey: "part:p9", Signature: "color=BK", ItemID: "peg-bk", Numerator: 1, Denominator: 2})
	cases := []struct {
		name        string
		supplier    int64
		line        matching.Line
		preselected string
		method      string
		conflict    string
	}{
		{"exact SKU", 0, matching.Line{SKU: " peg-ub-bk ", Color: "black"}, "peg-bk", matching.MethodSKU, ""},
		{"historical SKU", 0, matching.Line{SKU: "PEG-OLD-BK"}, "peg-bk", matching.MethodSKU, ""},
		{"SKU contradicted by colour", 0, matching.Line{SKU: "PEG-UB-SV", Color: "Black"}, "", "", "printed colour"},
		{"SKU colour code contradicted", 0, matching.Line{SKU: "BRK-UB-LVR-BK", Color: "silver"}, "", "", "printed colour"},
		{"SKU of a removed item", 0, matching.Line{SKU: "OLD-1"}, "", "", "removed"},
		{"SKU reused by two items", 0, matching.Line{SKU: "DUP-1"}, "", "", "2 items"},
		{"mapping", 1, matching.Line{PartNo: "P-9", Color: "BLK"}, "peg-bk", matching.MethodMapping, ""},
		{"mapping scoped to supplier", 2, matching.Line{PartNo: "P-9", Color: "BLK", Description: "foot pegs"}, "", "", ""},
		{"mapping scoped to signature", 1, matching.Line{PartNo: "P-9", Color: "silver", Description: "foot pegs"}, "", "", ""},
		{"mapping contradicts printed SKU", 1, matching.Line{PartNo: "P-9", Color: "BLK", SKU: "BRK-UB-LVR-BK"}, "", "", "different items"},
		{"text only", 0, matching.Line{Description: "foot pegs silver"}, "", "", ""},
	}
	for _, c := range cases {
		s := ix.Suggest(c.supplier, c.line)
		got := ""
		if s.Preselected != nil {
			got = s.Preselected.ItemID
			if s.Preselected.Method != c.method {
				t.Errorf("%s: method %s, want %s", c.name, s.Preselected.Method, c.method)
			}
		}
		if got != c.preselected {
			t.Errorf("%s: preselected %q, want %q (%+v)", c.name, got, c.preselected, s)
		}
		if joined := strings.Join(s.Conflicts, "; "); (c.conflict == "") != (joined == "") || !strings.Contains(joined, c.conflict) {
			t.Errorf("%s: conflicts %q, want %q", c.name, joined, c.conflict)
		}
	}
	if s := ix.Suggest(1, matching.Line{PartNo: "p9", Color: "black"}); s.Preselected == nil || s.Preselected.Numerator != 1 || s.Preselected.Denominator != 2 {
		t.Errorf("mapping conversion not carried: %+v", s)
	}
	if s := ix.Suggest(1, matching.Line{SKU: "PEG-UB-BK", PartNo: "P 9", Color: "black"}); s.Preselected == nil || s.Preselected.Method != matching.MethodSKU || s.Preselected.Numerator != 1 || s.Preselected.Denominator != 2 {
		t.Errorf("SKU and mapping agreeing should keep the mapped conversion: %+v", s)
	}
	s := ix.Suggest(0, matching.Line{Description: "foot pegs", Color: "silver"})
	if len(s.Candidates) < 2 || s.Candidates[0].ItemID != "peg-sv" || s.Candidates[0].Rung != matching.RungText {
		t.Errorf("text candidates should rank the colour match first: %+v", s.Candidates)
	}
	for _, c := range s.Candidates {
		if c.ItemID == "gone" {
			t.Error("a removed item offered as a text candidate")
		}
	}
}

func TestKeys(t *testing.T) {
	for in, want := range map[string]string{
		"Example Alloy Parts Co., Ltd.": "example alloy parts", "EXAMPLE ALLOY PARTS CO LTD": "example alloy parts",
		"Example Wheel Works Company Limited": "example wheel works", "Example Trading Firm": "example trading",
		"  Ltd ": "ltd", "Example Hardware Inc.": "example hardware",
	} {
		if got := matching.AliasKey(in); got != want {
			t.Errorf("AliasKey(%q) = %q, want %q", in, got, want)
		}
	}
	if matching.Key("INV-2026/0417") != matching.Key("inv 2026 0417") {
		t.Error("invoice number keys differ by punctuation only")
	}
	for in, want := range map[string]string{"Black": "BK", " SILVER ": "SV", "blk": "BK", "Burnt Blue": "BB", "Gold": "gold", "": ""} {
		if got := matching.ColorCode(in); got != want {
			t.Errorf("ColorCode(%q) = %q, want %q", in, got, want)
		}
	}
	if k := matching.MatchKey(matching.Line{PartNo: "", Description: "Wheelset 18/16"}); k != "desc:wheelset 18 16" {
		t.Errorf("description key %q", k)
	}
}
