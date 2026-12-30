package extraction_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/documents"
	"github.com/hegarty/shop_product_portfolio/internal/extraction"
	"github.com/hegarty/shop_product_portfolio/internal/extraction/extractiontest"
)

// correctionStore is an in-memory documents store for Correct.
type correctionStore struct {
	x      documents.Extraction
	xErr   error
	edits  []documents.Edit
	added  []documents.EditRequest
	addErr error
}

func (s *correctionStore) LatestExtraction(context.Context, int64) (documents.Extraction, error) {
	return s.x, s.xErr
}

func (s *correctionStore) Edits(context.Context, int64) ([]documents.Edit, error) {
	return s.edits, nil
}

func (s *correctionStore) AddEdit(_ context.Context, req documents.EditRequest) error {
	s.added = append(s.added, req)
	return s.addErr
}

func newCorrectionStore(t *testing.T) *correctionStore {
	t.Helper()
	raw, err := json.Marshal(extractiontest.ApprovableInvoice("INV-1").Draft)
	if err != nil {
		t.Fatal(err)
	}
	return &correctionStore{x: documents.Extraction{ID: 7, DocumentID: 3, Raw: raw}}
}

// TestCorrect_ReadsTheEffectiveDraft: the path is read against the draft
// with its earlier corrections, the value it replaces is the effective
// one, an empty value marks the field missing, and the store gets the
// canonical path.
func TestCorrect_ReadsTheEffectiveDraft(t *testing.T) {
	st := newCorrectionStore(t)
	st.edits = []documents.Edit{{Path: "lines[0].unit_price", NewValue: ptr("8.69")}}
	req := extraction.CorrectRequest{DocumentID: 3, ExtractionID: 7, Path: "  lines[0].unit_price ", Value: " 8.6900 ", Reason: "printed rounded", Actor: "reviewer"}
	if err := extraction.Correct(context.Background(), st, req); err != nil {
		t.Fatal(err)
	}
	got := st.added[0]
	if got.Path != "lines[0].unit_price" || got.OldValue == nil || *got.OldValue != "8.69" || got.NewValue == nil || *got.NewValue != "8.6900" {
		t.Errorf("edit: %+v", got)
	}
	if got.DocumentID != 3 || got.ExtractionID != 7 || got.Reason != "printed rounded" || got.Actor != "reviewer" {
		t.Errorf("edit identity: %+v", got)
	}

	// Appending a line (index = current length) is allowed; the old value
	// is missing. An empty value is stored as missing.
	if err := extraction.Correct(context.Background(), st, extraction.CorrectRequest{
		DocumentID: 3, ExtractionID: 7, Path: "lines[4].description", Value: "Extra", Reason: "r"}); err != nil {
		t.Fatal(err)
	}
	if e := st.added[1]; e.OldValue != nil || *e.NewValue != "Extra" {
		t.Errorf("append: %+v", e)
	}
	if err := extraction.Correct(context.Background(), st, extraction.CorrectRequest{
		DocumentID: 3, ExtractionID: 7, Path: "header.invoice_number", Value: "  ", Reason: "r"}); err != nil {
		t.Fatal(err)
	}
	if e := st.added[2]; e.NewValue != nil || e.OldValue == nil || *e.OldValue != "INV-1" {
		t.Errorf("clear: %+v", e)
	}
}

// TestCorrect_RefusesBadInput: an unknown path or a value the schema
// refuses is a CorrectionError with the reviewer's message, and nothing
// is stored; store errors pass through unchanged.
func TestCorrect_RefusesBadInput(t *testing.T) {
	cases := []struct{ path, value, msg string }{
		{"lines[9].description", "x", `unknown field "lines[9].description"`},
		{"header.nonsense", "x", `unknown field "header.nonsense"`},
		{"document.kind", "receipt", "document kind must be one of "},
		{"charges[0].kind", "", "charge kind must be one of "},
	}
	for _, c := range cases {
		st := newCorrectionStore(t)
		err := extraction.Correct(context.Background(), st, extraction.CorrectRequest{DocumentID: 3, ExtractionID: 7, Path: c.path, Value: c.value, Reason: "r"})
		var bad *extraction.CorrectionError
		if !errors.As(err, &bad) || len(err.Error()) < len(c.msg) || err.Error()[:len(c.msg)] != c.msg {
			t.Errorf("%s=%q: %v, want CorrectionError %q", c.path, c.value, err, c.msg)
		}
		if len(st.added) != 0 {
			t.Errorf("%s: stored %+v", c.path, st.added)
		}
	}

	st := newCorrectionStore(t)
	st.xErr = documents.ErrNoExtraction
	if err := extraction.Correct(context.Background(), st, extraction.CorrectRequest{Path: "header.currency"}); !errors.Is(err, documents.ErrNoExtraction) {
		t.Errorf("no extraction: %v", err)
	}
	st = newCorrectionStore(t)
	st.addErr = documents.ErrInvalid
	err := extraction.Correct(context.Background(), st, extraction.CorrectRequest{Path: "header.currency", Value: "USD"})
	var bad *extraction.CorrectionError
	if !errors.Is(err, documents.ErrInvalid) || errors.As(err, &bad) {
		t.Errorf("store refusal: %v, want documents.ErrInvalid and not a CorrectionError", err)
	}
}
