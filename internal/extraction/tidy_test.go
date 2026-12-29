package extraction

import "testing"

// TestTidyColours_RemovesTheQuantityOnlyWhenItIsTheQuantity: "Black 80" on
// a line of 80 is "Black"; a number that isn't the line's quantity, a
// colour without a number, and a reviewer's correction are kept as they are.
func TestTidyColours_RemovesTheQuantityOnlyWhenItIsTheQuantity(t *testing.T) {
	line := func(colour, qty string) map[string]Value {
		l := map[string]Value{"color": Missing(), "quantity": Missing()}
		if colour != "" {
			c := colour
			l["color"] = Value{Text: &c, Presence: "explicit", Confidence: "high"}
		}
		if qty != "" {
			q := qty
			l["quantity"] = Value{Text: &q, Presence: "explicit", Confidence: "high"}
		}
		return l
	}
	d := Draft{Lines: []map[string]Value{
		line("Black 80", "80"),
		line("Silver, 50", "50"),
		line("BLACK-30pcs", "30"),
		line("Grey 2", "10"),
		line("Black", "80"),
		line("Black 80", ""),
		line("Black 20", "20"),
		line("", "5"),
	}}
	out, tidied := TidyColours(d, func(p string) bool { return p == "lines[6].color" })
	want := []string{"Black", "Silver", "BLACK", "Grey 2", "Black", "Black 80", "Black 20", ""}
	for i, w := range want {
		if got := out.Lines[i]["color"].String(); got != w {
			t.Errorf("line %d: %q, want %q", i, got, w)
		}
	}
	if len(tidied) != 3 || tidied["lines[0].color"] != "Black 80" || tidied["lines[2].color"] != "BLACK-30pcs" {
		t.Errorf("tidied: %v", tidied)
	}
	if d.Lines[0]["color"].String() != "Black 80" {
		t.Error("the input draft was changed")
	}
}
