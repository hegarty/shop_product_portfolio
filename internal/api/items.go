package api

import (
	"context"
	"strings"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/economics"
	"github.com/hegarty/shop_product_portfolio/internal/family"
	"github.com/hegarty/shop_product_portfolio/internal/items"
	"github.com/hegarty/shop_product_portfolio/internal/sales"
)

// Items (ADR 0011): grouping, titles, totals, costs and margins come from
// internal/items, as on the item pages.

// itemCursor is the position after an item in the list order.
type itemCursor struct {
	Title string `json:"t"`
	Key   string `json:"k"`
}

func (c itemCursor) before(g *items.Group) bool {
	if t := strings.ToLower(g.Title); t != c.Title {
		return t > c.Title
	}
	return g.Key > c.Key
}

func stockScope(s catalog.StockScope) StockScope {
	return StockScope{Location: str(s.Location), Found: s.Found, Known: append([]string{}, s.Known...)}
}

func stock(onHand, available int, onHandOK, availableOK bool, stale int) Stock {
	out := Stock{Stale: stale}
	if onHandOK {
		out.OnHand = &onHand
	}
	if availableOK {
		out.Available = &available
	}
	return out
}

// ListItems pages the items in the list order, filtered by q.
func (h handlers) ListItems(ctx context.Context, req ListItemsRequestObject) (ListItemsResponseObject, error) {
	p := req.Params
	limit := limitOf(p.Limit)
	if limit < 1 || limit > catalog.MaxPage {
		return nil, catalog.ErrInvalid
	}
	var after *itemCursor
	if p.Cursor != nil {
		after = &itemCursor{}
		if err := decodeCursor(p.Cursor, after); err != nil {
			return nil, err
		}
	}
	vs, scope, err := h.s.Catalog.ActiveVariants(ctx, h.s.StockLocation)
	if err != nil {
		return nil, err
	}
	groups, _ := items.GroupVariants(vs)
	out := ListItems200JSONResponse{Items: []ItemSummary{}, Stock: stockScope(scope)}
	q := ""
	if p.Q != nil {
		q = *p.Q
	}
	for _, g := range items.Sorted(groups) {
		if (after != nil && !after.before(g)) || !g.Matches(q) {
			continue
		}
		if len(out.Items) == limit {
			last := out.Items[limit-1]
			out.NextCursor = encodeCursor(itemCursor{Title: strings.ToLower(last.Title), Key: last.Key})
			break
		}
		t := g.Totals
		out.Items = append(out.Items, ItemSummary{Key: g.Key, Name: g.Name, Title: g.Title, VariantCount: t.Variants, ProductCount: t.Products,
			Stock: stock(t.OnHand, t.Available, t.OnHandReported, t.AvailableReported, t.Stale)})
	}
	return out, nil
}

// errNoItem is an item key with no active variants.
var errNoItem = &problemError{404, "not_found", "No active variants belong to this item."}

// item loads one item's group, costed for finance.
func (h handlers) item(ctx context.Context, key string, fin bool) (*items.Group, catalog.StockScope, error) {
	if !family.ValidKey(key) {
		return nil, catalog.StockScope{}, errNoItem
	}
	vs, scope, err := h.s.Catalog.ActiveVariants(ctx, h.s.StockLocation)
	if err != nil {
		return nil, scope, err
	}
	groups, _ := items.GroupVariants(vs)
	g := groups[key]
	if g == nil {
		return nil, scope, errNoItem
	}
	if fin {
		ids := make([]string, len(g.Variants))
		for i, v := range g.Variants {
			ids[i] = v.InventoryItemID
		}
		approved, err := h.s.Costs.Latest(ctx, ids...)
		if err != nil {
			return nil, scope, err
		}
		if err := g.ApplyCosts(approved); err != nil {
			return nil, scope, err
		}
	}
	return g, scope, nil
}

// GetItem is the item page's summary and variants; sales are a separate
// request.
func (h handlers) GetItem(ctx context.Context, req GetItemRequestObject) (GetItemResponseObject, error) {
	fin := h.s.finance(session(ctx))
	g, scope, err := h.item(ctx, req.Key, fin)
	if err != nil {
		return nil, err
	}
	t := g.Totals
	out := GetItem200JSONResponse{Key: g.Key, Name: g.Name, Title: g.Title, Stock: stockScope(scope),
		Totals: ItemTotals{Variants: t.Variants, Products: t.Products, Stock: stock(t.OnHand, t.Available, t.OnHandReported, t.AvailableReported, t.Stale),
			MinPrice: money(t.MinPrice, t.PriceCur), MaxPrice: money(t.MaxPrice, t.PriceCur)},
		Products: make([]ProductRef, 0, len(g.Products)),
		Variants: make([]ItemVariant, 0, len(g.Variants))}
	for _, p := range g.Products {
		out.Products = append(out.Products, ProductRef{Id: tail(p.ID), Title: p.Title})
	}
	if fin {
		uncosted, mixed := t.Uncosted, t.MixedCurrency
		sources := append([]string{}, t.CostSources...)
		out.Totals.StockValue, out.Totals.Uncosted, out.Totals.MixedCurrency = money(t.Value, t.ValueCur), &uncosted, &mixed
		out.Totals.MinCost, out.Totals.MaxCost, out.Totals.CostSources = money(t.MinCost, t.CostCur), money(t.MaxCost, t.CostCur), &sources
	}
	for _, v := range g.Variants {
		iv := ItemVariant{Id: tail(v.VariantID), Sku: v.SKU, Title: v.Title, ProductId: tail(v.ProductID), ProductTitle: v.ProductTitle,
			InventoryItemId: tail(v.InventoryItemID), Tracked: v.Tracked, Fitment: str(v.Parts.Fitment()), Variation: str(v.Parts.Variation()),
			Price: money(v.Price, v.PriceCur), Stock: stock(v.Stock.OnHand, v.Stock.Available, v.Stock.OnHandReported, v.Stock.AvailableReported, v.Stock.Stale)}
		if fin {
			iv.UnitCost = &UnitCost{Source: UnitCostSource(v.CostStatus), Label: str(v.CostLabel)}
			if v.CostStatus != economics.SourceMissing {
				iv.UnitCost.Cost = money(v.Cost, v.CostCur)
			}
			iv.MarginLabel = str(v.MarginLabel)
		}
		out.Variants = append(out.Variants, iv)
	}
	return out, nil
}

// GetItemSales is the item page's sales section (sales.Summarize), with
// net amounts and the gross margin only for finance.
func (h handlers) GetItemSales(ctx context.Context, req GetItemSalesRequestObject) (GetItemSalesResponseObject, error) {
	fin := h.s.finance(session(ctx))
	g, _, err := h.item(ctx, req.Key, fin)
	if err != nil {
		return nil, err
	}
	if h.s.Sales == nil {
		return GetItemSales200JSONResponse{Available: false}, nil
	}
	it, err := h.s.Sales.ItemSales(ctx, g.Key, h.s.Now())
	if err != nil || !it.Available {
		return GetItemSales200JSONResponse{Available: false}, err
	}
	g.AttachSales(it)
	sm := sales.Summarize(it, g.VariantIDs())
	net := func(v string) *Money {
		if !fin {
			return nil
		}
		return money(v, sm.Currency)
	}
	units, removed, earlier, retiredUnits, loading, mixed := sm.Units, sm.Removed, sm.Earlier, sm.RetiredUnits, sm.Loading, sm.Mixed
	out := GetItemSales200JSONResponse{Available: true, Loading: &loading, BackfilledAt: utc(it.Backfilled), FirstSaleAt: utc(it.First), LastSaleAt: utc(it.Last),
		Units: &units, RemovedUnits: &removed, Net: net(sm.Net), EarlierMonths: &earlier, RetiredUnits: &retiredUnits}
	if fin {
		out.MixedCurrency = &mixed
	}
	months := make([]MonthSales, 0, len(sm.Months))
	for _, m := range sm.Months {
		months = append(months, MonthSales{Month: m.Month, Net: net(m.Net), RemovedUnits: m.Removed, Units: m.Units})
	}
	out.Months = &months
	channels := func(rows []sales.ChannelRow) *[]ChannelSales {
		cs := make([]ChannelSales, 0, len(rows))
		for _, c := range rows {
			cs = append(cs, ChannelSales{Code: c.Code, Label: c.Label, Units: c.Units, Share: c.Share, Net: net(c.Net)})
		}
		return &cs
	}
	out.Channels, out.Rollups = channels(sm.Channels), channels(sm.Rollups)
	retired := make([]RetiredSales, 0, len(sm.Retired))
	for _, r := range sm.Retired {
		retired = append(retired, RetiredSales{InactiveVariant: r.Inactive, Net: net(r.Net), Sku: r.Code, Units: r.Units})
	}
	out.Retired = &retired
	if fin {
		if m := items.GrossMarginOf(g, sm.Currency, sm.RetiredUnits); m != nil {
			out.GrossMargin = &GrossMargin{Amount: Money{Amount: m.Amount, Currency: m.Currency}, Percent: str(m.Percent),
				Net: Money{Amount: m.Net, Currency: m.Currency}, Cost: Money{Amount: m.Cost, Currency: m.Currency},
				CostedUnits: m.Costed, UncostedUnits: m.Uncosted, Partial: m.Partial, MixedCurrency: m.Mixed}
		}
	}
	return out, nil
}
