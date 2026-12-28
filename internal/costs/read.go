package costs

import (
	"context"
	"errors"
	"github.com/hegarty/shop_product_portfolio/internal/extraction"
	"slices"

	"github.com/jackc/pgx/v5"
)

const selectInvoice = `SELECT i.id, i.document_id, i.extraction_id, i.supplier_id, s.name, i.kind, i.supplier_invoice_no, i.revision, i.invoice_date,
	i.currency, i.incoterm, i.purchase_order_ref, i.subtotal::text, i.invoice_total::text, i.fx_rate::text, i.fx_rate_date, i.fx_source,
	i.supersedes_invoice_id, (SELECT n.id FROM invoices n WHERE n.supersedes_invoice_id = i.id), i.credits_invoice_id, i.duplicate_note,
	i.method_version, i.approved_by, i.approved_at
	FROM invoices i JOIN suppliers s ON s.id = i.supplier_id`

func scanInvoice(row pgx.Row) (Invoice, error) {
	var x Invoice
	err := row.Scan(&x.ID, &x.DocumentID, &x.ExtractionID, &x.SupplierID, &x.SupplierName, &x.Kind, &x.Number, &x.Revision, &x.Date,
		&x.Currency, &x.Incoterm, &x.PurchaseOrderRef, &x.Subtotal, &x.Total, &x.FXRate, &x.FXDate, &x.FXSource,
		&x.SupersedesInvoiceID, &x.SupersededByID, &x.CreditsInvoiceID, &x.DuplicateNote, &x.MethodVersion, &x.ApprovedBy, &x.ApprovedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return x, ErrNotFound
	}
	// Invoices approved before the revision fix may store the invoice number
	// as their revision; it is not one, so it is not shown.
	if x.Revision != nil && extraction.SameIdentifier(*x.Revision, x.Number) {
		x.Revision = nil
	}
	return x, err
}

func (s *Store) invoiceByExtraction(ctx context.Context, q querier, extractionID int64) (Invoice, error) {
	return scanInvoice(q.QueryRow(ctx, selectInvoice+` WHERE i.tenant_id=$1 AND i.extraction_id=$2`, s.Tenant, extractionID))
}

// Invoice returns an approved invoice with its lines.
func (s *Store) Invoice(ctx context.Context, id int64) (Invoice, error) {
	inv, err := scanInvoice(s.Pool.QueryRow(ctx, selectInvoice+` WHERE i.tenant_id=$1 AND i.id=$2`, s.Tenant, id))
	if err != nil {
		return inv, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT l.id, l.source, l.position, l.disposition, l.inventory_item_id, COALESCE(v.sku,''), l.supplier_part_no,
			l.devmoto_sku_printed, l.description, l.purchase_qty::text, l.purchase_uom, l.unit_price_printed, l.line_total::text, l.charge_kind,
			l.conv_numerator, l.conv_denominator, l.match_method, l.exclusion_reason
		FROM invoice_lines l LEFT JOIN catalog_variants v ON v.tenant_id=l.tenant_id AND v.inventory_item_id=l.inventory_item_id
		WHERE l.tenant_id=$1 AND l.invoice_id=$2 ORDER BY l.source DESC, l.position`, s.Tenant, id)
	if err != nil {
		return inv, err
	}
	inv.Lines, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (InvoiceLine, error) {
		var l InvoiceLine
		return l, row.Scan(&l.ID, &l.Source, &l.Position, &l.Disposition, &l.InventoryItemID, &l.SKU, &l.PartNo, &l.SKUPrinted, &l.Description,
			&l.PurchaseQty, &l.UOM, &l.UnitPrice, &l.LineTotal, &l.ChargeKind, &l.ConvNum, &l.ConvDen, &l.MatchMethod, &l.ExclusionReason)
	})
	return inv, err
}

// SupplierInvoices returns a supplier's approved invoices, newest first.
func (s *Store) SupplierInvoices(ctx context.Context, supplierID int64) ([]Invoice, error) {
	rows, err := s.Pool.Query(ctx, selectInvoice+` WHERE i.tenant_id=$1 AND i.supplier_id=$2 ORDER BY i.invoice_date DESC, i.id DESC`, s.Tenant, supplierID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Invoice, error) { return scanInvoice(r) })
}

const selectCost = `SELECT c.id, c.kind, c.inventory_item_id, COALESCE(v.sku,''), COALESCE(p.title,''), c.supplier_id, s.name, c.invoice_id,
	i.supplier_invoice_no, i.document_id, c.invoice_line_id, l.position, c.effective_date, c.recorded_at, c.currency, c.fx_rate::text,
	c.purchase_qty::text, c.conv_numerator, c.conv_denominator, c.inventory_qty::text, c.line_total::text, c.unit_cost::text, c.shop_currency,
	c.reason, c.method_version, c.supersedes_id, (SELECT n.id FROM cost_records n WHERE n.supersedes_id = c.id), c.approved_by, c.approved_at
	FROM cost_records c
	JOIN suppliers s ON s.id = c.supplier_id
	JOIN invoices i ON i.id = c.invoice_id
	JOIN invoice_lines l ON l.id = c.invoice_line_id
	LEFT JOIN catalog_variants v ON v.tenant_id = c.tenant_id AND v.inventory_item_id = c.inventory_item_id
	LEFT JOIN catalog_products p ON p.tenant_id = v.tenant_id AND p.product_id = v.product_id`

func (s *Store) costRecords(ctx context.Context, q querier, where string, args ...any) ([]CostRecord, error) {
	rows, err := q.Query(ctx, selectCost+` WHERE c.tenant_id=$1 AND `+where+
		` ORDER BY c.effective_date DESC, c.approved_at DESC, c.id DESC`, append([]any{s.Tenant}, args...)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (CostRecord, error) {
		var c CostRecord
		return c, r.Scan(&c.ID, &c.Kind, &c.ItemID, &c.SKU, &c.ProductTitle, &c.SupplierID, &c.SupplierName, &c.InvoiceID,
			&c.InvoiceNo, &c.DocumentID, &c.InvoiceLineID, &c.LinePosition, &c.EffectiveDate, &c.RecordedAt, &c.Currency, &c.FXRate,
			&c.PurchaseQty, &c.Conv.Num, &c.Conv.Den, &c.InventoryQty, &c.LineTotal, &c.UnitCost, &c.ShopCurrency,
			&c.Reason, &c.MethodVersion, &c.SupersedesID, &c.SupersededBy, &c.ApprovedBy, &c.ApprovedAt)
	})
}

// ItemHistory returns every cost record of an item (current and
// superseded), latest first.
func (s *Store) ItemHistory(ctx context.Context, itemID string) ([]CostRecord, error) {
	return s.costRecords(ctx, s.Pool, `c.inventory_item_id=$2`, itemID)
}

// InvoiceCosts returns an invoice's cost records in line order (each
// line's records oldest first, so corrections follow what they correct).
func (s *Store) InvoiceCosts(ctx context.Context, invoiceID int64) ([]CostRecord, error) {
	recs, err := s.costRecords(ctx, s.Pool, `c.invoice_id=$2`, invoiceID)
	slices.SortStableFunc(recs, func(a, b CostRecord) int {
		if a.LinePosition != b.LinePosition {
			return a.LinePosition - b.LinePosition
		}
		return int(a.ID - b.ID)
	})
	return recs, err
}

// Latest returns each item's latest current approved cost (B3: greatest
// effective date, then approval time). Items without one are absent.
func (s *Store) Latest(ctx context.Context, itemIDs ...string) (map[string]CostRecord, error) {
	where := `NOT EXISTS (SELECT 1 FROM cost_records n WHERE n.supersedes_id = c.id)`
	args := []any{}
	if len(itemIDs) > 0 {
		where += ` AND c.inventory_item_id = ANY($2)`
		args = append(args, itemIDs)
	}
	recs, err := s.costRecords(ctx, s.Pool, where, args...)
	if err != nil {
		return nil, err
	}
	out := map[string]CostRecord{}
	for _, c := range recs { // latest first
		if _, ok := out[c.ItemID]; !ok {
			out[c.ItemID] = c
		}
	}
	return out, nil
}
