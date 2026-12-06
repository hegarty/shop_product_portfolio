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
const Version = "1.2"

// BaselineVersion is the supplied baseline the current version derives from.
const BaselineVersion = "1.1"

// DocURL is the stable link to the current guideline edition.
const DocURL = "https://github.com/hegarty/shop_docs/blob/main/docs/sku-guideline/current.html"

// Code is one directory entry.
type Code struct {
	Code    string
	Meaning string
	Note    string
}

// Categories: §3 directory plus §12 additions (IGN, PLT). KIT is listed in
// §3 but §11 (the later, approved revision) forbids starting a newly
// constructed SKU with KIT-; it is accepted only as the final -KIT suffix.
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
	{"ACC", "Accessories", "Last resort; review before assigning"},
}

// Models: §4 bike/fitment codes, in the guideline's table order. GLS is in
// the same table but is "not a bike code" and is rejected as a model.
var Models = []Code{
	{"UB", "Surron Ultra Bee", "Use when specific to Ultra Bee"},
	{"LBX", "Surron Light Bee X", "Use for LBX fitment"},
	{"XXX", "Talaria XXX", "Use for Talaria XXX"},
	{"ER", "E Ride", "Use only when the product's stated compatibility supports it"},
	{"S73", "Super73", "Use for Super73-specific products"},
}

// Abbreviations: §5 and §12 item/attribute codes. The list is "common", not
// exhaustive; other uppercase tokens are allowed with a warning.
var Abbreviations = []Code{
	{"CAL", "Caliper", ""}, {"BKT", "Bracket", ""}, {"MNT", "Mount", ""}, {"CAP", "Cap", ""},
	{"RES", "Reservoir", ""}, {"LVR", "Lever", ""}, {"RTR", "Rotor", ""}, {"LNK", "Link", ""},
	{"BK", "Black", ""}, {"SV", "Silver", ""}, {"BB", "Burnt blue", "Where established and unambiguous"},
	{"PK", "Pink", "Where established and unambiguous"}, {"CF", "Carbon fiber", "Genuine carbon only (§12)"},
	{"ICF", "Imitation carbon fiber", "§12"}, {"TI", "Titanium", "Only where material or included hardware differentiates the SKU"},
	{"SID", "Side", "§12"}, {"RR", "Rear", "Only where front/rear differentiates the SKU (§12)"},
	{"318", "31.8 mm clamp diameter", ""}, {"58T", "58 teeth", "Tooth counts: <n>T"},
	{"V3", "Version 3", "Revisions: V<n>"},
}

// Filler tokens §6 says to eliminate.
var Filler = []string{"ALL", "EMOTO", "INC", "WITH", "BARS", "BOLTS"}

// VendorNamespaces: §1/§2 define only MXW- (MXWraps fulfilment inventory).
var VendorNamespaces = []Code{{"MXW", "MXWraps", "Always retain MXW-; standardize only the remainder"}}

// Decision is an open question the guideline does not settle. Inputs that
// depend on it are gated.
type Decision struct {
	ID       string
	Question string
	Evidence string
}

// OpenDecisions mirrors "Open decisions" in guideline v1.2. Closing one is a
// guideline change: publish a new version, then update this package.
var OpenDecisions = []Decision{
	{"D1", "Which additional fitment codes are approved, and what do they mean?",
		"YZ, TL, TUT, MX, RTR, RID, MAC and FAL appear in live SKUs but not in §4."},
	{"D2", "In what fixed order are multiple model codes listed?",
		"§4 requires 'a fixed order' but does not state it."},
	{"D3", "Is 1PK a valid pack-quantity code?",
		"§5/§11 show 2PK, 4PK, 6PK, 11PK; eight live SKUs end in 1PK."},
	{"D4", "Which vendor namespaces besides MXW- are approved?",
		"§1 allows VENDOR- prefixes but §2 defines only MXW-."},
	// D5 is shown to operators but gates nothing: the operator chooses a
	// §3 category, and ACC already requires a review confirmation.
	{"D5", "What category do multi-bike titanium bolt kits use?",
		"26 live kits start with a model code (e.g. UB-TI-BB-KIT); §11 forbids KIT- first."},
}
