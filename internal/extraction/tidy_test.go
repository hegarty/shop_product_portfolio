package extraction

import (
	"strings"
	"testing"
)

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
		line("Black (black pedal)", "50"),
		line("Silver (SILVER pedal) 30", "30"),
		line("Black (matte)", "10"),
	}}
	out, tidied := TidyColours(d, func(p string) bool { return p == "lines[6].color" })
	want := []string{"Black", "Silver", "BLACK", "Grey 2", "Black", "Black 80", "Black 20", "", "Black", "Silver", "Black (matte)"}
	for i, w := range want {
		if got := out.Lines[i]["color"].String(); got != w {
			t.Errorf("line %d: %q, want %q", i, got, w)
		}
	}
	if len(tidied) != 5 || tidied["lines[0].color"] != "Black 80" || tidied["lines[2].color"] != "BLACK-30pcs" {
		t.Errorf("tidied: %v", tidied)
	}
	if d.Lines[0]["color"].String() != "Black 80" {
		t.Error("the input draft was changed")
	}
}

// TestPrompt_ColorIsTheNameAlone: prompt-v4 tells the model to record the
// color name alone (owner request 2026-12-29), with the printed cell as the
// evidence, and to infer it only when the description or SKU names it.
func TestPrompt_ColorIsTheNameAlone(t *testing.T) {
	if PromptVersion != "prompt-v5" {
		t.Errorf("prompt version %q", PromptVersion)
	}
	for _, want := range []string{`color is the color name alone, in title case`, `"Black (black pedal)"`, `keep the whole printed cell as the evidence`, `presence "inferred"`} {
		if !strings.Contains(systemPrompt, want) {
			t.Errorf("prompt missing %q", want)
		}
	}
}

// TestPrompt_EveryUploadIsAnInvoice: prompt-v5 (owner decisions B17-B19)
// tells the model to ignore the title when choosing the kind, to read
// placeholder cells as missing and never to make up an invoice number.
func TestPrompt_EveryUploadIsAnInvoice(t *testing.T) {
	for _, want := range []string{`Every document uploaded here is an invoice`, `Ignore the title when choosing document.kind`,
		`"Order information"`, `only a placeholder ("/"`, `Never build one from the date`} {
		if !strings.Contains(systemPrompt, want) {
			t.Errorf("prompt missing %q", want)
		}
	}
}

// TestTidyPlaceholders: "/", "-", "N/A" and the like are read as missing
// (owner decision B18), anywhere in the draft; real values and reviewer
// corrections are left alone.
func TestTidyPlaceholders(t *testing.T) {
	d := Draft{Supplier: map[string]Value{"name": V("Acme")}, Header: map[string]Value{"invoice_number": V("/"), "currency": V("USD")},
		Lines: []map[string]Value{
			{"devmoto_sku": V(" / "), "supplier_part_no": V("-"), "description": V("LED strobe"), "color": V("N/A")},
			{"devmoto_sku": V("PEG-UB-BK"), "supplier_part_no": V("—"), "description": V("T-pedal")},
		}}
	got, tidied := TidyPlaceholders(d, func(p string) bool { return p == "lines[1].supplier_part_no" })
	for _, p := range []string{"header.invoice_number", "lines[0].devmoto_sku", "lines[0].supplier_part_no", "lines[0].color"} {
		if _, ok := tidied[p]; !ok {
			t.Errorf("%s not tidied: %v", p, tidied)
		}
	}
	if len(tidied) != 4 {
		t.Errorf("tidied %v", tidied)
	}
	if v := got.Lines[0]["devmoto_sku"]; v.Presence != "missing" || v.Text != nil {
		t.Errorf("placeholder SKU: %+v", v)
	}
	if got.Header["invoice_number"].Presence != "missing" || got.Lines[1]["devmoto_sku"].String() != "PEG-UB-BK" ||
		got.Lines[1]["supplier_part_no"].String() != "—" || got.Header["currency"].String() != "USD" {
		t.Errorf("tidied too much: %+v", got)
	}
	if d.Lines[0]["devmoto_sku"].String() != " / " || d.Header["invoice_number"].String() != "/" {
		t.Error("the input draft was changed")
	}
}

// V is a printed value.
func V(s string) Value { return Value{Text: &s, Presence: "explicit", Confidence: "high"} }
