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

// TestLineForm_EntersInheritsAndOverwritesValues: the invoice content form
// lists no suggestions and asks for what each line lacks. A SKU the catalog
// has fills the line's missing values from the item (shown, not stored); a
// value the reviewer overwrites is stored as a correction to this line
// only; a SKU the catalog does not have is saved and holds approval.
func TestLineForm_EntersInheritsAndOverwritesValues(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartApp()
	e.Extracted(extractiontest.ApprovableInvoice("LF-1"), "invoice")
	rv := app.Login(t, harness.Reviewer)
	save := func(v url.Values) string {
		t.Helper()
		v.Set("extraction_id", "1")
		v.Set("step", "content")
		v.Set("next", "content")
		res := rv.Post(t, "/documents/1/lines", v)
		_ = res.Body.Close()
		loc, _ := url.QueryUnescape(res.Header.Get("Location"))
		return loc
	}
	edits := func() []string {
		t.Helper()
		rows, err := e.Pool.Query(context.Background(), `SELECT path || '=' || COALESCE(new_value,'') || ' (' || reason || ')' FROM extraction_edits ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			out = append(out, s)
		}
		return out
	}
	lineHTML := func(page string, i int) string {
		start := strings.Index(page, `data-line="`+string(rune('0'+i))+`"`)
		if start < 0 {
			t.Fatalf("line %d not on the page", i+1)
		}
		end := strings.Index(page[start:], "</section>")
		return page[start : start+end]
	}
	res := rv.Post(t, "/documents/1/supplier", url.Values{"extraction_id": {"1"}, "mode": {"new"}, "create_name": {"Example Alloy"}})
	_ = res.Body.Close()

	_, page := get(t, rv, "/documents/1/verify/content")
	if strings.Contains(page, `data-testid="candidate"`) || strings.Contains(page, "in common with the catalog title") {
		t.Fatal("the form still lists suggestions")
	}
	l3 := lineHTML(page, 3)
	if !strings.Contains(l3, `data-field="color">Colour <span class="badge warn" data-testid="missing">not printed`) {
		t.Fatalf("line 4: missing colour not flagged:\n%s", l3)
	}

	// Matching the sample line to the silver peg inherits its colour.
	if loc := save(url.Values{"d3": {"matched"}, "sku3": {"PEG-UB-SV"}, "conv3": {"1"},
		"description3": {"Sample swatch"}, "shown_description3": {"Sample swatch"}, "color3": {""}, "shown_color3": {""}}); !strings.Contains(loc, "asaved=") {
		t.Fatalf("save: %s", loc)
	}
	_, page = get(t, rv, "/documents/1/verify/content")
	l3 = lineHTML(page, 3)
	if !strings.Contains(l3, `data-testid="inherited">from catalog</span>`) || !strings.Contains(l3, `name="color3" value="Silver"`) {
		t.Fatalf("line 4: colour not inherited from the item:\n%s", l3)
	}
	if got := edits(); len(got) != 0 {
		t.Fatalf("unchanged and inherited values were stored: %v", got)
	}

	// Overwriting the inherited colour corrects this line only; it now
	// contradicts the item, which blocks.
	save(url.Values{"d3": {"matched"}, "sku3": {"PEG-UB-SV"}, "conv3": {"1"}, "color3": {"Black"}, "shown_color3": {"Silver"}})
	if got := edits(); len(got) != 1 || got[0] != "lines[3].color=Black (entered on the invoice content form)" {
		t.Fatalf("overwrite stored as %v", got)
	}
	_, page = get(t, rv, "/documents/1/verify/content")
	if l3 = lineHTML(page, 3); !strings.Contains(l3, `data-testid="conflict"`) || !strings.Contains(l3, `name="color3" value="Black"`) {
		t.Fatalf("line 4: overwritten colour not shown, or no conflict:\n%s", l3)
	}

	// A SKU the catalog does not have is kept, flagged, and holds approval.
	if loc := save(url.Values{"d2": {"matched"}, "sku2": {"DM-KEYCH-NEW"}, "conv2": {"10"}}); !strings.Contains(loc, "asaved=") {
		t.Fatalf("unknown SKU refused: %s", loc)
	}
	_, page = get(t, rv, "/documents/1/verify/content")
	if l2 := lineHTML(page, 2); !strings.Contains(l2, `data-testid="pending-sku"`) || !strings.Contains(l2, `value="DM-KEYCH-NEW"`) {
		t.Fatalf("line 3: unknown SKU not kept and flagged:\n%s", l2)
	}
	if _, review := get(t, rv, "/documents/1/verify/review"); !strings.Contains(review, "SKU DM-KEYCH-NEW is not in the Shopify catalog yet") {
		t.Error("review does not hold approval for the unknown SKU")
	}
}

// TestPages_ShowOperatorNames: pages show who did something by name, the
// recorded operator ID kept on hover; names from sign-in (operator_names)
// are escaped, and an ID with no known name is shown as is.
func TestPages_ShowOperatorNames(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartApp()
	admin := app.Login(t, harness.Admin)
	res := admin.Post(t, "/suppliers", url.Values{"name": {"Named Co"}, "idempotency_key": {"n1"}})
	_ = res.Body.Close()
	if _, page := get(t, admin, "/suppliers/1"); !strings.Contains(page, `<span class="who" title="admin">Admin</span>`) {
		t.Errorf("supplier page does not name its creator:\n%s", page)
	}
	if _, err := e.Pool.Exec(context.Background(), `INSERT INTO operator_names (tenant_id, operator_id, display_name, updated_at)
		VALUES ($1, 'subj-1', '<b>Pat</b>', now())`, harness.Tenant); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.Suppliers().Create(context.Background(), suppliers.CreateRequest{Name: "Subject Co", IdempotencyKey: "s1", Actor: "subj-1"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.Suppliers().Create(context.Background(), suppliers.CreateRequest{Name: "Unknown Co", IdempotencyKey: "s2", Actor: "subj-2"}); err != nil {
		t.Fatal(err)
	}
	_, list := get(t, admin, "/suppliers")
	if !strings.Contains(list, `<span class="who" title="subj-1">&lt;b&gt;Pat&lt;/b&gt;</span>`) || !strings.Contains(list, "subj-2") {
		t.Errorf("suppliers list: names not resolved and escaped:\n%s", list)
	}
}
