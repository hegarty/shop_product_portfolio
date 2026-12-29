package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/documents"
	"github.com/hegarty/shop_product_portfolio/internal/extraction"
)

// Financial documents (milestone M2; docs/adr/0009-financial-documents.md).
// Uploads and corrections create drafts only; costs are created only by
// approval (approval.go, ADR 0010).

func (s *Server) documentRoutes() []Route {
	if !s.FinanceEnabled {
		return nil
	}
	return append([]Route{
		{Method: "GET", Pattern: "/documents", Perm: auth.FinanceRead, handle: s.documentList},
		{Method: "GET", Pattern: "/documents/new", Perm: auth.DocumentUpload, handle: s.documentForm},
		{Method: "POST", Pattern: "/documents", Perm: auth.DocumentUpload, Write: WriteOperator, Workflow: "document-upload",
			MaxBody: documents.MaxBytes + 1<<20, handle: s.documentUpload},
		{Method: "GET", Pattern: "/documents/{id}", Perm: auth.FinanceRead, handle: s.documentDetail},
		{Method: "GET", Pattern: "/documents/{id}/verify/{step}", Perm: auth.FinanceRead, handle: s.documentStep},
		{Method: "GET", Pattern: "/documents/{id}/file", Perm: auth.FinanceRead, handle: s.documentFile},
		{Method: "POST", Pattern: "/documents/{id}/retry", Perm: auth.DocumentUpload, Write: WriteOperator, Workflow: "document-upload", handle: s.documentRetry},
		{Method: "POST", Pattern: "/documents/{id}/reextract", Perm: auth.DocumentUpload, Write: WriteOperator, Workflow: "document-upload", handle: s.documentReextract},
		{Method: "POST", Pattern: "/documents/{id}/manual", Perm: auth.CostReview, Write: WriteOperator, Workflow: "document-review", handle: s.documentManual},
		{Method: "POST", Pattern: "/documents/{id}/corrections", Perm: auth.CostReview, Write: WriteOperator, Workflow: "document-review", handle: s.documentCorrect},
	}, s.approvalRoutes()...)
}

func docID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

func (s *Server) documentList(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	list, err := s.Documents.List(r.Context(), 200)
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	s.render(w, r, sess, http.StatusOK, "documents", map[string]any{"Documents": list})
}

func (s *Server) documentForm(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	s.render(w, r, sess, http.StatusOK, "document_form", map[string]any{
		"IdempotencyKey": newKey(), "Types": documents.DeclaredTypes, "MaxMB": documents.MaxBytes >> 20})
}

func (s *Server) documentUpload(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	again := func(status int, msg string) {
		s.render(w, r, sess, status, "document_form", map[string]any{
			"IdempotencyKey": newKey(), "Types": documents.DeclaredTypes, "MaxMB": documents.MaxBytes >> 20,
			"Error": msg, "Declared": r.PostFormValue("declared_type")})
	}
	f, hdr, err := r.FormFile("file")
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			again(http.StatusRequestEntityTooLarge, documents.ErrTooLarge.Error())
			return
		}
		again(http.StatusBadRequest, "Choose a file to upload.")
		return
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, documents.MaxBytes+1))
	if err != nil {
		again(http.StatusBadRequest, "The file could not be read.")
		return
	}
	d, created, err := s.Documents.Upload(r.Context(), documents.UploadRequest{
		Bytes: b, Filename: hdr.Filename, DeclaredType: r.PostFormValue("declared_type"),
		IdempotencyKey: r.PostFormValue("idempotency_key"), Actor: sess.Operator.ID,
	})
	switch {
	case errors.Is(err, documents.ErrEmpty), errors.Is(err, documents.ErrTooLarge), errors.Is(err, documents.ErrUnsupported),
		errors.Is(err, documents.ErrInvalid), errors.Is(err, documents.ErrIdempotencyMismatch):
		again(http.StatusUnprocessableEntity, err.Error())
		return
	case err != nil:
		s.internal(w, r, sess, err)
		return
	}
	q := ""
	if !created {
		q = "?duplicate=1"
	}
	http.Redirect(w, r, fmt.Sprintf("/documents/%d%s", d.ID, q), http.StatusSeeOther) //nolint:gosec // G710: same-site path built from a parsed integer ID
}

// reviewLine is one line of the effective draft for display.
type reviewLine struct {
	Index  int
	Values map[string]extraction.Value
}

func (s *Server) documentDetail(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	s.documentPage(w, r, sess, "overview")
}

// documentStep is one screen of the verification flow (supplier, invoice
// content, review); the overview is /documents/{id}.
func (s *Server) documentStep(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	step := r.PathValue("step")
	if step == "overview" || !validStep(step) {
		s.fail(w, r, sess, http.StatusNotFound, "No such step.")
		return
	}
	s.documentPage(w, r, sess, step)
}

func (s *Server) documentPage(w http.ResponseWriter, r *http.Request, sess *auth.Session, step string) {
	id, ok := docID(r)
	if !ok {
		s.fail(w, r, sess, http.StatusNotFound, "Document not found.")
		return
	}
	d, err := s.Documents.Get(r.Context(), id)
	if errors.Is(err, documents.ErrNotFound) {
		s.fail(w, r, sess, http.StatusNotFound, "Document not found.")
		return
	} else if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	data := map[string]any{"Doc": d, "Step": step, "Steps": steps(d.ID), "Duplicate": r.URL.Query().Get("duplicate") == "1",
		"Saved": r.URL.Query().Get("saved") == "1", "Error": r.URL.Query().Get("error"),
		"CorrectPath": r.URL.Query().Get("path"),
		"Headers":     extraction.HeaderFields, "SupplierFields": extraction.SupplierFields, "LineFields": extraction.LineFields,
		"DocumentKinds": extraction.DocumentKinds, "ChargeKinds": extraction.ChargeKinds}
	data["Approved"] = r.URL.Query().Get("approved") == "1"
	data["Models"] = s.ExtractionModels
	data["ApprovalError"], data["ApprovalSaved"] = r.URL.Query().Get("aerror"), r.URL.Query().Get("asaved")
	rv, err := s.Costs.Review(r.Context(), id)
	switch {
	case errors.Is(err, documents.ErrNoExtraction):
		if step != "overview" {
			s.fail(w, r, sess, http.StatusNotFound, "This document has no draft to verify yet.")
			return
		}
	case err != nil:
		s.internal(w, r, sess, err)
		return
	default:
		lines := make([]reviewLine, len(rv.Draft.Lines))
		for i, l := range rv.Draft.Lines {
			lines[i] = reviewLine{Index: i, Values: l}
		}
		data["Extraction"] = rv.Extraction
		data["Draft"] = rv.Draft
		data["Lines"] = lines
		data["Changed"] = rv.Changed
		data["Edits"] = rv.Edits
		data["Checks"] = rv.Checks
		data["Blocking"] = rv.Blocking()
		data["NextLine"] = len(rv.Draft.Lines)
		data["NextCharge"] = len(rv.Draft.Charges)
		if err := s.reviewData(r, sess, rv, data); err != nil {
			s.internal(w, r, sess, err)
			return
		}
	}
	s.render(w, r, sess, http.StatusOK, "document", data)
}

// documentFile returns the original bytes as a download, never rendered in
// the app's origin: a hostile PDF or image cannot run in this site's
// context (attachment + sandbox CSP + nosniff).
func (s *Server) documentFile(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id, ok := docID(r)
	if !ok {
		s.fail(w, r, sess, http.StatusNotFound, "Document not found.")
		return
	}
	d, err := s.Documents.Get(r.Context(), id)
	if errors.Is(err, documents.ErrNotFound) {
		s.fail(w, r, sess, http.StatusNotFound, "Document not found.")
		return
	} else if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	b, err := s.Documents.Bytes(r.Context(), d)
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", d.MediaType)
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": d.OriginalFilename}))
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Content-Length", strconv.Itoa(len(b)))
	_, _ = w.Write(b) //nolint:gosec // G705: the original is served as a sandboxed attachment (CSP sandbox, nosniff), never rendered in this origin
}

func (s *Server) documentRetry(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id, ok := docID(r)
	if !ok {
		s.fail(w, r, sess, http.StatusNotFound, "Document not found.")
		return
	}
	switch err := s.Documents.Retry(r.Context(), id, sess.Operator.ID); {
	case errors.Is(err, documents.ErrNotFound):
		s.fail(w, r, sess, http.StatusNotFound, "Document not found.")
	case errors.Is(err, documents.ErrNotRetryable):
		s.fail(w, r, sess, http.StatusConflict, err.Error())
	case err != nil:
		s.internal(w, r, sess, err)
	default:
		http.Redirect(w, r, fmt.Sprintf("/documents/%d", id), http.StatusSeeOther) //nolint:gosec // G710: same-site path built from a parsed integer ID
	}
}

// documentReextract queues a new extraction with one of the configured
// models (ADR 0009 amendment 2026-12-29).
func (s *Server) documentReextract(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id, ok := docID(r)
	if !ok {
		s.fail(w, r, sess, http.StatusNotFound, "Document not found.")
		return
	}
	model := strings.TrimSpace(r.PostFormValue("model"))
	allowed := false
	for _, m := range s.ExtractionModels {
		allowed = allowed || m == model
	}
	if !allowed {
		s.fail(w, r, sess, http.StatusBadRequest, "Choose one of the configured extraction models.")
		return
	}
	switch err := s.Documents.Reextract(r.Context(), id, model, sess.Operator.ID); {
	case errors.Is(err, documents.ErrNotFound):
		s.fail(w, r, sess, http.StatusNotFound, "Document not found.")
	case errors.Is(err, documents.ErrNotReextractable):
		s.fail(w, r, sess, http.StatusConflict, err.Error())
	case err != nil:
		s.internal(w, r, sess, err)
	default:
		http.Redirect(w, r, fmt.Sprintf("/documents/%d", id), http.StatusSeeOther) //nolint:gosec // G710: same-site path built from a parsed integer ID
	}
}

func (s *Server) documentManual(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id, ok := docID(r)
	if !ok {
		s.fail(w, r, sess, http.StatusNotFound, "Document not found.")
		return
	}
	skel, _ := json.Marshal(extraction.Skeleton())
	switch _, err := s.Documents.StartManual(r.Context(), id, skel, extraction.SchemaVersion, sess.Operator.ID); {
	case errors.Is(err, documents.ErrNotFound):
		s.fail(w, r, sess, http.StatusNotFound, "Document not found.")
	case errors.Is(err, documents.ErrInvalid):
		s.fail(w, r, sess, http.StatusConflict, err.Error())
	case err != nil:
		s.internal(w, r, sess, err)
	default:
		http.Redirect(w, r, fmt.Sprintf("/documents/%d", id), http.StatusSeeOther) //nolint:gosec // G710: same-site path built from a parsed integer ID
	}
}

func (s *Server) documentCorrect(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id, ok := docID(r)
	if !ok {
		s.fail(w, r, sess, http.StatusNotFound, "Document not found.")
		return
	}
	back := func(msg string) {
		http.Redirect(w, r, fmt.Sprintf("/documents/%d/verify/content?error=%s#correct", id, url.QueryEscape(msg)), http.StatusSeeOther) //nolint:gosec // G710: same-site path built from a parsed integer ID
	}
	xid, err := strconv.ParseInt(r.PostFormValue("extraction_id"), 10, 64)
	if err != nil {
		back("Reload the page and try again.")
		return
	}
	x, err := s.Documents.LatestExtraction(r.Context(), id)
	if errors.Is(err, documents.ErrNoExtraction) {
		back(err.Error())
		return
	} else if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	draft, err := extraction.Decode(x.Raw)
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	edits, err := s.Documents.Edits(r.Context(), x.ID)
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	var cs []extraction.Correction
	for _, e := range edits {
		cs = append(cs, extraction.Correction{Path: e.Path, NewValue: e.NewValue})
	}
	eff, _, err := extraction.Apply(draft, cs)
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	pathStr := strings.TrimSpace(r.PostFormValue("path"))
	p, err := extraction.ParsePath(pathStr, eff)
	if err != nil {
		back(err.Error())
		return
	}
	var newVal *string
	if v := strings.TrimSpace(r.PostFormValue("value")); v != "" {
		newVal = &v
	}
	// The value it replaces is the effective one (after earlier corrections).
	var oldVal *string
	if old := eff.Get(p); old != "" {
		oldVal = &old
	}
	// Validate the value against the schema before storing it.
	if err := eff.Set(p, newVal); err != nil {
		back(err.Error())
		return
	}
	err = s.Documents.AddEdit(r.Context(), documents.EditRequest{
		DocumentID: id, ExtractionID: xid, Path: p.String(), OldValue: oldVal, NewValue: newVal,
		Reason: r.PostFormValue("reason"), Actor: sess.Operator.ID,
	})
	switch {
	case errors.Is(err, documents.ErrInvalid), errors.Is(err, documents.ErrNoExtraction):
		back(err.Error())
	case err != nil:
		s.internal(w, r, sess, err)
	default:
		http.Redirect(w, r, fmt.Sprintf("/documents/%d/verify/content?saved=1#correct", id), http.StatusSeeOther) //nolint:gosec // G710: same-site path built from a parsed integer ID
	}
}
