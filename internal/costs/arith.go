// Package costs approves reviewed drafts into invoices, cost records and
// supplier relationships, and reads them back
// (docs/adr/0010-invoice-approval-and-costs.md). Money is exact
// (math/big.Rat in Go, NUMERIC in Postgres); no floating point is used
// anywhere in this package, and a test enforces it.
package costs

import (
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/economics"
	"github.com/hegarty/shop_product_portfolio/internal/extraction"
)

// MethodVersion identifies the purchase-cost method stored with results.
const MethodVersion = "purchase-v1"

// ShopCurrency is the currency costs are recorded in (B9: invoices in any
// other currency need a manual rate).
const ShopCurrency = "USD"

// Conversion is inventory units per purchase unit, as a positive fraction.
type Conversion struct{ Num, Den int }

func (c Conversion) String() string { return fmt.Sprintf("%d/%d", c.Num, c.Den) }

// Input is the conversion as a reviewer types it: "1" or "10" for whole
// numbers, "1/2" otherwise.
func (c Conversion) Input() string {
	if c.Den == 1 {
		return fmt.Sprint(c.Num)
	}
	return c.String()
}

// Valid reports a usable conversion.
func (c Conversion) Valid() bool { return c.Num > 0 && c.Den > 0 }

// ParseConversion reads "2", "1/2" or "10/1". Both parts are positive
// integers up to 10000.
func ParseConversion(s string) (Conversion, error) {
	t := strings.ReplaceAll(strings.TrimSpace(s), " ", "")
	n, d, has := strings.Cut(t, "/")
	if !has {
		d = "1"
	}
	num, err1 := strconv.Atoi(n)
	den, err2 := strconv.Atoi(d)
	if err1 != nil || err2 != nil || num <= 0 || den <= 0 || num > 10000 || den > 10000 {
		return Conversion{}, fmt.Errorf("conversion %q must be inventory units per purchase unit, e.g. 1, 2 or 1/2", s)
	}
	return Conversion{Num: num, Den: den}, nil
}

// InventoryQty is purchase_qty × num / den.
func InventoryQty(purchaseQty *big.Rat, c Conversion) *big.Rat {
	return new(big.Rat).Mul(purchaseQty, big.NewRat(int64(c.Num), int64(c.Den)))
}

// UnitCost is the exact unit cost in the shop currency: line total (net of
// any line discount, as printed: the line total is authoritative) × fx ÷
// inventory quantity. fx nil means the line is already in shop currency.
func UnitCost(lineTotal, fx, inventoryQty *big.Rat) (*big.Rat, error) {
	if inventoryQty == nil || inventoryQty.Sign() <= 0 {
		return nil, fmt.Errorf("inventory quantity must be positive")
	}
	v := new(big.Rat).Set(lineTotal)
	if fx != nil {
		v.Mul(v, fx)
	}
	return v.Quo(v, inventoryQty), nil
}

// Stored renders a stored NUMERIC: exact rationals with a finite decimal
// expansion keep every digit; others (e.g. 1/3) are rounded half away from
// zero to 12 places, which only the unit cost column (NUMERIC(20,6),
// re-rounded) ever receives.
func Stored(r *big.Rat) string {
	for places := 0; places <= 12; places++ {
		if s := r.FloatString(places); ratEq(s, r) {
			return s
		}
	}
	return economics.Format(r, 12)
}

func ratEq(s string, r *big.Rat) bool {
	x, ok := new(big.Rat).SetString(s)
	return ok && x.Cmp(r) == 0
}

// Rat parses a stored decimal (NUMERIC::text).
func Rat(s string) (*big.Rat, error) { return economics.Decimal(s) }

// Amount reads a printed amount exactly (extraction.ParseAmount: decimal
// commas refused, never a guess).
func Amount(s string) (*big.Rat, bool) {
	r, _, ok := extraction.ParseAmount(s)
	return r, ok
}

// Quantity reads a printed quantity.
func Quantity(s string) (*big.Rat, bool) { return extraction.ParseQuantity(s) }

var months = map[string]time.Month{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8,
	"sep": 9, "sept": 9, "oct": 10, "nov": 11, "dec": 12}

var (
	ymd = regexp.MustCompile(`^(\d{4})[-./](\d{1,2})[-./](\d{1,2})$`)
	dmy = regexp.MustCompile(`^(\d{1,2})[-./ ]([A-Za-z]{3,9})[-./ ,]*(\d{2}|\d{4})$`)
	mdy = regexp.MustCompile(`^([A-Za-z]{3,9})[-./ ]+(\d{1,2})(?:st|nd|rd|th)?[,]?[-./ ]+(\d{4})$`)
)

// ParseDate reads a printed invoice date in an unambiguous form:
// 2026-11-03, 2026.11.03, 2026/11/03, 01-Nov-26, 1 November 2026,
// Nov 1, 2026. All-numeric day-first or month-first forms (03/11/2026) are
// refused: the reviewer corrects them to YYYY-MM-DD.
func ParseDate(s string) (time.Time, bool) {
	t := strings.TrimSpace(s)
	var y, m, d int
	switch {
	case ymd.MatchString(t):
		p := ymd.FindStringSubmatch(t)
		y, m, d = atoi(p[1]), atoi(p[2]), atoi(p[3])
	case dmy.MatchString(t):
		p := dmy.FindStringSubmatch(t)
		mon, ok := monthOf(p[2])
		if !ok {
			return time.Time{}, false
		}
		y, m, d = year(p[3]), int(mon), atoi(p[1])
	case mdy.MatchString(t):
		p := mdy.FindStringSubmatch(t)
		mon, ok := monthOf(p[1])
		if !ok {
			return time.Time{}, false
		}
		y, m, d = atoi(p[3]), int(mon), atoi(p[2])
	default:
		return time.Time{}, false
	}
	out := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	if out.Year() != y || int(out.Month()) != m || out.Day() != d || y < 2000 || y > 2100 {
		return time.Time{}, false
	}
	return out, true
}

func monthOf(s string) (time.Month, bool) {
	k := strings.ToLower(s)
	if m, ok := months[k]; ok {
		return m, true
	}
	for name, m := range months {
		full := strings.ToLower(time.Month(m).String())
		if k == full && strings.HasPrefix(full, name) {
			return m, true
		}
	}
	return 0, false
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func year(s string) int {
	if len(s) == 2 {
		return 2000 + atoi(s)
	}
	return atoi(s)
}

// Currency reads a printed currency: a three-letter ISO code, or "US$".
// A bare "$" is refused (it is also CAD, HKD, AUD, …).
func Currency(s string) (string, bool) {
	t := strings.ToUpper(strings.TrimSpace(s))
	if t == "US$" || t == "US DOLLAR" || t == "US DOLLARS" {
		return "USD", true
	}
	if len(t) == 3 && strings.IndexFunc(t, func(r rune) bool { return r < 'A' || r > 'Z' }) < 0 {
		return t, true
	}
	return "", false
}
