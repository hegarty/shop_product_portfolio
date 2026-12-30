package extraction_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/extraction"
	"github.com/hegarty/shop_product_portfolio/internal/extraction/extractiontest"
)

func checksBy(cs []extraction.Check, name string) []extraction.Check {
	var out []extraction.Check
	for _, c := range cs {
		if c.Name == name {
			out = append(out, c)
		}
	}
	return out
}

// TestDecode_Strict: model output is validated again even though the API
// constrains it: unknown, missing and out-of-range fields are refused.
func TestDecode_Strict(t *testing.T) {
	good, _ := json.Marshal(extractiontest.RoundedPricesDDP().Draft)
	if _, err := extraction.Decode(good); err != nil {
		t.Fatalf("valid draft refused: %v", err)
	}
	var m map[string]any
	mutate := func(f func(map[string]any)) []byte {
		_ = json.Unmarshal(good, &m)
		f(m)
		b, _ := json.Marshal(m)
		return b
	}
	cases := map[string][]byte{
		"unknown top-level field": mutate(func(m map[string]any) { m["bank_account"] = "123" }),
		"missing header field":    mutate(func(m map[string]any) { delete(m["header"].(map[string]any), "invoice_total") }),
		"extra header field": mutate(func(m map[string]any) {
			m["header"].(map[string]any)["iban"] = m["header"].(map[string]any)["currency"]
		}),
		"bad presence": mutate(func(m map[string]any) {
			m["header"].(map[string]any)["currency"].(map[string]any)["presence"] = "guessed"
		}),
		"missing with text": mutate(func(m map[string]any) {
			v := m["header"].(map[string]any)["revision"].(map[string]any)
			v["text"] = "R1"
		}),
		"bad document kind": mutate(func(m map[string]any) { m["document"].(map[string]any)["kind"] = "receipt" }),
		"bad charge kind": mutate(func(m map[string]any) {
			m["charges"].([]any)[0].(map[string]any)["kind"] = "bribe"
		}),
		"trailing data": append(slices.Clone(good), []byte(` {}`)...),
		"not json":      []byte(`Sure! Here is the JSON you asked for`),
	}
	for name, raw := range cases {
		if _, err := extraction.Decode(raw); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestSchema_MatchesFieldLists: the schema sent to the model is built from
// the same field lists Decode enforces, closed and fully required.
func TestSchema_MatchesFieldLists(t *testing.T) {
	s := extraction.Schema()
	props := s["properties"].(map[string]any)
	for sec, fields := range map[string][]string{"supplier": extraction.SupplierFields, "header": extraction.HeaderFields} {
		obj := props[sec].(map[string]any)
		if obj["additionalProperties"] != false {
			t.Errorf("%s is not closed", sec)
		}
		if got := len(obj["required"].([]any)); got != len(fields) {
			t.Errorf("%s requires %d fields, want %d", sec, got, len(fields))
		}
	}
	line := props["lines"].(map[string]any)["items"].(map[string]any)
	if got := len(line["required"].([]any)); got != len(extraction.LineFields) {
		t.Errorf("lines require %d fields, want %d", got, len(extraction.LineFields))
	}
	b, _ := json.Marshal(s)
	for _, banned := range []string{"bank", "iban", "swift", "account"} {
		if strings.Contains(strings.ToLower(string(b)), banned) {
			t.Errorf("schema mentions %q: payment details must not be extracted", banned)
		}
	}
}

func TestParseAmount(t *testing.T) {
	cases := map[string]string{"$1,900.00": "1900.00", "US$7000.00": "7000.00", "-$37.50": "-37.50", "(12.5)": "-12.50",
		"USD 12": "12.00", " 3.6 ": "3.60", "$0.00": "0.00"}
	for in, want := range cases {
		r, _, ok := extraction.ParseAmount(in)
		if !ok || r.FloatString(2) != want {
			t.Errorf("ParseAmount(%q) = %v %v, want %s", in, r, ok, want)
		}
	}
	// Decimal commas are refused, never read as thousands ("1.234,50" is not 1.2345).
	for _, bad := range []string{"", "Black 80", "1e3", "12.5.1", "approx 10", "--", "1.234,50", "12,5", "€ 3,20", "(1,25)"} {
		if _, _, ok := extraction.ParseAmount(bad); ok {
			t.Errorf("ParseAmount(%q) accepted", bad)
		}
	}
	if _, ok := extraction.ParseQuantity("Black 80"); ok {
		t.Error("a mixed colour/quantity cell parsed as a quantity")
	}
	if _, ok := extraction.ParseQuantity("2,5"); ok {
		t.Error("a decimal-comma quantity parsed")
	}
}

// TestChecks_RoundedPricesFreightDiscount: rounded printed unit prices are
// informational (the line total is authoritative); invoice-level freight
// and a discount reconcile to the printed total; quantities match.
func TestChecks_RoundedPricesFreightDiscount(t *testing.T) {
	cs := extraction.Run(extractiontest.RoundedPricesDDP().Draft)
	if extraction.HasBlocking(cs) {
		t.Fatalf("unexpected blocking checks: %+v", cs)
	}
	arith := checksBy(cs, "line_arithmetic")
	if len(arith) != 1 || !strings.Contains(arith[0].Message, "rounded on 2 lines") {
		t.Fatalf("want one rounded-price note for 2 lines, got %+v", arith)
	}
	for _, c := range arith {
		if c.Severity != extraction.Info {
			t.Errorf("rounded price should be info: %+v", c)
		}
	}
	if !strings.Contains(arith[0].Message, " 8.6900") {
		t.Errorf("exact unit price not stated: %s", arith[0].Message)
	}
	for _, name := range []string{"total", "quantity_total"} {
		if c := checksBy(cs, name); len(c) != 1 || c[0].Severity != extraction.Passed {
			t.Errorf("%s: %+v", name, c)
		}
	}
	if c := checksBy(cs, "document_kind"); len(c) != 1 || c[0].Severity != extraction.Warning {
		t.Errorf("an order confirmation should warn it is not a final invoice: %+v", c)
	}
}

// TestChecks_InvoiceTotalReconciliation covers mismatches that must block.
func TestChecks_InvoiceTotalReconciliation(t *testing.T) {
	f := extractiontest.RoundedPricesDDP().Draft
	// A real arithmetic error (beyond print rounding) blocks.
	f.Lines[1]["line_total"] = extractiontest.V("$365.00")
	cs := extraction.Run(f)
	if !slices.ContainsFunc(checksBy(cs, "line_arithmetic"), func(c extraction.Check) bool {
		return c.Path == "lines[1].line_total" && c.Severity == extraction.Blocking
	}) {
		t.Errorf("30 × 12.0 = 365.00 should block: %+v", checksBy(cs, "line_arithmetic"))
	}
	if c := checksBy(cs, "total"); len(c) != 1 || c[0].Severity != extraction.Blocking {
		t.Errorf("total off by 5.00 should block: %+v", c)
	}
	if c := checksBy(cs, "quantity_total"); c[0].Severity != extraction.Passed {
		t.Errorf("quantities unchanged: %+v", c)
	}

	// A discount printed without a sign still reduces the total.
	g := extractiontest.RoundedPricesDDP().Draft
	g.Charges[1].Amount = extractiontest.V("37.50")
	if c := checksBy(extraction.Run(g), "total"); c[0].Severity != extraction.Passed {
		t.Errorf("unsigned discount: %+v", c)
	}

	// A deposit request is not a charge; shipping printed as 0.00 is an
	// explicit zero, not a missing value.
	p := extractiontest.ProformaSets().Draft
	cs = extraction.Run(p)
	if c := checksBy(cs, "total"); len(c) != 1 || c[0].Severity != extraction.Passed {
		t.Errorf("proforma total: %+v", c)
	}
	// Owner decision B2: a proforma is approvable; the kind is noted, not warned.
	if c := checksBy(cs, "document_kind"); len(c) != 1 || c[0].Severity != extraction.Info || !strings.Contains(c[0].Message, "supersede") {
		t.Errorf("proforma note: %+v", c)
	}
	if c := checksBy(extraction.Run(extractiontest.RoundedPricesDDP().Draft), "document_kind"); len(c) != 1 || c[0].Severity != extraction.Warning {
		t.Errorf("order confirmation warning: %+v", c)
	}

	// Missing required values block; nothing is assumed.
	m := extractiontest.ProformaSets().Draft
	m.Header["invoice_total"] = extraction.Missing()
	m.Supplier["name"] = extraction.Missing()
	cs = extraction.Run(m)
	var paths []string
	for _, c := range checksBy(cs, "required") {
		paths = append(paths, c.Path)
	}
	if !slices.Contains(paths, "header.invoice_total") || !slices.Contains(paths, "supplier.name") {
		t.Errorf("required checks: %v", paths)
	}
	if len(checksBy(cs, "total")) != 0 {
		t.Error("a missing total must not be reconciled as zero")
	}
}

// TestCorrections_ApplyAndAppend: corrections replay over the stored
// draft without mutating it; a reviewer can add a line (manual entry);
// paths outside the schema and enums are refused.
func TestCorrections_ApplyAndAppend(t *testing.T) {
	d := extractiontest.ProformaSets().Draft
	v := func(s string) *string { return &s }
	eff, changed, err := extraction.Apply(d, []extraction.Correction{
		{Path: "lines[0].unit_price", NewValue: v("$310.00")},
		{Path: "lines[2].description", NewValue: v("Spare spokes")},
		{Path: "lines[2].line_total", NewValue: v("$40.00")},
		{Path: "header.revision", NewValue: nil},
		{Path: "document.kind", NewValue: v("invoice")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if eff.Lines[0]["unit_price"].String() != "$310.00" || d.Lines[0]["unit_price"].String() != "$300.00" {
		t.Error("correction not applied, or the stored draft was mutated")
	}
	if len(eff.Lines) != 3 || eff.Lines[2]["description"].Presence != "explicit" || eff.Lines[2]["quantity"].Presence != "missing" {
		t.Errorf("appended line: %+v", eff.Lines[2])
	}
	if eff.Header["revision"].Presence != "missing" || eff.Document.Kind != "invoice" || !changed["lines[2].line_total"] {
		t.Error("clear / enum / changed-set")
	}
	for _, bad := range []string{"lines[5].color", "lines[-1].color", "lines.color", "header.iban", "bank.account", "charges[0].rate", "lines[0]"} {
		if _, err := extraction.ParsePath(bad, d); err == nil {
			t.Errorf("path %q accepted", bad)
		}
	}
	if _, _, err := extraction.Apply(d, []extraction.Correction{{Path: "charges[0].kind", NewValue: v("bribe")}}); err == nil {
		t.Error("charge kind outside the enum accepted")
	}
}

// TestChecks_RevisionRepeatingTheNumberIsNotARevision: a revision that is
// the invoice number again (letters and digits, any case) is warned about
// and is not a revision; a real revision marker is left alone.
func TestChecks_RevisionRepeatingTheNumberIsNotARevision(t *testing.T) {
	d := extractiontest.ProformaSets().Draft // revision printed as the number
	if !extraction.RevisionRepeatsNumber(d) {
		t.Fatal("revision equal to the invoice number not detected")
	}
	var found bool
	for _, c := range extraction.Run(d) {
		if c.Name == "revision" && c.Severity == extraction.Warning && c.Path == "header.revision" {
			found = true
		}
	}
	if !found {
		t.Error("no revision warning")
	}
	for _, c := range []struct {
		a, b string
		same bool
	}{{"PI-20261101-2", "pi 20261101/2", true}, {"Rev. 2", "PI-20261101-2", false}, {"", "", false}, {"alice20261108-1", "ALICE20261108-1", true}} {
		if got := extraction.SameIdentifier(c.a, c.b); got != c.same {
			t.Errorf("SameIdentifier(%q, %q) = %v", c.a, c.b, got)
		}
	}
	d.Header["revision"] = extraction.Value{Text: ptr("Rev. 2"), Presence: "explicit", Confidence: "high"}
	if extraction.RevisionRepeatsNumber(d) {
		t.Error("a real revision treated as the number")
	}
}

func ptr(s string) *string { return &s }
