// Package fixtures holds the synthetic catalog the deterministic suite runs
// against. Nothing here is real store data (this repository is public).
// Shapes mirror real catalog patterns found during the guideline review
// (protected sku-/DM-/MXW- namespaces, legacy model-first kits, blank SKUs).
package fixtures

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
)

// Stable IDs referenced by tests.
const (
	LocWarehouse = "gid://shopify/Location/9001"
	LocOverflow  = "gid://shopify/Location/9002"
	LocPartner   = "gid://shopify/Location/9003"

	ProdBracket = "gid://shopify/Product/1001" // standalone
	ProdPegs    = "gid://shopify/Product/1002" // multiple variants
	ProdKit     = "gid://shopify/Product/1003" // kit with authoritative BOM
	ProdPartner = "gid://shopify/Product/1004" // Collective sku- (protected, lowercase)
	ProdKeychn  = "gid://shopify/Product/1005" // DM- protected
	ProdBlank   = "gid://shopify/Product/1006" // blank SKU
	ProdCAD     = "gid://shopify/Product/1007" // cost in a different currency
	ProdMXW     = "gid://shopify/Product/1008" // vendor namespace

	VarBracket  = "gid://shopify/ProductVariant/2001"
	VarPegBlack = "gid://shopify/ProductVariant/2002"
	VarPegSilv  = "gid://shopify/ProductVariant/2003"
	VarKit      = "gid://shopify/ProductVariant/2004"

	ItemBracket  = "gid://shopify/InventoryItem/3001"
	ItemPegBlack = "gid://shopify/InventoryItem/3002"
	ItemPegSilv  = "gid://shopify/InventoryItem/3003"
	ItemKit      = "gid://shopify/InventoryItem/3004"
	ItemPartner  = "gid://shopify/InventoryItem/3005"
	ItemKeychn   = "gid://shopify/InventoryItem/3006"
	ItemBlank    = "gid://shopify/InventoryItem/3007"
	ItemCAD      = "gid://shopify/InventoryItem/3008"
	ItemMXW      = "gid://shopify/InventoryItem/3009"

	FillerCount = 30
)

func ptr[T any](v T) *T { return &v }

// LevelTime is the source-side updatedAt the fixtures report.
var LevelTime = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func level(loc string, avail, onHand *int) catalog.Level {
	return catalog.Level{LocationID: loc, Available: avail, OnHand: onHand, UpdatedAt: ptr(LevelTime)}
}

func usd(a string) *catalog.Money { return &catalog.Money{Amount: a, Currency: "USD"} }

func single(pid, handle, title, vendor, vid, iid, sku, price string, cost *catalog.Money, levels ...catalog.Level) catalog.Product {
	var s *string
	if sku != "" {
		s = ptr(sku)
	}
	return catalog.Product{
		ID: pid, Handle: handle, Title: title, Vendor: vendor, Status: "ACTIVE",
		Variants: []catalog.Variant{{
			ID: vid, Title: "Default Title", Position: 1, SKU: s, Price: price,
			Options:       []catalog.Option{{Name: "Title", Value: "Default Title"}},
			InventoryItem: catalog.InventoryItem{ID: iid, Tracked: true, UnitCost: cost, Levels: levels},
		}},
	}
}

// Catalog returns the synthetic store.
func Catalog() catalog.Snapshot {
	s := catalog.Snapshot{
		ShopCurrency: "USD",
		Locations: []catalog.Location{
			{ID: LocWarehouse, Name: "Main Warehouse", IsActive: true},
			{ID: LocOverflow, Name: "Overflow Shelf", IsActive: true},
			{ID: LocPartner, Name: "Partner Fulfilment", IsActive: true},
		},
		Products: []catalog.Product{
			single(ProdBracket, "caliper-bracket", "Ultra Bee Caliper Bracket", "DevMoto",
				VarBracket, ItemBracket, "BRK-UB-CAL-BKT-SV", "49.99", usd("12.50"),
				level(LocWarehouse, ptr(8), ptr(10)), level(LocOverflow, ptr(0), ptr(0))),
			{
				ID: ProdPegs, Handle: "foot-pegs", Title: "Ultra Bee Foot Pegs", Vendor: "DevMoto", Status: "ACTIVE",
				Variants: []catalog.Variant{
					{ID: VarPegBlack, Title: "Black", Position: 1, SKU: ptr("PEG-UB-BK"), Price: "89.00",
						Options:       []catalog.Option{{Name: "Color", Value: "Black"}},
						InventoryItem: catalog.InventoryItem{ID: ItemPegBlack, Tracked: true, UnitCost: usd("31.2500"), Levels: []catalog.Level{level(LocWarehouse, ptr(4), ptr(5))}}},
					{ID: VarPegSilv, Title: "Silver", Position: 2, SKU: ptr("PEG-UB-SV"), Price: "89.00",
						Options:       []catalog.Option{{Name: "Color", Value: "Silver"}},
						InventoryItem: catalog.InventoryItem{ID: ItemPegSilv, Tracked: true, Levels: []catalog.Level{level(LocWarehouse, ptr(-2), ptr(0))}}},
				},
			},
			single(ProdKit, "ultra-bee-titanium-kit", "Ultra Bee Titanium Bolt Kit", "DevMoto",
				VarKit, ItemKit, "UB-TI-BB-KIT", "129.00", nil, level(LocWarehouse, ptr(3), ptr(3))),
			single(ProdPartner, "partner-grips", "Partner Grips", "Partner Co",
				"gid://shopify/ProductVariant/2005", ItemPartner, "sku-7f3a9c", "24.00", nil, level(LocPartner, nil, nil)),
			single(ProdKeychn, "keychain", "DevMoto Keychain", "DevMoto",
				"gid://shopify/ProductVariant/2006", ItemKeychn, "DM-KEYCH-BK", "9.99", usd("1.10")),
			single(ProdBlank, "unsold-sample", "Unsold Sample", "DevMoto",
				"gid://shopify/ProductVariant/2007", ItemBlank, "", "5.00", nil),
			single(ProdCAD, "imported-lever", "Imported Brake Lever", "DevMoto",
				"gid://shopify/ProductVariant/2008", ItemCAD, "BRK-UB-LVR-BK", "39.00", &catalog.Money{Amount: "20.00", Currency: "CAD"},
				level(LocWarehouse, ptr(6), ptr(6))),
			single(ProdMXW, "mxw-shift-lock", "MXW Shift Lock", "MXWraps",
				"gid://shopify/ProductVariant/2009", ItemMXW, "MXW-SHL-UB-SV-1PK", "59.00", usd("22.00")),
		},
	}
	for i := 1; i <= FillerCount; i++ {
		s.Products = append(s.Products, single(
			fmt.Sprintf("gid://shopify/Product/5%03d", i), fmt.Sprintf("filler-%02d", i), fmt.Sprintf("Zz Filler Product %02d", i), "DevMoto",
			fmt.Sprintf("gid://shopify/ProductVariant/6%03d", i), fmt.Sprintf("gid://shopify/InventoryItem/7%03d", i),
			fmt.Sprintf("BDY-FILL-%02d", i), "10.00", usd("4.00")))
	}
	return s
}

// KitsCSVPath is the synthetic authoritative BOM fixture (same column
// layout as the fulfilment provider's kit import: Kit SKU, Component SKU,
// Component Quantity). One component (SPR-TI-BB-4PK) is deliberately not
// in the catalog, so kit cost is incomplete.
func KitsCSVPath() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "testdata", "kits.csv")
}

// MustExist panics if the fixture file is missing (clear failure in tests).
func MustExist(path string) string {
	if _, err := os.Stat(path); err != nil {
		panic(err)
	}
	return path
}
