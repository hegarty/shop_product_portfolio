// Package economics computes read-only unit economics from Shopify prices
// and the costs Shopify holds, with exact decimal arithmetic (math/big.Rat;
// never float64). It computes estimates only: realized P&L needs actual
// sales and landed costs and is out of scope (see shop_docs ADR-0017).
package economics

import (
	"fmt"
	"math/big"
	"strings"
)

// Status explains why a figure is or isn't available.
type Status string

// Statuses.
const (
	OK               Status = "ok"
	MissingCost      Status = "missing_cost"
	MissingPrice     Status = "missing_price"
	CurrencyMismatch Status = "currency_mismatch"
	ZeroPrice        Status = "zero_price"
	Incomplete       Status = "incomplete"
	Unavailable      Status = "unavailable"
)

// Decimal parses an exact decimal string ("12.50", "-3", "0.0001").
func Decimal(s string) (*big.Rat, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, fmt.Errorf("economics: empty decimal")
	}
	for i, r := range s {
		digit, dot, sign := r >= '0' && r <= '9', r == '.', r == '-' && i == 0
		if !digit && !dot && !sign {
			return nil, fmt.Errorf("economics: invalid decimal %q", s)
		}
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, fmt.Errorf("economics: invalid decimal %q", s)
	}
	return r, nil
}

// Format renders r with exactly places decimals, rounding half away from
// zero (the convention for displayed money and percentages).
func Format(r *big.Rat, places int) string {
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(places)), nil)
	n := new(big.Rat).Mul(r, new(big.Rat).SetInt(scale))
	num, den := n.Num(), n.Denom()
	q, m := new(big.Int).QuoRem(new(big.Int).Abs(num), den, new(big.Int))
	if new(big.Int).Mul(m, big.NewInt(2)).Cmp(den) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	s := q.String()
	if places > 0 {
		for len(s) <= places {
			s = "0" + s
		}
		s = s[:len(s)-places] + "." + s[len(s)-places:]
	}
	if num.Sign() < 0 && strings.Trim(s, "0.") != "" {
		s = "-" + s
	}
	return s
}

// Amount is an optional money value.
type Amount struct {
	Value    string // exact decimal string; "" when absent
	Currency string
}

// Margin is the estimated unit gross profit and gross margin.
type Margin struct {
	Status      Status
	GrossProfit string // price − cost, 2 dp, in Currency
	MarginPct   string // (price − cost) / price × 100, 1 dp
	Currency    string
}

// UnitMargin compares a price and a cost. Both must be present and in the
// same currency; otherwise the reason is reported and no figure is shown.
func UnitMargin(price, cost Amount) (Margin, error) {
	switch {
	case price.Value == "":
		return Margin{Status: MissingPrice}, nil
	case cost.Value == "":
		return Margin{Status: MissingCost}, nil
	case price.Currency == "" || cost.Currency == "" || price.Currency != cost.Currency:
		return Margin{Status: CurrencyMismatch}, nil
	}
	p, err := Decimal(price.Value)
	if err != nil {
		return Margin{}, err
	}
	c, err := Decimal(cost.Value)
	if err != nil {
		return Margin{}, err
	}
	gp := new(big.Rat).Sub(p, c)
	m := Margin{Status: OK, GrossProfit: Format(gp, 2), Currency: price.Currency}
	if p.Sign() == 0 {
		m.Status = ZeroPrice
		return m, nil
	}
	m.MarginPct = Format(new(big.Rat).Mul(new(big.Rat).Quo(gp, p), big.NewRat(100, 1)), 1)
	return m, nil
}

// Component is one kit line for costing.
type Component struct {
	SKU      string
	Quantity int
	Cost     Amount // the component's unit cost; Value "" if unknown
	Resolved bool   // the component SKU resolved to a catalog inventory item
}

// KitCost is the sum of component quantity × unit cost.
type KitCost struct {
	Status   Status
	Total    string // only when Status == OK
	Currency string
	Missing  []string // component SKUs whose cost or identity is missing
}

// SumKit costs a kit from its authoritative composition. Any unresolved
// component, missing cost or mixed currency makes the result incomplete,
// and the inputs at fault are listed.
func SumKit(components []Component, available bool) (KitCost, error) {
	if !available {
		return KitCost{Status: Unavailable}, nil
	}
	total := new(big.Rat)
	var cur string
	out := KitCost{Status: OK}
	mixed := false
	for _, c := range components {
		if !c.Resolved || c.Cost.Value == "" {
			out.Missing = append(out.Missing, c.SKU)
			continue
		}
		if cur == "" {
			cur = c.Cost.Currency
		} else if c.Cost.Currency != cur {
			mixed = true
			out.Missing = append(out.Missing, c.SKU+" ("+c.Cost.Currency+")")
			continue
		}
		v, err := Decimal(c.Cost.Value)
		if err != nil {
			return KitCost{}, err
		}
		total.Add(total, new(big.Rat).Mul(v, big.NewRat(int64(c.Quantity), 1)))
	}
	switch {
	case len(components) == 0:
		out.Status = Incomplete
	case mixed:
		out.Status = CurrencyMismatch
	case len(out.Missing) > 0:
		out.Status = Incomplete
	default:
		out.Total, out.Currency = Format(total, 2), cur
	}
	return out, nil
}

// Cost sources, in the catalog's precedence (owner decisions B3 and B4,
// docs/adr/0010-invoice-approval-and-costs.md).
const (
	// SourceApproved is the latest approved purchase cost from an invoice
	// (excludes freight and duty until landed cost exists).
	SourceApproved = "approved"
	// SourceShopify is Shopify's unitCost: entered by hand, unverified.
	SourceShopify = "shopify_unverified"
	// SourceMissing means no trusted cost source.
	SourceMissing = "missing"
)

// UnitCost is the cost the catalog shows for an item and where it came from.
type UnitCost struct {
	Amount
	Source string
}

// ChooseUnitCost applies the precedence: an approved invoice cost, then
// Shopify's cost (labelled unverified), else missing. Values are never
// mixed: the first source present wins whole.
func ChooseUnitCost(approved, shopify Amount) UnitCost {
	switch {
	case approved.Value != "":
		return UnitCost{Amount: approved, Source: SourceApproved}
	case shopify.Value != "":
		return UnitCost{Amount: shopify, Source: SourceShopify}
	}
	return UnitCost{Source: SourceMissing}
}
