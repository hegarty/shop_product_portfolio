package web_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/api"
	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/extraction/extractiontest"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
	"github.com/hegarty/shop_product_portfolio/internal/skuguide"
	"github.com/hegarty/shop_product_portfolio/internal/testenv"
	"github.com/hegarty/shop_product_portfolio/internal/web"
)

func TestMain(m *testing.M) { os.Exit(testenv.Main(m)) }

// AllowedOperatorWrites is the complete operator-facing mutation surface:
// workflow 1 (reserve a SKU), workflow 2 (suppliers: create, attach items,
// and since ADR 0010 aliases and relationships), the M2 financial-document
// workflows of ADR 0009 (upload/retry; review: manual entry and
// corrections — drafts only), and the M3 workflows of ADR 0010 (resolve a
// draft; approve or reject it into costs; correct an approved cost).
// Changing this list changes the service's scope — it needs an ADR and an
// update to docs/acceptance-matrix.md.
var AllowedOperatorWrites = map[string]string{
	"POST /skus":                         "reserve-sku",
	"POST /suppliers":                    "supplier",
	"POST /suppliers/{id}/items":         "supplier",
	"POST /suppliers/{id}/aliases":       "supplier",
	"POST /suppliers/{id}/relationships": "supplier",
	"POST /documents":                    "document-upload",
	"POST /documents/{id}/retry":         "document-upload",
	"POST /documents/{id}/reextract":     "document-upload",
	"POST /documents/{id}/manual":        "document-review",
	"POST /documents/{id}/corrections":   "document-review",
	"POST /documents/{id}/supplier":      "document-resolution",
	"POST /documents/{id}/lines":         "document-resolution",
	"POST /documents/{id}/terms":         "document-resolution",
	"POST /documents/{id}/approve":       "invoice-approval",
	"POST /documents/{id}/reject":        "invoice-approval",
	"POST /cost-records/{id}/correct":    "cost-correction",
}

// AllowedAPIWrites is the JSON API's write surface (ADR 0012): each API
// write route and the workflow of AllowedOperatorWrites it is, with that
// workflow's permission. An API write cannot exist outside the enumerated
// workflows; naming a new workflow here needs an ADR. Empty until the
// first API write (plan step 9).
var AllowedAPIWrites = map[string]string{}

// writePerms is the permission each workflow's routes require.
var writePerms = map[string]auth.Permission{
	"reserve-sku": auth.SKUReserve, "supplier": auth.SupplierWrite,
	"document-upload": auth.DocumentUpload, "document-review": auth.CostReview,
	"document-resolution": auth.CostReview, "invoice-approval": auth.CostApprove, "cost-correction": auth.CostApprove,
}

// Tables each operator workflow may write. Everything else (the catalog
// projection, observations, composition, price history) is written only by
// the sync.
var workflowTables = map[string][]string{
	"reserve-sku": {"sku_reservations", "audit_events"},
	"supplier":    {"suppliers", "supplier_inventory_items", "supplier_item_relationships", "supplier_aliases", "audit_events"},
	// The worker (not a route) writes document_extractions on success.
	"document-upload":     {"documents", "document_jobs", "audit_events"},
	"document-review":     {"document_extractions", "extraction_edits", "audit_events"},
	"document-resolution": {"document_resolutions", "extraction_edits", "audit_events"},
	"invoice-approval": {"invoices", "invoice_lines", "cost_records", "suppliers", "supplier_aliases", "supplier_item_relationships",
		"supplier_sku_mappings", "document_rejections", "audit_events"},
	"cost-correction": {"cost_records", "supplier_sku_mappings", "supplier_item_relationships", "audit_events"},
}

var allTables = []string{"sync_runs", "catalog_locations", "catalog_products", "catalog_inventory_items", "catalog_variants",
	"catalog_sku_history", "kit_components", "inventory_observations", "audit_events", "sku_reservations", "suppliers", "supplier_inventory_items",
	"documents", "document_jobs", "document_extractions", "extraction_edits",
	// ADR 0010 (M3).
	"document_resolutions", "document_rejections", "invoices", "invoice_lines", "cost_records", "supplier_aliases",
	"supplier_item_relationships", "supplier_sku_mappings", "catalog_price_history"}

func TestRoutes_MutationSurface(t *testing.T) {
	got, gotAPI := map[string]string{}, map[string]string{}
	workflows := map[string]bool{}
	for _, wf := range AllowedOperatorWrites {
		workflows[wf] = true
	}
	for _, rt := range (&web.Server{FinanceEnabled: true, API: &api.Server{}}).Routes() {
		key := rt.Method + " " + rt.Pattern
		if rt.API != strings.HasPrefix(rt.Pattern, api.Prefix+"/") {
			t.Errorf("%s: API routes are exactly those under %s", key, api.Prefix)
		}
		if rt.API {
			if rt.Public {
				t.Errorf("%s: an API route is public", key)
			}
			if rt.Write == web.WriteOperator {
				gotAPI[key] = rt.Workflow
				if !workflows[rt.Workflow] {
					t.Errorf("%s names workflow %q, which is not an operator write workflow", key, rt.Workflow)
				}
				if want := writePerms[rt.Workflow]; rt.Perm != want {
					t.Errorf("%s (workflow %s) requires %q, want %q", key, rt.Workflow, rt.Perm, want)
				}
			} else if rt.Method != "GET" {
				t.Errorf("%s is not GET but is not declared as a write", key)
			}
			continue
		}
		switch {
		case rt.Write == web.WriteOperator:
			got[key] = rt.Workflow
			if want := writePerms[rt.Workflow]; rt.Perm != want {
				t.Errorf("%s (workflow %s) requires %q, want %q", key, rt.Workflow, rt.Perm, want)
			}
		case rt.Method != "GET" && rt.Write == web.ReadOnly && key != "POST /skus/preview":
			t.Errorf("%s is not GET but is not declared as a write", key)
		}
		if rt.Public && rt.Method != "GET" && key != "POST /login" {
			t.Errorf("%s is public but not a read", key)
		}
	}
	if fmt.Sprint(sorted(got)) != fmt.Sprint(sorted(AllowedOperatorWrites)) {
		t.Fatalf("operator write surface = %v, want exactly %v", got, AllowedOperatorWrites)
	}
	if fmt.Sprint(sorted(gotAPI)) != fmt.Sprint(sorted(AllowedAPIWrites)) {
		t.Fatalf("API write surface = %v, want exactly %v", gotAPI, AllowedAPIWrites)
	}
	// With API_ENABLED off, no API route exists at all.
	for _, rt := range (&web.Server{FinanceEnabled: true}).Routes() {
		if rt.API || strings.HasPrefix(rt.Pattern, "/api/") {
			t.Errorf("%s %s served with API_ENABLED off", rt.Method, rt.Pattern)
		}
	}
	// With the feature off, no financial route exists at all.
	for _, rt := range (&web.Server{}).Routes() {
		if strings.HasPrefix(rt.Pattern, "/documents") {
			t.Errorf("%s %s served with FINANCE_ENABLED off", rt.Method, rt.Pattern)
		}
	}
}

func sorted(m map[string]string) []string {
	var out []string
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

func counts(t *testing.T, e *harness.Env) map[string]int {
	out := map[string]int{}
	for _, tb := range allTables {
		out[tb] = testenv.Count(t, e.Pool, tb)
	}
	return out
}

func get(t *testing.T, c *harness.Client, path string) (int, string) {
	t.Helper()
	res, err := c.Get(c.Base + path)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	return res.StatusCode, string(b)
}

// TestRoutes_ReadsDoNotWriteAndWritesStayInTheirTables exercises every
// route against a real database and diffs every table.
func TestRoutes_ReadsDoNotWriteAndWritesStayInTheirTables(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartApp()
	admin := app.Login(t, harness.Admin)

	// Seed one of each so detail pages have something to show.
	res := admin.Post(t, "/suppliers", url.Values{"name": {"Seed Co"}, "idempotency_key": {"seed"}})
	_ = res.Body.Close()
	res = admin.Post(t, "/skus", url.Values{"category": {"BRK"}, "models": {"UB"}, "item": {"RTR"}, "attributes": {"220"}, "idempotency_key": {"seed"}})
	_ = res.Body.Close()
	fx := extractiontest.RoundedPricesDDP()
	e.Model.Script(fx.Bytes, fx.Draft)
	res = admin.Upload(t, "seed.pdf", fx.Bytes, "invoice", "seed")
	_ = res.Body.Close()
	e.Drain()

	before := counts(t, e)
	itemNum := strings.TrimPrefix(fixtures.ItemBracket, "gid://shopify/InventoryItem/")
	prodNum := strings.TrimPrefix(fixtures.ProdKit, "gid://shopify/Product/")
	for _, p := range []string{"/", "/healthz", "/readyz", "/static/app.css", "/login", "/catalog", "/catalog?page=2", "/catalog/products/" + prodNum,
		"/inventory-items/" + itemNum, "/items", "/items/PEG", "/skus", "/skus/new", "/skus/1", "/suppliers", "/suppliers/new", "/suppliers/1", "/suppliers/1?page=2",
		"/documents", "/documents/new", "/documents/1", "/documents/1/file", "/documents/1/verify/supplier", "/documents/1/verify/content",
		"/documents/1/verify/content?path=lines[0].color", "/documents/1/verify/review",
		"/api/v1/session", "/api/v1/products", "/api/v1/products/" + prodNum, "/api/v1/inventory-items/" + itemNum, "/api/v1/inventory-items/" + itemNum + "/history",
		"/api/v1/sync-status", "/api/v1/items", "/api/v1/items/PEG", "/api/v1/items/PEG/sales",
		"/api/v1/sku-guideline", "/api/v1/sku-reservations", "/api/v1/sku-reservations/1", "/api/v1/suppliers", "/api/v1/suppliers/1",
		"/api/v1/suppliers/1/items", "/api/v1/suppliers/1/aliases", "/api/v1/suppliers/1/relationships", "/api/v1/suppliers/1/invoices",
		"/api/v1/extraction-models"} {
		if code, _ := get(t, admin, p); code >= 400 {
			t.Errorf("GET %s: %d", p, code)
		}
	}
	res = admin.Post(t, "/skus/preview", url.Values{"category": {"BRK"}, "item": {"LVR"}, "attributes": {"SV"}})
	_ = res.Body.Close()
	if after := counts(t, e); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("read-only routes changed data:\nbefore %v\nafter  %v", before, after)
	}

	check := func(workflow string, do func()) {
		t.Helper()
		b := counts(t, e)
		do()
		a := counts(t, e)
		allowed := map[string]bool{}
		for _, tb := range workflowTables[workflow] {
			allowed[tb] = true
		}
		changed := false
		for _, tb := range allTables {
			if a[tb] != b[tb] {
				changed = true
				if !allowed[tb] {
					t.Errorf("workflow %s wrote to %s", workflow, tb)
				}
			}
		}
		if !changed {
			t.Errorf("workflow %s changed nothing", workflow)
		}
	}
	check("reserve-sku", func() {
		r := admin.Post(t, "/skus", url.Values{"category": {"BRK"}, "item": {"LVR"}, "attributes": {"SV"}, "idempotency_key": {"k2"}})
		_ = r.Body.Close()
	})
	check("supplier", func() {
		r := admin.Post(t, "/suppliers", url.Values{"name": {"Other Co"}, "idempotency_key": {"k3"}})
		_ = r.Body.Close()
	})
	check("supplier", func() {
		r := admin.Post(t, "/suppliers/1/items", url.Values{"item": {itemNum}})
		_ = r.Body.Close()
	})
	check("document-upload", func() {
		r := admin.Upload(t, "p.pdf", extractiontest.ProformaSets().Bytes, "proforma", "k4")
		_ = r.Body.Close()
	})
	check("document-review", func() {
		r := admin.Post(t, "/documents/1/corrections", url.Values{"extraction_id": {"1"}, "path": {"lines[0].color"}, "value": {"Black"}, "reason": {"checked"}})
		_ = r.Body.Close()
	})
	// Fail the second document's extraction (unscripted), then retry and
	// start manual entry.
	e.Drain()
	check("document-upload", func() {
		r := admin.Post(t, "/documents/2/retry", url.Values{})
		_ = r.Body.Close()
	})
	e.Drain()
	check("document-review", func() {
		r := admin.Post(t, "/documents/2/manual", url.Values{})
		_ = r.Body.Close()
	})

	// M3 (ADR 0010): resolve, approve, correct, reject; supplier aliases
	// and relationships.
	ap := extractiontest.ApprovableInvoice("SURF-1")
	e.Model.Script(ap.Bytes, ap.Draft)
	r := admin.Upload(t, "ap.pdf", ap.Bytes, "invoice", "k5")
	_ = r.Body.Close()
	e.Drain()
	check("document-resolution", func() {
		r := admin.Post(t, "/documents/3/supplier", url.Values{"extraction_id": {"3"}, "mode": {"new"}, "create_name": {"Approved Co"}})
		_ = r.Body.Close()
	})
	check("document-resolution", func() {
		r := admin.Post(t, "/documents/3/lines", url.Values{"extraction_id": {"3"},
			"d0": {"matched"}, "sku0": {"PEG-UB-BK"}, "conv0": {"1"}, "d1": {"matched"}, "sku1": {"BRK-UB-CAL-BKT-SV"}, "conv1": {"1"},
			"d2": {"matched"}, "sku2": {"DM-KEYCH-BK"}, "conv2": {"10"}, "d3": {"excluded"}, "reason3": {"sample"}, "color3": {"Black"}, "shown_color3": {""}})
		_ = r.Body.Close()
	})
	check("document-resolution", func() {
		r := admin.Post(t, "/documents/3/terms", url.Values{"extraction_id": {"3"}, "not_duplicate_reason": {"first invoice"}})
		_ = r.Body.Close()
	})
	_, page := get(t, admin, "/documents/3/verify/review")
	m := regexp.MustCompile(`name="version" value="([^"]+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("no review version on the page")
	}
	check("invoice-approval", func() {
		r := admin.Post(t, "/documents/3/approve", url.Values{"extraction_id": {"3"}, "version": {m[1]}, "idempotency_key": {"k6"}})
		_ = r.Body.Close()
	})
	if n := testenv.Count(t, e.Pool, "cost_records"); n != 3 {
		t.Fatalf("approval over HTTP: cost_records = %d, want 3", n)
	}
	check("cost-correction", func() {
		r := admin.Post(t, "/cost-records/3/correct", url.Values{"document_id": {"3"}, "conversion": {"5"}, "reason": {"packs of 5"}})
		_ = r.Body.Close()
	})
	check("invoice-approval", func() {
		r := admin.Post(t, "/documents/1/reject", url.Values{"extraction_id": {"1"}, "reason": {"order confirmation, not an invoice"}})
		_ = r.Body.Close()
	})
	check("supplier", func() {
		r := admin.Post(t, "/suppliers/1/aliases", url.Values{"alias": {"Seed Company Ltd"}})
		_ = r.Body.Close()
	})
	check("supplier", func() {
		r := admin.Post(t, "/suppliers/1/relationships", url.Values{"item": {itemNum}, "action": {"prefer"}})
		_ = r.Body.Close()
	})
	before = counts(t, e)
	for _, p := range []string{"/documents/3", "/documents/3/verify/review", "/documents/1", "/documents/1/verify/content", "/suppliers/1", "/suppliers/3", "/inventory-items/" + itemNum} {
		if code, _ := get(t, admin, p); code >= 400 {
			t.Errorf("GET %s: %d", p, code)
		}
	}
	if after := counts(t, e); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("read-only routes changed data:\nbefore %v\nafter  %v", before, after)
	}

	// Undeclared methods are not routed.
	for _, m := range []string{"PUT", "DELETE", "PATCH"} {
		req, _ := http.NewRequest(m, app.URL+"/suppliers/1", nil)
		r, err := admin.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s /suppliers/1 = %d, want 405", m, r.StatusCode)
		}
	}
}

// TestSKUList_LinksGuidelineForViewers: the reservations list is the only SKU page a
// viewer can open, so it must link the current guideline edition.
func TestSKUList_LinksGuidelineForViewers(t *testing.T) {
	e := harness.New(t)
	app := e.StartApp()
	code, body := get(t, app.Login(t, harness.Viewer), "/skus")
	if code != http.StatusOK {
		t.Fatalf("viewer GET /skus = %d", code)
	}
	for _, want := range []string{`data-testid="guideline-link"`, `href="` + skuguide.DocURL + `"`, "v" + skuguide.Version} {
		if !strings.Contains(body, want) {
			t.Errorf("viewer /skus missing %q", want)
		}
	}
}

// TestAuthorization_WriteWorkflows: each role can do exactly its workflow.
func TestAuthorization_WriteWorkflows(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartApp()
	itemNum := strings.TrimPrefix(fixtures.ItemBracket, "gid://shopify/InventoryItem/")
	admin := app.Login(t, harness.Admin)
	r := admin.Post(t, "/suppliers", url.Values{"name": {"Seed"}, "idempotency_key": {"seed"}})
	_ = r.Body.Close()

	reserve := url.Values{"category": {"BRK"}, "models": {"UB"}, "item": {"RTR"}, "attributes": {"220"}}
	cases := []struct {
		op     string
		path   string
		values url.Values
		want   int
	}{
		{harness.Viewer, "/skus", reserve, http.StatusForbidden},
		{harness.Editor, "/skus", reserve, http.StatusForbidden},
		{harness.Viewer, "/suppliers", url.Values{"name": {"V"}}, http.StatusForbidden},
		{harness.Reserver, "/suppliers", url.Values{"name": {"R"}}, http.StatusForbidden},
		{harness.Reserver, "/suppliers/1/items", url.Values{"item": {itemNum}}, http.StatusForbidden},
		{harness.Reserver, "/skus", reserve, http.StatusSeeOther},
		{harness.Editor, "/suppliers", url.Values{"name": {"E"}}, http.StatusSeeOther},
		{harness.Editor, "/suppliers/1/items", url.Values{"item": {itemNum}}, http.StatusSeeOther},
	}
	for _, c := range cases {
		cl := app.Login(t, c.op)
		v := url.Values{}
		for k, vs := range c.values {
			v[k] = vs
		}
		v.Set("idempotency_key", c.op+c.path)
		res := cl.Post(t, c.path, v)
		_ = res.Body.Close()
		if res.StatusCode != c.want {
			t.Errorf("%s POST %s = %d, want %d", c.op, c.path, res.StatusCode, c.want)
		}
	}
	for _, p := range []string{"/skus/new", "/suppliers/new"} {
		if code, _ := get(t, app.Login(t, harness.Viewer), p); code != http.StatusForbidden {
			t.Errorf("viewer GET %s = %d", p, code)
		}
	}

	// No session, bad CSRF, cross-origin.
	anon := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, _ := anon.PostForm(app.URL+"/skus", reserve)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous POST = %d", res.StatusCode)
	}
	res, _ = anon.Get(app.URL + "/catalog")
	_ = res.Body.Close()
	if res.StatusCode != http.StatusSeeOther || !strings.HasPrefix(res.Header.Get("Location"), "/login") {
		t.Errorf("anonymous GET = %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	rs := app.Login(t, harness.Reserver)
	res = rs.Post(t, "/skus", url.Values{"csrf": {"wrong"}, "category": {"BRK"}, "item": {"LVR"}, "attributes": {"BK"}, "idempotency_key": {"x"}})
	_ = res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("bad CSRF = %d", res.StatusCode)
	}
	req, _ := http.NewRequest("POST", app.URL+"/skus", strings.NewReader(url.Values{"csrf": {rs.CSRF}, "category": {"BRK"}, "item": {"LVR"}, "attributes": {"BK"}, "idempotency_key": {"y"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	res, _ = rs.Do(req)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("cross-origin POST = %d", res.StatusCode)
	}
	if n := testenv.Count(t, e.Pool, "sku_reservations"); n != 1 {
		t.Errorf("reservations = %d, want only the authorized one", n)
	}
	var actors []string
	rows, _ := e.Pool.Query(context.Background(), `SELECT DISTINCT actor FROM audit_events ORDER BY actor`)
	for rows.Next() {
		var a string
		_ = rows.Scan(&a)
		actors = append(actors, a)
	}
	if fmt.Sprint(actors) != fmt.Sprint([]string{harness.Admin, harness.Editor, harness.Reserver}) {
		t.Errorf("audit actors = %v", actors)
	}
}

// TestHTTP_ConcurrentReservationsAndRetries: the same SKU submitted by many
// sessions at once yields one reservation; replaying one form returns it.
func TestHTTP_ConcurrentReservationsAndRetries(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartApp()
	form := url.Values{"category": {"BRK"}, "models": {"UB"}, "item": {"RTR"}, "attributes": {"220"}}
	var wg sync.WaitGroup
	codes := make([]int, 10)
	for i := range codes {
		cl := app.Login(t, harness.Reserver)
		wg.Add(1)
		go func() {
			defer wg.Done()
			v := url.Values{"idempotency_key": {fmt.Sprint("c", i)}}
			for k, vs := range form {
				v[k] = vs
			}
			res := cl.Post(t, "/skus", v)
			_ = res.Body.Close()
			codes[i] = res.StatusCode
		}()
	}
	wg.Wait()
	ok := 0
	for _, c := range codes {
		if c == http.StatusSeeOther {
			ok++
		} else if c != http.StatusConflict {
			t.Errorf("unexpected status %d", c)
		}
	}
	if ok != 1 || testenv.Count(t, e.Pool, "sku_reservations") != 1 {
		t.Fatalf("successes %d, rows %d", ok, testenv.Count(t, e.Pool, "sku_reservations"))
	}
	cl := app.Login(t, harness.Reserver)
	v := url.Values{"idempotency_key": {"replay"}, "category": {"BRK"}, "item": {"LVR"}, "attributes": {"SV"}}
	first := cl.Post(t, "/skus", v)
	_ = first.Body.Close()
	second := cl.Post(t, "/skus", v)
	_ = second.Body.Close()
	if strings.Split(first.Header.Get("Location"), "?")[0] != strings.Split(second.Header.Get("Location"), "?")[0] || !strings.Contains(second.Header.Get("Location"), "repeat=1") {
		t.Fatalf("replay: %q then %q", first.Header.Get("Location"), second.Header.Get("Location"))
	}
}
