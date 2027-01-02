package api

import (
	"context"
	"net/http"

	"github.com/hegarty/shop_product_portfolio/internal/suppliers"
	openapi_types "github.com/oapi-codegen/runtime/types"
)

// errFinanceOff: aliases, relationships and invoices exist only where cost
// intelligence is on (FINANCE_ENABLED), as on the supplier page.
var errFinanceOff = &problemError{http.StatusNotFound, "finance_disabled", "Cost intelligence is not enabled here."}

// ListSuppliers is every supplier, by name (small: no paging).
func (h handlers) ListSuppliers(ctx context.Context, _ ListSuppliersRequestObject) (ListSuppliersResponseObject, error) {
	list, err := h.s.Suppliers.List(ctx)
	if err != nil {
		return nil, err
	}
	out := ListSuppliers200JSONResponse{Items: make([]SupplierRecord, 0, len(list))}
	for _, s := range list {
		out.Items = append(out.Items, supplierRecord(s))
	}
	return out, nil
}

func supplierRecord(s suppliers.Supplier) SupplierRecord {
	return SupplierRecord{Id: s.ID, Name: s.Name, ContactEmail: str(s.ContactEmail), Notes: str(s.Notes), CreatedBy: s.CreatedBy,
		CreatedAt: s.CreatedAt.UTC(), ItemCount: s.ItemCount}
}

// GetSupplier is one supplier.
func (h handlers) GetSupplier(ctx context.Context, req GetSupplierRequestObject) (GetSupplierResponseObject, error) {
	s, err := h.s.Suppliers.Get(ctx, req.Id)
	if err != nil {
		return nil, err
	}
	return GetSupplier200JSONResponse(supplierRecord(s)), nil
}

// supplier checks the supplier exists (404 otherwise), and that cost
// intelligence is on when finance is set.
func (h handlers) supplier(ctx context.Context, id int64, finance bool) error {
	if finance && !h.s.Finance {
		return errFinanceOff
	}
	_, err := h.s.Suppliers.Get(ctx, id)
	return err
}

// ListSupplierItems is the supplier's attached items, with the catalog's
// current SKU and titles.
func (h handlers) ListSupplierItems(ctx context.Context, req ListSupplierItemsRequestObject) (ListSupplierItemsResponseObject, error) {
	if err := h.supplier(ctx, req.Id, false); err != nil {
		return nil, err
	}
	items, err := h.s.Suppliers.Items(ctx, req.Id)
	if err != nil {
		return nil, err
	}
	out := ListSupplierItems200JSONResponse{Items: make([]SupplierItem, 0, len(items))}
	for _, it := range items {
		out.Items = append(out.Items, SupplierItem{InventoryItemId: tail(it.InventoryItemID), Sku: str(it.SKU), VariantTitle: str(it.VariantTitle),
			ProductId: tailPtr(it.ProductID), ProductTitle: str(it.ProductTitle), Removed: it.Removed, LinkedBy: it.LinkedBy, LinkedAt: it.LinkedAt.UTC()})
	}
	return out, nil
}

// ListSupplierAliases is the names that resolve to the supplier.
func (h handlers) ListSupplierAliases(ctx context.Context, req ListSupplierAliasesRequestObject) (ListSupplierAliasesResponseObject, error) {
	if err := h.supplier(ctx, req.Id, true); err != nil {
		return nil, err
	}
	list, err := h.s.Suppliers.Aliases(ctx, req.Id)
	if err != nil {
		return nil, err
	}
	out := ListSupplierAliases200JSONResponse{Items: make([]SupplierAlias, 0, len(list))}
	for _, a := range list {
		out.Items = append(out.Items, SupplierAlias{Alias: a.Alias, SourceDocumentId: a.SourceDocumentID, CreatedBy: a.CreatedBy, CreatedAt: a.CreatedAt.UTC()})
	}
	return out, nil
}

// ListSupplierRelationships is the supplier's relationships with items,
// open first, with history.
func (h handlers) ListSupplierRelationships(ctx context.Context, req ListSupplierRelationshipsRequestObject) (ListSupplierRelationshipsResponseObject, error) {
	if err := h.supplier(ctx, req.Id, true); err != nil {
		return nil, err
	}
	list, err := h.s.Suppliers.Relationships(ctx, req.Id)
	if err != nil {
		return nil, err
	}
	out := ListSupplierRelationships200JSONResponse{Items: make([]SupplierRelationship, 0, len(list))}
	for _, r := range list {
		out.Items = append(out.Items, SupplierRelationship{Id: r.ID, InventoryItemId: tail(r.InventoryItemID), Sku: str(r.SKU),
			ProductTitle: str(r.ProductTitle), VariantTitle: str(r.VariantTitle), Preferred: r.Preferred, EffectiveFrom: r.EffectiveFrom.UTC(),
			EffectiveTo: utc(r.EffectiveTo), SourceInvoiceId: r.SourceInvoiceID, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt.UTC(), ClosedBy: r.ClosedBy})
	}
	return out, nil
}

// ListSupplierInvoices is the supplier's approved invoices, newest first.
func (h handlers) ListSupplierInvoices(ctx context.Context, req ListSupplierInvoicesRequestObject) (ListSupplierInvoicesResponseObject, error) {
	if err := h.supplier(ctx, req.Id, true); err != nil {
		return nil, err
	}
	if h.s.Costs == nil {
		return nil, errFinanceOff
	}
	list, err := h.s.Costs.SupplierInvoices(ctx, req.Id)
	if err != nil {
		return nil, err
	}
	out := ListSupplierInvoices200JSONResponse{Items: make([]SupplierInvoice, 0, len(list))}
	for _, inv := range list {
		si := SupplierInvoice{Id: inv.ID, DocumentId: inv.DocumentID, Kind: inv.Kind, Number: inv.Number, Revision: inv.Revision,
			Date: openapi_types.Date{Time: inv.Date.UTC()}, Total: Money{Amount: inv.Total, Currency: inv.Currency},
			SupersededById: inv.SupersededByID, ApprovedBy: inv.ApprovedBy, ApprovedAt: inv.ApprovedAt.UTC()}
		if inv.Subtotal != nil {
			si.Subtotal = money(*inv.Subtotal, inv.Currency)
		}
		out.Items = append(out.Items, si)
	}
	return out, nil
}

// ListExtractionModels is the configured models, the default first.
func (h handlers) ListExtractionModels(context.Context, ListExtractionModelsRequestObject) (ListExtractionModelsResponseObject, error) {
	out := ListExtractionModels200JSONResponse{Items: []ExtractionModel{}}
	if h.s.Finance {
		for i, m := range h.s.ExtractionModels {
			out.Items = append(out.Items, ExtractionModel{Id: m, Default: i == 0})
		}
	}
	return out, nil
}
