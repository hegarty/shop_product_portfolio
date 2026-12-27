package costs_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/costs"
)

// TestUnitCost_ExactConversionsAndFX: inventory quantity = purchase qty ×
// n/d; unit cost = line total × fx ÷ inventory qty, exactly. A set sold as
// one, a pack of 10 sold singly and a per-side part sold as a pair give the
// right cost; no conversion defaults to 1.
func TestUnitCost_ExactConversionsAndFX(t *testing.T) {
	r := func(s string) *big.Rat { v, _ := new(big.Rat).SetString(s); return v }
	cases := []struct {
		qty, total, fx, conv, want string
	}{
		{"40", "347.60", "", "1", "8.69"},        // rounded printed price; the line total is authoritative
		{"10", "3000", "", "1/1", "300"},         // a wheel set sold as one listing
		{"3", "30", "", "10", "1"},               // packs of 10 sold singly
		{"20", "110", "", "1/2", "11"},           // one side; DevMoto sells pairs
		{"3", "10", "", "1", "10/3"},             // a repeating decimal stays exact
		{"40", "347.60", "1.25", "1", "10.8625"}, // EUR → USD
	}
	for _, c := range cases {
		conv, err := costs.ParseConversion(c.conv)
		if err != nil {
			t.Fatal(err)
		}
		var fx *big.Rat
		if c.fx != "" {
			fx = r(c.fx)
		}
		got, err := costs.UnitCost(r(c.total), fx, costs.InventoryQty(r(c.qty), conv))
		if err != nil || got.Cmp(r(c.want)) != 0 {
			t.Errorf("%+v: got %v (%v), want %s", c, got, err, c.want)
		}
	}
	if _, err := costs.UnitCost(r("1"), nil, r("0")); err == nil {
		t.Error("zero quantity accepted")
	}
	for _, bad := range []string{"", "0", "-1", "1/0", "a", "1.5", "10001", "1/2/3"} {
		if _, err := costs.ParseConversion(bad); err == nil {
			t.Errorf("ParseConversion(%q) accepted", bad)
		}
	}
	if costs.Stored(r("10/3")) != "3.333333333333" || costs.Stored(r("452.60")) != "452.6" || costs.Stored(r("8.69")) != "8.69" {
		t.Errorf("Stored: %s %s", costs.Stored(r("10/3")), costs.Stored(r("452.60")))
	}
}

// TestParseDateAndCurrency: unambiguous printed dates parse; all-numeric
// day/month forms and bare "$" are refused, never guessed.
func TestParseDateAndCurrency(t *testing.T) {
	for in, want := range map[string]string{"2026-11-03": "2026-11-03", "2026.11.03": "2026-11-03", "2026/1/5": "2026-01-05",
		"01-Nov-26": "2026-11-01", "1 November 2026": "2026-11-01", "Nov 1, 2026": "2026-11-01", "3rd": "", "03/11/2026": "",
		"11/03/2026": "", "2026-02-30": "", "": "", "Sept 9 2026": "2026-09-09"} {
		d, ok := costs.ParseDate(in)
		got := ""
		if ok {
			got = d.Format("2006-01-02")
		}
		if got != want {
			t.Errorf("ParseDate(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"USD": "USD", "usd": "USD", "US$": "USD", "eur": "EUR", "$": "", "RMB¥": "", "": ""} {
		got, _ := costs.Currency(in)
		if got != want {
			t.Errorf("Currency(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestMoneyPath_NoFloatingPoint: the money path never uses float32/64
// (financial-methodology.md §1).
func TestMoneyPath_NoFloatingPoint(t *testing.T) {
	for _, dir := range []string{".", "../matching", "../economics"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			file, err := parser.ParseFile(token.NewFileSet(), f, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && (id.Name == "float32" || id.Name == "float64") {
					t.Errorf("%s uses %s", f, id.Name)
				}
				return true
			})
		}
	}
}
