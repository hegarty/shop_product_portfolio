package web_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/extraction/extractiontest"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
)

// TestAuthorization_ApprovalWorkflows (ADR 0010): resolving a draft needs
// cost:review; approving, rejecting and correcting need cost:approve
// (cost_approver or admin); supplier aliases and relationships need
// supplier:write. The review page offers each form only to its role.
func TestAuthorization_ApprovalWorkflows(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartApp()
	e.Extracted(extractiontest.ApprovableInvoice("AUTH-1"), "invoice")
	admin := app.Login(t, harness.Admin)
	r := admin.Post(t, "/suppliers", url.Values{"name": {"Seed"}, "idempotency_key": {"seed"}})
	_ = r.Body.Close()
	itemNum := strings.TrimPrefix(fixtures.ItemBracket, "gid://shopify/InventoryItem/")

	supplier := url.Values{"extraction_id": {"1"}, "mode": {"existing"}, "supplier_id": {"1"}}
	approve := url.Values{"extraction_id": {"1"}, "version": {"x"}, "idempotency_key": {"k"}}
	cases := []struct {
		op, path string
		values   url.Values
		want     int
	}{
		{harness.Viewer, "/documents/1/supplier", supplier, http.StatusForbidden},
		{harness.FinanceViewer, "/documents/1/supplier", supplier, http.StatusForbidden},
		{harness.FinanceViewer, "/documents/1/lines", url.Values{"extraction_id": {"1"}}, http.StatusForbidden},
		{harness.Editor, "/documents/1/terms", url.Values{"extraction_id": {"1"}}, http.StatusForbidden},
		{harness.Reviewer, "/documents/1/supplier", supplier, http.StatusSeeOther},
		{harness.Reviewer, "/documents/1/approve", approve, http.StatusForbidden},
		{harness.Reviewer, "/documents/1/reject", url.Values{"extraction_id": {"1"}, "reason": {"x"}}, http.StatusForbidden},
		{harness.Reviewer, "/cost-records/1/correct", url.Values{"document_id": {"1"}, "reason": {"x"}}, http.StatusForbidden},
		{harness.FinanceViewer, "/documents/1/approve", approve, http.StatusForbidden},
		{harness.Reviewer, "/suppliers/1/aliases", url.Values{"alias": {"Seed Ltd"}}, http.StatusForbidden},
		{harness.Editor, "/suppliers/1/aliases", url.Values{"alias": {"Seed Ltd"}}, http.StatusSeeOther},
		{harness.Editor, "/suppliers/1/relationships", url.Values{"item": {itemNum}, "action": {"end"}}, http.StatusSeeOther},
		{harness.Approver, "/documents/1/approve", approve, http.StatusSeeOther}, // refused as stale, on the page
	}
	for _, c := range cases {
		v := url.Values{} // Post adds the session's CSRF token: copy per session
		for k, vs := range c.values {
			v[k] = vs
		}
		res := app.Login(t, c.op).Post(t, c.path, v)
		_ = res.Body.Close()
		if res.StatusCode != c.want {
			t.Errorf("%s POST %s = %d, want %d", c.op, c.path, res.StatusCode, c.want)
		}
	}

	// The page offers each form only to the role that may use it.
	for _, c := range []struct {
		op               string
		resolve, approve bool
	}{
		{harness.FinanceViewer, false, false}, {harness.Reviewer, true, false}, {harness.Approver, true, true}, {harness.Admin, true, true},
	} {
		_, page := get(t, app.Login(t, c.op), "/documents/1")
		if strings.Contains(page, `data-testid="lines-form"`) != c.resolve || strings.Contains(page, `data-testid="approve-form"`) != c.approve {
			t.Errorf("%s: resolve form %v (want %v), approve form %v (want %v)", c.op,
				strings.Contains(page, `data-testid="lines-form"`), c.resolve, strings.Contains(page, `data-testid="approve-form"`), c.approve)
		}
	}

	// A stale or refused approval explains itself on the page and writes nothing.
	ap := app.Login(t, harness.Approver)
	res := ap.Post(t, "/documents/1/approve", url.Values{"extraction_id": {"1"}, "version": {"x"}, "idempotency_key": {"k"}})
	_ = res.Body.Close()
	if loc := res.Header.Get("Location"); !strings.Contains(loc, "aerror=") {
		t.Errorf("stale approval redirect %q", loc)
	}
	if _, page := get(t, ap, "/documents/1"); strings.Contains(page, `data-testid="invoice-approved"`) {
		t.Error("a stale approval approved the document")
	}
}
