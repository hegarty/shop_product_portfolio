package api

import (
	"context"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/reservations"
	"github.com/hegarty/shop_product_portfolio/internal/skuguide"
	openapi_types "github.com/oapi-codegen/runtime/types"
)

// GetSKUGuideline is the guideline version the reservation workflow
// applies (skuguide), with its code tables and decisions.
func (h handlers) GetSKUGuideline(context.Context, GetSKUGuidelineRequestObject) (GetSKUGuidelineResponseObject, error) {
	return GetSKUGuideline200JSONResponse{
		Version: skuguide.Version, BaselineVersion: skuguide.BaselineVersion, DocUrl: skuguide.DocURL,
		Categories: codes(skuguide.Categories), Models: codes(skuguide.Models), Abbreviations: codes(skuguide.Abbreviations),
		VendorNamespaces: codes(skuguide.VendorNamespaces), Filler: append([]string{}, skuguide.Filler...),
		OpenDecisions: decisions(skuguide.OpenDecisions), ClosedDecisions: decisions(skuguide.ClosedDecisions),
	}, nil
}

func codes(in []skuguide.Code) []GuidelineCode {
	out := make([]GuidelineCode, 0, len(in))
	for _, c := range in {
		out = append(out, GuidelineCode{Code: c.Code, Meaning: c.Meaning, Note: str(c.Note)})
	}
	return out
}

func decisions(in []skuguide.Decision) []GuidelineDecision {
	out := make([]GuidelineDecision, 0, len(in))
	for _, d := range in {
		g := GuidelineDecision{Id: d.ID, Question: d.Question, Evidence: str(d.Evidence), Outcome: str(d.Outcome)}
		if t, err := time.Parse(time.DateOnly, d.Decided); err == nil {
			g.Decided = &openapi_types.Date{Time: t}
		}
		out = append(out, g)
	}
	return out
}

// ListSKUReservations pages reservations newest first, by key
// (reservations.ListAfter).
func (h handlers) ListSKUReservations(ctx context.Context, req ListSKUReservationsRequestObject) (ListSKUReservationsResponseObject, error) {
	var after *reservations.Cursor
	if req.Params.Cursor != nil {
		after = &reservations.Cursor{}
		if err := decodeCursor(req.Params.Cursor, after); err != nil {
			return nil, err
		}
	}
	rows, next, err := h.s.Reservations.ListAfter(ctx, after, limitOf(req.Params.Limit))
	if err != nil {
		return nil, err
	}
	out := ListSKUReservations200JSONResponse{Items: make([]SKUReservation, 0, len(rows))}
	for _, r := range rows {
		out.Items = append(out.Items, reservation(r))
	}
	if next != nil {
		out.NextCursor = encodeCursor(next)
	}
	return out, nil
}

// GetSKUReservation is one reservation.
func (h handlers) GetSKUReservation(ctx context.Context, req GetSKUReservationRequestObject) (GetSKUReservationResponseObject, error) {
	r, err := h.s.Reservations.Get(ctx, req.Id)
	if err != nil {
		return nil, err
	}
	return GetSKUReservation200JSONResponse(reservation(r)), nil
}

func reservation(r reservations.Reservation) SKUReservation {
	in := r.Input
	out := SKUReservation{Id: r.ID, Sku: r.SKU, GuidelineVersion: r.GuidelineVersion, Note: str(r.Note),
		Status: SKUReservationStatus(r.Status), ReservedBy: r.ReservedBy, ReservedAt: r.ReservedAt.UTC(),
		Input: SKUInput{Namespace: in.Namespace, Category: in.Category, Models: nonNil(in.Models), Item: nonNil(in.Item),
			Attributes: nonNil(in.Attributes), PackQty: in.PackQty, Kit: in.Kit, KitBomConfirmed: in.KitBOMConfirmed},
		Conflicts: make([]SKUCandidate, 0, len(r.Conflicts))}
	if r.MatchedAt != nil && r.MatchedVariantID != "" {
		out.Match = &SKUMatch{VariantId: tail(r.MatchedVariantID), InventoryItemId: tail(r.MatchedInventoryItemID), MatchedAt: r.MatchedAt.UTC(),
			CurrentSku: str(r.CurrentSKU), ProductTitle: str(r.MatchedTitle)}
	}
	for _, c := range r.Conflicts {
		out.Conflicts = append(out.Conflicts, SKUCandidate{VariantId: tailPtr(c.VariantID), InventoryItemId: tailPtr(c.InventoryItemID),
			ProductTitle: c.ProductTitle, Sku: c.SKU})
	}
	return out
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
