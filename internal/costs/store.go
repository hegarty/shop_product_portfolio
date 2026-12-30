package costs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hegarty/shop_product_portfolio/internal/documents"
	"github.com/hegarty/shop_product_portfolio/internal/economics"
	"github.com/hegarty/shop_product_portfolio/internal/extraction"
	"github.com/hegarty/shop_product_portfolio/internal/matching"
	"github.com/hegarty/shop_product_portfolio/internal/suppliers"
)

// Errors.
var (
	ErrNotFound            = errors.New("not found")
	ErrInvalid             = errors.New("invalid request")
	ErrStale               = errors.New("the review changed since this page was loaded; reload it and check again")
	ErrAlreadyApproved     = errors.New("this document is already approved")
	ErrRejected            = errors.New("this extraction was rejected")
	ErrIdempotencyMismatch = errors.New("this form was already submitted for another document; reload and try again")
	ErrSuperseded          = errors.New("this cost record has been superseded; correct the current one")
)

// BlockedError refuses an approval and carries every blocking result.
type BlockedError struct{ Checks []extraction.Check }

func (e *BlockedError) Error() string {
	var msgs []string
	for _, c := range e.Checks {
		if c.Severity == extraction.Blocking {
			msgs = append(msgs, c.Message)
		}
	}
	return "approval refused: " + strings.Join(msgs, "; ")
}

// Blocking is how many of the checks block approval.
func (e *BlockedError) Blocking() int { return countBlocking(e.Checks) }

// Store approves and reads costs for one tenant.
type Store struct {
	Pool   *pgxpool.Pool
	Docs   *documents.Store
	Tenant string
	Now    func() time.Time
}

// Invoice is an approved document.
type Invoice struct {
	ID                  int64
	DocumentID          int64
	ExtractionID        int64
	SupplierID          int64
	SupplierName        string
	Kind                string
	Number              string
	Revision            *string
	Date                time.Time
	Currency            string
	Incoterm            *string
	PurchaseOrderRef    *string
	Subtotal            *string
	Total               string
	FXRate              *string
	FXDate              *time.Time
	FXSource            *string
	SupersedesInvoiceID *int64
	SupersededByID      *int64
	CreditsInvoiceID    *int64
	DuplicateNote       *string
	MethodVersion       string
	ApprovedBy          string
	ApprovedAt          time.Time
	Lines               []InvoiceLine
}

// InvoiceLine is one approved line or charge.
type InvoiceLine struct {
	ID              int64
	Source          string // line | charge
	Position        int
	Disposition     string
	InventoryItemID *string
	SKU             string // the item's current SKU (matched lines)
	PartNo          *string
	SKUPrinted      *string
	Description     *string
	PurchaseQty     *string
	UOM             *string
	UnitPrice       *string
	LineTotal       *string
	ChargeKind      *string
	ConvNum         *int
	ConvDen         *int
	MatchMethod     *string
	ExclusionReason *string
}

// CostRecord is one approved unit cost.
type CostRecord struct {
	ID            int64
	Kind          string // purchase | correction | credit
	ItemID        string
	SKU           string
	ProductTitle  string
	SupplierID    int64
	SupplierName  string
	InvoiceID     int64
	InvoiceNo     string
	DocumentID    int64
	InvoiceLineID int64
	LinePosition  int
	EffectiveDate time.Time
	RecordedAt    time.Time
	Currency      string
	FXRate        *string
	PurchaseQty   string
	Conv          Conversion
	InventoryQty  string
	LineTotal     string
	UnitCost      string // stored, 6 dp
	ShopCurrency  string
	Reason        *string
	MethodVersion string
	SupersedesID  *int64
	SupersededBy  *int64
	ApprovedBy    string
	ApprovedAt    time.Time
}

// Current reports that nothing supersedes the record.
func (c CostRecord) Current() bool { return c.SupersededBy == nil }

// Exact recomputes the unit cost exactly from the stored inputs.
func (c CostRecord) Exact() (*big.Rat, error) {
	total, err := Rat(c.LineTotal)
	if err != nil {
		return nil, err
	}
	qty, err := Rat(c.InventoryQty)
	if err != nil {
		return nil, err
	}
	var fx *big.Rat
	if c.FXRate != nil {
		if fx, err = Rat(*c.FXRate); err != nil {
			return nil, err
		}
	}
	return UnitCost(total, fx, qty)
}

// Display is the unit cost for presentation (4 dp, half away from zero).
func (c CostRecord) Display() string {
	r, err := c.Exact()
	if err != nil {
		return c.UnitCost
	}
	return economics.Format(r, 4)
}

// Review loads a document's review state.
func (s *Store) Review(ctx context.Context, docID int64) (*Review, error) {
	return s.load(ctx, s.Pool, docID)
}

// lockApprovals serialises approvals, rejections and corrections for the
// tenant: they are rare, and duplicate detection and supersession must see
// every committed approval.
func (s *Store) lockApprovals(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, s.Tenant+"|cost-approval")
	return err
}

func (s *Store) begin(ctx context.Context, docID int64) (pgx.Tx, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	if err := s.lockApprovals(ctx, tx); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	if docID != 0 {
		var id int64
		err := tx.QueryRow(ctx, `SELECT id FROM documents WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, s.Tenant, docID).Scan(&id)
		if err != nil {
			_ = tx.Rollback(ctx)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, documents.ErrNotFound
			}
			return nil, err
		}
	}
	return tx, nil
}

// ResolveRequest records reviewer resolutions for the latest extraction.
// Any of the parts may be nil/empty; lines are keyed by draft line index.
type ResolveRequest struct {
	DocumentID   int64
	ExtractionID int64
	Supplier     *SupplierChoice
	Lines        map[int]LineChoice
	Terms        *Terms
	// Edits are values a reviewer entered for a line on the invoice content
	// form (a value the draft lacks, or one they overwrote). They are stored
	// as corrections (extraction_edits), in the same transaction.
	Edits []LineEdit
	Actor string
}

// LineEdit sets one field of the effective draft; nil means "not printed".
type LineEdit struct {
	Path  string
	Value *string
}

// EditReason is the correction reason recorded for values entered on the
// invoice content form.
const EditReason = "entered on the invoice content form"

// Resolve validates and appends resolutions. A line resolution identical
// to the current one is not written again.
func (s *Store) Resolve(ctx context.Context, req ResolveRequest) error {
	if req.Actor == "" {
		return errors.New("costs: actor is required")
	}
	tx, err := s.begin(ctx, req.DocumentID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	r, err := s.load(ctx, tx, req.DocumentID)
	if err != nil {
		return err
	}
	switch {
	case r.Extraction.ID != req.ExtractionID:
		return ErrStale
	case r.Invoice != nil:
		return ErrAlreadyApproved
	case r.Rejection != nil:
		return ErrRejected
	}
	type row struct {
		target string
		value  any
	}
	type edit struct {
		path     string
		old, new *string
	}
	var edits []edit
	for _, e := range req.Edits {
		p, err := extraction.ParsePath(e.Path, r.Draft)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		if p.String() == "" || !strings.HasPrefix(p.String(), "lines[") {
			return fmt.Errorf("%w: only line values are entered here", ErrInvalid)
		}
		if e.Value != nil {
			v := strings.TrimSpace(*e.Value)
			if len(v) > 2000 {
				return fmt.Errorf("%w: value is longer than 2000 characters", ErrInvalid)
			}
			if v == "" {
				e.Value = nil
			} else {
				e.Value = &v
			}
		}
		var old *string
		if o := r.Draft.Get(p); o != "" {
			old = &o
		}
		if (old == nil && e.Value == nil) || (old != nil && e.Value != nil && *old == *e.Value) {
			continue
		}
		if err := r.Draft.Set(p, e.Value); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		edits = append(edits, edit{p.String(), old, e.Value})
	}
	var rows []row
	if c := req.Supplier; c != nil {
		c.CreateName = strings.Join(strings.Fields(c.CreateName), " ")
		switch {
		case (c.SupplierID == 0) == (c.CreateName == ""):
			return fmt.Errorf("%w: choose a supplier from the list, or select “New supplier named” and enter its name", ErrInvalid)
		case len(c.CreateName) > 200:
			return fmt.Errorf("%w: supplier name is longer than 200 characters", ErrInvalid)
		case c.SupplierID != 0:
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM suppliers WHERE tenant_id=$1 AND id=$2)`, s.Tenant, c.SupplierID).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("%w: unknown supplier", ErrInvalid)
			}
		}
		rows = append(rows, row{"supplier", c})
	}
	idx := make([]int, 0, len(req.Lines))
	for i := range req.Lines {
		idx = append(idx, i)
	}
	slices.Sort(idx)
	for _, i := range idx {
		c, err := normaliseLine(req.Lines[i], i, len(r.Draft.Lines), r.index)
		if err != nil {
			return err
		}
		if prev, ok := r.Resolutions.Lines[i]; ok && prev == c {
			continue
		}
		rows = append(rows, row{fmt.Sprintf("lines[%d]", i), c})
	}
	if t := req.Terms; t != nil {
		for name, v := range map[string]string{"exchange rate source": t.FXSource, "reason": t.NotDuplicate} {
			if len(v) > 500 {
				return fmt.Errorf("%w: %s is longer than 500 characters", ErrInvalid, name)
			}
		}
		t.FXRate, t.FXSource, t.FXDate, t.NotDuplicate = strings.TrimSpace(t.FXRate), strings.TrimSpace(t.FXSource), strings.TrimSpace(t.FXDate), strings.TrimSpace(t.NotDuplicate)
		if t.FXRate != "" {
			if v, ok := Amount(t.FXRate); !ok || v.Sign() <= 0 {
				return fmt.Errorf("%w: exchange rate must be a positive number", ErrInvalid)
			}
		}
		if t.FXDate != "" {
			if _, ok := ParseDate(t.FXDate); !ok {
				return fmt.Errorf("%w: exchange rate date must be YYYY-MM-DD", ErrInvalid)
			}
		}
		if *t != r.Resolutions.Terms {
			rows = append(rows, row{"terms", t})
		}
	}
	if len(rows) == 0 && len(edits) == 0 {
		return nil
	}
	now := s.Now().UTC()
	var targets, corrected []string
	for _, e := range edits {
		if _, err := tx.Exec(ctx, `INSERT INTO extraction_edits (tenant_id, extraction_id, path, old_value, new_value, reason, edited_by, edited_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, s.Tenant, req.ExtractionID, e.path, e.old, e.new, EditReason, req.Actor, now); err != nil {
			return err
		}
		corrected = append(corrected, e.path)
	}
	for _, x := range rows {
		b, _ := json.Marshal(x.value)
		if _, err := tx.Exec(ctx, `INSERT INTO document_resolutions (tenant_id, document_id, extraction_id, target, value, created_by, created_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`, s.Tenant, req.DocumentID, req.ExtractionID, x.target, b, req.Actor, now); err != nil {
			return err
		}
		targets = append(targets, x.target)
	}
	if err := audit(ctx, tx, s.Tenant, req.Actor, "document.resolve", "document", req.DocumentID, map[string]any{
		"extraction_id": req.ExtractionID, "targets": targets, "corrected": corrected}, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func normaliseLine(c LineChoice, i, n int, ix *matching.Index) (LineChoice, error) {
	bad := func(format string, a ...any) (LineChoice, error) {
		return LineChoice{}, fmt.Errorf("%w: line %d: %s", ErrInvalid, i+1, fmt.Sprintf(format, a...))
	}
	if i < 0 || i >= n {
		return bad("no such line")
	}
	c.Reason = strings.TrimSpace(c.Reason)
	switch c.Disposition {
	case Matched:
		c.SKU = strings.TrimSpace(c.SKU)
		switch _, ok := ix.Item(c.ItemID); {
		case c.ItemID != "" && !ok:
			return bad("choose an inventory item from the catalog")
		case c.ItemID == "" && c.SKU == "":
			return bad("enter the DevMoto SKU")
		case len(c.SKU) > 100:
			return bad("the SKU is longer than 100 characters")
		}
		// The conversion may be left for later (approval blocks until it is
		// entered), but a value given must be valid.
		if (c.Num != 0 || c.Den != 0) && (!c.Conversion().Valid() || c.Num > 10000 || c.Den > 10000) {
			return bad("units per purchase unit must be a whole number or a fraction, e.g. 1, 2 or 1/2")
		}
		return LineChoice{Disposition: Matched, ItemID: c.ItemID, SKU: c.SKU, Num: c.Num, Den: c.Den}, nil
	case Excluded:
		if c.Reason == "" || len(c.Reason) > 500 {
			return bad("say why the line is excluded (at most 500 characters)")
		}
		return LineChoice{Disposition: Excluded, Reason: c.Reason}, nil
	case Charge:
		if !slices.Contains(extraction.ChargeKinds, c.ChargeKind) {
			return bad("choose the kind of charge")
		}
		return LineChoice{Disposition: Charge, ChargeKind: c.ChargeKind}, nil
	}
	return bad("choose matched, excluded or charge")
}

// ApproveRequest approves the reviewed version of a document.
type ApproveRequest struct {
	DocumentID     int64
	ExtractionID   int64
	Version        string // Review.Version the approver saw
	IdempotencyKey string
	Actor          string
}

type pendingCost struct {
	line     int64
	item     string
	qty      *big.Rat
	conv     Conversion
	total    *big.Rat
	position int
}

// Approve writes the invoice, its lines, cost records, the supplier (when
// created), its alias, relationships and SKU mappings in one audited
// transaction, after re-running every check. created=false returns the
// invoice an identical earlier submission created.
func (s *Store) Approve(ctx context.Context, req ApproveRequest) (Invoice, bool, error) {
	if req.Actor == "" || req.IdempotencyKey == "" {
		return Invoice{}, false, errors.New("costs: actor and idempotency key are required")
	}
	tx, err := s.begin(ctx, req.DocumentID)
	if err != nil {
		return Invoice{}, false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	var prevID, prevDoc int64
	err = tx.QueryRow(ctx, `SELECT id, document_id FROM invoices WHERE tenant_id=$1 AND idempotency_key=$2`, s.Tenant, req.IdempotencyKey).Scan(&prevID, &prevDoc)
	switch {
	case err == nil && prevDoc == req.DocumentID:
		_ = tx.Rollback(ctx)
		inv, err := s.Invoice(ctx, prevID)
		return inv, false, err
	case err == nil:
		return Invoice{}, false, ErrIdempotencyMismatch
	case !errors.Is(err, pgx.ErrNoRows):
		return Invoice{}, false, err
	}

	r, err := s.load(ctx, tx, req.DocumentID)
	if err != nil {
		return Invoice{}, false, err
	}
	switch {
	case r.Invoice != nil:
		return *r.Invoice, false, ErrAlreadyApproved
	case r.Rejection != nil:
		return Invoice{}, false, ErrRejected
	case r.Extraction.ID != req.ExtractionID || r.Version != req.Version:
		return Invoice{}, false, ErrStale
	}
	checks := r.Checks
	d, res, t := r.Draft, r.Resolutions, r.Resolutions.Terms

	// Credit lines need the records they adjust: a check that reads the
	// database, run before anything is written.
	var credits map[int]CostRecord
	if d.Document.Kind == "credit_note" && r.credits != nil {
		var extra []extraction.Check
		credits, extra, err = s.creditTargets(ctx, tx, r)
		if err != nil {
			return Invoice{}, false, err
		}
		checks = append(checks, extra...)
	}
	if extraction.HasBlocking(checks) {
		return Invoice{}, false, &BlockedError{Checks: checks}
	}

	now := s.Now().UTC()
	supplierID := r.SupplierID
	if supplierID == 0 {
		name := res.Supplier.CreateName
		if err := tx.QueryRow(ctx, `INSERT INTO suppliers (tenant_id, name, name_key, created_by, created_at, idempotency_key)
			VALUES ($1,$2,$3,$4,$5,$6) RETURNING id`, s.Tenant, name, suppliers.NameKey(name), req.Actor, now, "approval:"+req.IdempotencyKey).Scan(&supplierID); err != nil {
			return Invoice{}, false, err
		}
		if err := audit(ctx, tx, s.Tenant, req.Actor, "supplier.create", "supplier", supplierID, map[string]any{"name": name, "document_id": req.DocumentID}, now); err != nil {
			return Invoice{}, false, err
		}
	}
	docRef := req.DocumentID
	if printed := d.Supplier["name"].String(); printed != "" {
		if _, err := suppliers.InsertAlias(ctx, tx, s.Tenant, supplierID, printed, &docRef, req.Actor, now); err != nil && !errors.Is(err, suppliers.ErrAliasTaken) {
			return Invoice{}, false, err
		}
	}

	date, _ := ParseDate(d.Header["invoice_date"].String())
	total, _ := Amount(d.Header["invoice_total"].String())
	cur, _ := Currency(d.Header["currency"].String())
	var subtotal *string
	if v, ok := Amount(d.Header["subtotal"].String()); ok {
		x := Stored(v)
		subtotal = &x
	}
	var fx *big.Rat
	var fxRate, fxSource *string
	var fxDate *time.Time
	if cur != ShopCurrency {
		fx, _ = Amount(t.FXRate)
		rs, src := Stored(fx), t.FXSource
		dd, _ := ParseDate(t.FXDate)
		fxRate, fxSource, fxDate = &rs, &src, &dd
	}
	var supersedes, creditsID *int64
	if t.SupersedesInvoiceID != 0 {
		supersedes = &t.SupersedesInvoiceID
	}
	if d.Document.Kind == "credit_note" {
		creditsID = &t.CreditsInvoiceID
	}
	var dupNote *string
	if len(r.Duplicates) > 0 && t.NotDuplicate != "" {
		dupNote = &t.NotDuplicate
	}
	checksJSON, _ := json.Marshal(checks)
	var invID int64
	err = tx.QueryRow(ctx, `INSERT INTO invoices (tenant_id, document_id, extraction_id, supplier_id, kind, supplier_invoice_no, number_key, revision,
			invoice_date, currency, incoterm, purchase_order_ref, subtotal, invoice_total, fx_rate, fx_rate_date, fx_source,
			supersedes_invoice_id, credits_invoice_id, duplicate_note, checks, method_version, approved_by, approved_at, idempotency_key)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25) RETURNING id`,
		s.Tenant, req.DocumentID, r.Extraction.ID, supplierID, d.Document.Kind, strings.TrimSpace(d.Header["invoice_number"].String()),
		matching.Key(d.Header["invoice_number"].String()), revision(d), date, cur, opt(d.Header["incoterm"]),
		opt(d.Header["purchase_order_ref"]), subtotal, Stored(total), fxRate, fxDate, fxSource, supersedes, creditsID, dupNote,
		checksJSON, MethodVersion, req.Actor, now, req.IdempotencyKey).Scan(&invID)
	if err != nil {
		return Invoice{}, false, err
	}

	var pending []pendingCost
	matchedLines := map[int]int64{}
	for i, l := range d.Lines {
		c := res.Lines[i]
		attrs := map[string]string{}
		for _, f := range []string{"color", "model_fitment", "material", "size_or_dimensions", "other_attributes", "pack_quantity"} {
			if v := l[f].String(); v != "" {
				attrs[f] = v
			}
		}
		ab, _ := json.Marshal(attrs)
		var qty, lt, disc *string
		var qtyR, ltR *big.Rat
		if v, ok := Quantity(l["quantity"].String()); ok {
			x := Stored(v)
			qty, qtyR = &x, v
		}
		if v, ok := Amount(l["line_total"].String()); ok {
			x := Stored(v)
			lt, ltR = &x, v
		}
		if v, ok := Amount(l["line_discount"].String()); ok {
			x := Stored(v)
			disc = &x
		}
		var item, method, reason, chargeKind *string
		var num, den *int
		switch c.Disposition {
		case Matched:
			it, m := c.ItemID, matching.MethodManual
			if p := r.Suggestions[i].Preselected; p != nil && p.ItemID == it {
				m = p.Method
			}
			item, method, num, den = &it, &m, &c.Num, &c.Den
		case Excluded:
			reason = &c.Reason
		case Charge:
			chargeKind = &c.ChargeKind
		}
		var lineID int64
		err := tx.QueryRow(ctx, `INSERT INTO invoice_lines (tenant_id, invoice_id, source, position, disposition, inventory_item_id, supplier_part_no,
				devmoto_sku_printed, description, attributes, purchase_qty, purchase_uom, unit_price_printed, line_discount, line_total,
				charge_kind, conv_numerator, conv_denominator, match_method, exclusion_reason)
			VALUES ($1,$2,'line',$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19) RETURNING id`,
			s.Tenant, invID, i+1, c.Disposition, item, opt(l["supplier_part_no"]), opt(l["devmoto_sku"]), opt(l["description"]), ab,
			qty, opt(l["unit_of_measure"]), opt(l["unit_price"]), disc, lt, chargeKind, num, den, method, reason).Scan(&lineID)
		if err != nil {
			return Invoice{}, false, err
		}
		if c.Disposition == Matched {
			matchedLines[i] = lineID
			pending = append(pending, pendingCost{line: lineID, item: c.ItemID, qty: qtyR, conv: c.Conversion(), total: ltR, position: i + 1})
		}
	}
	for j, ch := range d.Charges {
		var amt *string
		if v, ok := Amount(ch.Amount.String()); ok {
			x := Stored(v)
			amt = &x
		}
		kind := ch.Kind
		if _, err := tx.Exec(ctx, `INSERT INTO invoice_lines (tenant_id, invoice_id, source, position, disposition, description, line_total, charge_kind)
			VALUES ($1,$2,'charge',$3,'charge',$4,$5,$6)`, s.Tenant, invID, j+1, opt(ch.LabelAsPrinted), amt, kind); err != nil {
			return Invoice{}, false, err
		}
	}

	// Cost records.
	var older map[string][]CostRecord
	if supersedes != nil {
		if older, err = s.currentByItem(ctx, tx, *supersedes); err != nil {
			return Invoice{}, false, err
		}
	}
	nCosts := 0
	for k, p := range pending {
		invQty := InventoryQty(p.qty, p.conv)
		kind, reason := "purchase", (*string)(nil)
		lineTotal, qty, conv, eff := p.total, p.qty, p.conv, date
		var sup *int64
		if d.Document.Kind == "credit_note" {
			base := credits[k]
			baseTotal, _ := Rat(base.LineTotal)
			lineTotal = new(big.Rat).Sub(baseTotal, new(big.Rat).Abs(p.total))
			qty, _ = Rat(base.PurchaseQty)
			conv, eff = base.Conv, base.EffectiveDate
			invQty = InventoryQty(qty, conv)
			kind = "credit"
			why := fmt.Sprintf("credit note %s (invoice #%d)", strings.TrimSpace(d.Header["invoice_number"].String()), invID)
			reason, sup = &why, &base.ID
		} else if q := older[p.item]; len(q) > 0 {
			sup = &q[0].ID
			older[p.item] = q[1:]
		}
		unit, err := UnitCost(lineTotal, fx, invQty)
		if err != nil {
			return Invoice{}, false, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO cost_records (tenant_id, kind, inventory_item_id, supplier_id, invoice_id, invoice_line_id, effective_date,
				recorded_at, currency, fx_rate, purchase_qty, conv_numerator, conv_denominator, inventory_qty, line_total, unit_cost, shop_currency,
				reason, method_version, supersedes_id, approved_by, approved_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22)`,
			s.Tenant, kind, p.item, supplierID, invID, p.line, eff, r.Extraction.CreatedAt, cur, fxRate, Stored(qty), conv.Num, conv.Den,
			Stored(invQty), Stored(lineTotal), economics.Format(unit, 6), ShopCurrency, reason, MethodVersion, sup, req.Actor, now); err != nil {
			return Invoice{}, false, err
		}
		nCosts++
		inv := invID
		if _, err := suppliers.OpenRelationship(ctx, tx, s.Tenant, supplierID, p.item, date, &inv, req.Actor, now); err != nil {
			return Invoice{}, false, err
		}
	}

	// SKU mappings (not from credit notes: they restate, not establish).
	if d.Document.Kind != "credit_note" {
		if err := s.saveMappings(ctx, tx, r, supplierID, invID, matchedLines, req.Actor, now); err != nil {
			return Invoice{}, false, err
		}
	}

	names := make([]string, 0, len(checks))
	for _, c := range checks {
		names = append(names, c.Name+":"+string(c.Severity))
	}
	if err := audit(ctx, tx, s.Tenant, req.Actor, "invoice.approve", "document", req.DocumentID, map[string]any{
		"invoice_id": invID, "extraction_id": r.Extraction.ID, "supplier_id": supplierID, "cost_records": nCosts,
		"method_version": MethodVersion, "checks_method": extraction.MethodVersion, "checks": names, "review_version": r.Version}, now); err != nil {
		return Invoice{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Invoice{}, false, err
	}
	inv, err := s.Invoice(ctx, invID)
	return inv, true, err
}

// creditTargets pairs each matched credit line with the current cost
// record it adjusts on the credited invoice.
func (s *Store) creditTargets(ctx context.Context, q querier, r *Review) (map[int]CostRecord, []extraction.Check, error) {
	byItem, err := s.currentByItem(ctx, q, r.credits.ID)
	if err != nil {
		return nil, nil, err
	}
	var checks []extraction.Check
	out := map[int]CostRecord{}
	k := 0
	cur, _ := Currency(r.Draft.Header["currency"].String())
	for i, l := range r.Draft.Lines {
		c := r.Resolutions.Lines[i]
		if c.Disposition != Matched {
			continue
		}
		block := func(format string, a ...any) {
			checks = append(checks, extraction.Check{Name: "credit", Severity: extraction.Blocking, Path: fmt.Sprintf("lines[%d]", i), Message: fmt.Sprintf(format, a...)})
		}
		q := byItem[c.ItemID]
		if len(q) == 0 {
			block("line %d: the item has no current cost on invoice #%d", i+1, r.credits.ID)
			k++
			continue
		}
		base := q[0]
		byItem[c.ItemID] = q[1:]
		amt, _ := Amount(l["line_total"].String())
		bt, _ := Rat(base.LineTotal)
		switch {
		case base.Currency != cur:
			block("line %d: the credit is in %s but invoice #%d is in %s", i+1, cur, r.credits.ID, base.Currency)
		case amt != nil && new(big.Rat).Sub(bt, new(big.Rat).Abs(amt)).Sign() < 0:
			block("line %d: the credit is larger than the line it adjusts", i+1)
		}
		out[k] = base
		k++
	}
	return out, checks, nil
}

// saveMappings records (supplier, part/description, signature) → item and
// conversion for each matched line. A live mapping naming another item or
// conversion is retired and replaced (the approver overrode it). A key that
// this invoice itself maps to two different items gets no mapping.
func (s *Store) saveMappings(ctx context.Context, tx pgx.Tx, r *Review, supplierID, invID int64, lines map[int]int64, actor string, now time.Time) error {
	type want struct {
		item string
		conv Conversion
		line int64
	}
	plan := map[[2]string]*want{}
	conflicted := map[[2]string]bool{}
	for i := range r.Draft.Lines {
		lineID, ok := lines[i]
		if !ok {
			continue
		}
		ml := LineOf(r.Draft.Lines[i])
		key := matching.MatchKey(ml)
		if key == "" {
			continue
		}
		k := [2]string{key, matching.Signature(ml)}
		c := r.Resolutions.Lines[i]
		w := &want{item: c.ItemID, conv: c.Conversion(), line: lineID}
		if p, ok := plan[k]; ok && (p.item != w.item || p.conv != w.conv) {
			conflicted[k] = true
			continue
		}
		if _, ok := plan[k]; !ok {
			plan[k] = w
		}
	}
	for k, w := range plan {
		if conflicted[k] {
			continue
		}
		var id int64
		var item string
		var num, den int
		err := tx.QueryRow(ctx, `SELECT id, inventory_item_id, conv_numerator, conv_denominator FROM supplier_sku_mappings
			WHERE tenant_id=$1 AND supplier_id=$2 AND match_key=$3 AND signature=$4 AND retired_at IS NULL`, s.Tenant, supplierID, k[0], k[1]).Scan(&id, &item, &num, &den)
		switch {
		case err == nil && item == w.item && (Conversion{num, den}) == w.conv:
			continue
		case err == nil:
			if _, err := tx.Exec(ctx, `UPDATE supplier_sku_mappings SET retired_at=$2, retired_by=$3, retire_reason=$4 WHERE id=$1`,
				id, now, actor, fmt.Sprintf("replaced on approval of invoice #%d", invID)); err != nil {
				return err
			}
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO supplier_sku_mappings (tenant_id, supplier_id, match_key, signature, inventory_item_id,
				conv_numerator, conv_denominator, approved_from_invoice_line_id, created_by, created_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, s.Tenant, supplierID, k[0], k[1], w.item, w.conv.Num, w.conv.Den, w.line, actor, now); err != nil {
			return err
		}
	}
	return nil
}

// currentByItem returns an invoice's current cost records grouped by item,
// in line order.
func (s *Store) currentByItem(ctx context.Context, q querier, invoiceID int64) (map[string][]CostRecord, error) {
	recs, err := s.costRecords(ctx, q, `c.invoice_id=$2 AND NOT EXISTS (SELECT 1 FROM cost_records n WHERE n.supersedes_id=c.id)`, invoiceID)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(recs, func(a, b CostRecord) int { return a.LinePosition - b.LinePosition })
	out := map[string][]CostRecord{}
	for _, c := range recs {
		out[c.ItemID] = append(out[c.ItemID], c)
	}
	return out, nil
}

// Reject records that an extraction will not be approved.
func (s *Store) Reject(ctx context.Context, docID, extractionID int64, reason, actor string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > 500 {
		return fmt.Errorf("%w: say why the document is rejected (at most 500 characters)", ErrInvalid)
	}
	tx, err := s.begin(ctx, docID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	r, err := s.load(ctx, tx, docID)
	if err != nil {
		return err
	}
	switch {
	case r.Extraction.ID != extractionID:
		return ErrStale
	case r.Invoice != nil:
		return ErrAlreadyApproved
	case r.Rejection != nil:
		return ErrRejected
	}
	now := s.Now().UTC()
	if _, err := tx.Exec(ctx, `INSERT INTO document_rejections (tenant_id, document_id, extraction_id, reason, rejected_by, rejected_at)
		VALUES ($1,$2,$3,$4,$5,$6)`, s.Tenant, docID, extractionID, reason, actor, now); err != nil {
		return err
	}
	if err := audit(ctx, tx, s.Tenant, actor, "invoice.reject", "document", docID, map[string]any{"extraction_id": extractionID}, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CorrectRequest corrects an approved cost record. Empty fields keep the
// record's value.
type CorrectRequest struct {
	CostRecordID int64
	ItemID       string
	Conversion   *Conversion
	LineTotal    string // document currency
	Reason       string
	Actor        string
}

// Correct inserts a correction superseding the current record; the
// original stays in history. Changing the item or conversion also retires
// the mapping the line created and records the corrected one, so later
// invoices do not repeat the error.
func (s *Store) Correct(ctx context.Context, req CorrectRequest) (CostRecord, error) {
	req.Reason = strings.TrimSpace(req.Reason)
	if req.Reason == "" || len(req.Reason) > 500 {
		return CostRecord{}, fmt.Errorf("%w: a reason is required (at most 500 characters)", ErrInvalid)
	}
	tx, err := s.begin(ctx, 0)
	if err != nil {
		return CostRecord{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	recs, err := s.costRecords(ctx, tx, `c.id=$2`, req.CostRecordID)
	if err != nil {
		return CostRecord{}, err
	}
	if len(recs) == 0 {
		return CostRecord{}, ErrNotFound
	}
	old := recs[0]
	if !old.Current() {
		return CostRecord{}, ErrSuperseded
	}
	item, conv := old.ItemID, old.Conv
	total, err := Rat(old.LineTotal)
	if err != nil {
		return CostRecord{}, err
	}
	if req.ItemID != "" {
		ix, err := s.index(ctx, tx)
		if err != nil {
			return CostRecord{}, err
		}
		if it, ok := ix.Item(req.ItemID); !ok || it.Removed {
			return CostRecord{}, fmt.Errorf("%w: choose an active inventory item", ErrInvalid)
		}
		item = req.ItemID
	}
	if req.Conversion != nil {
		if !req.Conversion.Valid() {
			return CostRecord{}, fmt.Errorf("%w: invalid conversion", ErrInvalid)
		}
		conv = *req.Conversion
	}
	if strings.TrimSpace(req.LineTotal) != "" {
		v, ok := Amount(req.LineTotal)
		if !ok || v.Sign() < 0 {
			return CostRecord{}, fmt.Errorf("%w: line total must be a number of zero or more", ErrInvalid)
		}
		total = v
	}
	oldTotal, _ := Rat(old.LineTotal)
	if item == old.ItemID && conv == old.Conv && total.Cmp(oldTotal) == 0 {
		return CostRecord{}, fmt.Errorf("%w: nothing to correct", ErrInvalid)
	}
	qty, err := Rat(old.PurchaseQty)
	if err != nil {
		return CostRecord{}, err
	}
	invQty := InventoryQty(qty, conv)
	var fx *big.Rat
	if old.FXRate != nil {
		fx, _ = Rat(*old.FXRate)
	}
	unit, err := UnitCost(total, fx, invQty)
	if err != nil {
		return CostRecord{}, err
	}
	now := s.Now().UTC()
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO cost_records (tenant_id, kind, inventory_item_id, supplier_id, invoice_id, invoice_line_id, effective_date,
			recorded_at, currency, fx_rate, purchase_qty, conv_numerator, conv_denominator, inventory_qty, line_total, unit_cost, shop_currency,
			reason, method_version, supersedes_id, approved_by, approved_at)
		VALUES ($1,'correction',$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21) RETURNING id`,
		s.Tenant, item, old.SupplierID, old.InvoiceID, old.InvoiceLineID, old.EffectiveDate, old.RecordedAt, old.Currency, old.FXRate,
		old.PurchaseQty, conv.Num, conv.Den, Stored(invQty), Stored(total), economics.Format(unit, 6), old.ShopCurrency, req.Reason,
		MethodVersion, old.ID, req.Actor, now).Scan(&id); err != nil {
		return CostRecord{}, err
	}
	if item != old.ItemID || conv != old.Conv {
		var mid int64
		var key, sig string
		err := tx.QueryRow(ctx, `SELECT id, match_key, signature FROM supplier_sku_mappings
			WHERE tenant_id=$1 AND approved_from_invoice_line_id=$2 AND retired_at IS NULL`, s.Tenant, old.InvoiceLineID).Scan(&mid, &key, &sig)
		switch {
		case err == nil:
			if _, err := tx.Exec(ctx, `UPDATE supplier_sku_mappings SET retired_at=$2, retired_by=$3, retire_reason=$4 WHERE id=$1`,
				mid, now, req.Actor, fmt.Sprintf("corrected by cost record #%d", id)); err != nil {
				return CostRecord{}, err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO supplier_sku_mappings (tenant_id, supplier_id, match_key, signature, inventory_item_id,
					conv_numerator, conv_denominator, approved_from_invoice_line_id, created_by, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, s.Tenant, old.SupplierID, key, sig, item, conv.Num, conv.Den, old.InvoiceLineID, req.Actor, now); err != nil {
				return CostRecord{}, err
			}
		case !errors.Is(err, pgx.ErrNoRows):
			return CostRecord{}, err
		}
		if item != old.ItemID {
			inv := old.InvoiceID
			if _, err := suppliers.OpenRelationship(ctx, tx, s.Tenant, old.SupplierID, item, old.EffectiveDate, &inv, req.Actor, now); err != nil {
				return CostRecord{}, err
			}
		}
	}
	if err := audit(ctx, tx, s.Tenant, req.Actor, "cost.correct", "cost_record", id, map[string]any{
		"supersedes_id": old.ID, "item_changed": item != old.ItemID, "conversion_changed": conv != old.Conv,
		"line_total_changed": total.Cmp(oldTotal) != 0}, now); err != nil {
		return CostRecord{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CostRecord{}, err
	}
	out, err := s.costRecords(ctx, s.Pool, `c.id=$2`, id)
	if err != nil || len(out) == 0 {
		return CostRecord{}, errors.Join(err, ErrNotFound)
	}
	return out[0], nil
}

func audit(ctx context.Context, tx pgx.Tx, tenant, actor, action, entity string, id int64, detail map[string]any, at time.Time) error {
	d, _ := json.Marshal(detail)
	_, err := tx.Exec(ctx, `INSERT INTO audit_events (tenant_id, actor, action, entity_type, entity_id, detail, occurred_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, tenant, actor, action, entity, fmt.Sprint(id), d, at)
	return err
}

// opt is a printed value, trimmed; nil when not printed.
func opt(v extraction.Value) *string {
	if v.Text == nil {
		return nil
	}
	x := strings.TrimSpace(*v.Text)
	return &x
}

// revision is the draft's revision for the invoice row: none when it only
// repeats the invoice number (extraction.RevisionRepeatsNumber).
func revision(d extraction.Draft) *string {
	if extraction.RevisionRepeatsNumber(d) {
		return nil
	}
	return opt(d.Header["revision"])
}
