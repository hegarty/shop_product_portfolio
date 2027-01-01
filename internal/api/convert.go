package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/economics"
	"github.com/hegarty/shop_product_portfolio/internal/suppliers"
	"github.com/hegarty/shop_product_portfolio/internal/valuation"
)

// Shopify IDs travel as their numeric tail (ADR 0012).
var gidRe = regexp.MustCompile(`^gid://shopify/[A-Za-z]+/(\d+)$`)

func tail(gid string) string {
	if m := gidRe.FindStringSubmatch(gid); m != nil {
		return m[1]
	}
	return ""
}

func gid(kind, n string) string { return "gid://shopify/" + kind + "/" + n }

// tailPtr is tail, absent when the ID is empty.
func tailPtr(g string) *string {
	if t := tail(g); t != "" {
		return &t
	}
	return nil
}

func str(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// money is an amount, absent when there is none.
func money(v, cur string) *Money {
	if v == "" {
		return nil
	}
	return &Money{Amount: v, Currency: cur}
}

func unitCost(u economics.UnitCost, label string) *UnitCost {
	out := &UnitCost{Source: UnitCostSource(u.Source), Label: str(label)}
	if u.Source != economics.SourceMissing {
		out.Cost = money(valuation.Shown(u), u.Currency)
	}
	return out
}

func unitMargin(m economics.Margin, label string) *UnitMargin {
	out := &UnitMargin{Status: UnitMarginStatus(m.Status), Label: label}
	if m.Status == economics.OK {
		out.GrossProfit = money(m.GrossProfit, m.Currency)
		out.Percent = str(m.MarginPct)
	}
	return out
}

func supplierRefs(in []suppliers.Supplier) []Supplier {
	out := make([]Supplier, 0, len(in))
	for _, s := range in {
		out = append(out, Supplier{Id: s.ID, Name: s.Name})
	}
	return out
}

// errBadCursor is a cursor this server did not issue.
var errBadCursor = errors.New("the cursor is not one this API issued; start from the first page")

// encodeCursor makes a store cursor opaque (ADR 0012).
func encodeCursor(v any) *string {
	b, _ := json.Marshal(v)
	c := base64.RawURLEncoding.EncodeToString(b)
	return &c
}

func decodeCursor(c *string, v any) error {
	if c == nil {
		return nil
	}
	b, err := base64.RawURLEncoding.DecodeString(*c)
	if err != nil || json.Unmarshal(b, v) != nil {
		return errBadCursor
	}
	return nil
}

// limitOf is the page size, default 50.
func limitOf(l *int) int {
	if l == nil {
		return 50
	}
	return *l
}

// problemError is a request error with its problem code, for handlers
// that refuse input before calling the domain.
type problemError struct {
	status int
	code   string
	msg    string
}

func (e *problemError) Error() string { return e.msg }

func badRequest(code, msg string) error {
	return &problemError{http.StatusBadRequest, code, msg}
}
