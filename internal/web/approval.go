package web

import (
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/costs"
	"github.com/hegarty/shop_product_portfolio/internal/documents"
	"github.com/hegarty/shop_product_portfolio/internal/economics"
	"github.com/hegarty/shop_product_portfolio/internal/extraction"
	"github.com/hegarty/shop_product_portfolio/internal/matching"
	"github.com/hegarty/shop_product_portfolio/internal/suppliers"
)

// Invoice approval (milestone M3; docs/adr/0010-invoice-approval-and-costs.md).
// Reviewers resolve a draft (supplier, lines, terms); approvers approve it
// into cost records, reject it, or correct an approved cost.

func (s *Server) approvalRoutes() []Route {
	return []Route{
		{Method: "POST", Pattern: "/documents/{id}/supplier", Perm: auth.CostReview, Write: WriteOperator, Workflow: "document-resolution", handle: s.documentSupplier},
		{Method: "POST", Pattern: "/documents/{id}/lines", Perm: auth.CostReview, Write: WriteOperator, Workflow: "document-resolution", handle: s.documentLines},
		{Method: "POST", Pattern: "/documents/{id}/terms", Perm: auth.CostReview, Write: WriteOperator, Workflow: "document-resolution", handle: s.documentTerms},
		{Method: "POST", Pattern: "/documents/{id}/approve", Perm: auth.CostApprove, Write: WriteOperator, Workflow: "invoice-approval", handle: s.documentApprove},
		{Method: "POST", Pattern: "/documents/{id}/reject", Perm: auth.CostApprove, Write: WriteOperator, Workflow: "invoice-approval", handle: s.documentReject},
		{Method: "POST", Pattern: "/cost-records/{id}/correct", Perm: auth.CostApprove, Write: WriteOperator, Workflow: "cost-correction", handle: s.costCorrect},
	}
}

// supplierRelationshipRoutes extend workflow 2 (ADR 0010).
func (s *Server) supplierRelationshipRoutes() []Route {
	if !s.FinanceEnabled {
		return nil
	}
	return []Route{
		{Method: "POST", Pattern: "/suppliers/{id}/aliases", Perm: auth.SupplierWrite, Write: WriteOperator, Workflow: "supplier", handle: s.supplierAlias},
		{Method: "POST", Pattern: "/suppliers/{id}/relationships", Perm: auth.SupplierWrite, Write: WriteOperator, Workflow: "supplier", handle: s.supplierRelationship},
	}
}

// itemOption is one entry of the item picker.
type itemOption struct{ Ref, Label string }

// itemRef is how a form names an item: its current SKU, or "id:<n>" for an
// item without one.
func itemRef(it matching.Item) string {
	if it.SKU != "" {
		return it.SKU
	}
	return "id:" + num(it.ID)
}

func itemLabel(it matching.Item) string {
	l := it.ProductTitle
	if it.VariantTitle != "" && it.VariantTitle != "Default Title" {
		l += " — " + it.VariantTitle
	}
	if it.Removed {
		l += " (removed)"
	}
	return l
}

// lineView is one draft line on the review form.
type lineView struct {
	Index       int
	Values      map[string]extraction.Value
	Resolved    *costs.LineChoice
	Suggestion  matching.Suggestion
	ItemRef     string // prefilled item: resolved, else preselected
	ItemLabel   string
	Conv        string // prefilled conversion: resolved, else from a mapping; never defaulted
	Disposition string // prefilled: resolved, else "matched" when preselected
	ChargeKind  string // resolved charge kind
	Preview     string // review: the unit cost approval would record (USD, 4 dp)
	Candidates  []itemOption
}

func (s *Server) reviewView(rv *costs.Review) []lineView {
	ix := rv.Index()
	out := make([]lineView, len(rv.Draft.Lines))
	for i, l := range rv.Draft.Lines {
		v := lineView{Index: i, Values: l, Suggestion: rv.Suggestions[i]}
		if c, ok := rv.Resolutions.Lines[i]; ok {
			v.Resolved, v.Disposition, v.ChargeKind = &c, c.Disposition, c.ChargeKind
			if c.Disposition == costs.Matched {
				v.Conv = c.Conversion().String()
				if it, ok := ix.Item(c.ItemID); ok {
					v.ItemRef, v.ItemLabel = itemRef(it), itemLabel(it)
				}
			}
		} else if p := v.Suggestion.Preselected; p != nil {
			v.Disposition = costs.Matched
			if it, ok := ix.Item(p.ItemID); ok {
				v.ItemRef, v.ItemLabel = itemRef(it), itemLabel(it)
			}
			if p.Numerator > 0 {
				v.Conv = costs.Conversion{Num: p.Numerator, Den: p.Denominator}.String()
			}
		}
		v.Preview = previewCost(rv, i)
		for _, c := range v.Suggestion.Candidates {
			if it, ok := ix.Item(c.ItemID); ok {
				v.Candidates = append(v.Candidates, itemOption{Ref: itemRef(it), Label: itemLabel(it) + " · " + c.Reason})
			}
		}
		out[i] = v
	}
	return out
}

// previewCost is the unit cost approving line i would record, or "" when
// it cannot be computed yet (unmatched, unparseable, or no rate).
func previewCost(rv *costs.Review, i int) string {
	c, ok := rv.Resolutions.Lines[i]
	if !ok || c.Disposition != costs.Matched || !c.Conversion().Valid() {
		return ""
	}
	l := rv.Draft.Lines[i]
	qty, okQ := costs.Quantity(l["quantity"].String())
	total, okT := costs.Amount(l["line_total"].String())
	if !okQ || !okT || qty.Sign() <= 0 {
		return ""
	}
	var fx *big.Rat
	if cur, _ := costs.Currency(rv.Draft.Header["currency"].String()); cur != costs.ShopCurrency {
		r, ok := costs.Amount(rv.Resolutions.Terms.FXRate)
		if !ok || r.Sign() <= 0 {
			return "needs an exchange rate"
		}
		fx = r
	}
	u, err := costs.UnitCost(total, fx, costs.InventoryQty(qty, c.Conversion()))
	if err != nil {
		return ""
	}
	return economics.Format(u, 4)
}

// reviewData adds the M3 review state to the document page.
func (s *Server) reviewData(r *http.Request, sess *auth.Session, rv *costs.Review, data map[string]any) error {
	data["Review"] = rv
	data["LineViews"] = s.reviewView(rv)
	data["CanApprove"] = sess.Operator.Can(auth.CostApprove)
	data["ApproveKey"] = newKey()
	data["Dispositions"] = []string{costs.Matched, costs.Excluded, costs.Charge}
	var opts []itemOption
	for _, it := range rv.Index().Items() {
		if !it.Removed {
			opts = append(opts, itemOption{Ref: itemRef(it), Label: itemLabel(it)})
		}
	}
	data["ItemOptions"] = opts
	sups, err := s.Suppliers.List(r.Context())
	if err != nil {
		return err
	}
	data["SupplierOptions"] = sups
	if c := rv.Resolutions.Supplier; c != nil {
		if c.CreateName != "" {
			data["SupplierLabel"] = "new supplier “" + c.CreateName + "”"
		}
		for _, sp := range sups {
			if sp.ID == rv.SupplierID && rv.SupplierID != 0 {
				data["SupplierLabel"] = sp.Name
			}
		}
	}
	cur, _ := costs.Currency(rv.Draft.Header["currency"].String())
	data["Currency"] = cur
	if rv.SupplierID != 0 {
		invs, err := s.Costs.SupplierInvoices(r.Context(), rv.SupplierID)
		if err != nil {
			return err
		}
		data["SupplierInvoices"] = invs
	}
	if rv.Invoice != nil {
		recs, err := s.Costs.InvoiceCosts(r.Context(), rv.Invoice.ID)
		if err != nil {
			return err
		}
		inv, err := s.Costs.Invoice(r.Context(), rv.Invoice.ID)
		if err != nil {
			return err
		}
		data["Invoice"], data["CostRecords"] = inv, recs
	}
	return nil
}

// Verification steps, in order. The overview is /documents/{id}.
type stepLink struct{ Name, Label, URL string }

var stepNames = []string{"overview", "supplier", "content", "review"}

func validStep(s string) bool {
	for _, n := range stepNames {
		if n == s {
			return true
		}
	}
	return false
}

func stepPath(id int64, step string) string {
	if step == "" || step == "overview" || !validStep(step) {
		return fmt.Sprintf("/documents/%d", id)
	}
	return fmt.Sprintf("/documents/%d/verify/%s", id, step)
}

func steps(id int64) []stepLink {
	labels := map[string]string{"overview": "Document", "supplier": "Supplier", "content": "Invoice content", "review": "Review and save"}
	out := make([]stepLink, len(stepNames))
	for i, n := range stepNames {
		out[i] = stepLink{Name: n, Label: labels[n], URL: stepPath(id, n)}
	}
	return out
}

// backTo redirects after a verification form: on success to the form's
// "next" step, otherwise back to its "step" (both checked against the step
// list; anything else is the overview).
func backTo(w http.ResponseWriter, r *http.Request, id int64, key, msg string) {
	step := r.PostFormValue("step")
	if key == "asaved" {
		if n := r.PostFormValue("next"); validStep(n) {
			step = n
		}
	}
	q := ""
	if msg != "" {
		q = "?" + key + "=" + url.QueryEscape(msg)
	}
	http.Redirect(w, r, stepPath(id, step)+q, http.StatusSeeOther) //nolint:gosec // G710: same-site path from a parsed integer ID and a fixed step name
}

func formInt(r *http.Request, name string) int64 {
	n, _ := strconv.ParseInt(strings.TrimSpace(r.PostFormValue(name)), 10, 64)
	return n
}

// resolveErr maps store errors to the page or a failure.
func (s *Server) resolveErr(w http.ResponseWriter, r *http.Request, sess *auth.Session, id int64, err error) {
	var blocked *costs.BlockedError
	switch {
	case err == nil:
		backTo(w, r, id, "asaved", "Saved.")
	case errors.Is(err, documents.ErrNotFound):
		s.fail(w, r, sess, http.StatusNotFound, "Document not found.")
	case errors.As(err, &blocked):
		n := 0
		for _, c := range blocked.Checks {
			if c.Severity == extraction.Blocking {
				n++
			}
		}
		backTo(w, r, id, "aerror", fmt.Sprintf("Not approved: %d blocking check(s) remain; see Checks.", n))
	case errors.Is(err, costs.ErrInvalid), errors.Is(err, costs.ErrStale), errors.Is(err, costs.ErrAlreadyApproved),
		errors.Is(err, costs.ErrRejected), errors.Is(err, costs.ErrIdempotencyMismatch), errors.Is(err, documents.ErrNoExtraction):
		backTo(w, r, id, "aerror", err.Error())
	default:
		s.internal(w, r, sess, err)
	}
}

func (s *Server) documentSupplier(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id, ok := docID(r)
	if !ok {
		s.fail(w, r, sess, http.StatusNotFound, "Document not found.")
		return
	}
	c := &costs.SupplierChoice{}
	if r.PostFormValue("mode") == "new" {
		c.CreateName = r.PostFormValue("create_name")
	} else {
		c.SupplierID = formInt(r, "supplier_id")
	}
	s.resolveErr(w, r, sess, id, s.Costs.Resolve(r.Context(), costs.ResolveRequest{
		DocumentID: id, ExtractionID: formInt(r, "extraction_id"), Supplier: c, Actor: sess.Operator.ID}))
}

// documentLines saves every line whose disposition is set. A blank
// disposition leaves that line as it is.
func (s *Server) documentLines(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id, ok := docID(r)
	if !ok {
		s.fail(w, r, sess, http.StatusNotFound, "Document not found.")
		return
	}
	rv, err := s.Costs.Review(r.Context(), id)
	if err != nil {
		s.resolveErr(w, r, sess, id, err)
		return
	}
	ix := rv.Index()
	lines := map[int]costs.LineChoice{}
	for i := range rv.Draft.Lines {
		k := strconv.Itoa(i)
		c := costs.LineChoice{Disposition: r.PostFormValue("d" + k), Reason: r.PostFormValue("reason" + k), ChargeKind: r.PostFormValue("charge" + k)}
		if c.Disposition == "" {
			continue
		}
		if c.Disposition == costs.Matched {
			item, err := lookupItem(ix, r.PostFormValue("item"+k))
			if err != nil {
				backTo(w, r, id, "aerror", fmt.Sprintf("Line %d: %v", i+1, err))
				return
			}
			conv, err := costs.ParseConversion(r.PostFormValue("conv" + k))
			if err != nil {
				backTo(w, r, id, "aerror", fmt.Sprintf("Line %d: %v", i+1, err))
				return
			}
			c.ItemID, c.Num, c.Den = item, conv.Num, conv.Den
		}
		lines[i] = c
	}
	if len(lines) == 0 {
		backTo(w, r, id, "aerror", "Choose matched, excluded or charge for at least one line.")
		return
	}
	s.resolveErr(w, r, sess, id, s.Costs.Resolve(r.Context(), costs.ResolveRequest{
		DocumentID: id, ExtractionID: formInt(r, "extraction_id"), Lines: lines, Actor: sess.Operator.ID}))
}

// lookupItem reads an item reference typed by a reviewer: a current SKU,
// or id:<n> for an item without one.
func lookupItem(ix *matching.Index, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if n, ok := strings.CutPrefix(ref, "id:"); ok {
		if gid, ok := toGID("InventoryItem", n); ok {
			if _, found := ix.Item(gid); found {
				return gid, nil
			}
		}
		return "", errors.New("no inventory item with that ID")
	}
	switch ids := ix.ByCurrentSKU(ref); len(ids) {
	case 1:
		return ids[0], nil
	case 0:
		return "", fmt.Errorf("no active item has the SKU %q", ref)
	default:
		return "", fmt.Errorf("SKU %q names %d items; use id:<number>", ref, len(ids))
	}
}

func (s *Server) documentTerms(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id, ok := docID(r)
	if !ok {
		s.fail(w, r, sess, http.StatusNotFound, "Document not found.")
		return
	}
	t := &costs.Terms{FXRate: r.PostFormValue("fx_rate"), FXSource: r.PostFormValue("fx_source"), FXDate: r.PostFormValue("fx_date"),
		SupersedesInvoiceID: formInt(r, "supersedes_invoice_id"), CreditsInvoiceID: formInt(r, "credits_invoice_id"),
		NotDuplicate: r.PostFormValue("not_duplicate_reason")}
	s.resolveErr(w, r, sess, id, s.Costs.Resolve(r.Context(), costs.ResolveRequest{
		DocumentID: id, ExtractionID: formInt(r, "extraction_id"), Terms: t, Actor: sess.Operator.ID}))
}

func (s *Server) documentApprove(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id, ok := docID(r)
	if !ok {
		s.fail(w, r, sess, http.StatusNotFound, "Document not found.")
		return
	}
	inv, _, err := s.Costs.Approve(r.Context(), costs.ApproveRequest{DocumentID: id, ExtractionID: formInt(r, "extraction_id"),
		Version: r.PostFormValue("version"), IdempotencyKey: r.PostFormValue("idempotency_key"), Actor: sess.Operator.ID})
	if err == nil {
		s.Log.Info("invoice approved", "operator", sess.Operator.ID, "document_id", id, "invoice_id", inv.ID)
		backTo(w, r, id, "approved", "1")
		return
	}
	s.resolveErr(w, r, sess, id, err)
}

func (s *Server) documentReject(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id, ok := docID(r)
	if !ok {
		s.fail(w, r, sess, http.StatusNotFound, "Document not found.")
		return
	}
	s.resolveErr(w, r, sess, id, s.Costs.Reject(r.Context(), id, formInt(r, "extraction_id"), r.PostFormValue("reason"), sess.Operator.ID))
}

func (s *Server) costCorrect(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	cid, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || cid <= 0 {
		s.fail(w, r, sess, http.StatusNotFound, "Cost record not found.")
		return
	}
	doc := formInt(r, "document_id")
	if doc <= 0 {
		s.fail(w, r, sess, http.StatusBadRequest, "Reload the page and try again.")
		return
	}
	req := costs.CorrectRequest{CostRecordID: cid, LineTotal: r.PostFormValue("line_total"), Reason: r.PostFormValue("reason"), Actor: sess.Operator.ID}
	if ref := strings.TrimSpace(r.PostFormValue("item")); ref != "" {
		rv, err := s.Costs.Review(r.Context(), doc)
		if err != nil {
			s.resolveErr(w, r, sess, doc, err)
			return
		}
		if req.ItemID, err = lookupItem(rv.Index(), ref); err != nil {
			backTo(w, r, doc, "aerror", err.Error())
			return
		}
	}
	if v := strings.TrimSpace(r.PostFormValue("conversion")); v != "" {
		c, err := costs.ParseConversion(v)
		if err != nil {
			backTo(w, r, doc, "aerror", err.Error())
			return
		}
		req.Conversion = &c
	}
	switch _, err := s.Costs.Correct(r.Context(), req); {
	case err == nil:
		backTo(w, r, doc, "asaved", "Correction recorded.")
	case errors.Is(err, costs.ErrNotFound):
		s.fail(w, r, sess, http.StatusNotFound, "Cost record not found.")
	case errors.Is(err, costs.ErrInvalid), errors.Is(err, costs.ErrSuperseded):
		backTo(w, r, doc, "aerror", err.Error())
	default:
		s.internal(w, r, sess, err)
	}
}

func supplierBack(w http.ResponseWriter, r *http.Request, id int64, key, msg string) {
	http.Redirect(w, r, fmt.Sprintf("/suppliers/%d?%s=%s#relationships", id, key, url.QueryEscape(msg)), http.StatusSeeOther) //nolint:gosec // G710: same-site path built from a parsed integer ID
}

func (s *Server) supplierAlias(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, r, sess, http.StatusNotFound, "No such supplier.")
		return
	}
	switch added, err := s.Suppliers.AddAlias(r.Context(), id, r.PostFormValue("alias"), sess.Operator.ID); {
	case err == nil && added:
		supplierBack(w, r, id, "notice", "Alias added.")
	case err == nil:
		supplierBack(w, r, id, "notice", "That name is already an alias of this supplier.")
	case errors.Is(err, suppliers.ErrNotFound):
		s.fail(w, r, sess, http.StatusNotFound, "No such supplier.")
	case errors.Is(err, suppliers.ErrInvalid), errors.Is(err, suppliers.ErrAliasTaken):
		supplierBack(w, r, id, "error", err.Error())
	default:
		s.internal(w, r, sess, err)
	}
}

func (s *Server) supplierRelationship(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, r, sess, http.StatusNotFound, "No such supplier.")
		return
	}
	item, ok := toGID("InventoryItem", r.PostFormValue("item"))
	if !ok {
		s.fail(w, r, sess, http.StatusBadRequest, "Invalid inventory item.")
		return
	}
	switch err := s.Suppliers.SetRelationship(r.Context(), id, item, r.PostFormValue("action"), sess.Operator.ID); {
	case err == nil:
		supplierBack(w, r, id, "notice", "Relationship updated.")
	case errors.Is(err, suppliers.ErrNotFound):
		s.fail(w, r, sess, http.StatusNotFound, "No such supplier.")
	case errors.Is(err, suppliers.ErrUnknownAction), errors.Is(err, suppliers.ErrNoRelationship),
		errors.Is(err, suppliers.ErrAlreadyPreferred), errors.Is(err, suppliers.ErrUnknownItems):
		supplierBack(w, r, id, "error", err.Error())
	default:
		s.internal(w, r, sess, err)
	}
}
