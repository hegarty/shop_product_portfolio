package web_test

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/extraction/extractiontest"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
	"github.com/hegarty/shop_product_portfolio/internal/suppliers"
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
		cl := app.Login(t, c.op)
		_, content := get(t, cl, "/documents/1/verify/content")
		_, review := get(t, cl, "/documents/1/verify/review")
		if strings.Contains(content, `data-testid="lines-form"`) != c.resolve || strings.Contains(review, `data-testid="approve-form"`) != c.approve {
			t.Errorf("%s: resolve form %v (want %v), approve form %v (want %v)", c.op,
				strings.Contains(content, `data-testid="lines-form"`), c.resolve, strings.Contains(review, `data-testid="approve-form"`), c.approve)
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

// TestSupplierForm_DefaultsToNewWhenNothingMatches: with no supplier the
// printed name resolves to, the form preselects "New supplier named" (with
// the printed name), so saving it as rendered creates the resolution; once
// a supplier matches by alias, "Existing supplier" is preselected instead.
func TestSupplierForm_DefaultsToNewWhenNothingMatches(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartApp()
	e.Extracted(extractiontest.ApprovableInvoice("FORM-1"), "invoice")
	rv := app.Login(t, harness.Reviewer)
	_, page := get(t, rv, "/documents/1/verify/supplier")
	checked := regexp.MustCompile(`<input type="radio" name="mode" value="(\w+)" checked`)
	if m := checked.FindAllStringSubmatch(page, -1); len(m) != 1 || m[0][1] != "new" {
		t.Fatalf("checked supplier mode = %v, want only \"new\"", m)
	}
	// Submit exactly what the rendered form holds.
	res := rv.Post(t, "/documents/1/supplier", url.Values{"extraction_id": {"1"}, "mode": {"new"}, "supplier_id": {""},
		"create_name": {"Example Alloy Parts Co., Ltd."}, "step": {"supplier"}, "next": {"content"}})
	_ = res.Body.Close()
	if loc := res.Header.Get("Location"); !strings.HasPrefix(loc, "/documents/1/verify/content?asaved=") {
		t.Fatalf("save supplier as rendered: %s", loc)
	}
	// Choosing "existing" with nothing selected explains what to do.
	res = rv.Post(t, "/documents/1/supplier", url.Values{"extraction_id": {"1"}, "mode": {"existing"}, "supplier_id": {""}, "step": {"supplier"}, "next": {"content"}})
	_ = res.Body.Close()
	if loc, _ := url.QueryUnescape(res.Header.Get("Location")); !strings.HasPrefix(loc, "/documents/1/verify/supplier?aerror=") || !strings.Contains(loc, "New supplier named") {
		t.Errorf("empty existing choice message: %s", loc)
	}
	// A supplier the printed name matches by alias is preselected as existing.
	sup, _, err := e.Suppliers().Create(context.Background(), suppliers.CreateRequest{Name: "Alloy", IdempotencyKey: "s", Actor: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Suppliers().AddAlias(context.Background(), sup.ID, "Example Alloy Parts Co Ltd", "op"); err != nil {
		t.Fatal(err)
	}
	f := extractiontest.ApprovableInvoice("FORM-2")
	e.Extracted(f, "invoice")
	_, page = get(t, rv, "/documents/2/verify/supplier")
	if m := checked.FindAllStringSubmatch(page, -1); len(m) != 1 || m[0][1] != "existing" {
		t.Errorf("alias match: checked supplier mode = %v, want only \"existing\"", m)
	}
}
