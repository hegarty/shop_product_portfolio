package costs

import (
	"fmt"
	"math/big"
	"strings"

	"github.com/hegarty/shop_product_portfolio/internal/economics"
	"github.com/hegarty/shop_product_portfolio/internal/extraction"
	"github.com/hegarty/shop_product_portfolio/internal/matching"
)

// FormField is a line value the invoice content form asks for; the rest
// stay under "all fields" (and the correction form).
type FormField struct{ Name, Label string }

// FormFields are the line values the review shows and takes as inputs, in
// order.
var FormFields = []FormField{
	{"supplier_part_no", "Supplier part no."}, {"description", "Description"}, {"color", "Color"},
	{"quantity", "Quantity"}, {"unit_of_measure", "Unit"}, {"unit_price", "Unit price"}, {"line_total", "Line total"},
}

// LineField is one value the review shows for a line. Shown is what the
// input holds; a submitted value that differs from it is stored as a
// correction to this invoice line only.
type LineField struct {
	Name, Label string
	Shown       string
	// Source is "printed", "corrected", "printed as “…”, quantity
	// removed" (tidied), "catalog" or "" (missing).
	Source string
}

// LineView is what a reviewer sees for one draft line: what was printed,
// how it is resolved (or would be), where each value came from, and the
// unit cost approval would record.
type LineView struct {
	Index       int
	Values      map[string]extraction.Value
	Resolved    *LineChoice
	Conflicts   []string
	Summary     string // the printed line, without the empty fields
	SKU         string // resolved, else printed, else from an approved mapping
	SKUSource   string // why it is prefilled
	Auto        bool   // matched automatically, not saved by anyone (owner decision B20)
	Pending     bool   // resolved to a SKU the catalog does not have yet
	ItemRef     string // the matched item, as a reviewer names it
	ItemLabel   string
	Conv        string // resolved, else inherited from the supplier's mapping, else 1 unless the invoice states a pack
	ConvSource  string
	Disposition string // resolved, else "matched"
	ChargeKind  string
	Fields      []LineField
	Preview     string // the unit cost approval would record (USD, 4 dp), or why not
}

// Lines is the review's view of every draft line, in order.
func (r *Review) Lines() []LineView {
	ix := r.index
	out := make([]LineView, len(r.Draft.Lines))
	for i, l := range r.Draft.Lines {
		var sug matching.Suggestion
		if i < len(r.Suggestions) {
			sug = r.Suggestions[i]
		}
		v := LineView{Index: i, Values: l, Disposition: Matched, Conflicts: sug.Conflicts, Summary: summary(l)}

		itemID := ""
		if c, ok := r.Resolutions.Lines[i]; ok {
			v.Resolved, v.Disposition, v.ChargeKind = &c, c.Disposition, c.ChargeKind
			if c.Auto != "" {
				v.Auto, v.SKUSource = true, "matched automatically: "+c.Auto
			}
			if c.Disposition == Matched {
				itemID, v.SKU = c.ItemID, c.SKU
				if c.Conversion().Valid() {
					v.Conv, v.ConvSource = c.Conversion().Input(), c.ConvSource
				}
				v.Pending = c.ItemID == ""
				v.Conflicts = nil
				if c.ItemID != "" {
					v.Conflicts = ix.Conflicts(c.ItemID, LineOf(l))
				}
			}
		}
		if v.Resolved == nil {
			if t := l["devmoto_sku"].String(); t != "" {
				v.SKU, v.SKUSource = t, "printed on the invoice"
			}
			if p := sug.Preselected; p != nil {
				itemID = p.ItemID
				if p.Method == matching.MethodMapping {
					v.SKUSource = "from your approved match for this supplier"
				}
				if p.Numerator > 0 {
					v.Conv, v.ConvSource = Conversion{Num: p.Numerator, Den: p.Denominator}.String(), "from your approved match"
				}
			}
		}
		it, haveItem := ix.Item(itemID)
		if haveItem {
			v.ItemRef, v.ItemLabel = it.Ref(), it.Label()
			if v.SKU == "" || v.SKUSource != "" {
				v.SKU = it.Ref()
			}
			if v.Conv == "" && r.SupplierID != 0 {
				if m, ok := ix.ItemMapping(r.SupplierID, itemID); ok {
					v.Conv, v.ConvSource = Conversion{Num: m.Numerator, Den: m.Denominator}.String(), ConvInherited
				}
			}
		} else if v.Pending {
			v.ItemRef = v.SKU
		}
		if v.Conv == "" && v.Disposition == Matched {
			if c, ok := defaultConversion(l); ok {
				v.Conv, v.ConvSource = c.Input(), ConvDefault
			}
		}
		v.Fields = r.fields(i, it, haveItem)
		v.Preview = r.previewCost(i)
		out[i] = v
	}
	return out
}

// summary is the printed line in a few words: part number, SKU,
// description, and the colour when the description does not say it.
func summary(l map[string]extraction.Value) string {
	var parts []string
	for _, f := range []string{"supplier_part_no", "devmoto_sku", "description"} {
		if t := l[f].String(); t != "" {
			parts = append(parts, t)
		}
	}
	if c := l["color"].String(); c != "" && !strings.Contains(strings.ToLower(l["description"].String()), strings.ToLower(c)) {
		parts = append(parts, c)
	}
	return strings.Join(parts, " · ")
}

// fields are line i's form values and where each came from: printed,
// corrected, tidied, or (when not printed) the matched catalog item.
func (r *Review) fields(i int, it matching.Item, haveItem bool) []LineField {
	l := r.Draft.Lines[i]
	out := make([]LineField, 0, len(FormFields))
	for _, f := range FormFields {
		lf := LineField{Name: f.Name, Label: f.Label}
		if val := l[f.Name]; val.Presence != "missing" {
			lf.Shown, lf.Source = val.String(), "printed"
			path := fmt.Sprintf("lines[%d].%s", i, f.Name)
			if r.Changed[path] {
				lf.Source = "corrected"
			} else if was, ok := r.Tidied[path]; ok {
				lf.Source = "printed as “" + was + "”, quantity removed"
			}
		} else if haveItem {
			switch f.Name {
			case "description":
				lf.Shown, lf.Source = it.Label(), "catalog"
			case "color":
				if c := it.Color(); c != "" {
					lf.Shown, lf.Source = c, "catalog"
				}
			}
		}
		out = append(out, lf)
	}
	return out
}

// previewCost is the unit cost approving line i would record, "" when it
// cannot be computed yet (unmatched, unparseable), or "needs an exchange
// rate".
func (r *Review) previewCost(i int) string {
	c, ok := r.Resolutions.Lines[i]
	if !ok || c.Disposition != Matched || !c.Conversion().Valid() {
		return ""
	}
	l := r.Draft.Lines[i]
	qty, okQ := Quantity(l["quantity"].String())
	total, okT := Amount(l["line_total"].String())
	if !okQ || !okT || qty.Sign() <= 0 {
		return ""
	}
	var fx *big.Rat
	if cur, _ := Currency(r.Draft.Header["currency"].String()); cur != ShopCurrency {
		rate, ok := Amount(r.Resolutions.Terms.FXRate)
		if !ok || rate.Sign() <= 0 {
			return "needs an exchange rate"
		}
		fx = rate
	}
	u, err := UnitCost(total, fx, InventoryQty(qty, c.Conversion()))
	if err != nil {
		return ""
	}
	return economics.Format(u, 4)
}
