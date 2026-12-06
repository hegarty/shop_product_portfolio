package shopify

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
)

// Page sizes keep each query's requested cost under Shopify's 1,000-point
// single-query limit (variants × levels dominates: 10 × 50).
const (
	productsPerPage  = 50
	variantsPerPage  = 10
	levelsPerItem    = 50
	locationsPerPage = 100
)

const pageInfo = `pageInfo { hasNextPage endCursor }`

// The documents below are the adapter's entire upstream surface. Each is a
// query; TestQueries_AreReadOnly checks them.
const (
	QueryShop      = `query Shop { shop { currencyCode } }`
	QueryLocations = `query Locations($after: String) {
  locations(first: 100, after: $after, includeLegacy: true, includeInactive: true) {
    nodes { id name isActive }
    ` + pageInfo + `
  }
}`
	QueryProducts = `query Products($after: String) {
  products(first: 50, after: $after, sortKey: ID) {
    nodes { id handle title vendor productType status }
    ` + pageInfo + `
  }
}`
	QueryVariants = `query Variants($after: String) {
  productVariants(first: 10, after: $after) {
    nodes {
      id title position sku price
      product { id }
      selectedOptions { name value }
      inventoryItem {
        id tracked
        unitCost { amount currencyCode }
        inventoryLevels(first: 50) {
          nodes { location { id } updatedAt quantities(names: ["available", "on_hand"]) { name quantity } }
          pageInfo { hasNextPage }
        }
      }
    }
    ` + pageInfo + `
  }
}`
)

// Queries lists every document the adapter sends.
var Queries = []string{QueryShop, QueryLocations, QueryProducts, QueryVariants}

// Source adapts a Client to catalog.Source.
type Source struct {
	Client *Client
	Now    func() time.Time
}

// Name identifies the source in sync runs and observation provenance.
func (s *Source) Name() string { return "shopify.admin_graphql." + APIVersion }

type page struct {
	Nodes    []json.RawMessage `json:"nodes"`
	PageInfo struct {
		HasNextPage bool    `json:"hasNextPage"`
		EndCursor   *string `json:"endCursor"`
	} `json:"pageInfo"`
}

func paginate(ctx context.Context, c *Client, query, field string, fn func([]json.RawMessage) error) error {
	var after *string
	for {
		vars := map[string]any{}
		if after != nil {
			vars["after"] = *after
		}
		var data map[string]page
		if err := c.Query(ctx, query, vars, &data); err != nil {
			return fmt.Errorf("%s: %w", field, err)
		}
		pg, ok := data[field]
		if !ok {
			return fmt.Errorf("%s: missing from response", field)
		}
		if err := fn(pg.Nodes); err != nil {
			return err
		}
		if !pg.PageInfo.HasNextPage || pg.PageInfo.EndCursor == nil {
			return nil
		}
		after = pg.PageInfo.EndCursor
	}
}

type variantNode struct {
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	Position int     `json:"position"`
	SKU      *string `json:"sku"`
	Price    *string `json:"price"`
	Product  struct {
		ID string `json:"id"`
	} `json:"product"`
	SelectedOptions []catalog.Option `json:"selectedOptions"`
	InventoryItem   struct {
		ID       string `json:"id"`
		Tracked  bool   `json:"tracked"`
		UnitCost *struct {
			Amount       string `json:"amount"`
			CurrencyCode string `json:"currencyCode"`
		} `json:"unitCost"`
		InventoryLevels struct {
			Nodes []struct {
				Location struct {
					ID string `json:"id"`
				} `json:"location"`
				UpdatedAt  *time.Time `json:"updatedAt"`
				Quantities []struct {
					Name     string `json:"name"`
					Quantity int    `json:"quantity"`
				} `json:"quantities"`
			} `json:"nodes"`
			PageInfo struct {
				HasNextPage bool `json:"hasNextPage"`
			} `json:"pageInfo"`
		} `json:"inventoryLevels"`
	} `json:"inventoryItem"`
}

// Fetch reads the complete catalog. It fails rather than truncate.
func (s *Source) Fetch(ctx context.Context) (*catalog.Snapshot, error) {
	c := s.Client
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	snap := &catalog.Snapshot{ObservedAt: now().UTC()}

	var shop struct {
		Shop struct {
			CurrencyCode string `json:"currencyCode"`
		} `json:"shop"`
	}
	if err := c.Query(ctx, QueryShop, nil, &shop); err != nil {
		return nil, fmt.Errorf("shop: %w", err)
	}
	snap.ShopCurrency = shop.Shop.CurrencyCode

	if err := paginate(ctx, c, QueryLocations, "locations", func(nodes []json.RawMessage) error {
		for _, n := range nodes {
			var l catalog.Location
			if err := json.Unmarshal(n, &l); err != nil {
				return err
			}
			snap.Locations = append(snap.Locations, l)
		}
		return nil
	}); err != nil {
		return nil, err
	}

	byID := map[string]*catalog.Product{}
	var order []string
	if err := paginate(ctx, c, QueryProducts, "products", func(nodes []json.RawMessage) error {
		for _, n := range nodes {
			var p catalog.Product
			if err := json.Unmarshal(n, &p); err != nil {
				return err
			}
			byID[p.ID] = &p
			order = append(order, p.ID)
		}
		return nil
	}); err != nil {
		return nil, err
	}

	if err := paginate(ctx, c, QueryVariants, "productVariants", func(nodes []json.RawMessage) error {
		for _, n := range nodes {
			var v variantNode
			if err := json.Unmarshal(n, &v); err != nil {
				return err
			}
			p, ok := byID[v.Product.ID]
			if !ok {
				// A product created between the two reads; the next sync gets it.
				continue
			}
			if v.InventoryItem.InventoryLevels.PageInfo.HasNextPage {
				return fmt.Errorf("variant %s has more than %d inventory levels; raise levelsPerItem", v.ID, levelsPerItem)
			}
			p.Variants = append(p.Variants, mapVariant(v))
		}
		return nil
	}); err != nil {
		return nil, err
	}

	for _, id := range order {
		p := byID[id]
		sort.SliceStable(p.Variants, func(i, j int) bool { return p.Variants[i].Position < p.Variants[j].Position })
		snap.Products = append(snap.Products, *p)
	}
	return snap, nil
}

func mapVariant(v variantNode) catalog.Variant {
	cv := catalog.Variant{ID: v.ID, Title: v.Title, Position: v.Position, Options: v.SelectedOptions}
	if v.SKU != nil && *v.SKU != "" {
		s := *v.SKU // preserved exactly, including case and whitespace
		cv.SKU = &s
	}
	if v.Price != nil {
		cv.Price = *v.Price
	}
	ii := v.InventoryItem
	cv.InventoryItem = catalog.InventoryItem{ID: ii.ID, Tracked: ii.Tracked}
	if ii.UnitCost != nil && ii.UnitCost.Amount != "" {
		cv.InventoryItem.UnitCost = &catalog.Money{Amount: ii.UnitCost.Amount, Currency: ii.UnitCost.CurrencyCode}
	}
	for _, l := range ii.InventoryLevels.Nodes {
		lv := catalog.Level{LocationID: l.Location.ID, UpdatedAt: l.UpdatedAt}
		for _, q := range l.Quantities {
			qty := q.Quantity
			switch q.Name {
			case "available":
				lv.Available = &qty
			case "on_hand":
				lv.OnHand = &qty
			}
		}
		cv.InventoryItem.Levels = append(cv.InventoryItem.Levels, lv)
	}
	return cv
}
