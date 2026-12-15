// Package skuguide encodes the DevMoto SKU Construction Standard that the
// reservation workflow applies. The platform-owned, versioned text lives in
// shop_docs (docs/sku-guideline/); this package must match the version it
// names. When the guideline changes: update the tables and gates here, the
// Go fixtures in skuguide_test.go, and Version — in the same change.
//
// Only rules the written guideline states are enforced. Where the text is
// silent or ambiguous, or conflicts with existing catalog usage, the
// affected input is *gated*: it can be previewed but not reserved until an
// owner decision is recorded (see OpenDecisions). Examples are never
// treated as rules.
package skuguide

// Version is the guideline version this package implements. Every
// reservation records it.
const Version = "1.3"

// BaselineVersion is the supplied baseline the current version derives from.
const BaselineVersion = "1.1"

// DocURL is the stable, rendered link (GitHub Pages) to the current edition.
const DocURL = "https://hegarty.github.io/shop_docs/sku-guideline/current.html"

// Code is one directory entry.
type Code struct {
	Code    string
	Meaning string
	Note    string
}

// Categories: the §3 directory (v1.3 lists IGN and PLT there and adds HDW,
// decision D5). KIT is not a category; it is only the final -KIT suffix (§11).
var Categories = []Code{
	{"BRK", "Brakes", "Calipers, brackets, levers, brake mounts, reservoirs, rotors"},
	{"PEG", "Foot pegs", "Pegs, peg brackets, peg-related mounting hardware"},
	{"HBR", "Handlebars", "Bars and bar-specific variants"},
	{"DMT", "Direct mounts", "Stem/direct-mount components; distinguish from handlebars"},
	{"SUS", "Suspension", "Links, shocks, forks, suspension mounting parts"},
	{"WHL", "Wheels", "Rims, wheels, hubs, wheel sets"},
	{"BDY", "Body / trim", "Covers, guards, panels, ignition covers"},
	{"LGT", "Lighting", "Headlights, taillights, light mounts"},
	{"THR", "Throttle", "Throttle units and related assemblies"},
	{"SPR", "Sprockets", "Sprockets and tooth-count variants"},
	{"SHL", "Shift locks", "Shift-lock products and bundles"},
	{"DRV", "Drivetrain", "Chains, belt parts and drivetrain items not covered by SPR"},
	{"CTL", "Controls", "Switches, buttons, grips and control accessories"},
	{"BAT", "Battery / power", "Battery accessories and electrical power parts"},
	{"IGN", "Ignition / key", "Standalone ignition assembly; use BDY for a decorative ignition cover (§12)"},
	{"PLT", "Plate", "Distinct plate product when BRK, DMT or BDY would be misleading (§12)"},
	{"HDW", "Hardware", "Fastener sets that span the whole bike, e.g. HDW-UB-TI-BB-KIT (D5)"},
	{"ACC", "Accessories", "Last resort; review before assigning"},
}

// Models: §4 bike/fitment codes. The slice order IS the required order for
// multiple models (decision D2); new codes are appended, never inserted.
var Models = []Code{
	{"UB", "Surron Ultra Bee", "Use when specific to Ultra Bee"},
	{"LBX", "Surron Light Bee X", "Use for LBX fitment"},
	{"XXX", "Talaria XXX", "Use for Talaria XXX"},
	{"ER", "E Ride", "Use only when the product's stated compatibility supports it"},
	{"S73", "Super73", "Use for Super73-specific products"},
	{"YZ", "Yozma", ""},
	{"TUT", "Tuttio", ""},
	{"RTM", "RTR (the bike)", "RTR means rotor (§5)"},
	{"TL", "Talaria, more than one model", "Not combined with XXX or MX"},
	{"MX", "Talaria MX3 / MX4 / MX5", ""},
	{"RID", "Ridstar", ""},
	{"MAC", "MacFox", ""},
	{"FAL", "Falcon", ""},
}

// talaria are the single-platform Talaria codes that TL replaces when a
// product fits more than one of them (§4).
var talaria = []string{"XXX", "MX"}

// Abbreviations: §5 and §12 item/attribute codes. The list is "common", not
// exhaustive; other uppercase tokens are allowed with a warning.
var Abbreviations = []Code{
	{"CAL", "Caliper", ""}, {"BKT", "Bracket", ""}, {"MNT", "Mount", ""}, {"CAP", "Cap", ""},
	{"RES", "Reservoir", ""}, {"LVR", "Lever", ""}, {"RTR", "Rotor", "Rotor only; the RTR bike is RTM"}, {"LNK", "Link", ""},
	{"BK", "Black", ""}, {"SV", "Silver", ""}, {"BB", "Burnt blue", "Where established and unambiguous"},
	{"PK", "Pink", "Where established and unambiguous"}, {"CF", "Carbon fiber", "Genuine carbon only (§12)"},
	{"ICF", "Imitation carbon fiber", "§12"}, {"TI", "Titanium", "Only where material or included hardware differentiates the SKU"},
	{"SID", "Side", "§12"}, {"RR", "Rear", "Only where front/rear differentiates the SKU (§12)"},
	{"318", "31.8 mm clamp diameter", ""}, {"58T", "58 teeth", "Tooth counts: <n>T"},
	{"V3", "Version 3", "Revisions: V<n>"},
}

// Filler tokens §6 says to eliminate.
var Filler = []string{"ALL", "EMOTO", "INC", "WITH", "BARS", "BOLTS"}

// VendorNamespaces: MXW- is the only vendor namespace (§2, decision D4).
var VendorNamespaces = []Code{{"MXW", "MXWraps", "Always retain MXW-; standardize only the remainder"}}

// Decision is a question the guideline settles (or has yet to settle).
type Decision struct {
	ID       string
	Question string
	Evidence string // open decisions: why it is open
	Outcome  string // closed decisions: what was decided
	Decided  string // closed decisions: owner decision date
}

// OpenDecisions lists questions the current version leaves open; inputs that
// depend on one are gated. v1.3 has none. Opening or closing one is a
// guideline change: publish a new version, then update this package.
var OpenDecisions = []Decision{}

// ClosedDecisions mirrors §16 of guideline v1.3.
var ClosedDecisions = []Decision{
	{ID: "D1", Question: "Additional fitment codes", Decided: "2026-12-15",
		Outcome: "YZ, TUT, TL, MX, RID, MAC, FAL approved; RTR stays rotor and the RTR bike is RTM."},
	{ID: "D2", Question: "Order of multiple model codes", Decided: "2026-12-15",
		Outcome: "The §4 table order."},
	{ID: "D3", Question: "1PK", Decided: "2026-12-15",
		Outcome: "No pack code means a single unit; 1PK is not used."},
	{ID: "D4", Question: "Vendor namespaces", Decided: "2026-12-15",
		Outcome: "MXW- is the only one; other vendors' products get house SKUs."},
	{ID: "D5", Question: "Category for whole-bike bolt kits", Decided: "2026-12-15",
		Outcome: "HDW; full body kits use BDY."},
}
