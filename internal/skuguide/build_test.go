package skuguide

import (
	"strings"
	"testing"
)

func has(r Result, sev Severity, rule string) bool {
	for _, i := range r.Issues {
		if i.Severity == sev && i.Rule == rule {
			return true
		}
	}
	return false
}

// TestBuild_GuidelineExamples: the guideline's examples (as corrected in
// v1.3) construct from their parts. Examples are fixtures, not rules: each
// row states which written rule makes it reservable or not.
func TestBuild_GuidelineExamples(t *testing.T) {
	cases := []struct {
		name       string
		in         Input
		want       string
		reservable bool
		gate       string
	}{
		{"§1 caliper bracket", Input{Category: "BRK", Models: []string{"UB"}, Item: []string{"CAL", "BKT"}, Attributes: []string{"SV"}}, "BRK-UB-CAL-BKT-SV", true, ""},
		{"§5 peg bracket", Input{Category: "PEG", Models: []string{"UB"}, Item: []string{"BKT"}, Attributes: []string{"BK"}}, "PEG-UB-BKT-BK", true, ""},
		{"§5 sprocket teeth", Input{Category: "SPR", Attributes: []string{"58T", "BK"}}, "SPR-58T-BK", true, ""},
		{"§5 link", Input{Category: "SUS", Models: []string{"LBX"}, Item: []string{"LNK"}, Attributes: []string{"BK"}}, "SUS-LBX-LNK-BK", true, ""},
		{"§13 ICF side battery lid", Input{Category: "BDY", Models: []string{"LBX"}, Item: []string{"BAT", "SID", "LID"}, Attributes: []string{"ICF"}}, "BDY-LBX-BAT-SID-LID-ICF", true, ""},
		{"§13 kit suffix", Input{Category: "DMT", Item: []string{"318"}, Attributes: []string{"SV", "TI", "BB"}, Kit: true, KitBOMConfirmed: true}, "DMT-318-SV-TI-BB-KIT", true, ""},
		{"§13 vendor kit", Input{Namespace: "MXW", Category: "BRK", Models: []string{"UB"}, Attributes: []string{"BK"}, Kit: true, KitBOMConfirmed: true}, "MXW-BRK-UB-BK-KIT", true, ""},
		{"§1 vendor two-pack", Input{Namespace: "mxw", Category: "shl", Models: []string{"ub"}, Attributes: []string{"sv"}, PackQty: 2}, "MXW-SHL-UB-SV-2PK", true, ""},
		{"§5 handlebar (corrected in v1.2)", Input{Category: "HBR", Item: []string{"V3"}, Attributes: []string{"GLS", "BK"}}, "HBR-V3-GLS-BK", true, ""},
		{"§1 two models in §4 order", Input{Category: "PEG", Models: []string{"LBX", "ER"}, Attributes: []string{"BK"}}, "PEG-LBX-ER-BK", true, ""},
		{"§13 D1 fitment codes in order", Input{Category: "PEG", Models: []string{"YZ", "TUT"}, Attributes: []string{"BK"}}, "PEG-YZ-TUT-BK", true, ""},
		{"§13 D5 whole-bike hardware kit", Input{Category: "HDW", Models: []string{"UB"}, Attributes: []string{"TI", "BB"}, Kit: true, KitBOMConfirmed: true}, "HDW-UB-TI-BB-KIT", true, ""},
		{"D1 RTR bike is RTM", Input{Category: "DMT", Models: []string{"YZ", "TUT", "RTM"}, Item: []string{"318"}, Attributes: []string{"BK"}}, "DMT-YZ-TUT-RTM-318-BK", true, ""},
		{"D1 Talaria family", Input{Category: "BRK", Models: []string{"UB", "TL"}, Item: []string{"RES", "MNT"}, Attributes: []string{"BK"}}, "BRK-UB-TL-RES-MNT-BK", true, ""},
		{"D1 rotor still RTR", Input{Category: "BRK", Models: []string{"UB"}, Item: []string{"RTR"}, Attributes: []string{"TI", "BB"}, PackQty: 12}, "BRK-UB-RTR-TI-BB-12PK", true, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := Build(c.in)
			if r.SKU != c.want {
				t.Fatalf("SKU = %q, want %q", r.SKU, c.want)
			}
			if r.Reservable() != c.reservable {
				t.Fatalf("Reservable = %v, want %v; issues %+v", r.Reservable(), c.reservable, r.Issues)
			}
			if c.gate != "" && !has(r, Gated, c.gate) {
				t.Fatalf("expected gate %s, issues %+v", c.gate, r.Issues)
			}
			if r.Version != Version {
				t.Fatalf("version %q", r.Version)
			}
		})
	}
}

// TestBuild_RejectsWrittenRuleViolations covers each written rule that
// blocks a reservation.
func TestBuild_RejectsWrittenRuleViolations(t *testing.T) {
	cases := []struct {
		name string
		in   Input
		rule string
	}{
		{"missing category", Input{Item: []string{"BKT"}}, "§1"},
		{"KIT as leading category", Input{Category: "KIT", Item: []string{"TI"}}, "§11"},
		{"unknown category", Input{Category: "BKT", Item: []string{"SV"}}, "§3"},
		{"ACC without review", Input{Category: "ACC", Item: []string{"STK"}}, "§3"},
		{"GLS as model", Input{Category: "HBR", Models: []string{"GLS"}, Attributes: []string{"BK"}}, "§4"},
		{"duplicate model", Input{Category: "PEG", Models: []string{"UB", "UB"}, Attributes: []string{"BK"}}, "§4"},
		{"punctuation", Input{Category: "DMT", Item: []string{"31.8"}, Attributes: []string{"BK"}}, "§6"},
		{"filler", Input{Category: "BRK", Item: []string{"ROTOR", "BOLTS"}}, "§6"},
		{"KIT token in attributes", Input{Category: "BRK", Attributes: []string{"BK", "KIT"}}, "§11"},
		{"pack code typed as attribute", Input{Category: "SHL", Attributes: []string{"SV", "2PK"}}, "§5"},
		{"kit without BOM confirmation", Input{Category: "BRK", Attributes: []string{"BK"}, Kit: true}, "§11"},
		{"kit and multipack", Input{Category: "BRK", Attributes: []string{"BK"}, Kit: true, KitBOMConfirmed: true, PackQty: 4}, "§11"},
		{"nothing distinguishing", Input{Category: "BRK", Models: []string{"UB"}}, "§1"},
		{"D1 unknown fitment code", Input{Category: "BDY", Models: []string{"ZZZ"}, Attributes: []string{"BK"}}, "D1"},
		{"D1 RTR as a fitment code", Input{Category: "DMT", Models: []string{"RTR"}, Attributes: []string{"BK"}}, "D1"},
		{"D2 models out of order", Input{Category: "PEG", Models: []string{"TUT", "YZ"}, Attributes: []string{"BK"}}, "D2"},
		{"D2 models out of order, table codes", Input{Category: "PEG", Models: []string{"ER", "LBX"}, Attributes: []string{"BK"}}, "D2"},
		{"D3 1PK", Input{Namespace: "MXW", Category: "SHL", Models: []string{"UB"}, Attributes: []string{"SV"}, PackQty: 1}, "D3"},
		{"D4 other vendor namespace", Input{Namespace: "CGX", Category: "BDY", Item: []string{"DECAL"}}, "D4"},
		{"§4 TL with a Talaria model", Input{Category: "BRK", Models: []string{"TL", "MX"}, Attributes: []string{"BK"}}, "§4"},
		{"§4 two Talaria models", Input{Category: "BRK", Models: []string{"XXX", "MX"}, Attributes: []string{"BK"}}, "§4"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := Build(c.in)
			if r.Reservable() {
				t.Fatalf("%q should not be reservable", r.SKU)
			}
			if !has(r, Error, c.rule) {
				t.Fatalf("expected error under %s, got %+v", c.rule, r.Issues)
			}
		})
	}
}

func TestBuild_Warnings(t *testing.T) {
	r := Build(Input{Category: "BDY", Models: []string{"LBX"}, Item: []string{"IGN", "CVR"}, Attributes: []string{"CF"}})
	if !r.Reservable() || !has(r, Warning, "§12") {
		t.Fatalf("CF should warn (genuine vs imitation), not block: %+v", r.Issues)
	}
	long := Build(Input{Category: "BRK", Models: []string{"UB"}, Item: []string{"RES", "MNT", "PIVOT"}, Attributes: []string{"TI", "BLT", "CH"}, Kit: true, KitBOMConfirmed: true})
	if !has(long, Warning, "§6") || !long.Reservable() {
		t.Fatalf("over-25 should warn, not block: %q %+v", long.SKU, long.Issues)
	}
	acc := Build(Input{Category: "ACC", Item: []string{"STK"}, CategoryReviewed: true})
	if !acc.Reservable() {
		t.Fatalf("reviewed ACC should be reservable: %+v", acc.Issues)
	}
}

func TestProtectedNamespaces(t *testing.T) {
	for _, s := range []string{"sku-abc", "SKU-ABC", "DM-KEYCH-BK", "dm-x"} {
		if CheckNotProtected(s) == "" {
			t.Errorf("%q should be protected", s)
		}
	}
	if CheckNotProtected("BRK-UB-CAL-BKT-SV") != "" {
		t.Error("house SKU flagged as protected")
	}
	cases := map[string]string{"sku-7f3a9c": "sku- protected", "DM-KEYCH-BK": "DM- protected", "MXW-31.8-MM-DIR": "MXW- vendor namespace",
		"": "blank — flag for review (§2)", "UB-TI-BB-KIT": "legacy — frozen, kept as is (§2)", "BRK-UB-LVR-BK": "category BRK"}
	for in, want := range cases {
		if got := Namespace(in); got != want {
			t.Errorf("Namespace(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestKey_ComparisonRule(t *testing.T) {
	if Key(" brk-ub-lvr-bk ") != Key("BRK-UB-LVR-BK") {
		t.Fatal("case/whitespace variants must collide")
	}
	if Key("BRK-UB-LVR-BK") == Key("BRK-UB-LVR-SV") {
		t.Fatal("different SKUs must not collide")
	}
}

func TestDecisionsAreComplete(t *testing.T) {
	for _, d := range OpenDecisions {
		if !strings.HasPrefix(d.ID, "D") || d.Question == "" || d.Evidence == "" {
			t.Errorf("incomplete open decision %+v", d)
		}
	}
	for _, d := range ClosedDecisions {
		if !strings.HasPrefix(d.ID, "D") || d.Question == "" || d.Outcome == "" || d.Decided == "" {
			t.Errorf("incomplete closed decision %+v", d)
		}
	}
}

// TestBuild_NothingGatedInV13: v1.3 closed every open decision, so no input
// is gated; each is either reservable or rejected under a written rule.
func TestBuild_NothingGatedInV13(t *testing.T) {
	for _, in := range []Input{
		{Category: "PEG", Models: []string{"TUT", "YZ"}, Attributes: []string{"BK"}},
		{Category: "PEG", Models: []string{"ZZZ"}, Attributes: []string{"BK"}},
		{Namespace: "CGX", Category: "BDY", Attributes: []string{"BK"}},
		{Category: "SHL", Attributes: []string{"SV"}, PackQty: 1},
	} {
		for _, i := range Build(in).Issues {
			if i.Severity == Gated {
				t.Errorf("%+v gated: %+v", in, i)
			}
		}
	}
}

// TestModelOrderIsAppendOnly pins the §4 order: published codes must keep
// their positions; a new version may only append.
func TestModelOrderIsAppendOnly(t *testing.T) {
	want := []string{"UB", "LBX", "XXX", "ER", "S73", "YZ", "TUT", "RTM", "TL", "MX", "RID", "MAC", "FAL"}
	got := modelCodes()
	if len(got) < len(want) {
		t.Fatalf("models %v", got)
	}
	for i, c := range want {
		if got[i] != c {
			t.Fatalf("position %d = %s, want %s (codes may only be appended)", i, got[i], c)
		}
	}
}
