package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/costs"
	"github.com/hegarty/shop_product_portfolio/internal/documents"
	"github.com/hegarty/shop_product_portfolio/internal/extraction"
	"github.com/hegarty/shop_product_portfolio/internal/matching"
	"github.com/hegarty/shop_product_portfolio/internal/reservations"
	"github.com/hegarty/shop_product_portfolio/internal/suppliers"
)

// ProblemType is the base of every problem's type URI; the code follows.
const ProblemType = "https://app.devmoto.us/api/problems/"

// WriteProblem writes an RFC 9457 problem with a stable code.
func WriteProblem(w http.ResponseWriter, r *http.Request, status int, code, detail string) {
	p := Problem{Type: ProblemType + code, Title: http.StatusText(status), Status: status, Code: code}
	if detail != "" {
		p.Detail = &detail
	}
	if r != nil {
		inst := r.URL.Path
		p.Instance = &inst
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(p)
}

// mapped is one domain error and the problem it is.
type mapped struct {
	err    error
	status int
	code   string
}

// domainErrors maps each typed error the stores return to one problem code
// (ADR 0012). The detail is the error's own message, which the stores
// write for operators. Anything not listed is a 500 without detail.
var domainErrors = []mapped{
	{documents.ErrNotFound, http.StatusNotFound, "not_found"},
	{costs.ErrNotFound, http.StatusNotFound, "not_found"},
	{suppliers.ErrNotFound, http.StatusNotFound, "not_found"},
	{catalog.ErrNotFound, http.StatusNotFound, "not_found"},
	{reservations.ErrNotFound, http.StatusNotFound, "not_found"},

	{catalog.ErrInvalid, http.StatusBadRequest, "invalid_page"},
	{reservations.ErrInvalidPage, http.StatusBadRequest, "invalid_page"},
	{documents.ErrInvalid, http.StatusUnprocessableEntity, "invalid"},
	{costs.ErrInvalid, http.StatusUnprocessableEntity, "invalid"},
	{suppliers.ErrInvalid, http.StatusUnprocessableEntity, "invalid"},

	{documents.ErrIdempotencyMismatch, http.StatusUnprocessableEntity, "idempotency_mismatch"},
	{costs.ErrIdempotencyMismatch, http.StatusUnprocessableEntity, "idempotency_mismatch"},
	{suppliers.ErrIdempotencyMismatch, http.StatusUnprocessableEntity, "idempotency_mismatch"},
	{reservations.ErrIdempotencyMismatch, http.StatusUnprocessableEntity, "idempotency_mismatch"},
	{suppliers.ErrMissingKey, http.StatusPreconditionRequired, "idempotency_key_required"},

	{documents.ErrEmpty, http.StatusUnprocessableEntity, "empty_file"},
	{documents.ErrTooLarge, http.StatusRequestEntityTooLarge, "too_large"},
	{documents.ErrUnsupported, http.StatusUnsupportedMediaType, "unsupported_media_type"},
	{documents.ErrNotRetryable, http.StatusConflict, "not_retryable"},
	{documents.ErrNoExtraction, http.StatusConflict, "no_extraction"},
	{documents.ErrNotReextractable, http.StatusConflict, "not_reextractable"},
	{documents.ErrModelNotAllowed, http.StatusUnprocessableEntity, "model_not_allowed"},

	{costs.ErrStale, http.StatusPreconditionFailed, "stale_review"},
	{costs.ErrAlreadyApproved, http.StatusConflict, "already_approved"},
	{costs.ErrRejected, http.StatusConflict, "rejected"},
	{costs.ErrSuperseded, http.StatusConflict, "superseded"},

	{suppliers.ErrAliasTaken, http.StatusConflict, "alias_taken"},
	{suppliers.ErrNoRelationship, http.StatusConflict, "no_relationship"},
	{suppliers.ErrUnknownAction, http.StatusUnprocessableEntity, "unknown_action"},
	{suppliers.ErrAlreadyPreferred, http.StatusConflict, "already_preferred"},
	{suppliers.ErrDuplicateName, http.StatusConflict, "duplicate_name"},
	{suppliers.ErrUnknownItems, http.StatusUnprocessableEntity, "unknown_items"},

	{reservations.ErrNotReservable, http.StatusUnprocessableEntity, "not_reservable"},
	{reservations.ErrAlreadyInShopify, http.StatusConflict, "sku_in_shopify"},
	{reservations.ErrAlreadyReserved, http.StatusConflict, "sku_reserved"},

	{matching.ErrNoSuchSKU, http.StatusUnprocessableEntity, "no_such_sku"},
	{matching.ErrNoSuchItem, http.StatusUnprocessableEntity, "no_such_item"},
}

// Classify returns the problem status and code for a domain error, and
// whether its message may be shown. Wrapped errors resolve to what they
// wrap.
func Classify(err error) (status int, code string, show bool) {
	var pe *problemError
	if errors.As(err, &pe) {
		return pe.status, pe.code, true
	}
	if errors.Is(err, errBadCursor) {
		return http.StatusBadRequest, "invalid_cursor", true
	}
	var blocked *costs.BlockedError
	var correction *extraction.CorrectionError
	var ambiguous *matching.AmbiguousSKUError
	switch {
	case errors.As(err, &blocked):
		return http.StatusUnprocessableEntity, "blocked", true
	case errors.As(err, &correction):
		return http.StatusUnprocessableEntity, "invalid_correction", true
	case errors.As(err, &ambiguous):
		return http.StatusUnprocessableEntity, "ambiguous_sku", true
	}
	for _, m := range domainErrors {
		if errors.Is(err, m.err) {
			return m.status, m.code, true
		}
	}
	return http.StatusInternalServerError, "internal", false
}

// WriteError writes a domain error as its problem. An unknown error is
// logged and shown only as an internal error.
func (s *Server) WriteError(w http.ResponseWriter, r *http.Request, err error) {
	status, code, show := Classify(err)
	detail := ""
	if show {
		detail = err.Error()
	} else if s.Log != nil {
		s.Log.Error("api error", "route", r.Pattern, "error", err)
	}
	WriteProblem(w, r, status, code, detail)
}
