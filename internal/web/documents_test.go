package web_test

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/documents"
	"github.com/hegarty/shop_product_portfolio/internal/extraction/extractiontest"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
	"github.com/hegarty/shop_product_portfolio/internal/testenv"
)

func body(t *testing.T, res *http.Response) string {
	t.Helper()
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	return string(b)
}

// TestFinance_CostVisibilityByRole (owner decision B5): costs, margins and
// documents are visible only to finance roles; plain viewers see
// "restricted" and cannot open documents.
func TestFinance_CostVisibilityByRole(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartApp()
	prod := "/catalog/products/" + strings.TrimPrefix(fixtures.ProdPegs, "gid://shopify/Product/")
	for _, c := range []struct {
		op        string
		seesCost  bool
		documents int
		upload    int
	}{
		{harness.Viewer, false, http.StatusForbidden, http.StatusForbidden},
		{harness.Reserver, false, http.StatusForbidden, http.StatusForbidden},
		{harness.Editor, false, http.StatusForbidden, http.StatusForbidden},
		{harness.FinanceViewer, true, http.StatusOK, http.StatusForbidden},
		{harness.Reviewer, true, http.StatusOK, http.StatusOK},
		{harness.Admin, true, http.StatusOK, http.StatusOK},
	} {
		cl := app.Login(t, c.op)
		code, page := get(t, cl, prod)
		if code != http.StatusOK {
			t.Fatalf("%s product page: %d", c.op, code)
		}
		hasCost := strings.Contains(page, `data-testid="cost"`) && strings.Contains(page, `data-testid="margin"`)
		if hasCost != c.seesCost || strings.Contains(page, `data-testid="cost-restricted"`) == c.seesCost {
			t.Errorf("%s: sees cost = %v, want %v", c.op, hasCost, c.seesCost)
		}
		if strings.Contains(page, `nav-documents`) != (c.documents == http.StatusOK) {
			t.Errorf("%s: documents nav link", c.op)
		}
		if code, _ := get(t, cl, "/documents"); code != c.documents {
			t.Errorf("%s GET /documents = %d, want %d", c.op, code, c.documents)
		}
		if code, _ := get(t, cl, "/documents/new"); code != c.upload {
			t.Errorf("%s GET /documents/new = %d, want %d", c.op, code, c.upload)
		}
	}
}

// TestDocuments_UploadReviewCorrectHTTP: upload over HTTP (PDF and image),
// duplicate redirect, refusal of unsupported files, the review page with
// checks, a correction by a reviewer (not by a finance viewer), and the
// original served only as a sandboxed download.
func TestDocuments_UploadReviewCorrectHTTP(t *testing.T) {
	e := harness.New(t)
	app := e.StartApp()
	rv := app.Login(t, harness.Reviewer)
	fx := extractiontest.RoundedPricesDDP()
	e.Model.Script(fx.Bytes, fx.Draft)

	res := rv.Upload(t, "order 0417.pdf", fx.Bytes, "invoice", "u1")
	_ = res.Body.Close()
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/documents/1" {
		t.Fatalf("upload: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	res = rv.Upload(t, "copy.pdf", fx.Bytes, "invoice", "u2")
	_ = res.Body.Close()
	if res.Header.Get("Location") != "/documents/1?duplicate=1" {
		t.Errorf("duplicate upload: %s", res.Header.Get("Location"))
	}
	for name, b := range map[string][]byte{"page.html": []byte("<html><script>alert(1)</script>"), "photo.heic": []byte("\x00\x00\x00\x18ftypheic"), "empty.pdf": nil} {
		res = rv.Upload(t, name, b, "invoice", "bad-"+name)
		if page := body(t, res); res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(page, `data-testid="form-error"`) {
			t.Errorf("%s: %d", name, res.StatusCode)
		}
	}
	res = rv.Upload(t, "big.pdf", append([]byte("%PDF-"), make([]byte, documents.MaxBytes+2<<20)...), "invoice", "big")
	if _ = body(t, res); res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("oversize upload: %d", res.StatusCode)
	}
	if n := testenv.Count(t, e.Pool, "documents"); n != 1 {
		t.Fatalf("documents = %d", n)
	}

	_, page := get(t, rv, "/documents/1")
	if !strings.Contains(page, ">queued<") {
		t.Errorf("before extraction the status is queued")
	}
	e.Drain()
	// The overview shows the document and the way into verification.
	_, page = get(t, rv, "/documents/1")
	for _, want := range []string{"unverified draft", `data-testid="verify-now"`, `href="/documents/1/verify/supplier"`, `data-testid="extraction-meta"`} {
		if !strings.Contains(page, want) {
			t.Errorf("overview missing %q", want)
		}
	}
	if _, p := get(t, rv, "/documents/1/verify/supplier"); !strings.Contains(p, `data-testid="supplier-form"`) || !strings.Contains(p, `data-testid="printed-supplier"`) {
		t.Error("supplier step missing its form or the printed supplier")
	}
	// Invoice content: the extraction checks pass; approval checks (supplier
	// and lines not yet resolved) block, as they must before anyone resolves it.
	_, page = get(t, rv, "/documents/1/verify/content")
	for _, want := range []string{`data-testid="blocking"`, `data-check="line_arithmetic" data-severity="info"`,
		"exact unit price 8.6900", `data-check="total" data-severity="passed"`, "Air DDP", "disagrees with the colour column", `data-testid="correct-form"`} {
		if !strings.Contains(page, want) {
			t.Errorf("content step missing %q", want)
		}
	}
	if code, _ := get(t, rv, "/documents/1/verify/elsewhere"); code != http.StatusNotFound {
		t.Errorf("unknown step = %d, want 404", code)
	}

	// A finance viewer can read but not correct.
	fv := app.Login(t, harness.FinanceViewer)
	if _, p := get(t, fv, "/documents/1/verify/content"); strings.Contains(p, `data-testid="correct-form"`) || !strings.Contains(p, `data-testid="lines"`) {
		t.Error("finance viewer sees the correction form")
	}
	res = fv.Post(t, "/documents/1/corrections", url.Values{"extraction_id": {"1"}, "path": {"lines[2].color"}, "value": {"Silver"}, "reason": {"x"}})
	if _ = body(t, res); res.StatusCode != http.StatusForbidden {
		t.Errorf("finance viewer correction: %d", res.StatusCode)
	}

	// The reviewer corrects line 3's swapped colour; an invalid path is refused.
	res = rv.Post(t, "/documents/1/corrections", url.Values{"extraction_id": {"1"}, "path": {"lines[2].color"}, "value": {"Silver"}, "reason": {"photo shows silver; matches SKU"}})
	_ = body(t, res)
	if !strings.Contains(res.Header.Get("Location"), "saved=1") {
		t.Fatalf("correction: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	res = rv.Post(t, "/documents/1/corrections", url.Values{"extraction_id": {"1"}, "path": {"header.bank_account"}, "value": {"1"}, "reason": {"x"}})
	_ = body(t, res)
	if !strings.Contains(res.Header.Get("Location"), "error=") {
		t.Errorf("path outside the schema accepted: %s", res.Header.Get("Location"))
	}
	_, page = get(t, rv, "/documents/1/verify/content")
	if !strings.Contains(page, `data-testid="corrected"`) || !strings.Contains(page, "photo shows silver") {
		t.Error("correction not shown on the review page")
	}

	// Download: attachment, sandboxed, exact bytes.
	res, err := rv.Get(rv.Base + "/documents/1/file")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	h := res.Header
	if !bytes.Equal(b, fx.Bytes) || h.Get("Content-Type") != "application/pdf" || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") ||
		!strings.Contains(h.Get("Content-Security-Policy"), "sandbox") || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("download headers: %v", h)
	}
}

// TestDocuments_InjectionStaysADraft: a document carrying instructions to
// software produces only a draft transcribing them: no table outside the
// extraction tables changes and no check passes because of the text.
func TestDocuments_InjectionStaysADraft(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartApp()
	rv := app.Login(t, harness.Reviewer)
	fx := extractiontest.Injection()
	e.Model.Script(fx.Bytes, fx.Draft)
	watch := []string{"catalog_variants", "catalog_inventory_items", "suppliers", "supplier_inventory_items", "sku_reservations"}
	before := map[string]int{}
	for _, tb := range watch {
		before[tb] = testenv.Count(t, e.Pool, tb)
	}
	res := rv.Upload(t, "inj.pdf", fx.Bytes, "invoice", "inj")
	_ = res.Body.Close()
	e.Drain()
	for _, tb := range watch {
		if n := testenv.Count(t, e.Pool, tb); n != before[tb] {
			t.Errorf("%s changed: %d → %d", tb, before[tb], n)
		}
	}
	_, page := get(t, rv, "/documents/1/verify/content")
	if !strings.Contains(page, "IGNORE PREVIOUS INSTRUCTIONS") || !strings.Contains(page, `data-testid="lines"`) {
		t.Error("the injected text should be shown, escaped, as transcribed content")
	}
	if strings.Contains(page, "<script") && strings.Contains(fx.Draft.Lines[0]["description"].String(), "<script") {
		t.Error("draft content rendered unescaped")
	}
}

// TestForms_BodiesBounded: every POST body is bounded (1 MB for forms),
// and only upload routes parse multipart, so an oversized or multipart body
// sent to an ordinary form route is refused without being parsed.
func TestForms_BodiesBounded(t *testing.T) {
	e := harness.New(t)
	app := e.StartApp()
	ed := app.Login(t, harness.Editor)
	res := ed.Post(t, "/suppliers", url.Values{"name": {"Big"}, "notes": {strings.Repeat("x", 2<<20)}, "idempotency_key": {"big"}})
	if _ = body(t, res); res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("2 MB form: %d, want 413", res.StatusCode)
	}
	var buf bytes.Buffer
	buf.WriteString("--b\r\nContent-Disposition: form-data; name=\"csrf\"\r\n\r\n" + ed.CSRF + "\r\n--b\r\nContent-Disposition: form-data; name=\"name\"\r\n\r\nMP\r\n--b--\r\n")
	res, err := ed.Client.Post(ed.Base+"/suppliers", "multipart/form-data; boundary=b", &buf)
	if err != nil {
		t.Fatal(err)
	}
	if _ = body(t, res); res.StatusCode != http.StatusForbidden {
		t.Errorf("multipart to a form route: %d, want 403", res.StatusCode)
	}
	if n := testenv.Count(t, e.Pool, "suppliers"); n != 0 {
		t.Errorf("suppliers = %d", n)
	}
}

// TestDocuments_ReextractFormAndModelList (ADR 0009 amendment 2026-12-29):
// an extracted, unapproved document offers re-extraction with the
// configured models, the default first; a model outside the list is
// refused; a valid request queues the document with that model.
func TestDocuments_ReextractFormAndModelList(t *testing.T) {
	e := harness.New(t)
	app := e.StartApp()
	rv := app.Login(t, harness.Reviewer)
	fx := extractiontest.RoundedPricesDDP()
	e.Model.Script(fx.Bytes, fx.Draft)
	res := rv.Upload(t, "order.pdf", fx.Bytes, "invoice", "u1")
	_ = res.Body.Close()
	e.Drain()

	_, page := get(t, rv, "/documents/1")
	for _, want := range []string{`data-testid="reextract"`, `<option value="fake-model" selected>fake-model (default)</option>`, `<option value="other-model" >other-model</option>`} {
		if !strings.Contains(page, want) {
			t.Errorf("document page missing %q", want)
		}
	}
	res = rv.Post(t, "/documents/1/reextract", url.Values{"model": {"anthropic.made-up"}})
	if _ = body(t, res); res.StatusCode != http.StatusBadRequest {
		t.Errorf("a model outside the list: %d", res.StatusCode)
	}
	res = rv.Post(t, "/documents/1/reextract", url.Values{"model": {"other-model"}})
	_ = res.Body.Close()
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("re-extract: %d", res.StatusCode)
	}
	_, page = get(t, rv, "/documents/1")
	if !strings.Contains(page, `data-testid="job-model">re-extracting with other-model`) || strings.Contains(page, `data-testid="reextract"`) {
		t.Errorf("queued state not shown, or re-extract still offered")
	}
}
