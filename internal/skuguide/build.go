package skuguide

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Input is what an operator enters to construct a SKU.
type Input struct {
	// Namespace is "" for house inventory or a vendor namespace (MXW).
	Namespace string `json:"namespace"`
	Category  string `json:"category"`
	// Models are fitment codes; empty for truly universal items (§4).
	Models []string `json:"models"`
	// Item is the component descriptor, one or more tokens (e.g. CAL BKT).
	Item []string `json:"item"`
	// Attributes distinguish sellable variants (color, size, material,
	// revision, side), in the order the operator wants them.
	Attributes []string `json:"attributes"`
	// PackQty is the multipack quantity (0 = not a multipack).
	PackQty int `json:"pack_qty"`
	// Kit marks a verified, BOM-backed multi-component kit (-KIT suffix).
	Kit bool `json:"kit"`
	// KitBOMConfirmed: the operator confirms the kit is BOM-backed in the
	// fulfilment provider (§11, §13).
	KitBOMConfirmed bool `json:"kit_bom_confirmed"`
	// CategoryReviewed: required for ACC, "last resort; review before
	// assigning" (§3).
	CategoryReviewed bool `json:"category_reviewed"`
}

// Severity of an Issue.
type Severity string

// Issue severities.
const (
	Error   Severity = "error"   // violates a written rule; cannot reserve
	Gated   Severity = "gated"   // depends on an open decision; cannot reserve yet
	Warning Severity = "warning" // allowed, but worth a second look
)

// Issue is one finding about an input.
type Issue struct {
	Severity Severity `json:"severity"`
	Field    string   `json:"field"`
	Message  string   `json:"message"`
	Rule     string   `json:"rule"` // guideline section or decision ID
}

// Result is a preview.
type Result struct {
	SKU     string  `json:"sku"`
	Version string  `json:"version"`
	Issues  []Issue `json:"issues"`
	Input   Input   `json:"input"`
}

// Reservable reports whether the SKU may be reserved (no errors, no gates).
func (r Result) Reservable() bool {
	for _, i := range r.Issues {
		if i.Severity == Error || i.Severity == Gated {
			return false
		}
	}
	return r.SKU != ""
}

// Key is the comparison key for uniqueness checks: surrounding whitespace
// removed and case folded. It is deliberately stricter than byte equality —
// two SKUs differing only in case would collide in any case-insensitive
// downstream system (warehouse, barcode, spreadsheet lookups) — and it is
// never stored or shown in place of the exact SKU.
func Key(sku string) string { return strings.ToUpper(strings.TrimSpace(sku)) }

var (
	tokenRe = regexp.MustCompile(`^[A-Z0-9]+$`)
	packRe  = regexp.MustCompile(`^\d+PK$`)
)

func codeIn(list []Code, c string) bool {
	return slices.ContainsFunc(list, func(x Code) bool { return x.Code == c })
}

func clean(tokens []string) []string {
	var out []string
	for _, t := range tokens {
		for _, part := range strings.FieldsFunc(t, func(r rune) bool { return r == '-' || r == ' ' || r == ',' }) {
			if p := strings.ToUpper(strings.TrimSpace(part)); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

// Normalize uppercases and splits operator input without changing meaning.
func Normalize(in Input) Input {
	in.Namespace = strings.ToUpper(strings.TrimSpace(in.Namespace))
	in.Category = strings.ToUpper(strings.TrimSpace(in.Category))
	in.Models = clean(in.Models)
	in.Item = clean(in.Item)
	in.Attributes = clean(in.Attributes)
	return in
}

// Build validates an input against the guideline and constructs the SKU.
// The SKU is returned even when not reservable, so the preview can show it.
func Build(raw Input) Result {
	in := Normalize(raw)
	r := Result{Version: Version, Input: in}
	add := func(sev Severity, field, rule, format string, a ...any) {
		r.Issues = append(r.Issues, Issue{Severity: sev, Field: field, Rule: rule, Message: fmt.Sprintf(format, a...)})
	}

	// Namespace (§1, §2).
	switch {
	case in.Namespace == "":
	case codeIn(VendorNamespaces, in.Namespace):
	default:
		add(Error, "namespace", "D4", "%q is not a vendor namespace: MXW- is the only one, and other vendors' products get house SKUs", in.Namespace)
	}

	// Category (§3, §11, §12).
	switch {
	case in.Category == "":
		add(Error, "category", "§1", "a category is required: the first meaningful segment must identify it")
	case in.Category == "KIT":
		add(Error, "category", "§11", "do not start a new SKU with KIT-; choose the component category and mark it as a kit (-KIT suffix)")
	case !codeIn(Categories, in.Category):
		add(Error, "category", "§3", "%q is not in the category directory; do not create a new code per product", in.Category)
	case in.Category == "ACC" && !in.CategoryReviewed:
		add(Error, "category", "§3", "ACC is a last resort: confirm the category was reviewed before assigning it")
	}

	// Models (§4).
	seen := map[string]bool{}
	for _, m := range in.Models {
		switch {
		case seen[m]:
			add(Error, "models", "§4", "model %q is listed twice", m)
		case m == "GLS":
			add(Error, "models", "§4", "GLS is not a bike code; use it as an attribute only for a verified product line")
		case m == "RTR":
			add(Error, "models", "D1", "RTR means rotor; the RTR bike's fitment code is RTM")
		case !codeIn(Models, m):
			add(Error, "models", "D1", "%q is not an approved fitment code; a new code needs a new guideline version", m)
		}
		seen[m] = true
	}
	if !modelsInOrder(in.Models) {
		add(Error, "models", "D2", "list models in the §4 table order: %s", strings.Join(modelCodes(), ", "))
	}
	if n := countIn(in.Models, talaria); n > 1 || (n == 1 && slices.Contains(in.Models, "TL")) {
		add(Error, "models", "§4", "for more than one Talaria model use TL alone, not XXX, MX or TL together")
	}

	// Item and attributes (§5, §6, §11, §12).
	if len(in.Item) == 0 && len(in.Attributes) == 0 && in.PackQty == 0 && !in.Kit {
		add(Error, "item", "§1", "add an item or attribute segment: a category and model alone do not identify a sellable variant")
	} else if len(in.Item) == 0 {
		add(Warning, "item", "§1", "no item segment — fine when the category itself names the product (as in SHL-UB-SV-2PK), otherwise add one")
	}
	check := func(field string, toks []string) {
		for _, t := range toks {
			switch {
			case !tokenRe.MatchString(t):
				add(Error, field, "§6", "%q: new SKUs use only uppercase letters, digits and hyphens", t)
			case slices.Contains(Filler, t):
				add(Error, field, "§6", "%q is filler the guideline says to eliminate", t)
			case t == "KIT":
				add(Error, field, "§11", "KIT is only the final segment; use the kit option instead")
			case packRe.MatchString(t):
				add(Error, field, "§5", "%q is a pack quantity; use the pack quantity field", t)
			case t == "CF":
				add(Warning, field, "§12", "CF means genuine carbon fiber; imitation carbon is ICF")
			case t == in.Category || seen[t]:
				add(Warning, field, "§6", "%q repeats the category or a model code", t)
			case !codeIn(Abbreviations, t) && !codeIn(Models, t):
				add(Warning, field, "§5", "%q is not in the guideline's abbreviation list; check it is established and unambiguous", t)
			}
		}
	}
	check("item", in.Item)
	check("attributes", in.Attributes)

	// Pack quantity and kit (§5, §11).
	switch {
	case in.PackQty < 0:
		add(Error, "pack_qty", "§5", "pack quantity cannot be negative")
	case in.PackQty == 1:
		add(Error, "pack_qty", "D3", "a single unit has no pack code; 1PK is not used (leave the pack quantity empty)")
	}
	if in.Kit {
		if !in.KitBOMConfirmed {
			add(Error, "kit", "§11", "-KIT is reserved for verified multi-component kits: confirm the kit is BOM-backed")
		}
		if in.PackQty > 0 {
			add(Error, "kit", "§11", "a kit uses -KIT and an ordinary multipack uses a quantity code — not both")
		}
	}

	// Assemble.
	var parts []string
	if in.Namespace != "" {
		parts = append(parts, in.Namespace)
	}
	if in.Category != "" {
		parts = append(parts, in.Category)
	}
	parts = append(parts, in.Models...)
	parts = append(parts, in.Item...)
	parts = append(parts, in.Attributes...)
	if in.PackQty > 0 {
		parts = append(parts, strconv.Itoa(in.PackQty)+"PK")
	}
	if in.Kit {
		parts = append(parts, "KIT")
	}
	r.SKU = strings.Join(parts, "-")

	if err := CheckNotProtected(r.SKU); err != "" {
		add(Error, "sku", "§2", "%s", err)
	}
	if n := len(r.SKU); n > 25 {
		add(Warning, "sku", "§6", "%d characters; prefer 12–25 where possible without losing a real variant distinction", n)
	}
	return r
}

// CheckNotProtected returns a message if sku would claim a protected
// namespace a newly constructed SKU must not use (§2).
func CheckNotProtected(sku string) string {
	switch {
	case strings.HasPrefix(strings.ToLower(sku), "sku-"):
		return "sku- identifiers are protected external/collective identifiers"
	case strings.HasPrefix(strings.ToUpper(sku), "DM-"):
		return "DM- is the protected titanium SKU convention"
	}
	return ""
}

// Namespace classifies an existing (imported) SKU for display. Imported
// values are never altered.
func Namespace(sku string) string {
	switch {
	case strings.TrimSpace(sku) == "":
		return "blank — flag for review (§2)"
	case strings.HasPrefix(sku, "sku-"):
		return "sku- protected"
	case strings.HasPrefix(sku, "DM-"):
		return "DM- protected"
	case strings.HasPrefix(sku, "MXW-"):
		return "MXW- vendor namespace"
	}
	first := strings.SplitN(sku, "-", 2)[0]
	if codeIn(Categories, first) {
		return "category " + first
	}
	return "legacy — frozen, kept as is (§2)"
}

func modelCodes() []string {
	out := make([]string, len(Models))
	for i, m := range Models {
		out[i] = m.Code
	}
	return out
}

// modelsInOrder reports whether the known codes in ms follow the §4 table
// order. Unknown codes are reported separately and ignored here.
func modelsInOrder(ms []string) bool {
	last := -1
	for _, m := range ms {
		i := slices.Index(modelCodes(), m)
		if i < 0 {
			continue
		}
		if i < last {
			return false
		}
		last = i
	}
	return true
}

func countIn(ms, set []string) int {
	n := 0
	for _, m := range ms {
		if slices.Contains(set, m) {
			n++
		}
	}
	return n
}
