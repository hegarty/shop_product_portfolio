package family

import (
	"reflect"
	"testing"
)

// TestParse_GroupsByCategoryAndItemNotVariation (ADR 0011): fitment,
// colour/material, revision, size, pack and kit are variations of one
// item; the category plus the remaining tokens name the item. SKUs not
// built to the guideline are not grouped.
func TestParse_GroupsByCategoryAndItemNotVariation(t *testing.T) {
	cases := []struct {
		sku, key, fitment, variation string
	}{
		{"PEG-UB-BK", "PEG", "Surron Ultra Bee", "Black"},
		{"PEG-LBX-SV", "PEG", "Surron Light Bee X", "Silver"},
		{"PEG-XXX-TI-2PK", "PEG", "Talaria XXX", "Titanium · 2-pack"},
		{"PEG-UB-BKT-BK", "PEG-BKT", "Surron Ultra Bee", "Black"},
		{"BRK-UB-CAL-BKT-SV", "BRK-CAL-BKT", "Surron Ultra Bee", "Silver"},
		{"SPR-UB-58T", "SPR", "Surron Ultra Bee", "58 teeth"},
		{"HBR-318-BK", "HBR", "Universal", "31.8 mm clamp diameter · Black"},
		{"MXW-SHL-UB-SV-1PK", "MXW-SHL", "Surron Ultra Bee", "Silver"},
		{"HDW-UB-TI-BB-KIT", "HDW", "Surron Ultra Bee", "Titanium · Burnt blue · kit"},
		{"BRK-UB-LVR-V3", "BRK-LVR", "Surron Ultra Bee", "Version 3"},
	}
	for _, c := range cases {
		p, ok := Parse(c.sku)
		if !ok {
			t.Errorf("%s: not parsed", c.sku)
			continue
		}
		if p.Key != c.key || p.Fitment() != c.fitment || p.Variation() != c.variation {
			t.Errorf("%s: got key %q fitment %q variation %q, want %q %q %q", c.sku, p.Key, p.Fitment(), p.Variation(), c.key, c.fitment, c.variation)
		}
	}
	if p, _ := Parse("PEG-UB-LBX-XXX-BK"); !reflect.DeepEqual(p.Models, []string{"UB", "LBX", "XXX"}) {
		t.Errorf("multiple models: %v", p.Models)
	}
	for _, sku := range []string{"", "UB-TI-BB-KIT", "DM-KEYCH-BK", "sku-7f3a9c", "peg-ub-bk", "PEG--BK", " PEG-UB-BK", "ZZZ-UB-BK", "PEG UB"} {
		if _, ok := Parse(sku); ok {
			t.Errorf("%q should not be grouped", sku)
		}
	}
	if Name("PEG-BKT") != "Foot pegs · Bracket" || Name("MXW-SHL") != "MXWraps · Shift locks" {
		t.Errorf("names: %q, %q", Name("PEG-BKT"), Name("MXW-SHL"))
	}
	for k, want := range map[string]bool{"PEG": true, "BRK-CAL-BKT": true, "PEG-UB": false, "PEG-BK": false, "peg": false, "../x": false} {
		if ValidKey(k) != want {
			t.Errorf("ValidKey(%q) = %v", k, !want)
		}
	}
}
