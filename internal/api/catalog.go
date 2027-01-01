package api

import (
	"context"
	"net/http"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/costs"
	"github.com/hegarty/shop_product_portfolio/internal/economics"
	"github.com/hegarty/shop_product_portfolio/internal/family"
	"github.com/hegarty/shop_product_portfolio/internal/valuation"
	openapi_types "github.com/oapi-codegen/runtime/types"
)

// ListProducts pages the catalog list by key (catalog.ProductsAfter). The
// cost filters reveal costs, so they need finance:read; an unknown filter
// value is a 400.
func (h handlers) ListProducts(ctx context.Context, req ListProductsRequestObject) (ListProductsResponseObject, error) {
	sess, p := session(ctx), req.Params
	fin := h.s.finance(sess)
	var f catalog.ProductFilter
	if p.Cost != nil || p.Supplier != nil {
		if !fin {
			return nil, &problemError{http.StatusForbidden, "finance_filter", "Filtering by cost or supplier reveals costs; it needs finance:read."}
		}
		if p.Cost != nil {
			if *p.Cost != ListProductsParamsCostMissing {
				return nil, badRequest("invalid_filter", "cost must be \"missing\".")
			}
			f.MissingCost = true
		}
		if p.Supplier != nil {
			if *p.Supplier < 1 {
				return nil, badRequest("invalid_filter", "supplier must be a supplier ID.")
			}
			f.SupplierID = *p.Supplier
		}
	}
	var after *catalog.ProductCursor
	if p.Cursor != nil {
		after = &catalog.ProductCursor{}
		if err := decodeCursor(p.Cursor, after); err != nil {
			return nil, err
		}
	}
	rows, next, err := h.s.Catalog.ProductsAfter(ctx, f, after, limitOf(p.Limit))
	if err != nil {
		return nil, err
	}
	out := ListProducts200JSONResponse{Items: make([]ProductSummary, 0, len(rows))}
	for _, r := range rows {
		ps := ProductSummary{Id: tail(r.ID), Title: r.Title, Vendor: r.Vendor, Status: r.Status, Kind: ProductSummaryKind(r.Kind()),
			VariantCount: r.VariantCount, Skus: r.SKUs, KitByName: r.KitByName, Removed: r.Removed}
		if fin {
			n := r.ApprovedVariants
			ps.ApprovedVariants = &n
			if r.LatestCostDate != nil {
				ps.LatestCostDate = &openapi_types.Date{Time: r.LatestCostDate.UTC()}
			}
			pref := r.Preferred
			ps.PreferredSuppliers = &pref
		}
		out.Items = append(out.Items, ps)
	}
	if next != nil {
		out.NextCursor = encodeCursor(next)
	}
	return out, nil
}

// GetProduct is the product page's content: each variant's cost by the
// precedence (valuation.Value) and its kit cost (valuation.Kit), as the
// HTML page computes them.
func (h handlers) GetProduct(ctx context.Context, req GetProductRequestObject) (GetProductResponseObject, error) {
	fin := h.s.finance(session(ctx))
	p, err := h.s.Catalog.GetProduct(ctx, gid("Product", req.Id))
	if err != nil {
		return nil, err
	}
	sync, err := h.s.Catalog.Sync(ctx)
	if err != nil {
		return nil, err
	}
	approved := map[string]costs.CostRecord{}
	if fin {
		var ids []string
		for _, v := range p.Variants {
			ids = append(ids, v.InventoryItemID)
			for _, c := range v.Components {
				if c.InventoryItemID != "" {
					ids = append(ids, c.InventoryItemID)
				}
			}
		}
		if approved, err = h.s.Costs.Latest(ctx, ids...); err != nil {
			return nil, err
		}
	}
	recOf := func(id string) *costs.CostRecord {
		if c, ok := approved[id]; ok {
			return &c
		}
		return nil
	}
	out := GetProduct200JSONResponse{Id: tail(p.ID), Handle: p.Handle, Title: p.Title, Vendor: p.Vendor, ProductType: p.ProductType, Status: p.Status,
		FirstSeenAt: p.FirstSeen.UTC(), LastSeenAt: p.LastSeen.UTC(), Removed: p.Removed, CompositionFeed: sync.CompositionStatus == "available",
		Variants: make([]Variant, 0, len(p.Variants))}
	for _, v := range p.Variants {
		vo := Variant{Id: tail(v.VariantID), Title: v.Title, Position: v.Position, Options: make([]Option, 0, len(v.Options)), Sku: v.SKU,
			Price: money(v.Price, v.PriceCur), InventoryItemId: tail(v.InventoryItemID), Tracked: v.Tracked, Removed: v.Removed,
			KitByName: v.IsKitByName(), SkuHistory: make([]SKUObservation, 0, len(v.SKUHistory)),
			CompositionSource: str(v.CompositionSource), CompositionObservedAt: utc(v.CompositionObserved)}
		if fp, ok := family.Parse(v.SKU); ok {
			vo.Item = &fp.Key
		}
		for _, o := range v.Options {
			vo.Options = append(vo.Options, Option{Name: o.Name, Value: o.Value})
		}
		for _, o := range v.SKUHistory {
			vo.SkuHistory = append(vo.SkuHistory, SKUObservation{Sku: o.SKU, FirstSeenAt: o.FirstSeen.UTC(), LastSeenAt: o.LastSeen.UTC()})
		}
		sups, err := h.s.Suppliers.ForItem(ctx, v.InventoryItemID)
		if err != nil {
			return nil, err
		}
		vo.Suppliers = supplierRefs(sups)
		comps := v.Components
		if fin {
			u, err := valuation.Value(recOf(v.InventoryItemID), economics.Amount{Value: v.Cost, Currency: v.CostCur}, economics.Amount{Value: v.Price, Currency: v.PriceCur})
			if err != nil {
				return nil, err
			}
			vo.UnitCost, vo.Margin = unitCost(u.Cost, u.CostLabel), unitMargin(u.Margin, u.MarginLabel)
			if len(v.Components) > 0 {
				var k economics.KitCost
				if comps, k, err = valuation.Kit(v.Components, recOf); err != nil {
					return nil, err
				}
				kc := &KitCost{Status: string(k.Status), Missing: append([]string{}, k.Missing...)}
				if k.Status == economics.OK {
					kc.Total = money(k.Total, k.Currency)
				}
				vo.KitCost = kc
			}
		}
		if len(comps) > 0 {
			cs := make([]KitComponent, 0, len(comps))
			for _, c := range comps {
				kc := KitComponent{ComponentSku: c.ComponentSKU, Quantity: c.Quantity, InventoryItemId: tailPtr(c.InventoryItemID),
					CurrentSku: str(c.CurrentSKU), ProductTitle: str(c.ProductTitle)}
				if fin {
					kc.Cost = money(c.Cost, c.CostCur)
				}
				cs = append(cs, kc)
			}
			vo.Components = &cs
		}
		out.Variants = append(out.Variants, vo)
	}
	return out, nil
}

// GetInventoryItem is the inventory item page's content; Financials come
// from valuation.Reader.Item, as on the page.
func (h handlers) GetInventoryItem(ctx context.Context, req GetInventoryItemRequestObject) (GetInventoryItemResponseObject, error) {
	id := gid("InventoryItem", req.Id)
	it, err := h.s.Catalog.Item(ctx, id)
	if err != nil {
		return nil, err
	}
	states, _, err := h.s.Catalog.Inventory(ctx, id)
	if err != nil {
		return nil, err
	}
	sups, err := h.s.Suppliers.ForItem(ctx, id)
	if err != nil {
		return nil, err
	}
	out := GetInventoryItem200JSONResponse{Id: tail(it.InventoryItemID), Sku: it.SKU, VariantTitle: it.VariantTitle, ProductId: tailPtr(it.ProductID),
		ProductTitle: it.ProductTitle, Removed: it.Removed, Levels: make([]Level, 0, len(states)), Suppliers: supplierRefs(sups)}
	for _, st := range states {
		l := Level{LocationId: tail(st.LocationID), LocationName: st.LocationName, Metric: LevelMetric(st.Metric), State: LevelState(st.State),
			LastConfirmedAt: utc(st.LastConfirmed), Source: str(st.Source)}
		if st.State != "no_data" {
			q := st.Quantity
			l.Quantity = &q
		}
		out.Levels = append(out.Levels, l)
	}
	if h.s.finance(session(ctx)) {
		f, err := valuation.Reader{Costs: h.s.Costs, Catalog: h.s.Catalog, Suppliers: h.s.Suppliers}.Item(ctx, id)
		if err != nil {
			return nil, err
		}
		out.Financials = financials(f)
	}
	return out, nil
}

func financials(f *valuation.Item) *Financials {
	out := &Financials{UnitCost: *unitCost(f.Cost, f.CostLabel), Margin: *unitMargin(f.Margin, f.MarginLabel), Price: money(f.Price, f.PriceCur),
		CostHistory: make([]CostRecord, 0, len(f.History)), Relationships: make([]Relationship, 0, len(f.Relationships)),
		PriceHistory: make([]PricePoint, 0, len(f.Prices))}
	if f.Current != nil {
		id := f.Current.ID
		out.CurrentCostRecordId = &id
	}
	for _, c := range f.History {
		out.CostHistory = append(out.CostHistory, costRecord(c))
	}
	for _, r := range f.Relationships {
		out.Relationships = append(out.Relationships, Relationship{Id: r.ID, Supplier: Supplier{Id: r.SupplierID, Name: r.SupplierName}, Preferred: r.Preferred,
			EffectiveFrom: r.EffectiveFrom.UTC(), EffectiveTo: utc(r.EffectiveTo), SourceInvoiceId: r.SourceInvoiceID, CreatedBy: r.CreatedBy,
			CreatedAt: r.CreatedAt.UTC(), ClosedBy: r.ClosedBy})
	}
	for _, p := range f.Prices {
		out.PriceHistory = append(out.PriceHistory, PricePoint{Price: money(p.Price, p.PriceCur), ShopifyCost: money(p.Cost, p.CostCur), ObservedAt: p.ObservedAt.UTC()})
	}
	return out
}

func costRecord(c costs.CostRecord) CostRecord {
	return CostRecord{Id: c.ID, Kind: CostRecordKind(c.Kind), Supplier: Supplier{Id: c.SupplierID, Name: c.SupplierName}, InvoiceId: c.InvoiceID,
		InvoiceNo: c.InvoiceNo, DocumentId: c.DocumentID, EffectiveDate: openapi_types.Date{Time: c.EffectiveDate}, RecordedAt: c.RecordedAt.UTC(),
		Currency: c.Currency, FxRate: c.FXRate, PurchaseQty: c.PurchaseQty, Conversion: c.Conv.Input(), InventoryQty: c.InventoryQty,
		LineTotal: c.LineTotal, UnitCost: Money{Amount: c.UnitCost, Currency: c.ShopCurrency}, Reason: c.Reason, SupersedesId: c.SupersedesID,
		SupersededBy: c.SupersededBy, ApprovedBy: c.ApprovedBy, ApprovedAt: c.ApprovedAt.UTC()}
}

// GetInventoryHistory lists every recorded change point, newest first.
func (h handlers) GetInventoryHistory(ctx context.Context, req GetInventoryHistoryRequestObject) (GetInventoryHistoryResponseObject, error) {
	id := gid("InventoryItem", req.Id)
	if _, err := h.s.Catalog.Item(ctx, id); err != nil {
		return nil, err
	}
	_, hist, err := h.s.Catalog.Inventory(ctx, id)
	if err != nil {
		return nil, err
	}
	out := GetInventoryHistory200JSONResponse{Items: make([]Observation, 0, len(hist))}
	for _, o := range hist {
		out.Items = append(out.Items, Observation{LocationId: tail(o.LocationID), LocationName: o.LocationName, Metric: ObservationMetric(o.Metric),
			Quantity: o.Quantity, Source: o.Source, FirstObservedAt: o.FirstObserved.UTC(), LastConfirmedAt: o.LastConfirmed.UTC(),
			SourceUpdatedAt: utc(o.SourceUpdatedAt)})
	}
	return out, nil
}

// GetSyncStatus reports the latest sync; stale after StaleAfter without a
// successful one, as the pages' banner says.
func (h handlers) GetSyncStatus(ctx context.Context, _ GetSyncStatusRequestObject) (GetSyncStatusResponseObject, error) {
	st, err := h.s.Catalog.Sync(ctx)
	if err != nil {
		return nil, err
	}
	after := h.s.StaleAfter
	if after == 0 {
		after = 2 * time.Hour
	}
	stale := st.LastSuccess == nil || h.s.Now().Sub(*st.LastSuccess) > after
	return GetSyncStatus200JSONResponse{LastSuccessAt: utc(st.LastSuccess), LastFinishedAt: utc(st.LastFinished), LastStatus: str(st.LastStatus),
		LastError: str(st.LastError), Stale: stale, CompositionStatus: st.CompositionStatus, CompositionSource: str(st.CompositionSource),
		Source: str(st.Source)}, nil
}
