package costs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hegarty/shop_product_portfolio/internal/documents"
	"github.com/hegarty/shop_product_portfolio/internal/extraction"
	"github.com/hegarty/shop_product_portfolio/internal/matching"
	"github.com/hegarty/shop_product_portfolio/internal/suppliers"
)

// Dispositions of a draft line.
const (
	Matched  = "matched"
	Excluded = "excluded"
	Charge   = "charge"
)

// ApprovableKinds are the document kinds approval accepts in M3.
var ApprovableKinds = []string{"invoice", "proforma", "revised_invoice", "credit_note"}

// SupplierChoice resolves the draft's supplier: an existing supplier, or a
// new one created at approval.
type SupplierChoice struct {
	SupplierID int64  `json:"supplier_id,omitempty"`
	CreateName string `json:"create_name,omitempty"`
}

// LineChoice resolves one draft line.
type LineChoice struct {
	Disposition string `json:"disposition"`
	ItemID      string `json:"inventory_item_id,omitempty"`
	// SKU is what the reviewer typed. A SKU not in the synced catalog is
	// kept with no ItemID; the line links up once a sync brings the item in
	// (owner decision 2026-12-27: save it, hold approval).
	SKU        string `json:"sku,omitempty"`
	Num        int    `json:"conv_numerator,omitempty"`
	Den        int    `json:"conv_denominator,omitempty"`
	Reason     string `json:"reason,omitempty"`
	ChargeKind string `json:"charge_kind,omitempty"`
	// ConvSource is set when the conversion was not entered: ConvInherited
	// or ConvDefault. Never stored in the resolution.
	ConvSource string `json:"-"`
	// Auto says why a line nobody saved is matched: its printed SKU (or
	// this supplier's approved mapping) names exactly one catalog item and
	// nothing contradicts it (owner decision B20). Never stored.
	Auto string `json:"-"`
}

// Where a conversion that was not entered comes from.
const (
	ConvInherited = "last approved for this supplier"
	ConvDefault   = "default: 1 per purchase unit (change it if the invoice line is a pack, box or carton)"
)

// packUnits are units of measure that hold several inventory units, so a
// conversion of 1 can't be assumed.
var packUnits = map[string]bool{"box": true, "boxes": true, "carton": true, "cartons": true, "ctn": true, "ctns": true,
	"case": true, "cases": true, "cs": true, "pack": true, "packs": true, "pk": true, "dozen": true, "doz": true, "dz": true,
	"bag": true, "bags": true, "bundle": true, "bundles": true, "roll": true, "rolls": true, "lot": true}

// PackStated reports whether the invoice line says one purchase unit holds
// several inventory units: a pack quantity above 1, or a pack-type unit
// of measure (box, carton, case, pack, dozen…). Then the conversion is
// never defaulted to 1.
func PackStated(l map[string]extraction.Value) bool {
	if q, ok := extraction.ParseQuantity(l["pack_quantity"].String()); ok && q.Cmp(big.NewRat(1, 1)) > 0 {
		return true
	}
	u := strings.ToLower(strings.Trim(strings.TrimSpace(l["unit_of_measure"].String()), "."))
	return packUnits[u]
}

// defaultConversion is a matched line's conversion when neither the
// reviewer nor an approved mapping gives one: 1 per purchase unit, unless
// the invoice states a pack (then the reviewer must enter it).
func defaultConversion(l map[string]extraction.Value) (Conversion, bool) {
	if PackStated(l) {
		return Conversion{}, false
	}
	return Conversion{Num: 1, Den: 1}, true
}

// Conversion of a matched line.
func (l LineChoice) Conversion() Conversion { return Conversion{Num: l.Num, Den: l.Den} }

// Terms are what approval needs and the draft cannot supply.
type Terms struct {
	FXRate              string `json:"fx_rate,omitempty"`
	FXSource            string `json:"fx_source,omitempty"`
	FXDate              string `json:"fx_date,omitempty"`
	SupersedesInvoiceID int64  `json:"supersedes_invoice_id,omitempty"`
	CreditsInvoiceID    int64  `json:"credits_invoice_id,omitempty"`
	NotDuplicate        string `json:"not_duplicate_reason,omitempty"`
}

// Resolution is one stored resolution row.
type Resolution struct {
	ID        int64
	Target    string
	Value     json.RawMessage
	CreatedBy string
	CreatedAt time.Time
}

// Resolutions are the newest resolution per target.
type Resolutions struct {
	Supplier *SupplierChoice
	Lines    map[int]LineChoice
	Terms    Terms
	History  []Resolution // every row, oldest first
}

var (
	lineTarget = regexp.MustCompile(`^lines\[([0-9]+)\]$`)
	linePath   = regexp.MustCompile(`^lines\[([0-9]+)\]`)
)

func foldResolutions(rows []Resolution) (Resolutions, error) {
	out := Resolutions{Lines: map[int]LineChoice{}, History: rows}
	for _, r := range rows {
		switch r.Target {
		case "supplier":
			var s SupplierChoice
			if err := json.Unmarshal(r.Value, &s); err != nil {
				return out, err
			}
			out.Supplier = &s
		case "terms":
			if err := json.Unmarshal(r.Value, &out.Terms); err != nil {
				return out, err
			}
		default:
			m := lineTarget.FindStringSubmatch(r.Target)
			if m == nil {
				return out, fmt.Errorf("costs: unknown resolution target %q", r.Target)
			}
			var l LineChoice
			if err := json.Unmarshal(r.Value, &l); err != nil {
				return out, err
			}
			n, _ := strconv.Atoi(m[1])
			out.Lines[n] = l
		}
	}
	return out, nil
}

// InvoiceRef is an approved invoice as approval checks see it.
type InvoiceRef struct {
	ID         int64
	SupplierID int64
	Number     string
	Kind       string
	Date       time.Time
	Superseded bool // a later invoice supersedes it
}

// Review is everything the review screen and approval need for a document.
type Review struct {
	Document   documents.Document
	Extraction documents.Extraction
	Draft      extraction.Draft // effective: extraction + corrections, colours tidied
	Changed    map[string]bool
	// Tidied holds, per path, a value as printed before it was tidied: a
	// colour without its quantity (extraction.TidyColours) or a
	// placeholder read as missing (extraction.TidyPlaceholders).
	Tidied map[string]string
	// KindWas is the kind the model read when it was not approvable; every
	// upload is an invoice (owner decision B19), so the draft says invoice.
	KindWas string
	// Filled holds, per header path, why a value that was not printed was
	// filled in (owner decisions B17 and B18). Not set once approved.
	Filled      map[string]string
	Edits       []documents.Edit
	Resolutions Resolutions
	// Version identifies exactly what was reviewed (extraction, newest
	// correction, newest resolution). Approval must name the version the
	// approver saw.
	Version string
	// SupplierID is the resolved existing supplier (0 when unresolved or
	// to be created); AliasSupplierID is the supplier the draft's name
	// resolves to by alias, for preselection.
	SupplierID      int64
	AliasSupplierID int64
	Suggestions     []matching.Suggestion // per draft line
	Duplicates      []InvoiceRef          // approved, same supplier and number
	Checks          []extraction.Check    // extraction checks + approval checks
	Invoice         *Invoice              // set once approved
	Rejection       *Rejection
	index           *matching.Index
	supplierTaken   bool // a create name collides with an existing supplier
	supersedes      *InvoiceRef
	credits         *InvoiceRef
}

// Index is the matching index the review was built with.
func (r *Review) Index() *matching.Index { return r.index }

// Blocking reports whether approval is refused.
func (r *Review) Blocking() bool { return extraction.HasBlocking(r.Checks) }

// BlockingCount is how many checks the reviewer must clear.
func (r *Review) BlockingCount() int { return countBlocking(r.Checks) }

func countBlocking(cs []extraction.Check) int {
	n := 0
	for _, c := range cs {
		if c.Severity == extraction.Blocking {
			n++
		}
	}
	return n
}

// Rejection is a rejected extraction.
type Rejection struct {
	Reason     string
	RejectedBy string
	RejectedAt time.Time
}

// LineOf is the matching view of a draft line.
func LineOf(l map[string]extraction.Value) matching.Line {
	return matching.Line{PartNo: l["supplier_part_no"].String(), SKU: l["devmoto_sku"].String(), Description: l["description"].String(),
		Color: l["color"].String(), Fitment: l["model_fitment"].String(), Size: l["size_or_dimensions"].String()}
}

// querier is a pool or a transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// load builds a Review from q (inside the approval transaction, or not).
func (s *Store) load(ctx context.Context, q querier, docID int64) (*Review, error) {
	r := &Review{}
	var err error
	if r.Document, err = s.Docs.Get(ctx, docID); err != nil {
		return nil, err
	}
	var raw []byte
	x := &r.Extraction
	err = q.QueryRow(ctx, `SELECT id, document_id, source, model_id, model_platform, prompt_version, schema_version, detected_kind,
			raw_output, input_tokens, output_tokens, created_by, created_at
		FROM document_extractions WHERE tenant_id=$1 AND document_id=$2 ORDER BY id DESC LIMIT 1`, s.Tenant, docID).Scan(
		&x.ID, &x.DocumentID, &x.Source, &x.ModelID, &x.ModelPlatform, &x.PromptVersion, &x.SchemaVersion, &x.DetectedKind,
		&raw, &x.InputTokens, &x.OutputTokens, &x.CreatedBy, &x.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, documents.ErrNoExtraction
	} else if err != nil {
		return nil, err
	}
	x.Raw = raw
	draft, err := extraction.Decode(raw)
	if err != nil {
		return nil, fmt.Errorf("costs: stored draft %d: %w", x.ID, err)
	}
	erows, err := q.Query(ctx, `SELECT id, path, old_value, new_value, reason, edited_by, edited_at
		FROM extraction_edits WHERE tenant_id=$1 AND extraction_id=$2 ORDER BY id`, s.Tenant, x.ID)
	if err != nil {
		return nil, err
	}
	if r.Edits, err = pgx.CollectRows(erows, func(row pgx.CollectableRow) (documents.Edit, error) {
		var e documents.Edit
		return e, row.Scan(&e.ID, &e.Path, &e.OldValue, &e.NewValue, &e.Reason, &e.EditedBy, &e.EditedAt)
	}); err != nil {
		return nil, err
	}
	var cs []extraction.Correction
	for _, e := range r.Edits {
		cs = append(cs, extraction.Correction{Path: e.Path, NewValue: e.NewValue})
	}
	if r.Draft, r.Changed, err = extraction.Apply(draft, cs); err != nil {
		return nil, err
	}
	// Colour cells that carry the quantity ("Black 80" on a line of 80) are
	// read without it; the printed value stays in Tidied (owner request
	// 2026-12-29). A reviewer's correction is never tidied.
	corrected := func(p string) bool { return r.Changed[p] }
	r.Draft, r.Tidied = extraction.TidyColours(r.Draft, corrected)
	var ph map[string]string
	r.Draft, ph = extraction.TidyPlaceholders(r.Draft, corrected)
	maps.Copy(r.Tidied, ph)
	// Only invoices are uploaded (owner decision B19, 2026-12-29): a title
	// such as "Order information" never makes one unapprovable.
	if k := r.Draft.Document.Kind; !slices.Contains(ApprovableKinds, k) && !r.Changed["document.kind"] {
		r.Draft.Document.Kind, r.KindWas = "invoice", k
	}
	rows, err := q.Query(ctx, `SELECT id, target, value, created_by, created_at FROM document_resolutions
		WHERE tenant_id=$1 AND extraction_id=$2 ORDER BY id`, s.Tenant, r.Extraction.ID)
	if err != nil {
		return nil, err
	}
	hist, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Resolution, error) {
		var x Resolution
		return x, row.Scan(&x.ID, &x.Target, &x.Value, &x.CreatedBy, &x.CreatedAt)
	})
	if err != nil {
		return nil, err
	}
	if r.Resolutions, err = foldResolutions(hist); err != nil {
		return nil, err
	}
	var lastEdit, lastRes int64
	if len(r.Edits) > 0 {
		lastEdit = r.Edits[len(r.Edits)-1].ID
	}
	if len(hist) > 0 {
		lastRes = hist[len(hist)-1].ID
	}
	r.Version = fmt.Sprintf("x%d.e%d.r%d", x.ID, lastEdit, lastRes)
	var rej Rejection
	err = q.QueryRow(ctx, `SELECT reason, rejected_by, rejected_at FROM document_rejections WHERE tenant_id=$1 AND extraction_id=$2`,
		s.Tenant, r.Extraction.ID).Scan(&rej.Reason, &rej.RejectedBy, &rej.RejectedAt)
	if err == nil {
		r.Rejection = &rej
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if inv, err := s.invoiceByExtraction(ctx, q, r.Extraction.ID); err == nil {
		r.Invoice = &inv
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}

	// Supplier: the choice, else the alias of the draft's name.
	if err := q.QueryRow(ctx, `SELECT supplier_id FROM supplier_aliases WHERE tenant_id=$1 AND alias_key=$2`,
		s.Tenant, matching.AliasKey(r.Draft.Supplier["name"].String())).Scan(&r.AliasSupplierID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if c := r.Resolutions.Supplier; c != nil {
		if c.SupplierID != 0 {
			var ok bool
			if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM suppliers WHERE tenant_id=$1 AND id=$2)`, s.Tenant, c.SupplierID).Scan(&ok); err != nil {
				return nil, err
			}
			if ok {
				r.SupplierID = c.SupplierID
			}
		} else if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM suppliers WHERE tenant_id=$1 AND name_key=$2)`,
			s.Tenant, suppliers.NameKey(c.CreateName)).Scan(&r.supplierTaken); err != nil {
			return nil, err
		}
	}

	if r.index, err = s.index(ctx, q); err != nil {
		return nil, err
	}
	// A line saved with a SKU the catalog did not have links up once a sync
	// brings in exactly one active item with that SKU.
	for i, c := range r.Resolutions.Lines {
		if c.Disposition == Matched && c.ItemID == "" && c.SKU != "" {
			if ids := r.index.ByCurrentSKU(c.SKU); len(ids) == 1 {
				c.ItemID = ids[0]
				r.Resolutions.Lines[i] = c
			}
		}
	}
	r.Suggestions = make([]matching.Suggestion, len(r.Draft.Lines))
	for i, l := range r.Draft.Lines {
		r.Suggestions[i] = r.index.Suggest(r.SupplierID, LineOf(l))
	}
	open := r.Invoice == nil && r.Rejection == nil
	// A line nobody saved is matched when the ladder preselects an item:
	// its printed SKU or this supplier's approved mapping names exactly one
	// catalog item and nothing contradicts it (owner decision B20). Lines
	// with no SKU, an unknown SKU or a conflict still need the reviewer.
	if open {
		for i, sug := range r.Suggestions {
			if _, saved := r.Resolutions.Lines[i]; saved || sug.Preselected == nil {
				continue
			}
			p := sug.Preselected
			c := LineChoice{Disposition: Matched, ItemID: p.ItemID, Auto: p.Reason}
			if p.Numerator > 0 {
				c.Num, c.Den, c.ConvSource = p.Numerator, p.Denominator, ConvInherited
			}
			r.Resolutions.Lines[i] = c
		}
	}
	// Units per purchase unit (owner decision 2026-12-29, ADR 0010
	// amendment): a matched line with none uses the conversion last
	// approved for this supplier and item, else 1, unless the invoice
	// states a pack (then it must be entered). Not stored until approval
	// records it; ConvSource says where it came from.
	for i, c := range r.Resolutions.Lines {
		if c.Disposition != Matched || c.Num != 0 || c.Den != 0 || i >= len(r.Draft.Lines) {
			continue
		}
		if m, ok := r.index.ItemMapping(r.SupplierID, c.ItemID); ok && c.ItemID != "" && m.Numerator > 0 {
			c.Num, c.Den, c.ConvSource = m.Numerator, m.Denominator, ConvInherited
		} else if d, ok := defaultConversion(r.Draft.Lines[i]); ok {
			c.Num, c.Den, c.ConvSource = d.Num, d.Den, ConvDefault
		}
		r.Resolutions.Lines[i] = c
	}

	if r.SupplierID != 0 {
		if num := matching.Key(r.Draft.Header["invoice_number"].String()); num != "" {
			if r.Duplicates, err = s.invoiceRefs(ctx, q, `i.supplier_id=$2 AND i.number_key=$3`, r.SupplierID, num); err != nil {
				return nil, err
			}
		}
	}
	for _, x := range []struct {
		id  int64
		out **InvoiceRef
	}{{r.Resolutions.Terms.SupersedesInvoiceID, &r.supersedes}, {r.Resolutions.Terms.CreditsInvoiceID, &r.credits}} {
		if x.id == 0 {
			continue
		}
		refs, err := s.invoiceRefs(ctx, q, `i.id=$2`, x.id)
		if err != nil {
			return nil, err
		}
		if len(refs) == 1 {
			*x.out = &refs[0]
		}
	}
	if open {
		if err := s.fill(ctx, q, r); err != nil {
			return nil, err
		}
	}
	r.Checks = Evaluate(r)
	return r, nil
}

// fill supplies the header values approval stores that the invoice did not
// print (owner decisions B17 and B18, 2026-12-29), so that only a line's
// name, SKU, unit price, quantity and line total ever need the reviewer:
//   - invoice date: the upload date;
//   - currency: the shop currency;
//   - invoice total: the line totals plus charges, when every one parses;
//   - invoice number: the invoice date as YYYYMMDD, then -1, -2, … when
//     approved invoices already carry it.
//
// Each filled value is marked calculated and listed in r.Filled.
func (s *Store) fill(ctx context.Context, q querier, r *Review) error {
	r.Filled = map[string]string{}
	h := maps.Clone(r.Draft.Header)
	set := func(f, v, why string) {
		h[f] = extraction.Value{Text: &v, Presence: "calculated", Confidence: "high"}
		r.Filled["header."+f] = why
	}
	if h["invoice_date"].Presence == "missing" {
		set("invoice_date", r.Document.UploadedAt.UTC().Format("2006-01-02"), "no invoice date is printed: the upload date is used")
	}
	if h["currency"].Presence == "missing" {
		set("currency", ShopCurrency, "no currency is printed: "+ShopCurrency+" is used")
	}
	if h["invoice_total"].Presence == "missing" {
		if t, ok := extraction.LinesAndCharges(r.Draft); ok {
			set("invoice_total", Stored(t), "no invoice total is printed: the line totals plus charges are used")
		}
	}
	if h["invoice_number"].Presence == "missing" {
		if d, ok := ParseDate(h["invoice_date"].String()); ok {
			n, err := s.dateNumber(ctx, q, d)
			if err != nil {
				return err
			}
			set("invoice_number", n, "no invoice number is printed: numbered by the invoice date")
		}
	}
	r.Draft.Header = h
	return nil
}

// dateNumber is the next free date-based invoice number (owner decision
// B17): "20261119", then "20261119-1", "20261119-2", … across every
// approved invoice of the tenant.
func (s *Store) dateNumber(ctx context.Context, q querier, d time.Time) (string, error) {
	base := d.Format("20060102")
	rows, err := q.Query(ctx, `SELECT supplier_invoice_no FROM invoices
		WHERE tenant_id=$1 AND (supplier_invoice_no=$2 OR supplier_invoice_no LIKE $2 || '-%')`, s.Tenant, base)
	if err != nil {
		return "", err
	}
	taken, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", err
	}
	return NextDateNumber(base, taken), nil
}

// NextDateNumber is base when no taken number uses it, else base-N with N
// one above the highest suffix in use (a bare base counts as 0).
func NextDateNumber(base string, taken []string) string {
	next := -1
	for _, t := range taken {
		n := 0
		if t != base {
			suffix, ok := strings.CutPrefix(t, base+"-")
			v, err := strconv.Atoi(suffix)
			if !ok || err != nil || v < 1 {
				continue
			}
			n = v
		}
		next = max(next, n+1)
	}
	if next < 0 {
		return base
	}
	return fmt.Sprintf("%s-%d", base, max(next, 1))
}

func (s *Store) invoiceRefs(ctx context.Context, q querier, where string, args ...any) ([]InvoiceRef, error) {
	rows, err := q.Query(ctx, `SELECT i.id, i.supplier_id, i.supplier_invoice_no, i.kind, i.invoice_date,
			EXISTS (SELECT 1 FROM invoices n WHERE n.supersedes_invoice_id = i.id)
		FROM invoices i WHERE i.tenant_id=$1 AND `+where+` ORDER BY i.id`, append([]any{s.Tenant}, args...)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (InvoiceRef, error) {
		var x InvoiceRef
		return x, row.Scan(&x.ID, &x.SupplierID, &x.Number, &x.Kind, &x.Date, &x.Superseded)
	})
}

// index loads every catalog item (with SKU history and options) and every
// live mapping.
func (s *Store) index(ctx context.Context, q querier) (*matching.Index, error) {
	rows, err := q.Query(ctx, `SELECT i.inventory_item_id, COALESCE(v.sku,''), COALESCE(p.title,''), COALESCE(v.title,''), COALESCE(v.options,'[]'::jsonb),
			i.removed_at IS NOT NULL OR v.removed_at IS NOT NULL,
			ARRAY(SELECT h.sku FROM catalog_sku_history h WHERE h.tenant_id=i.tenant_id AND h.inventory_item_id=i.inventory_item_id AND h.sku IS NOT NULL)
		FROM catalog_inventory_items i
		LEFT JOIN catalog_variants v ON v.tenant_id=i.tenant_id AND v.inventory_item_id=i.inventory_item_id
		LEFT JOIN catalog_products p ON p.tenant_id=v.tenant_id AND p.product_id=v.product_id
		WHERE i.tenant_id=$1`, s.Tenant)
	if err != nil {
		return nil, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (matching.Item, error) {
		var it matching.Item
		var opts []byte
		if err := row.Scan(&it.ID, &it.SKU, &it.ProductTitle, &it.VariantTitle, &opts, &it.Removed, &it.HistoricalSKUs); err != nil {
			return it, err
		}
		var o []struct{ Name, Value string }
		_ = json.Unmarshal(opts, &o)
		it.Options = map[string]string{}
		for _, x := range o {
			it.Options[x.Name] = x.Value
		}
		return it, nil
	})
	if err != nil {
		return nil, err
	}
	mrows, err := q.Query(ctx, `SELECT id, supplier_id, match_key, signature, inventory_item_id, conv_numerator, conv_denominator
		FROM supplier_sku_mappings WHERE tenant_id=$1 AND retired_at IS NULL`, s.Tenant)
	if err != nil {
		return nil, err
	}
	maps, err := pgx.CollectRows(mrows, func(row pgx.CollectableRow) (matching.Mapping, error) {
		var m matching.Mapping
		return m, row.Scan(&m.ID, &m.SupplierID, &m.MatchKey, &m.Signature, &m.ItemID, &m.Numerator, &m.Denominator)
	})
	if err != nil {
		return nil, err
	}
	return matching.NewIndex(items, maps), nil
}

// Evaluate is every check approval applies: the extraction checks (ADR
// 0009) and the approval checks (ADR 0010). It is pure over the review.
func Evaluate(r *Review) []extraction.Check {
	out := extraction.Run(r.Draft)
	add := func(name, path, format string, a ...any) {
		out = append(out, extraction.Check{Name: name, Severity: extraction.Blocking, Path: path, Message: fmt.Sprintf(format, a...)})
	}
	pass := func(name, format string, a ...any) {
		out = append(out, extraction.Check{Name: name, Severity: extraction.Passed, Message: fmt.Sprintf(format, a...)})
	}
	d, res := r.Draft, r.Resolutions

	if r.Rejection != nil {
		add("state", "", "this extraction was rejected")
	}
	switch c := res.Supplier; {
	case c == nil:
		add("supplier", "", "choose the supplier, or create it")
	case c.SupplierID != 0 && r.SupplierID == 0:
		add("supplier", "", "the chosen supplier no longer exists")
	case c.SupplierID == 0 && r.supplierTaken:
		add("supplier", "", "a supplier named %q already exists: choose it instead", c.CreateName)
	default:
		pass("supplier", "supplier resolved")
	}

	if r.KindWas != "" {
		out = append(out, extraction.Check{Name: "kind", Severity: extraction.Info, Path: "document.kind",
			Message: fmt.Sprintf("the model read the title as %q; every upload is an invoice, so it is approved as one (owner decision B19)", strings.ReplaceAll(r.KindWas, "_", " "))})
	}
	for _, path := range slices.Sorted(maps.Keys(r.Filled)) {
		out = append(out, extraction.Check{Name: "filled", Severity: extraction.Info, Path: path,
			Message: fmt.Sprintf("%s: %s", r.Filled[path], d.Header[strings.TrimPrefix(path, "header.")].String())})
	}
	if !slices.Contains(ApprovableKinds, d.Document.Kind) {
		add("kind", "document.kind", "a %s cannot be approved in this milestone (approvable: %s)", d.Document.Kind, strings.Join(ApprovableKinds, ", "))
	}
	if v := d.Header["invoice_date"]; v.Presence != "missing" {
		if _, ok := ParseDate(v.String()); !ok {
			add("date", "header.invoice_date", "invoice date %q is not an unambiguous date: correct it to YYYY-MM-DD", v.String())
		}
	}
	cur := ""
	if v := d.Header["currency"]; v.Presence != "missing" {
		var ok bool
		if cur, ok = Currency(v.String()); !ok {
			add("currency", "header.currency", "currency %q is not an ISO code: correct it (for example USD)", v.String())
		}
	}
	if cur != "" && cur != ShopCurrency {
		t := res.Terms
		rate, ok := Amount(t.FXRate)
		_, dok := ParseDate(t.FXDate)
		switch {
		case !ok || rate.Sign() <= 0:
			add("fx", "", "the invoice is in %s: enter the rate to %s (owner decision B9)", cur, ShopCurrency)
		case strings.TrimSpace(t.FXSource) == "" || !dok:
			add("fx", "", "enter the exchange rate's source and date (YYYY-MM-DD)")
		default:
			pass("fx", "exchange rate %s %s→%s recorded", t.FXRate, cur, ShopCurrency)
		}
	}

	resolved := 0
	for i, l := range d.Lines {
		at := fmt.Sprintf("lines[%d]", i)
		c, ok := res.Lines[i]
		if !ok {
			var sug matching.Suggestion
			if i < len(r.Suggestions) {
				sug = r.Suggestions[i]
			}
			switch {
			case len(sug.Conflicts) > 0:
				add("line", at, "line %d: %s: choose the item, exclude the line or mark it a charge", i+1, strings.Join(sug.Conflicts, "; "))
			case l["devmoto_sku"].Presence == "missing" && l["supplier_part_no"].Presence == "missing":
				add("line", at, "line %d has no SKU: enter the DevMoto SKU, exclude the line or mark it a charge", i+1)
			case l["devmoto_sku"].Presence != "missing":
				add("line", at, "line %d: SKU %s is not in the Shopify catalog: enter the right SKU, exclude the line or mark it a charge", i+1, l["devmoto_sku"].String())
			default:
				add("line", at, "line %d is not resolved: match it, exclude it or mark it a charge", i+1)
			}
			continue
		}
		resolved++
		if c.Disposition != Matched {
			continue
		}
		// The fields a stock line needs (owner decision B18); everything
		// else may stay blank.
		if l["description"].Presence == "missing" {
			add("line", at+".description", "line %d: the name is missing", i+1)
		}
		if _, _, ok := extraction.ParseAmount(l["unit_price"].String()); !ok {
			add("line", at+".unit_price", "line %d: the unit price is missing or not a number", i+1)
		}
		if q, ok := Quantity(l["quantity"].String()); !ok || q.Sign() <= 0 {
			add("line", at+".quantity", "line %d: a matched line needs a quantity above zero", i+1)
		}
		if !c.Conversion().Valid() {
			add("conversion", at, "line %d: the invoice shows a pack (%s): enter the units per purchase unit (inventory units one invoice unit holds)", i+1, packText(l))
		}
		if c.ItemID == "" {
			add("sku", at, "line %d: SKU %s is not in the Shopify catalog yet: create it in Shopify; the line links up after the next sync", i+1, c.SKU)
			continue
		}
		for _, msg := range r.index.Conflicts(c.ItemID, LineOf(l)) {
			add("conflict", at, "line %d: %s", i+1, msg)
		}
	}
	if len(d.Lines) > 0 && resolved == len(d.Lines) {
		pass("line", "every line is resolved")
	}

	t := res.Terms
	open := 0
	for _, dup := range r.Duplicates {
		if !dup.Superseded && dup.ID != t.SupersedesInvoiceID {
			open++
		}
	}
	if open > 0 && strings.TrimSpace(t.NotDuplicate) == "" {
		add("duplicate", "", "invoice %s from this supplier was already approved: mark this one as superseding it, or say why it is not a duplicate",
			d.Header["invoice_number"].String())
	}
	if t.SupersedesInvoiceID != 0 {
		switch s := r.supersedes; {
		case s == nil:
			add("supersedes", "", "the invoice this one supersedes (#%d) does not exist", t.SupersedesInvoiceID)
		case s.SupplierID != r.SupplierID:
			add("supersedes", "", "invoice #%d is from another supplier", s.ID)
		case s.Superseded:
			add("supersedes", "", "invoice #%d is already superseded", s.ID)
		}
	}
	if d.Document.Kind == "credit_note" {
		switch c := r.credits; {
		case t.CreditsInvoiceID == 0:
			add("credit", "", "choose the invoice this credit note adjusts")
		case c == nil:
			add("credit", "", "invoice #%d does not exist", t.CreditsInvoiceID)
		case c.SupplierID != r.SupplierID:
			add("credit", "", "invoice #%d is from another supplier", c.ID)
		}
	}
	// A line that is excluded or a charge is not stock: its quantity and
	// unit price are not needed (owner decision B18).
	for i := range out {
		if out[i].Severity != extraction.Blocking || !strings.HasPrefix(out[i].Path, "lines[") {
			continue
		}
		m := linePath.FindStringSubmatch(out[i].Path)
		if m == nil || (out[i].Name != "line_quantity" && out[i].Name != "line_total") {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		if c, ok := res.Lines[n]; ok && c.Disposition != Matched {
			out[i].Severity = extraction.Info
			out[i].Message += " (not stock, so not needed)"
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return rank(out[i].Severity) < rank(out[j].Severity) })
	return out
}

func rank(s extraction.Severity) int {
	return map[extraction.Severity]int{extraction.Blocking: 0, extraction.Warning: 1, extraction.Info: 2, extraction.Passed: 3}[s]
}

// packText describes the pack an invoice line states.
func packText(l map[string]extraction.Value) string {
	var parts []string
	if p := l["pack_quantity"].String(); p != "" {
		parts = append(parts, "pack of "+p)
	}
	if u := l["unit_of_measure"].String(); u != "" {
		parts = append(parts, "unit "+u)
	}
	if len(parts) == 0 {
		return "no conversion found"
	}
	return strings.Join(parts, ", ")
}
