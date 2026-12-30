package extraction

import (
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"unicode"
)

// Severity of a check result.
type Severity string

// Severities. Blocking results will stop approval (M3); in M2 they are shown.
const (
	Blocking Severity = "blocking"
	Warning  Severity = "warning"
	Info     Severity = "info"
	Passed   Severity = "passed"
)

// Check is one deterministic check result. Messages contain figures and
// field names only, never free text from the document.
type Check struct {
	Name     string
	Severity Severity
	Path     string // where to look, when one field is at fault
	Message  string
}

// MethodVersion identifies the check rules; stored with results in M3.
const MethodVersion = "checks-v1"

var moneyJunk = regexp.MustCompile(`(?i)(US\$|USD|US|\$|€|£|¥|RMB|CNY|EUR|GBP|,|\s)`)

// decimalComma is a comma used as the decimal mark ("12,5", "1.234,50").
// Such amounts are refused rather than misread as thousands.
var decimalComma = regexp.MustCompile(`,\d{1,2}\)?$|\.\d{3},`)

// ParseAmount reads a printed amount exactly: currency symbols and codes,
// thousands separators and spaces are dropped; "(12.50)" and "-12.50" are
// negative. A decimal comma ("1.234,50") is refused. ok=false for anything
// else: never a guess, never zero.
func ParseAmount(s string) (*big.Rat, int, bool) {
	t := strings.TrimSpace(s)
	if decimalComma.MatchString(t) {
		return nil, 0, false
	}
	neg := false
	if strings.HasPrefix(t, "(") && strings.HasSuffix(t, ")") {
		neg, t = true, t[1:len(t)-1]
	}
	t = moneyJunk.ReplaceAllString(t, "")
	if strings.HasPrefix(t, "-") {
		neg, t = !neg, t[1:]
	}
	if t == "" || strings.ContainsAny(t, "+-eE/") {
		return nil, 0, false
	}
	r, ok := new(big.Rat).SetString(t)
	if !ok {
		return nil, 0, false
	}
	dp := 0
	if _, frac, has := strings.Cut(t, "."); has {
		dp = len(frac)
	}
	if neg {
		r.Neg(r)
	}
	return r, dp, true
}

// ParseQuantity reads a printed quantity: a plain non-negative decimal
// (thousands separators allowed). "Black 80" is not a quantity.
func ParseQuantity(s string) (*big.Rat, bool) {
	if decimalComma.MatchString(strings.TrimSpace(s)) {
		return nil, false
	}
	t := strings.ReplaceAll(strings.TrimSpace(s), ",", "")
	if t == "" || strings.ContainsAny(t, "+-eE/ ") {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(t)
	return r, ok && r.Sign() >= 0
}

func fmtRat(r *big.Rat) string { return r.FloatString(2) }

// Run checks the effective draft. It never changes it.
func Run(d Draft) []Check {
	var out []Check
	add := func(name string, sev Severity, path, format string, a ...any) {
		out = append(out, Check{Name: name, Severity: sev, Path: path, Message: fmt.Sprintf(format, a...)})
	}

	for _, f := range []string{"invoice_number", "invoice_date", "invoice_total", "currency"} {
		if d.Header[f].Presence == "missing" {
			add("required", Blocking, "header."+f, "%s is missing", f)
		}
	}
	// Only line name, SKU, unit price, quantity and line total block a line
	// (owner decision B18). The supplier is chosen on the review page, so a
	// name that is not printed is a warning.
	if d.Supplier["name"].Presence == "missing" {
		add("required", Warning, "supplier.name", "supplier name is not printed: choose the supplier")
	}
	if len(d.Lines) == 0 {
		add("required", Blocking, "", "no lines were extracted")
	}
	for f, v := range map[string]Value{"header.currency": d.Header["currency"], "header.invoice_total": d.Header["invoice_total"]} {
		if v.Presence == "inferred" || v.Presence == "calculated" {
			add("presence", Warning, f, "%s is %s, not printed; confirm it", f, v.Presence)
		}
	}
	if RevisionRepeatsNumber(d) {
		add("revision", Warning, "header.revision", "the revision repeats the invoice number, so it is not a revision: it is stored as no revision (correct it if a revision is printed)")
	}
	switch d.Document.Kind {
	case "proforma":
		// Owner decision B2 (2026-12-27): a proforma's costs are approved like an invoice's.
		add("document_kind", Info, "document.kind", "document is a proforma: approving it records its costs; a later commercial invoice should supersede it")
	case "quote", "order_confirmation", "other":
		add("document_kind", Warning, "document.kind", "document is a %s: it cannot be approved into costs; correct the kind if it is an invoice", d.Document.Kind)
	}

	// Lines: the line total is authoritative. A difference from qty × printed
	// unit price within the printed price's rounding is informational.
	sumLines := new(big.Rat)
	sumQty := new(big.Rat)
	linesOK, qtyOK := true, true
	// Rounded printed prices are one note for the whole invoice, not one
	// per line (owner request 2026-12-29: few things to read per invoice).
	var rounded []string
	for i, l := range d.Lines {
		at := fmt.Sprintf("lines[%d]", i)
		total, _, totalOK := ParseAmount(l["line_total"].String())
		qty, qOK := ParseQuantity(l["quantity"].String())
		price, priceDP, priceOK := ParseAmount(l["unit_price"].String())
		if !qOK {
			qtyOK = false
			add("line_quantity", Blocking, at+".quantity", "line %d: quantity %q is not a number", i+1, l["quantity"].String())
		} else {
			sumQty.Add(sumQty, qty)
		}
		if !totalOK {
			linesOK = false
			add("line_total", Blocking, at+".line_total", "line %d: line total is missing or not a number", i+1)
			continue
		}
		sumLines.Add(sumLines, total)
		if !qOK || !priceOK {
			continue
		}
		expected := new(big.Rat).Mul(qty, price)
		if disc, _, ok := ParseAmount(l["line_discount"].String()); ok {
			expected.Sub(expected, new(big.Rat).Abs(disc))
		}
		diff := new(big.Rat).Sub(total, expected)
		if diff.Sign() == 0 {
			continue
		}
		// Half a unit of the price's last printed digit, per unit.
		halfUnit := new(big.Rat).SetFrac(big.NewInt(1), new(big.Int).Mul(big.NewInt(2), new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(priceDP)), nil)))
		tol := new(big.Rat).Mul(halfUnit, qty)
		if new(big.Rat).Abs(diff).Cmp(tol) <= 0 {
			unit := new(big.Rat).Quo(total, qty)
			rounded = append(rounded, fmt.Sprintf("line %d %s", i+1, unit.FloatString(4)))
		} else {
			add("line_arithmetic", Blocking, at+".line_total", "line %d: %s × %s = %s, but the line total is %s",
				i+1, qty.FloatString(2), price.FloatString(priceDP), fmtRat(expected), fmtRat(total))
		}
	}

	if len(rounded) > 0 {
		noun := "lines"
		if len(rounded) == 1 {
			noun = "line"
		}
		add("line_arithmetic", Info, "", "printed unit price is rounded on %d %s; the line totals are authoritative, so the exact unit prices are used (%s)",
			len(rounded), noun, strings.Join(rounded, ", "))
	}

	if v := d.Header["printed_total_quantity"]; v.Presence != "missing" && qtyOK && len(d.Lines) > 0 {
		if want, ok := ParseQuantity(v.String()); !ok {
			add("quantity_total", Warning, "header.printed_total_quantity", "printed total quantity is not a number")
		} else if want.Cmp(sumQty) != 0 {
			add("quantity_total", Blocking, "header.printed_total_quantity", "line quantities sum to %s, printed total quantity is %s", sumQty.FloatString(2), want.FloatString(2))
		} else {
			add("quantity_total", Passed, "", "line quantities sum to the printed total (%s)", want.FloatString(0))
		}
	}

	if !linesOK {
		return out
	}
	if v := d.Header["subtotal"]; v.Presence != "missing" {
		if sub, _, ok := ParseAmount(v.String()); !ok {
			add("subtotal", Blocking, "header.subtotal", "subtotal is not a number")
		} else if sub.Cmp(sumLines) != 0 {
			add("subtotal", Blocking, "header.subtotal", "line totals sum to %s, subtotal is %s", fmtRat(sumLines), fmtRat(sub))
		} else {
			add("subtotal", Passed, "", "line totals sum to the subtotal (%s)", fmtRat(sub))
		}
	}

	// Total = lines + charges. A deposit request is a payment instruction,
	// not a charge. A discount reduces the total whichever sign is printed.
	expected := new(big.Rat).Set(sumLines)
	chargesOK := true
	for i, c := range d.Charges {
		if c.Kind == "deposit_request" {
			continue
		}
		amt, _, ok := ParseAmount(c.Amount.String())
		if !ok {
			chargesOK = false
			add("charge_amount", Blocking, fmt.Sprintf("charges[%d].amount", i), "charge %d (%s): amount is missing or not a number", i+1, c.Kind)
			continue
		}
		if c.Kind == "discount" {
			amt = new(big.Rat).Neg(new(big.Rat).Abs(amt))
		}
		expected.Add(expected, amt)
	}
	if v := d.Header["invoice_total"]; v.Presence != "missing" && chargesOK {
		if total, _, ok := ParseAmount(v.String()); !ok {
			add("total", Blocking, "header.invoice_total", "invoice total is not a number")
		} else if total.Cmp(expected) != 0 {
			add("total", Blocking, "header.invoice_total", "lines and charges come to %s, invoice total is %s", fmtRat(expected), fmtRat(total))
		} else {
			add("total", Passed, "", "lines and charges reconcile to the invoice total (%s)", fmtRat(total))
		}
	}
	return out
}

// HasBlocking reports whether any check blocks approval.
func HasBlocking(cs []Check) bool {
	for _, c := range cs {
		if c.Severity == Blocking {
			return true
		}
	}
	return false
}

// RevisionRepeatsNumber reports whether the draft's revision is the invoice
// number again (letters and digits compared, case-insensitive). Models copy
// the number there when nothing else is printed; such a value says nothing
// and is stored as no revision (approval) and not shown (pages).
func RevisionRepeatsNumber(d Draft) bool {
	return SameIdentifier(d.Header["revision"].String(), d.Header["invoice_number"].String())
}

// SameIdentifier compares two printed identifiers by their letters and
// digits, ignoring case; empty never matches.
func SameIdentifier(a, b string) bool {
	key := func(s string) string {
		var out []rune
		for _, r := range strings.ToLower(s) {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				out = append(out, r)
			}
		}
		return string(out)
	}
	ka := key(a)
	return ka != "" && ka == key(b)
}

// LinesAndCharges is what the invoice total should be: the line totals plus
// the charges (a deposit request is not a charge; a discount reduces it
// whichever sign is printed). ok=false when any amount does not parse.
func LinesAndCharges(d Draft) (*big.Rat, bool) {
	sum := new(big.Rat)
	for _, l := range d.Lines {
		t, _, ok := ParseAmount(l["line_total"].String())
		if !ok {
			return nil, false
		}
		sum.Add(sum, t)
	}
	for _, c := range d.Charges {
		if c.Kind == "deposit_request" {
			continue
		}
		a, _, ok := ParseAmount(c.Amount.String())
		if !ok {
			return nil, false
		}
		if c.Kind == "discount" {
			a = new(big.Rat).Neg(new(big.Rat).Abs(a))
		}
		sum.Add(sum, a)
	}
	return sum, len(d.Lines) > 0
}
