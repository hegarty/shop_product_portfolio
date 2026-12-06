// Package catalog is Product Portfolio's source-neutral model of what a
// catalog source reports (Snapshot) and the read side of the projection the
// sync writes. The Shopify adapter maps API responses into Snapshot; the
// sync, UI and tests depend only on this package's types.
package catalog

import (
	"context"
	"time"
)

// Snapshot is one complete read of the catalog from a source.
type Snapshot struct {
	// ShopCurrency is the currency of every variant price (Shopify prices
	// are in the shop's currency).
	ShopCurrency string
	Locations    []Location
	Products     []Product
	// ObservedAt is when the source was read (from the service clock).
	ObservedAt time.Time
}

// Location is a stock location.
type Location struct {
	ID       string
	Name     string
	IsActive bool
}

// Product is a Shopify product.
type Product struct {
	ID          string
	Handle      string
	Title       string
	Vendor      string
	ProductType string
	Status      string
	Variants    []Variant
}

// Option is one selected option value of a variant.
type Option struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Variant is a sellable variant. SKU is nil when Shopify's SKU is blank.
type Variant struct {
	ID            string
	Title         string
	Position      int
	Options       []Option
	SKU           *string
	Price         string // decimal string in Snapshot.ShopCurrency; "" if unknown
	InventoryItem InventoryItem
}

// Money is an exact decimal amount and its currency.
type Money struct {
	Amount   string
	Currency string
}

// InventoryItem is the stock-keeping identity behind a variant.
type InventoryItem struct {
	ID       string
	Tracked  bool
	UnitCost *Money // nil when Shopify has no cost
	Levels   []Level
}

// Level is one inventory item's quantities at one location. A nil
// quantity means the source did not report that metric — not zero.
type Level struct {
	LocationID string
	Available  *int
	OnHand     *int
	UpdatedAt  *time.Time
}

// Source reads a full catalog snapshot. Implementations must be read-only
// toward the upstream system.
type Source interface {
	Name() string
	Fetch(ctx context.Context) (*Snapshot, error)
}

// KitComponent is one line of an authoritative kit bill of materials.
type KitComponent struct {
	KitSKU       string
	ComponentSKU string
	Quantity     int
}

// CompositionSource reports kit/bundle composition from an authoritative
// BOM feed. Available reports whether a feed is configured at all; when it
// is not, composition is shown as unavailable rather than empty.
type CompositionSource interface {
	Name() string
	Available() bool
	Fetch(ctx context.Context) ([]KitComponent, error)
}
