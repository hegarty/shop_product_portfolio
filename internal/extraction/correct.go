package extraction

import (
	"context"
	"strings"

	"github.com/hegarty/shop_product_portfolio/internal/documents"
)

// CorrectionStore is what Correct needs from the documents store.
type CorrectionStore interface {
	LatestExtraction(ctx context.Context, docID int64) (documents.Extraction, error)
	Edits(ctx context.Context, extractionID int64) ([]documents.Edit, error)
	AddEdit(ctx context.Context, req documents.EditRequest) error
}

// CorrectRequest is one reviewer correction to a field of a document's
// latest extraction, as typed: Path like "lines[2].unit_price", Value
// empty to mark the field missing.
type CorrectRequest struct {
	DocumentID   int64
	ExtractionID int64 // the extraction the reviewer saw
	Path         string
	Value        string
	Reason       string
	Actor        string
}

// CorrectionError is a correction the reviewer must change: a path the
// draft does not have, or a value the schema refuses. Its message is the
// reviewer's.
type CorrectionError struct{ Err error }

func (e *CorrectionError) Error() string { return e.Err.Error() }
func (e *CorrectionError) Unwrap() error { return e.Err }

// Correct records a reviewer correction. The path is read against the
// effective draft (the extraction with its earlier corrections), the value
// it replaces is the effective one, and the new value is validated against
// the schema before it is stored.
//
// Errors: *CorrectionError for a bad path or value; documents.ErrNoExtraction
// and documents.ErrInvalid (no reason, too long, a newer extraction) from
// the store; anything else is internal.
func Correct(ctx context.Context, st CorrectionStore, req CorrectRequest) error {
	x, err := st.LatestExtraction(ctx, req.DocumentID)
	if err != nil {
		return err
	}
	draft, err := Decode(x.Raw)
	if err != nil {
		return err
	}
	edits, err := st.Edits(ctx, x.ID)
	if err != nil {
		return err
	}
	cs := make([]Correction, 0, len(edits))
	for _, e := range edits {
		cs = append(cs, Correction{Path: e.Path, NewValue: e.NewValue})
	}
	eff, _, err := Apply(draft, cs)
	if err != nil {
		return err
	}
	p, err := ParsePath(strings.TrimSpace(req.Path), eff)
	if err != nil {
		return &CorrectionError{Err: err}
	}
	var newVal *string
	if v := strings.TrimSpace(req.Value); v != "" {
		newVal = &v
	}
	var oldVal *string
	if old := eff.Get(p); old != "" {
		oldVal = &old
	}
	if err := eff.Set(p, newVal); err != nil {
		return &CorrectionError{Err: err}
	}
	return st.AddEdit(ctx, documents.EditRequest{
		DocumentID: req.DocumentID, ExtractionID: req.ExtractionID, Path: p.String(), OldValue: oldVal, NewValue: newVal,
		Reason: req.Reason, Actor: req.Actor,
	})
}
