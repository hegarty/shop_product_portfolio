package costs_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/costs"
	"github.com/hegarty/shop_product_portfolio/internal/documents"
	"github.com/hegarty/shop_product_portfolio/internal/extraction"
	"github.com/hegarty/shop_product_portfolio/internal/extraction/extractiontest"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
	"github.com/hegarty/shop_product_portfolio/internal/matching"
	"github.com/hegarty/shop_product_portfolio/internal/shopify/shopifyfake"
	"github.com/hegarty/shop_product_portfolio/internal/testenv"
)

func TestMain(m *testing.M) { os.Exit(testenv.Main(m)) }

var ctx = context.Background()

// resolveAll matches lines 1–3 of ApprovableInvoice (keychain packs 10/1)
// and excludes line 4.
func resolveAll(t *testing.T, st *costs.Store, docID int64, supplier costs.SupplierChoice) *costs.Review {
	t.Helper()
	r, err := st.Review(ctx, docID)
	if err != nil {
		t.Fatal(err)
	}
	err = st.Resolve(ctx, costs.ResolveRequest{DocumentID: docID, ExtractionID: r.Extraction.ID, Actor: harness.Reviewer,
		Supplier: &supplier,
		Lines: map[int]costs.LineChoice{
			0: {Disposition: costs.Matched, ItemID: fixtures.ItemPegBlack, Num: 1, Den: 1},
			1: {Disposition: costs.Matched, ItemID: fixtures.ItemBracket, Num: 1, Den: 1},
			2: {Disposition: costs.Matched, ItemID: fixtures.ItemKeychn, Num: 10, Den: 1},
			3: {Disposition: costs.Excluded, Reason: "sample, not stocked"},
		}})
	if err != nil {
		t.Fatal(err)
	}
	r, err = st.Review(ctx, docID)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func approve(st *costs.Store, r *costs.Review, key string) (costs.Invoice, bool, error) {
	return st.Approve(ctx, costs.ApproveRequest{DocumentID: r.Document.ID, ExtractionID: r.Extraction.ID, Version: r.Version,
		IdempotencyKey: key, Actor: harness.Admin})
}

func blocking(cs []extraction.Check) []string {
	var out []string
	for _, c := range cs {
		if c.Severity == extraction.Blocking {
			out = append(out, c.Name+": "+c.Message)
		}
	}
	return out
}

// TestApprove_WritesInvoiceCostsSupplierAndMappings: one approval creates
// the supplier and its alias, the invoice and every line and charge, exact
// cost records (line total authoritative; pack conversion applied),
// relationships and mappings, audited once.
func TestApprove_WritesInvoiceCostsSupplierAndMappings(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	st := e.Costs()
	doc := e.Extracted(extractiontest.ApprovableInvoice("INV-100"), "invoice")
	r := resolveAll(t, st, doc, costs.SupplierChoice{CreateName: "Example Alloy Parts"})
	if b := blocking(r.Checks); len(b) > 0 {
		t.Fatalf("unexpected blocking checks: %v", b)
	}
	auditBefore := testenv.Count(t, e.Pool, "audit_events")
	inv, created, err := approve(st, r, "a1")
	if err != nil || !created {
		t.Fatalf("approve: %v created=%v", err, created)
	}
	if inv.Total != "452.6" || inv.Currency != "USD" || inv.Date.Format("2006-01-02") != "2026-11-03" || inv.SupplierName != "Example Alloy Parts" {
		t.Errorf("invoice: %+v", inv)
	}
	if len(inv.Lines) != 5 {
		t.Errorf("invoice lines = %d, want 4 lines + 1 charge", len(inv.Lines))
	}
	want := map[string]string{fixtures.ItemPegBlack: "8.690000", fixtures.ItemBracket: "5.000000", fixtures.ItemKeychn: "1.000000"}
	latest, err := st.Latest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(latest) != len(want) {
		t.Fatalf("cost records for %d items, want %d", len(latest), len(want))
	}
	for item, unit := range want {
		c := latest[item]
		if c.UnitCost != unit || c.Kind != "purchase" || c.MethodVersion != costs.MethodVersion || c.EffectiveDate != inv.Date {
			t.Errorf("%s: %+v, want unit %s", item, c, unit)
		}
	}
	if k := latest[fixtures.ItemKeychn]; k.InventoryQty != "30" || k.Conv != (costs.Conversion{Num: 10, Den: 1}) {
		t.Errorf("pack conversion: qty %s conv %v", k.InventoryQty, k.Conv)
	}
	if d := latest[fixtures.ItemPegBlack].Display(); d != "8.6900" {
		t.Errorf("display %s", d)
	}
	for tb, n := range map[string]int{"invoices": 1, "invoice_lines": 5, "cost_records": 3, "suppliers": 1, "supplier_aliases": 1,
		"supplier_item_relationships": 3, "supplier_sku_mappings": 3} {
		if got := testenv.Count(t, e.Pool, tb); got != n {
			t.Errorf("%s = %d, want %d", tb, got, n)
		}
	}
	// One supplier.create and one invoice.approve audit event.
	if got := testenv.Count(t, e.Pool, "audit_events") - auditBefore; got != 2 {
		t.Errorf("audit events = %d, want 2", got)
	}
	var detail string
	if err := e.Pool.QueryRow(ctx, `SELECT detail::text FROM audit_events WHERE action='invoice.approve'`).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"Foot peg", "Example Alloy", "347.60", "INV-100"} {
		if strings.Contains(detail, leak) {
			t.Errorf("audit detail carries document content %q: %s", leak, detail)
		}
	}
	// Approved: the review is closed to further resolutions and approvals.
	if err := st.Resolve(ctx, costs.ResolveRequest{DocumentID: doc, ExtractionID: r.Extraction.ID, Actor: "x",
		Terms: &costs.Terms{NotDuplicate: "x"}}); !errors.Is(err, costs.ErrAlreadyApproved) {
		t.Errorf("resolve after approval: %v", err)
	}
}

// TestApprove_BlocksUntilResolvedAndOnConflicts: unresolved lines, a
// missing supplier, a printed SKU contradicting the colour, a missing
// conversion and a non-approvable kind all block; nothing is written.
func TestApprove_BlocksUntilResolvedAndOnConflicts(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	st := e.Costs()
	f := extractiontest.ApprovableInvoice("INV-200")
	// Line 1's printed SKU is the silver peg, its colour column black.
	f.Draft.Lines[0]["devmoto_sku"] = extractiontest.V("PEG-UB-SV")
	doc := e.Extracted(f, "invoice")
	r, err := st.Review(ctx, doc)
	if err != nil {
		t.Fatal(err)
	}
	b := strings.Join(blocking(r.Checks), "\n")
	// Each unresolved line says what is wrong with it (owner decision B20):
	// line 1's SKU contradicts its colour, line 4 prints no SKU.
	for _, want := range []string{"supplier:", `line 1: printed color "Black" does not match the item`, "line 4 has no SKU"} {
		if !strings.Contains(b, want) {
			t.Errorf("missing blocking %q in:\n%s", want, b)
		}
	}
	// The ladder never preselects the contradicted SKU.
	if s := r.Suggestions[0]; s.Preselected != nil || len(s.Conflicts) == 0 {
		t.Errorf("contradicted SKU preselected: %+v", s)
	}
	if s := r.Suggestions[1]; s.Preselected == nil || s.Preselected.ItemID != fixtures.ItemBracket || s.Preselected.Method != matching.MethodSKU {
		t.Errorf("exact SKU not preselected: %+v", s)
	}
	if _, _, err := approve(st, r, "b1"); !isBlocked(err) {
		t.Fatalf("approve unresolved: %v", err)
	}
	// Matching line 1 to the silver peg its SKU names still conflicts on colour.
	r = resolveAll(t, st, doc, costs.SupplierChoice{CreateName: "Example Alloy Parts"})
	if err := st.Resolve(ctx, costs.ResolveRequest{DocumentID: doc, ExtractionID: r.Extraction.ID, Actor: harness.Reviewer,
		Lines: map[int]costs.LineChoice{0: {Disposition: costs.Matched, ItemID: fixtures.ItemPegSilv, Num: 1, Den: 1}}}); err != nil {
		t.Fatal(err)
	}
	r, _ = st.Review(ctx, doc)
	if b := strings.Join(blocking(r.Checks), "\n"); !strings.Contains(b, "conflict: line 1: printed color") {
		t.Errorf("colour conflict not blocking:\n%s", b)
	}
	// Matching it to the black peg conflicts with the printed SKU instead.
	if err := st.Resolve(ctx, costs.ResolveRequest{DocumentID: doc, ExtractionID: r.Extraction.ID, Actor: harness.Reviewer,
		Lines: map[int]costs.LineChoice{0: {Disposition: costs.Matched, ItemID: fixtures.ItemPegBlack, Num: 1, Den: 1}}}); err != nil {
		t.Fatal(err)
	}
	r, _ = st.Review(ctx, doc)
	if b := strings.Join(blocking(r.Checks), "\n"); !strings.Contains(b, "belongs to a different item") {
		t.Errorf("SKU conflict not blocking:\n%s", b)
	}
	if _, _, err := approve(st, r, "b2"); !isBlocked(err) {
		t.Fatalf("approve with conflict: %v", err)
	}
	// A line saved without a conversion, whose invoice line states no pack,
	// takes the default of 1 (owner decision 2026-12-29); an invalid one is
	// refused at resolve.
	if err := st.Resolve(ctx, costs.ResolveRequest{DocumentID: doc, ExtractionID: r.Extraction.ID, Actor: harness.Reviewer,
		Lines: map[int]costs.LineChoice{1: {Disposition: costs.Matched, ItemID: fixtures.ItemBracket}}}); err != nil {
		t.Fatalf("save without conversion: %v", err)
	}
	r, _ = st.Review(ctx, doc)
	if c := r.Resolutions.Lines[1]; c.Num != 1 || c.Den != 1 || c.ConvSource != costs.ConvDefault {
		t.Errorf("conversion not defaulted to 1: %+v", c)
	}
	if b := strings.Join(blocking(r.Checks), "\n"); strings.Contains(b, "line 2:") && strings.Contains(b, "units per purchase unit") {
		t.Errorf("defaulted conversion still blocking:\n%s", b)
	}
	if err := st.Resolve(ctx, costs.ResolveRequest{DocumentID: doc, ExtractionID: r.Extraction.ID, Actor: harness.Reviewer,
		Lines: map[int]costs.LineChoice{1: {Disposition: costs.Matched, ItemID: fixtures.ItemBracket, Num: 0, Den: 2}}}); !errors.Is(err, costs.ErrInvalid) {
		t.Errorf("invalid conversion accepted: %v", err)
	}
	if err := st.Resolve(ctx, costs.ResolveRequest{DocumentID: doc, ExtractionID: r.Extraction.ID, Actor: harness.Reviewer,
		Lines: map[int]costs.LineChoice{3: {Disposition: costs.Excluded}}}); !errors.Is(err, costs.ErrInvalid) {
		t.Errorf("exclusion without reason accepted: %v", err)
	}
	// A stale page cannot approve.
	stale := *r
	stale.Version = "x0.e0.r0"
	if _, _, err := approve(st, &stale, "b3"); !errors.Is(err, costs.ErrStale) {
		t.Errorf("stale approve: %v", err)
	}
	for _, tb := range []string{"invoices", "cost_records", "suppliers", "supplier_sku_mappings"} {
		if n := testenv.Count(t, e.Pool, tb); n != 0 {
			t.Errorf("%s = %d after refused approvals", tb, n)
		}
	}
	// Every upload is an invoice (owner decision B19): a draft the model
	// read as an order confirmation is reviewed as an invoice, with a note.
	oc := e.Extracted(extractiontest.RoundedPricesDDP(), "invoice")
	r, _ = st.Review(ctx, oc)
	if b := strings.Join(blocking(r.Checks), "\n"); strings.Contains(b, "kind:") {
		t.Errorf("an order confirmation still blocks on its kind:\n%s", b)
	}
	if r.Draft.Document.Kind != "invoice" || r.KindWas != "order_confirmation" ||
		!slices.ContainsFunc(r.Checks, func(c extraction.Check) bool { return c.Name == "kind" && c.Severity == extraction.Info }) {
		t.Errorf("kind %q (was %q), checks %+v", r.Draft.Document.Kind, r.KindWas, r.Checks)
	}
}

func isBlocked(err error) bool {
	var b *costs.BlockedError
	return errors.As(err, &b)
}

// TestApprove_IdempotentAndConcurrent: a resubmitted approval returns the
// same invoice; concurrent approvals of one document create exactly one.
func TestApprove_IdempotentAndConcurrent(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	st := e.Costs()
	doc := e.Extracted(extractiontest.ApprovableInvoice("INV-300"), "invoice")
	r := resolveAll(t, st, doc, costs.SupplierChoice{CreateName: "Example Alloy Parts"})
	var wg sync.WaitGroup
	results := make([]error, 8)
	ids := make([]int64, 8)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			inv, _, err := approve(st, r, fmt.Sprintf("c%d", i))
			results[i], ids[i] = err, inv.ID
		}(i)
	}
	wg.Wait()
	ok, already := 0, 0
	for _, err := range results {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, costs.ErrAlreadyApproved):
			already++
		default:
			t.Errorf("concurrent approve: %v", err)
		}
	}
	if ok != 1 || already != 7 {
		t.Errorf("ok=%d already=%d, want 1 and 7", ok, already)
	}
	var key string
	for i, err := range results {
		if err == nil {
			key = fmt.Sprintf("c%d", i)
		}
	}
	inv, created, err := approve(st, r, key)
	if err != nil || created {
		t.Fatalf("resubmit: %v created=%v", err, created)
	}
	for tb, n := range map[string]int{"invoices": 1, "cost_records": 3, "suppliers": 1} {
		if got := testenv.Count(t, e.Pool, tb); got != n {
			t.Errorf("%s = %d, want %d", tb, got, n)
		}
	}
	other := e.Extracted(extractiontest.ProformaSets(), "proforma")
	ro, _ := st.Review(ctx, other)
	if _, _, err := approve(st, ro, key); !errors.Is(err, costs.ErrIdempotencyMismatch) {
		t.Errorf("key reused on another document: %v (invoice %d)", err, inv.ID)
	}
}

// TestApprove_AliasAndMappingReusedOnNextInvoice: the supplier's printed
// name resolves by alias, and the mapping saved at first approval
// preselects the SKU-less line with its pack conversion.
func TestApprove_AliasAndMappingReusedOnNextInvoice(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	st := e.Costs()
	first := e.Extracted(extractiontest.ApprovableInvoice("INV-400"), "invoice")
	if _, _, err := approve(st, resolveAll(t, st, first, costs.SupplierChoice{CreateName: "Example Alloy Parts"}), "m1"); err != nil {
		t.Fatal(err)
	}
	f := extractiontest.ApprovableInvoice("INV-401")
	f.Draft.Supplier["name"] = extractiontest.V("EXAMPLE ALLOY PARTS CO LTD")
	next := e.Extracted(f, "invoice")
	r, err := st.Review(ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	if r.AliasSupplierID == 0 {
		t.Fatal("printed name did not resolve by alias")
	}
	// Mapping lookups need the supplier resolved.
	if err := st.Resolve(ctx, costs.ResolveRequest{DocumentID: next, ExtractionID: r.Extraction.ID, Actor: harness.Reviewer,
		Supplier: &costs.SupplierChoice{SupplierID: r.AliasSupplierID}}); err != nil {
		t.Fatal(err)
	}
	r, _ = st.Review(ctx, next)
	p := r.Suggestions[2].Preselected
	if p == nil || p.ItemID != fixtures.ItemKeychn || p.Method != matching.MethodMapping || p.Numerator != 10 || p.Denominator != 1 {
		t.Errorf("mapping not reused: %+v", r.Suggestions[2])
	}
	if p := r.Suggestions[0].Preselected; p == nil || p.Numerator != 1 {
		t.Errorf("SKU line lost its mapped conversion: %+v", r.Suggestions[0])
	}
}

// TestApprove_DuplicateRevisionSupersedes: an invoice number already
// approved from the supplier blocks until answered; a revision supersedes
// the earlier records line by line, keeping them in history; records for
// items the revision omits stay current.
func TestApprove_DuplicateRevisionSupersedes(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	st := e.Costs()
	first := e.Extracted(extractiontest.ApprovableInvoice("INV-500"), "invoice")
	inv1, _, err := approve(st, resolveAll(t, st, first, costs.SupplierChoice{CreateName: "Example Alloy Parts"}), "d1")
	if err != nil {
		t.Fatal(err)
	}
	f := extractiontest.ApprovableInvoice("INV-500")
	f.Name = "approvable-INV-500-rev"
	f.Bytes = append(f.Bytes, []byte("rev B")...)
	f.Draft.Document.Kind = "revised_invoice"
	f.Draft.Header["revision"] = extractiontest.V("B")
	// The revision drops the bracket and reprices the peg to $8.50 × 40.
	f.Draft.Lines = []map[string]extraction.Value{f.Draft.Lines[0], f.Draft.Lines[2], f.Draft.Lines[3]}
	f.Draft.Lines[0]["unit_price"], f.Draft.Lines[0]["line_total"] = extractiontest.V("$8.50"), extractiontest.V("$340.00")
	f.Draft.Header["subtotal"], f.Draft.Header["invoice_total"] = extractiontest.V("$375.00"), extractiontest.V("$395.00")
	rev := e.Extracted(f, "revised_invoice")
	r, _ := st.Review(ctx, rev)
	if err := st.Resolve(ctx, costs.ResolveRequest{DocumentID: rev, ExtractionID: r.Extraction.ID, Actor: harness.Reviewer,
		Supplier: &costs.SupplierChoice{SupplierID: inv1.SupplierID},
		Lines: map[int]costs.LineChoice{
			0: {Disposition: costs.Matched, ItemID: fixtures.ItemPegBlack, Num: 1, Den: 1},
			1: {Disposition: costs.Matched, ItemID: fixtures.ItemKeychn, Num: 10, Den: 1},
			2: {Disposition: costs.Excluded, Reason: "sample"},
		}}); err != nil {
		t.Fatal(err)
	}
	r, _ = st.Review(ctx, rev)
	if b := strings.Join(blocking(r.Checks), "\n"); !strings.Contains(b, "duplicate:") {
		t.Fatalf("duplicate number not blocking:\n%s", b)
	}
	if err := st.Resolve(ctx, costs.ResolveRequest{DocumentID: rev, ExtractionID: r.Extraction.ID, Actor: harness.Reviewer,
		Terms: &costs.Terms{SupersedesInvoiceID: inv1.ID}}); err != nil {
		t.Fatal(err)
	}
	r, _ = st.Review(ctx, rev)
	inv2, _, err := approve(st, r, "d2")
	if err != nil {
		t.Fatalf("approve revision: %v", err)
	}
	latest, _ := st.Latest(ctx)
	peg := latest[fixtures.ItemPegBlack]
	if peg.InvoiceID != inv2.ID || peg.UnitCost != "8.500000" || peg.SupersedesID == nil {
		t.Errorf("peg after revision: %+v", peg)
	}
	if br := latest[fixtures.ItemBracket]; br.InvoiceID != inv1.ID || !br.Current() {
		t.Errorf("bracket omitted from the revision should stay current: %+v", br)
	}
	hist, _ := st.ItemHistory(ctx, fixtures.ItemPegBlack)
	if len(hist) != 2 || hist[1].Current() || hist[1].UnitCost != "8.690000" {
		t.Errorf("history keeps the original: %+v", hist)
	}
	got, _ := st.Invoice(ctx, inv1.ID)
	if got.SupersededByID == nil || *got.SupersededByID != inv2.ID {
		t.Errorf("original not marked superseded: %+v", got.SupersededByID)
	}
	// A third approval may not supersede the already-superseded invoice.
	g := extractiontest.ApprovableInvoice("INV-500")
	g.Name, g.Bytes = "approvable-INV-500-rev-c", append(g.Bytes, []byte("rev C")...)
	third := e.Extracted(g, "revised_invoice")
	r, _ = st.Review(ctx, third)
	_ = st.Resolve(ctx, costs.ResolveRequest{DocumentID: third, ExtractionID: r.Extraction.ID, Actor: harness.Reviewer,
		Terms: &costs.Terms{SupersedesInvoiceID: inv1.ID}, Supplier: &costs.SupplierChoice{SupplierID: inv1.SupplierID}})
	r, _ = st.Review(ctx, third)
	if b := strings.Join(blocking(r.Checks), "\n"); !strings.Contains(b, "already superseded") {
		t.Errorf("double supersession not blocked:\n%s", b)
	}
}

// TestCorrect_SupersedesAndFixesTheMapping: a correction is a new record
// (reason required, original kept); a conversion correction retires the
// line's mapping and records the corrected one.
func TestCorrect_SupersedesAndFixesTheMapping(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	st := e.Costs()
	doc := e.Extracted(extractiontest.ApprovableInvoice("INV-600"), "invoice")
	if _, _, err := approve(st, resolveAll(t, st, doc, costs.SupplierChoice{CreateName: "Example Alloy Parts"}), "x1"); err != nil {
		t.Fatal(err)
	}
	latest, _ := st.Latest(ctx)
	kc := latest[fixtures.ItemKeychn]
	if _, err := st.Correct(ctx, costs.CorrectRequest{CostRecordID: kc.ID, Conversion: &costs.Conversion{Num: 5, Den: 1}, Actor: harness.Admin}); !errors.Is(err, costs.ErrInvalid) {
		t.Errorf("correction without reason: %v", err)
	}
	c, err := st.Correct(ctx, costs.CorrectRequest{CostRecordID: kc.ID, Conversion: &costs.Conversion{Num: 5, Den: 1}, Reason: "packs of 5, not 10", Actor: harness.Admin})
	if err != nil {
		t.Fatal(err)
	}
	if c.Kind != "correction" || c.UnitCost != "2.000000" || c.SupersedesID == nil || *c.SupersedesID != kc.ID || c.InventoryQty != "15" {
		t.Errorf("correction: %+v", c)
	}
	if _, err := st.Correct(ctx, costs.CorrectRequest{CostRecordID: kc.ID, LineTotal: "1", Reason: "again", Actor: harness.Admin}); !errors.Is(err, costs.ErrSuperseded) {
		t.Errorf("correcting a superseded record: %v", err)
	}
	var live, retired int
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE retired_at IS NULL AND conv_numerator=5), count(*) FILTER (WHERE retired_at IS NOT NULL)
		FROM supplier_sku_mappings WHERE match_key='part:kc10'`).Scan(&live, &retired); err != nil {
		t.Fatal(err)
	}
	if live != 1 || retired != 1 {
		t.Errorf("mapping after correction: live(5/1)=%d retired=%d", live, retired)
	}
	hist, _ := st.ItemHistory(ctx, fixtures.ItemKeychn)
	if len(hist) != 2 {
		t.Errorf("history = %d records, want 2", len(hist))
	}
}

// TestApprove_CreditNoteReducesTheLine: a credit note's matched line
// supersedes the credited invoice's record with a reduced line total.
func TestApprove_CreditNoteReducesTheLine(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	st := e.Costs()
	doc := e.Extracted(extractiontest.ApprovableInvoice("INV-700"), "invoice")
	inv, _, err := approve(st, resolveAll(t, st, doc, costs.SupplierChoice{CreateName: "Example Alloy Parts"}), "cr1")
	if err != nil {
		t.Fatal(err)
	}
	f := extractiontest.ApprovableInvoice("CN-700")
	f.Draft.Document.Kind = "credit_note"
	f.Draft.Lines = f.Draft.Lines[:1]
	f.Draft.Lines[0]["unit_price"], f.Draft.Lines[0]["line_total"] = extractiontest.V("$0.5"), extractiontest.V("$20.00")
	f.Draft.Header["subtotal"], f.Draft.Header["invoice_total"] = extractiontest.V("$20.00"), extractiontest.V("$20.00")
	f.Draft.Charges = []extraction.Charge{}
	cn := e.Extracted(f, "credit_note")
	r, _ := st.Review(ctx, cn)
	if b := strings.Join(blocking(r.Checks), "\n"); !strings.Contains(b, "choose the invoice this credit note adjusts") {
		t.Errorf("credit note without reference approvable:\n%s", b)
	}
	if err := st.Resolve(ctx, costs.ResolveRequest{DocumentID: cn, ExtractionID: r.Extraction.ID, Actor: harness.Reviewer,
		Supplier: &costs.SupplierChoice{SupplierID: inv.SupplierID}, Terms: &costs.Terms{CreditsInvoiceID: inv.ID},
		Lines: map[int]costs.LineChoice{0: {Disposition: costs.Matched, ItemID: fixtures.ItemPegBlack, Num: 1, Den: 1}}}); err != nil {
		t.Fatal(err)
	}
	r, _ = st.Review(ctx, cn)
	if _, _, err := approve(st, r, "cr2"); err != nil {
		t.Fatalf("approve credit: %v", err)
	}
	latest, _ := st.Latest(ctx)
	peg := latest[fixtures.ItemPegBlack]
	// (347.60 − 20.00) ÷ 40 = 8.19
	if peg.Kind != "credit" || peg.UnitCost != "8.190000" || peg.LineTotal != "327.6" || peg.EffectiveDate != inv.Date {
		t.Errorf("credited peg: %+v", peg)
	}
}

// TestApprove_ProformaApprovedAndFXRequired: a proforma is approved like an
// invoice (B2); a non-USD invoice needs a rate, its source and date (B9)
// and the cost is converted exactly.
func TestApprove_ProformaApprovedAndFXRequired(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	st := e.Costs()
	f := extractiontest.ApprovableInvoice("PI-800")
	f.Draft.Document.Kind = "proforma"
	f.Draft.Header["currency"] = extractiontest.V("EUR")
	f.Draft.Header["revision"] = extractiontest.V("pi-800") // the number again, as models write it
	doc := e.Extracted(f, "proforma")
	r := resolveAll(t, st, doc, costs.SupplierChoice{CreateName: "Example Alloy Parts"})
	if b := strings.Join(blocking(r.Checks), "\n"); !strings.Contains(b, "fx:") || strings.Contains(b, "kind:") {
		t.Fatalf("want only the fx block for a EUR proforma:\n%s", b)
	}
	if err := st.Resolve(ctx, costs.ResolveRequest{DocumentID: doc, ExtractionID: r.Extraction.ID, Actor: harness.Reviewer,
		Terms: &costs.Terms{FXRate: "1.25"}}); err != nil {
		t.Fatal(err)
	}
	r, _ = st.Review(ctx, doc)
	if b := strings.Join(blocking(r.Checks), "\n"); !strings.Contains(b, "source and date") {
		t.Errorf("rate without source accepted:\n%s", b)
	}
	if err := st.Resolve(ctx, costs.ResolveRequest{DocumentID: doc, ExtractionID: r.Extraction.ID, Actor: harness.Reviewer,
		Terms: &costs.Terms{FXRate: "1.25", FXSource: "bank statement", FXDate: "2026-11-03"}}); err != nil {
		t.Fatal(err)
	}
	r, _ = st.Review(ctx, doc)
	inv, _, err := approve(st, r, "fx1")
	if err != nil {
		t.Fatal(err)
	}
	latest, _ := st.Latest(ctx)
	// 347.60 EUR × 1.25 ÷ 40 = 10.8625 USD
	if p := latest[fixtures.ItemPegBlack]; inv.Kind != "proforma" || p.UnitCost != "10.862500" || p.Currency != "EUR" || p.ShopCurrency != "USD" {
		t.Errorf("proforma EUR: kind %s, %+v", inv.Kind, p)
	}
	// A revision that only repeats the invoice number is stored as none.
	var rev *string
	if err := e.Pool.QueryRow(ctx, `SELECT revision FROM invoices WHERE id=$1`, inv.ID).Scan(&rev); err != nil || rev != nil {
		t.Errorf("stored revision = %v (%v), want NULL", rev, err)
	}
}

// TestReject_ClosesTheExtraction: a rejected extraction cannot be
// resolved or approved; the reason is required.
func TestReject_ClosesTheExtraction(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	st := e.Costs()
	doc := e.Extracted(extractiontest.ApprovableInvoice("INV-900"), "invoice")
	r := resolveAll(t, st, doc, costs.SupplierChoice{CreateName: "Example Alloy Parts"})
	if err := st.Reject(ctx, doc, r.Extraction.ID, " ", harness.Admin); !errors.Is(err, costs.ErrInvalid) {
		t.Errorf("reject without reason: %v", err)
	}
	if err := st.Reject(ctx, doc, r.Extraction.ID, "duplicate scan", harness.Admin); err != nil {
		t.Fatal(err)
	}
	r, _ = st.Review(ctx, doc)
	if _, _, err := approve(st, r, "r1"); !errors.Is(err, costs.ErrRejected) {
		t.Errorf("approve after reject: %v", err)
	}
	if r.Rejection == nil || r.Rejection.Reason != "duplicate scan" {
		t.Errorf("rejection: %+v", r.Rejection)
	}
}

// TestFinancialTables_AppendOnly: cost history cannot be edited or deleted
// in place; relationships and mappings can only be closed, once.
func TestFinancialTables_AppendOnly(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	st := e.Costs()
	doc := e.Extracted(extractiontest.ApprovableInvoice("INV-1000"), "invoice")
	if _, _, err := approve(st, resolveAll(t, st, doc, costs.SupplierChoice{CreateName: "Example Alloy Parts"}), "ao"); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`UPDATE cost_records SET unit_cost = 0`,
		`DELETE FROM cost_records`,
		`UPDATE invoices SET invoice_total = 0`,
		`DELETE FROM invoice_lines`,
		`UPDATE document_resolutions SET value = '{}'`,
		`DELETE FROM supplier_aliases`,
		`UPDATE supplier_item_relationships SET preferred = true`,
		`DELETE FROM supplier_item_relationships`,
		`UPDATE supplier_sku_mappings SET conv_numerator = 99`,
		`UPDATE supplier_sku_mappings SET retired_at = now(), retired_by = 'x', retire_reason = 'x', conv_numerator = 99`,
	} {
		if _, err := e.Pool.Exec(ctx, sql); err == nil {
			t.Errorf("%s: allowed", sql)
		}
	}
	// Closing once is allowed; closing again is not.
	if _, err := e.Pool.Exec(ctx, `UPDATE supplier_sku_mappings SET retired_at = now(), retired_by = 'x', retire_reason = 'x' WHERE match_key = 'part:kc10'`); err != nil {
		t.Errorf("retire once: %v", err)
	}
	if _, err := e.Pool.Exec(ctx, `UPDATE supplier_sku_mappings SET retired_at = now(), retired_by = 'y', retire_reason = 'y' WHERE match_key = 'part:kc10'`); err == nil {
		t.Error("retired twice")
	}
	var view int
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM v_approved_unit_costs`).Scan(&view); err != nil || view != 3 {
		t.Errorf("v_approved_unit_costs rows = %d (%v), want 3", view, err)
	}
}

// TestResolve_UnknownSKUHoldsApprovalUntilTheSyncBringsItIn (owner
// decision 2026-12-27): a line saved with a SKU the catalog does not have
// is kept and blocks approval; once Shopify has the SKU and a sync runs,
// the line links to that item and approval goes through.
func TestResolve_UnknownSKUHoldsApprovalUntilTheSyncBringsItIn(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	st := e.Costs()
	doc := e.Extracted(extractiontest.ApprovableInvoice("PEND-1"), "invoice")
	r := resolveAll(t, st, doc, costs.SupplierChoice{CreateName: "Example Alloy"})
	if err := st.Resolve(ctx, costs.ResolveRequest{DocumentID: doc, ExtractionID: r.Extraction.ID, Actor: harness.Reviewer,
		Lines: map[int]costs.LineChoice{2: {Disposition: costs.Matched, SKU: "DM-KEYCH-NEW", Num: 10, Den: 1}}}); err != nil {
		t.Fatalf("unknown SKU refused: %v", err)
	}
	r, _ = st.Review(ctx, doc)
	if b := strings.Join(blocking(r.Checks), "\n"); !strings.Contains(b, "line 3: SKU DM-KEYCH-NEW is not in the Shopify catalog yet") {
		t.Fatalf("unknown SKU not blocking:\n%s", b)
	}
	if _, _, err := approve(st, r, "p1"); !isBlocked(err) {
		t.Fatalf("approved with an unknown SKU: %v", err)
	}

	e.Shop.Update(func(s *catalog.Snapshot) {
		sku := "DM-KEYCH-NEW"
		shopifyfake.FindVariant(s, "DM-KEYCH-BK").SKU = &sku
	})
	e.Sync()
	r, _ = st.Review(ctx, doc)
	if c := r.Resolutions.Lines[2]; c.ItemID != fixtures.ItemKeychn {
		t.Fatalf("line 3 did not link up after the sync: %+v", c)
	}
	if b := blocking(r.Checks); len(b) != 0 {
		t.Fatalf("still blocking after the sync: %v", b)
	}
	if _, _, err := approve(st, r, "p2"); err != nil {
		t.Fatalf("approve after the sync: %v", err)
	}
}

// TestConversion_DefaultsToOneUnlessThePackIsStated (owner decision
// 2026-12-29): a matched line without a conversion uses 1, unless its
// invoice line states a pack (here "packs"), which must be entered;
// approval records the defaulted 1. A colour cell carrying the quantity
// ("Black 40" on a line of 40) is read as "Black", so it matches the item.
func TestConversion_DefaultsToOneUnlessThePackIsStated(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	st := e.Costs()
	f := extractiontest.ApprovableInvoice("INV-900")
	f.Draft.Lines[0]["color"] = extractiontest.V("Black 40")
	doc := e.Extracted(f, "invoice")
	r, err := st.Review(ctx, doc)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Draft.Lines[0]["color"].String(); got != "Black" || r.Tidied["lines[0].color"] != "Black 40" {
		t.Errorf("colour not tidied: %q %v", got, r.Tidied)
	}
	supplier := costs.SupplierChoice{CreateName: "Example Alloy Parts"}
	if err := st.Resolve(ctx, costs.ResolveRequest{DocumentID: doc, ExtractionID: r.Extraction.ID, Actor: harness.Reviewer,
		Supplier: &supplier,
		Lines: map[int]costs.LineChoice{
			0: {Disposition: costs.Matched, ItemID: fixtures.ItemPegBlack},
			1: {Disposition: costs.Matched, ItemID: fixtures.ItemBracket},
			2: {Disposition: costs.Matched, ItemID: fixtures.ItemKeychn},
			3: {Disposition: costs.Excluded, Reason: "sample, not stocked"},
		}}); err != nil {
		t.Fatal(err)
	}
	r, _ = st.Review(ctx, doc)
	b := strings.Join(blocking(r.Checks), "\n")
	if !strings.Contains(b, "line 3: the invoice shows a pack (unit packs)") {
		t.Errorf("a stated pack should need its conversion:\n%s", b)
	}
	if strings.Contains(b, "line 1:") || strings.Contains(b, "line 2:") {
		t.Errorf("lines without a pack should default to 1:\n%s", b)
	}
	if err := st.Resolve(ctx, costs.ResolveRequest{DocumentID: doc, ExtractionID: r.Extraction.ID, Actor: harness.Reviewer,
		Lines: map[int]costs.LineChoice{2: {Disposition: costs.Matched, ItemID: fixtures.ItemKeychn, Num: 10, Den: 1}}}); err != nil {
		t.Fatal(err)
	}
	r, _ = st.Review(ctx, doc)
	if b := blocking(r.Checks); len(b) > 0 {
		t.Fatalf("unexpected blocking checks: %v", b)
	}
	if _, _, err := approve(st, r, "conv1"); err != nil {
		t.Fatal(err)
	}
	latest, err := st.Latest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Same costs as with conversions entered by hand: 1, 1 and 10.
	for item, unit := range map[string]string{fixtures.ItemPegBlack: "8.690000", fixtures.ItemBracket: "5.000000", fixtures.ItemKeychn: "1.000000"} {
		if got := latest[item].UnitCost; got != unit {
			t.Errorf("%s: unit cost %s, want %s", item, got, unit)
		}
	}
	var n int
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM invoice_lines WHERE disposition='matched' AND conv_numerator=1 AND conv_denominator=1`).Scan(&n); err != nil || n != 2 {
		t.Errorf("defaulted conversions recorded: %d, %v", n, err)
	}
}

// TestReextract_NewDraftWithTheChosenModel (ADR 0009 amendment
// 2026-12-29): a document that is not approved can be re-extracted with
// another configured model. The new draft is stored next to the old one
// and the review moves to it, without the old line decisions; a model the
// worker doesn't have fails without retry; it is refused while queued and
// once the document is approved; each request is audited.
func TestReextract_NewDraftWithTheChosenModel(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	st, docs := e.Costs(), e.Docs()
	f := extractiontest.ApprovableInvoice("INV-700")
	doc := e.Extracted(f, "invoice")
	first, _ := st.Review(ctx, doc)
	if err := st.Resolve(ctx, costs.ResolveRequest{DocumentID: doc, ExtractionID: first.Extraction.ID, Actor: harness.Reviewer,
		Lines: map[int]costs.LineChoice{0: {Disposition: costs.Matched, ItemID: fixtures.ItemPegBlack, Num: 1, Den: 1}}}); err != nil {
		t.Fatal(err)
	}

	// Only a configured model is accepted, before the document is looked up.
	models := []string{"fake-model", "other-model"}
	for _, m := range []string{"", "not-configured"} {
		if err := docs.Reextract(ctx, doc, m, models, harness.Reviewer); !errors.Is(err, documents.ErrModelNotAllowed) {
			t.Errorf("model %q: %v, want ErrModelNotAllowed", m, err)
		}
	}
	if err := docs.Reextract(ctx, 999999, "not-configured", models, harness.Reviewer); !errors.Is(err, documents.ErrModelNotAllowed) {
		t.Errorf("unknown document, unknown model: %v, want ErrModelNotAllowed", err)
	}

	other := &extractiontest.Fake{ID: "other-model"}
	better := f.Draft
	better.Lines = better.Lines[:3] // the other model drops the sample line
	other.Script(f.Bytes, better)
	w := e.Worker(nil)
	w.ModelID, w.Models = "fake-model", map[string]extraction.Model{"other-model": other}
	drain := func() {
		for {
			ran, err := w.RunOnce(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !ran {
				return
			}
		}
	}

	if err := docs.Reextract(ctx, doc, "other-model", models, harness.Reviewer); err != nil {
		t.Fatal(err)
	}
	if d, _ := docs.Get(ctx, doc); d.JobStatus != "queued" || d.JobModel != "other-model" {
		t.Fatalf("not queued with the model: %+v", d)
	}
	if err := docs.Reextract(ctx, doc, "other-model", models, harness.Reviewer); !errors.Is(err, documents.ErrNotReextractable) {
		t.Errorf("re-extracting a queued document: %v", err)
	}
	drain()
	r, err := st.Review(ctx, doc)
	if err != nil {
		t.Fatal(err)
	}
	if r.Extraction.ID <= first.Extraction.ID || r.Extraction.ModelID != "other-model" || len(r.Draft.Lines) != 3 {
		t.Errorf("review not on the new draft: #%d %s, %d lines", r.Extraction.ID, r.Extraction.ModelID, len(r.Draft.Lines))
	}
	for i, c := range r.Resolutions.Lines {
		if c.Auto == "" {
			t.Errorf("old line decision carried over: line %d %+v", i+1, c)
		}
	}
	if n := testenv.Count(t, e.Pool, "document_extractions"); n != 2 {
		t.Errorf("extractions: %d, want the old and the new", n)
	}

	// A model the worker doesn't have: failed, not retried.
	if err := docs.Reextract(ctx, doc, "unknown-model", []string{"unknown-model"}, harness.Reviewer); err != nil {
		t.Fatal(err)
	}
	drain()
	if d, _ := docs.Get(ctx, doc); d.JobStatus != "failed" || d.JobError != "model_not_allowed" {
		t.Errorf("unknown model: %+v", d)
	}

	var audits int
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE action='document.reextract'`).Scan(&audits); err != nil || audits != 2 {
		t.Errorf("audit rows: %d, %v", audits, err)
	}

	// Back on the default model, then approved: no more re-extraction.
	e.Model.Script(f.Bytes, f.Draft)
	if err := docs.Reextract(ctx, doc, "fake-model", models, harness.Reviewer); err != nil {
		t.Fatal(err)
	}
	drain()
	r = resolveAll(t, st, doc, costs.SupplierChoice{CreateName: "Example Alloy Parts"})
	if _, _, err := approve(st, r, "rx1"); err != nil {
		t.Fatal(err)
	}
	if err := docs.Reextract(ctx, doc, "other-model", models, harness.Reviewer); !errors.Is(err, documents.ErrNotReextractable) {
		t.Errorf("re-extracting an approved document: %v", err)
	}
}

// TestApprove_OnlyRequiredFieldsBlock (owner decisions B17, B18 and B20,
// 2026-12-29): lines whose printed SKU names one catalog item are matched
// without anyone saving them; a missing invoice number, currency and total
// are filled (the number from the invoice date, incremented per day); a
// placeholder quantity on an excluded line doesn't block; a stock line
// without a unit price does.
func TestApprove_OnlyRequiredFieldsBlock(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	st := e.Costs()
	bare := func(name string) extractiontest.Fixture {
		f := extractiontest.ApprovableInvoice(name)
		for _, h := range []string{"invoice_number", "currency", "invoice_total"} {
			f.Draft.Header[h] = extraction.Missing()
		}
		f.Draft.Lines[3]["quantity"] = extractiontest.V("/")
		return f
	}
	doc := e.Extracted(bare("no-number-1"), "invoice")
	r, err := st.Review(ctx, doc)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if c := r.Resolutions.Lines[i]; c.Disposition != costs.Matched || c.Auto == "" || c.Num != 1 {
			t.Errorf("line %d not matched automatically: %+v", i+1, c)
		}
	}
	if _, ok := r.Resolutions.Lines[2]; ok {
		t.Error("a line with no SKU was matched automatically")
	}
	for path, want := range map[string]string{"header.invoice_number": "20261103", "header.currency": "USD", "header.invoice_total": "452.6"} {
		k := strings.TrimPrefix(path, "header.")
		if r.Filled[path] == "" || r.Draft.Header[k].String() != want || r.Draft.Header[k].Presence != "calculated" {
			t.Errorf("%s: %q (%s), filled %q", path, r.Draft.Header[k].String(), r.Draft.Header[k].Presence, r.Filled[path])
		}
	}
	if b := strings.Join(blocking(r.Checks), "\n"); strings.Contains(b, "required") || strings.Contains(b, "line 1") || strings.Contains(b, "line 2") {
		t.Errorf("filled or matched values still block:\n%s", b)
	}
	if n := r.BlockingCount(); n != 4 { // supplier, keychain, swatch's line and its quantity
		t.Errorf("blocking %d:\n%s", n, strings.Join(blocking(r.Checks), "\n"))
	}
	// A stock line needs its unit price.
	noPrice := *r
	noPrice.Draft.Lines = slices.Clone(r.Draft.Lines)
	noPrice.Draft.Lines[0] = maps.Clone(r.Draft.Lines[0])
	noPrice.Draft.Lines[0]["unit_price"] = extraction.Missing()
	if b := strings.Join(blocking(costs.Evaluate(&noPrice)), "\n"); !strings.Contains(b, "line 1: the unit price is missing") {
		t.Errorf("missing unit price on a stock line not blocking:\n%s", b)
	}

	// Three decisions: the supplier, the keychain, the swatch.
	err = st.Resolve(ctx, costs.ResolveRequest{DocumentID: doc, ExtractionID: r.Extraction.ID, Actor: harness.Reviewer,
		Supplier: &costs.SupplierChoice{CreateName: "Example Alloy Parts"},
		Lines: map[int]costs.LineChoice{
			2: {Disposition: costs.Matched, ItemID: fixtures.ItemKeychn, Num: 10, Den: 1},
			3: {Disposition: costs.Excluded, Reason: "sample, not stocked"},
		}})
	if err != nil {
		t.Fatal(err)
	}
	r, _ = st.Review(ctx, doc)
	if r.Blocking() {
		t.Fatalf("still blocking:\n%s", strings.Join(blocking(r.Checks), "\n"))
	}
	inv, _, err := approve(st, r, "only-required-1")
	if err != nil {
		t.Fatal(err)
	}
	if inv.Number != "20261103" || inv.Currency != "USD" {
		t.Errorf("approved as %q %s", inv.Number, inv.Currency)
	}
	var methods []string
	rows, _ := e.Pool.Query(ctx, `SELECT COALESCE(match_method, '') FROM product_portfolio.invoice_lines WHERE invoice_id=$1 AND source='line' ORDER BY position`, inv.ID)
	for rows.Next() {
		var m string
		_ = rows.Scan(&m)
		methods = append(methods, m)
	}
	if strings.Join(methods, ",") != "sku,sku,manual," {
		t.Errorf("match methods %v", methods)
	}

	// The second unnumbered invoice of the same day is -1.
	r2, err := st.Review(ctx, e.Extracted(bare("no-number-2"), "invoice"))
	if err != nil {
		t.Fatal(err)
	}
	if got := r2.Draft.Header["invoice_number"].String(); got != "20261103-1" {
		t.Errorf("second number %q", got)
	}
}

// TestNextDateNumber: the bare date first, then -1, -2, … above the
// highest suffix in use; unrelated numbers are ignored.
func TestNextDateNumber(t *testing.T) {
	for _, c := range []struct {
		taken []string
		want  string
	}{
		{nil, "20261119"},
		{[]string{"20261119"}, "20261119-1"},
		{[]string{"20261119", "20261119-1"}, "20261119-2"},
		{[]string{"20261119-3"}, "20261119-4"},
		{[]string{"20261119-x", "20261119-0"}, "20261119"},
	} {
		if got := costs.NextDateNumber("20261119", c.taken); got != c.want {
			t.Errorf("%v: %q, want %q", c.taken, got, c.want)
		}
	}
}
