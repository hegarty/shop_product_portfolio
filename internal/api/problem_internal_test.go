package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/costs"
	"github.com/hegarty/shop_product_portfolio/internal/extraction"
	"github.com/hegarty/shop_product_portfolio/internal/matching"
	"github.com/hegarty/shop_product_portfolio/internal/reservations"
)

// TestClassify_EveryDomainErrorHasOneCode (ADR 0012, K3): each typed
// domain error maps to one problem code, also when wrapped; a code always
// has the same status; an unknown error is a 500 whose message is not
// shown.
func TestClassify_EveryDomainErrorHasOneCode(t *testing.T) {
	statusOf := map[string]int{}
	seen := map[error]bool{}
	for _, m := range domainErrors {
		if seen[m.err] {
			t.Errorf("%v is mapped twice", m.err)
		}
		seen[m.err] = true
		if s, ok := statusOf[m.code]; ok && s != m.status {
			t.Errorf("code %s is both %d and %d", m.code, s, m.status)
		}
		statusOf[m.code] = m.status
		status, code, show := Classify(fmt.Errorf("context: %w", m.err))
		if status != m.status || code != m.code || !show {
			t.Errorf("%v → %d %s (shown %v), want %d %s", m.err, status, code, show, m.status, m.code)
		}
	}
	for err, code := range map[error]string{
		&costs.BlockedError{Checks: []extraction.Check{{}}}:          "blocked",
		&extraction.CorrectionError{Err: errors.New("bad path")}:     "invalid_correction",
		&matching.AmbiguousSKUError{SKU: "A", Items: 2}:              "ambiguous_sku",
		&reservations.Conflict{Err: reservations.ErrAlreadyReserved}: "sku_reserved",
	} {
		if _, got, _ := Classify(fmt.Errorf("wrapped: %w", err)); got != code {
			t.Errorf("%T → %s, want %s", err, got, code)
		}
	}
	if status, code, show := Classify(errors.New("connection reset: secret details")); status != 500 || code != "internal" || show {
		t.Errorf("unknown error → %d %s shown=%v", status, code, show)
	}

	w := httptest.NewRecorder()
	(&Server{}).WriteError(w, httptest.NewRequest("GET", "/api/v1/x", nil), errors.New("secret details"))
	var p Problem
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || w.Code != 500 || p.Detail != nil || p.Instance == nil || *p.Instance != "/api/v1/x" ||
		w.Header().Get("Content-Type") != "application/problem+json" || p.Title != http.StatusText(500) {
		t.Errorf("internal problem: %d %s", w.Code, w.Body)
	}
}
