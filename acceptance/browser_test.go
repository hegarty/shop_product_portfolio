// Package acceptance drives the real UI in a real, pinned Chromium (go-rod
// downloads the revision its go.mod version pins) against the deterministic
// harness: isolated migrated Postgres, the synthetic Shopify fake, a fixed
// clock. Tests act as an operator: open pages, fill forms, click, read
// feedback, reload. The database is used only for independent assertions.
//
// On failure a screenshot and the page HTML are written to artifacts/
// (synthetic data only; no credentials are ever rendered into pages).
package acceptance

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/extraction/extractiontest"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
	"github.com/hegarty/shop_product_portfolio/internal/shopify/shopifyfake"
	"github.com/hegarty/shop_product_portfolio/internal/testenv"
)

var browser *rod.Browser

func TestMain(m *testing.M) {
	l := launcher.New().Revision(launcher.RevisionDefault).Headless(true).Leakless(true).
		Set("disable-gpu").Set("no-first-run").Set("lang", "en-US")
	if os.Getenv("CI") != "" {
		l = l.NoSandbox(true)
	}
	u, err := l.Launch()
	if err != nil {
		fmt.Fprintln(os.Stderr, "acceptance: launching pinned Chromium", launcher.RevisionDefault, ":", err)
		os.Exit(1)
	}
	browser = rod.New().ControlURL(u)
	if err := browser.Connect(); err != nil {
		fmt.Fprintln(os.Stderr, "acceptance: connect:", err)
		os.Exit(1)
	}
	code := testenv.Main(m)
	_ = browser.Close()
	l.Cleanup()
	os.Exit(code)
}

func ptr[T any](v T) *T { return &v }

// ui is one operator's browser session.
type ui struct {
	t        *testing.T
	app      *harness.App
	base     *rod.Page
	captured bool
}

// page bounds each browser operation, not the whole test.
func (u *ui) pg() *rod.Page { return u.base.Timeout(15 * time.Second) }

func open(t *testing.T, app *harness.App, operator string) *ui {
	t.Helper()
	inc := browser.MustIncognito()
	page := inc.MustPage("")
	u := &ui{t: t, app: app}
	// Turn rod's Must* panics into test failures with a capture.
	u.base = page.WithPanic(func(v interface{}) {
		u.capture()
		t.Fatalf("browser: %v", v)
	})
	t.Cleanup(func() {
		if t.Failed() && !u.captured {
			u.capture()
		}
		_ = inc.Close()
	})
	_ = proto.BrowserGrantPermissions{Origin: app.URL, Permissions: []proto.BrowserPermissionType{
		proto.BrowserPermissionTypeClipboardReadWrite, proto.BrowserPermissionTypeClipboardSanitizedWrite}}.Call(inc)
	u.goTo("/login")
	u.fill(`input[name=operator]`, operator)
	u.fill(`input[name=password]`, harness.Password)
	u.clickNav(`[data-testid=login-submit]`)
	if got := u.text(`[data-testid=operator]`); !strings.Contains(got, operator) {
		t.Fatalf("not signed in as %s: %q", operator, got)
	}
	return u
}

func (u *ui) capture() {
	u.captured = true
	dir := filepath.Join("..", "artifacts")
	_ = os.MkdirAll(dir, 0o755)
	name := regexp.MustCompile(`[^A-Za-z0-9_-]+`).ReplaceAllString(u.t.Name(), "_")
	p := u.base.Timeout(5 * time.Second)
	if b, err := p.Screenshot(true, nil); err == nil {
		_ = os.WriteFile(filepath.Join(dir, name+".png"), b, 0o644)
	}
	if h, err := p.HTML(); err == nil {
		_ = os.WriteFile(filepath.Join(dir, name+".html"), []byte(h), 0o644)
	}
	if info, err := p.Info(); err == nil {
		u.t.Logf("page at failure: %s (artifacts/%s.{png,html})", info.URL, name)
	}
}

func (u *ui) goTo(path string) {
	u.t.Helper()
	u.pg().MustNavigate(u.app.URL + path).MustWaitLoad()
}

func (u *ui) clickNav(sel string) {
	u.t.Helper()
	wait := u.pg().MustWaitNavigation()
	u.pg().MustElement(sel).MustClick()
	wait()
	u.pg().MustWaitLoad()
}

func (u *ui) reload() {
	u.t.Helper()
	u.pg().MustReload().MustWaitLoad()
}

func (u *ui) fill(sel, v string) {
	u.t.Helper()
	el := u.pg().MustElement(sel)
	el.MustSelectAllText().MustInput("")
	if v != "" {
		el.MustInput(v)
	}
}

func (u *ui) choose(sel, value string) {
	u.t.Helper()
	if err := u.pg().MustElement(sel).Select([]string{fmt.Sprintf(`option[value=%q]`, value)}, true, rod.SelectorTypeCSSSector); err != nil {
		u.t.Fatalf("select %s=%s: %v", sel, value, err)
	}
}

func (u *ui) check(sel string, on bool) {
	u.t.Helper()
	el := u.pg().MustElement(sel)
	if el.MustProperty("checked").Bool() != on {
		el.MustClick()
	}
}

func (u *ui) text(sel string) string {
	u.t.Helper()
	return strings.TrimSpace(u.pg().MustElement(sel).MustText())
}

func (u *ui) texts(sel string) []string {
	u.t.Helper()
	var out []string
	for _, el := range u.pg().MustElements(sel) {
		out = append(out, strings.TrimSpace(el.MustText()))
	}
	return out
}

func (u *ui) has(sel string) bool {
	u.t.Helper()
	ok, _, err := u.pg().Has(sel)
	if err != nil {
		u.t.Fatal(err)
	}
	return ok
}

func (u *ui) path() string {
	u.t.Helper()
	pu, _ := url.Parse(u.pg().MustInfo().URL)
	return pu.Path
}

func numOf(gid string) string { return gid[strings.LastIndex(gid, "/")+1:] }

// TestBrowser_CatalogBrowseAndDetail: browse with pagination; standalone,
// multi-variant and kit products are distinct; kit components show
// quantities and an unresolved component; economics and inventory states
// render as specified.
func TestBrowser_CatalogBrowseAndDetail(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	// Economics are shown to finance roles only (owner decision B5;
	// TestFinance_CostVisibilityByRole covers the plain viewer).
	u := open(t, e.StartApp(), harness.FinanceViewer)

	u.goTo("/catalog")
	total := 8 + fixtures.FillerCount
	if got := u.text(`[data-testid=page-indicator]`); got != "Page 1 of 2" {
		t.Fatalf("pager: %q", got)
	}
	if n := len(u.pg().MustElements(`[data-testid=product-row]`)); n != 25 {
		t.Fatalf("rows on page 1: %d", n)
	}
	kind := func(prod string) string {
		return u.text(fmt.Sprintf(`[data-product="%s"] [data-testid=kind]`, numOf(prod)))
	}
	if kind(fixtures.ProdBracket) != "standalone" || kind(fixtures.ProdPegs) != "multi-variant" || kind(fixtures.ProdKit) != "kit" {
		t.Fatalf("kinds: %s %s %s", kind(fixtures.ProdBracket), kind(fixtures.ProdPegs), kind(fixtures.ProdKit))
	}
	u.clickNav(`[data-testid=next-page]`)
	if got := u.text(`[data-testid=page-indicator]`); got != "Page 2 of 2" {
		t.Fatalf("page 2: %q", got)
	}
	if n := len(u.pg().MustElements(`[data-testid=product-row]`)); n != total-25 {
		t.Fatalf("rows on page 2: %d", n)
	}
	u.clickNav(`[data-testid=prev-page]`)

	// Multi-variant product: two distinct variants with their own items.
	u.clickNav(fmt.Sprintf(`[data-product="%s"] [data-testid=product-link]`, numOf(fixtures.ProdPegs)))
	if skus := u.texts(`[data-testid=variant-sku]`); fmt.Sprint(skus) != "[PEG-UB-BK PEG-UB-SV]" {
		t.Fatalf("variant SKUs %v", skus)
	}
	if m := u.text(fmt.Sprintf(`[data-item="%s"] [data-testid=margin]`, numOf(fixtures.ItemPegBlack))); m != "57.75 USD (64.9%)" {
		t.Fatalf("peg margin %q", m)
	}
	if m := u.text(fmt.Sprintf(`[data-item="%s"] [data-testid=margin]`, numOf(fixtures.ItemPegSilv))); !strings.Contains(m, "no cost") {
		t.Fatalf("missing cost must be explicit: %q", m)
	}

	// Kit: components with quantities, unresolved component, incomplete cost.
	u.goTo("/catalog/products/" + numOf(fixtures.ProdKit))
	if n := len(u.pg().MustElements(`[data-testid=component]`)); n != 3 {
		t.Fatalf("components %d", n)
	}
	if q := u.texts(`[data-testid=component-qty]`); fmt.Sprint(q) != "[1 2 1]" {
		t.Fatalf("quantities %v", q)
	}
	if !u.has(`[data-testid=unresolved]`) {
		t.Fatal("unresolved component not shown")
	}
	if c := u.text(`[data-testid=kit-cost]`); !strings.Contains(c, "incomplete") || !strings.Contains(c, "SPR-TI-BB-4PK") {
		t.Fatalf("kit cost %q", c)
	}

	// Currency mismatch and blank SKU.
	u.goTo("/catalog/products/" + numOf(fixtures.ProdCAD))
	if m := u.text(`[data-testid=margin]`); !strings.Contains(m, "different currencies") {
		t.Fatalf("currency mismatch: %q", m)
	}
	u.goTo("/catalog/products/" + numOf(fixtures.ProdBlank))
	if s := u.text(`[data-testid=variant-sku]`); !strings.Contains(s, "blank SKU") {
		t.Fatalf("blank SKU: %q", s)
	}

	// Inventory: distinct metrics, reported zero vs no data.
	u.goTo("/catalog/products/" + numOf(fixtures.ProdBracket))
	u.clickNav(`[data-testid=item-link]`)
	level := func(loc, metric string) (string, string) {
		el := u.pg().MustElement(fmt.Sprintf(`[data-testid=level][data-location=%q][data-metric=%q]`, loc, metric))
		return *el.MustAttribute("data-state"), strings.TrimSpace(el.MustElement(`[data-testid=level-value]`).MustText())
	}
	if s, v := level("Main Warehouse", "on_hand"); s != "reported" || v != "10" {
		t.Fatalf("warehouse on hand %s %s", s, v)
	}
	if s, v := level("Main Warehouse", "available"); s != "reported" || v != "8" {
		t.Fatalf("warehouse available %s %s", s, v)
	}
	if s, v := level("Overflow Shelf", "on_hand"); s != "reported" || v != "0" {
		t.Fatalf("reported zero %s %s", s, v)
	}
	if s, v := level("Partner Fulfilment", "on_hand"); s != "no_data" || v != "no data" {
		t.Fatalf("missing %s %s", s, v)
	}
	if n := len(u.pg().MustElements(`[data-testid=history-row]`)); n != 4 {
		t.Fatalf("history rows %d", n)
	}
}

// TestBrowser_ReserveSKU: preview shows the guideline version and issues;
// invalid, gated and existing-Shopify SKUs cannot be reserved; a valid one
// is reserved, copyable, persists across reload, and reconciles once it
// appears in Shopify.
func TestBrowser_ReserveSKU(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartApp()
	u := open(t, app, harness.Reserver)

	u.goTo("/skus")
	u.clickNav(`[data-testid=new-sku]`)
	if v := u.text(`[data-testid=guideline-version]`); !strings.Contains(v, "v1.3") {
		t.Fatalf("version not shown: %q", v)
	}

	// Invalid: punctuation is rejected, no reserve button.
	u.choose(`[data-testid=category]`, "DMT")
	u.fill(`[data-testid=item]`, "31.8")
	u.fill(`[data-testid=attributes]`, "BK")
	u.clickNav(`[data-testid=preview]`)
	if !u.has(`[data-testid=issue][data-severity=error][data-rule="§6"]`) || u.has(`[data-testid=reserve]`) {
		t.Fatal("invalid input should show a §6 error and no reserve button")
	}

	// Two fitment codes: v1.3 closed D2 (§4 table order), so the form's
	// table-ordered checkboxes give a reservable SKU and nothing is gated.
	u.choose(`[data-testid=category]`, "PEG")
	u.fill(`[data-testid=item]`, "BKT")
	u.check(`[data-testid=model-LBX]`, true)
	u.check(`[data-testid=model-ER]`, true)
	u.clickNav(`[data-testid=preview]`)
	if s := u.text(`[data-testid=preview-sku]`); s != "PEG-LBX-ER-BKT-BK" || u.has(`[data-testid=issue][data-severity=gated]`) || !u.has(`[data-testid=reserve]`) {
		t.Fatalf("multi-model in §4 order should be reservable: %q", s)
	}
	u.check(`[data-testid=model-LBX]`, false)
	u.check(`[data-testid=model-ER]`, false)

	// Existing Shopify SKU (entered in lower case).
	u.choose(`[data-testid=category]`, "BRK")
	u.check(`[data-testid=model-UB]`, true)
	u.fill(`[data-testid=item]`, "cal bkt")
	u.fill(`[data-testid=attributes]`, "sv")
	u.clickNav(`[data-testid=preview]`)
	if c := u.text(`[data-testid=conflict]`); !strings.Contains(c, "BRK-UB-CAL-BKT-SV") || u.has(`[data-testid=reserve]`) {
		t.Fatalf("existing Shopify SKU not refused: %q", c)
	}

	// Valid.
	u.fill(`[data-testid=item]`, "RTR")
	u.fill(`[data-testid=attributes]`, "220")
	u.fill(`[data-testid=note]`, "220 mm rotor, new product")
	u.clickNav(`[data-testid=preview]`)
	if s := u.text(`[data-testid=preview-sku]`); s != "BRK-UB-RTR-220" {
		t.Fatalf("preview %q", s)
	}
	u.clickNav(`[data-testid=reserve]`)
	if !strings.HasPrefix(u.path(), "/skus/") || !strings.Contains(u.text(`[data-testid=flash]`), "Reserved") {
		t.Fatalf("not on reservation page: %s", u.path())
	}
	if v := *u.pg().MustElement(`[data-testid=reserved-sku]`).MustAttribute("value"); v != "BRK-UB-RTR-220" {
		t.Fatalf("reserved %q", v)
	}
	u.pg().MustElement(`[data-testid=copy]`).MustClick()
	if err := u.pg().Wait(rod.Eval(`() => document.querySelector("[data-testid=copy-feedback]").textContent.length > 0`)); err != nil {
		t.Fatal(err)
	}
	if fb := u.text(`[data-testid=copy-feedback]`); !strings.Contains(fb, "Copied BRK-UB-RTR-220") && !strings.Contains(fb, "Selected") {
		t.Fatalf("copy feedback %q", fb)
	}
	reservationPath := u.path()
	u.reload()
	if u.text(`[data-testid=reservation-version]`) != "v1.3" || u.text(`[data-testid=status]`) != "reserved" || u.text(`[data-testid=reserved-by]`) != "Reserver" ||
		u.pg().MustElement(`[data-testid=reserved-by] .who`).MustAttribute("title") == nil || *u.pg().MustElement(`[data-testid=reserved-by] .who`).MustAttribute("title") != harness.Reserver {
		t.Fatal("reservation did not persist with its version and actor")
	}
	var dbVersion string
	_ = e.Pool.QueryRow(context.Background(), `SELECT guideline_version FROM sku_reservations WHERE sku='BRK-UB-RTR-220'`).Scan(&dbVersion)
	if dbVersion != "1.3" {
		t.Fatalf("stored version %q", dbVersion)
	}

	// Reserving it again from a fresh form is refused.
	u.goTo("/skus/new")
	u.choose(`[data-testid=category]`, "BRK")
	u.check(`[data-testid=model-UB]`, true)
	u.fill(`[data-testid=item]`, "RTR")
	u.fill(`[data-testid=attributes]`, "220")
	u.clickNav(`[data-testid=preview]`)
	if c := u.text(`[data-testid=conflict]`); !strings.Contains(c, "already reserved") {
		t.Fatalf("second reservation of the same SKU: %q", c)
	}

	// The operator creates the product in Shopify; the sync reconciles.
	e.Shop.Update(func(s *catalog.Snapshot) {
		s.Products = append(s.Products, catalog.Product{ID: "gid://shopify/Product/8001", Handle: "rotor", Title: "Ultra Bee 220 Rotor", Vendor: "DevMoto", Status: "DRAFT",
			Variants: []catalog.Variant{{ID: "gid://shopify/ProductVariant/8101", Title: "Default Title", Position: 1, SKU: ptr("BRK-UB-RTR-220"), Price: "60.00",
				InventoryItem: catalog.InventoryItem{ID: "gid://shopify/InventoryItem/8201", Tracked: true}}}})
	})
	e.Sync()
	u.goTo(reservationPath)
	if u.text(`[data-testid=status]`) != "matched" || !strings.Contains(u.text(`[data-testid=matched]`), "gid://shopify/InventoryItem/8201") {
		t.Fatalf("not reconciled: %s", u.text(`[data-testid=status]`))
	}
}

// TestBrowser_AmbiguousReconciliation: two Shopify variants carry the
// reserved SKU — the page shows both candidates and attaches neither.
func TestBrowser_AmbiguousReconciliation(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartApp()
	api := app.Login(t, harness.Reserver)
	res := api.Post(t, "/skus", url.Values{"category": {"BRK"}, "item": {"LVR"}, "attributes": {"SV"}, "idempotency_key": {"amb"}})
	_ = res.Body.Close()
	loc := res.Header.Get("Location")
	e.Shop.Update(func(s *catalog.Snapshot) {
		s.Products = append(s.Products, catalog.Product{ID: "gid://shopify/Product/8002", Handle: "lever", Title: "Lever Twin", Vendor: "DevMoto", Status: "DRAFT",
			Variants: []catalog.Variant{
				{ID: "gid://shopify/ProductVariant/8102", Title: "A", Position: 1, SKU: ptr("BRK-LVR-SV"), InventoryItem: catalog.InventoryItem{ID: "gid://shopify/InventoryItem/8202"}},
				{ID: "gid://shopify/ProductVariant/8103", Title: "B", Position: 2, SKU: ptr("brk-lvr-sv"), InventoryItem: catalog.InventoryItem{ID: "gid://shopify/InventoryItem/8203"}}}})
	})
	e.Sync()
	u := open(t, app, harness.Viewer)
	u.goTo(strings.Split(loc, "?")[0])
	if u.text(`[data-testid=status]`) != "conflict" || u.has(`[data-testid=matched]`) {
		t.Fatal("ambiguous match must surface as a conflict")
	}
	c := u.text(`[data-testid=conflicts]`)
	if !strings.Contains(c, "InventoryItem/8202") || !strings.Contains(c, "InventoryItem/8203") {
		t.Fatalf("candidates not listed: %q", c)
	}
}

// TestBrowser_SupplierAttach: create a supplier, attach two inventory items,
// reload, repeat the request, then change SKU and title in Shopify.
func TestBrowser_SupplierAttach(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartApp()
	u := open(t, app, harness.Editor)

	u.goTo("/suppliers")
	u.clickNav(`[data-testid=new-supplier]`)
	u.fill(`[data-testid=supplier-name]`, "Acme Machining")
	u.fill(`[data-testid=supplier-email]`, "orders@acme.example")
	u.clickNav(`[data-testid=supplier-submit]`)
	if u.text(`[data-testid=supplier-title]`) != "Acme Machining" {
		t.Fatal("supplier not created")
	}
	supplierPath := u.path()
	u.check(`[data-testid=pick-`+numOf(fixtures.ItemBracket)+`]`, true)
	u.check(`[data-testid=pick-`+numOf(fixtures.ItemPegBlack)+`]`, true)
	u.clickNav(`[data-testid=attach-submit]`)
	if f := u.text(`[data-testid=flash]`); !strings.Contains(f, "Attached 2") {
		t.Fatalf("flash %q", f)
	}
	u.reload()
	if skus := u.texts(`[data-testid=linked-sku]`); len(skus) != 2 {
		t.Fatalf("linked after reload %v", skus)
	}
	if !u.pg().MustElement(`[data-testid=pick-` + numOf(fixtures.ItemBracket) + `]`).MustProperty("disabled").Bool() {
		t.Fatal("already linked items should be disabled in the picker")
	}

	// Retry the same submission (e.g. a resent request): no duplicate links.
	api := app.Login(t, harness.Editor)
	res := api.Post(t, supplierPath+"/items", url.Values{"item": {numOf(fixtures.ItemBracket), numOf(fixtures.ItemPegBlack)}})
	_ = res.Body.Close()
	if !strings.Contains(res.Header.Get("Location"), "attached=0&already=2") {
		t.Fatalf("retry result %q", res.Header.Get("Location"))
	}
	if n := testenv.Count(t, e.Pool, "supplier_inventory_items"); n != 2 {
		t.Fatalf("links in DB %d", n)
	}

	// Shopify renames the product and changes the SKU; the link follows the item.
	e.Shop.Update(func(s *catalog.Snapshot) {
		shopifyfake.FindProduct(s, fixtures.ProdPegs).Title = "Foot Pegs Gen 2"
		shopifyfake.FindVariant(s, "PEG-UB-BK").SKU = ptr("PEG-UB-BK-V2")
	})
	e.Sync()
	u.goTo(supplierPath)
	row := u.pg().MustElement(`[data-testid=linked-item][data-item="` + numOf(fixtures.ItemPegBlack) + `"]`)
	if s := strings.TrimSpace(row.MustElement(`[data-testid=linked-sku]`).MustText()); s != "PEG-UB-BK-V2" {
		t.Fatalf("linked SKU %q", s)
	}
	if s := strings.TrimSpace(row.MustElement(`[data-testid=linked-title]`).MustText()); s != "Foot Pegs Gen 2" {
		t.Fatalf("linked title %q", s)
	}
	// And it shows on the product page.
	u.goTo("/catalog/products/" + numOf(fixtures.ProdPegs))
	if s := u.text(fmt.Sprintf(`[data-item="%s"] [data-testid=variant-suppliers]`, numOf(fixtures.ItemPegBlack))); !strings.Contains(s, "Acme Machining") {
		t.Fatalf("supplier not shown on product: %q", s)
	}
}

// TestBrowser_UploadAndReviewDocument (M2): a reviewer uploads an invoice
// in the browser, sees it queued, and after extraction reviews the draft
// (checks, flagged anomaly), corrects a value with a reason and sees the
// correction after a reload. A finance viewer sees the draft read-only.
func TestBrowser_UploadAndReviewDocument(t *testing.T) {
	e := harness.New(t)
	app := e.StartApp()
	fx := extractiontest.RoundedPricesDDP()
	e.Model.Script(fx.Bytes, fx.Draft)
	file := filepath.Join(t.TempDir(), "order 0417.pdf")
	if err := os.WriteFile(file, fx.Bytes, 0o600); err != nil {
		t.Fatal(err)
	}

	u := open(t, app, harness.Reviewer)
	u.goTo("/catalog")
	u.clickNav(`[data-testid=nav-documents]`)
	u.clickNav(`[data-testid=new-document]`)
	u.pg().MustElement(`[data-testid=document-file]`).MustSetFiles(file)
	u.choose(`[data-testid=document-type]`, "invoice")
	u.clickNav(`[data-testid=document-submit]`)
	if got := u.text(`[data-testid=document-title]`); got != "order 0417.pdf" {
		t.Fatalf("title %q", got)
	}
	if st := u.text(`[data-testid=document-status]`); st != "queued" {
		t.Fatalf("status before extraction %q", st)
	}

	e.Drain()
	u.reload()
	if st := u.text(`[data-testid=document-status]`); st != "extracted" {
		t.Fatalf("status after extraction %q", st)
	}
	// Overview → Verify now → supplier step → invoice content step.
	u.clickNav(`[data-testid=verify-now]`)
	if u.path() != "/documents/1/verify/supplier" || !u.has(`[data-testid=printed-supplier]`) {
		t.Fatalf("verify now went to %s", u.path())
	}
	u.clickNav(`[data-testid=step-content]`)
	// Extraction checks pass; approval checks block until the draft is resolved (ADR 0010).
	if !u.has(`[data-testid=blocking]`) || len(u.texts(`[data-testid=line]`)) != 6 {
		t.Fatal("draft not shown with 6 lines, blocked until resolved")
	}
	if n := u.text(`[data-testid=notes]`); !strings.Contains(n, "disagrees with the colour column") {
		t.Fatalf("anomaly note %q", n)
	}

	u.pg().MustElement(`#correct summary`).MustClick()
	u.fill(`[data-testid=correct-path]`, "lines[2].color")
	u.fill(`[data-testid=correct-value]`, "Silver")
	u.fill(`[data-testid=correct-reason]`, "photo shows silver, as the SKU says")
	u.clickNav(`[data-testid=correct-submit]`)
	if !u.has(`[data-testid=saved]`) || u.path() != "/documents/1/verify/content" {
		t.Fatal("correction not confirmed on the content step")
	}
	u.reload()
	cell := u.text(`[data-testid=line][data-line="2"] [data-field=color]`)
	if v := u.pg().MustElement(`[data-testid=line][data-line="2"] [data-testid=field-color]`).MustProperty("value").String(); v != "Silver" || !strings.Contains(cell, "✎") {
		t.Fatalf("corrected colour %q (label %q)", v, cell)
	}

	fv := open(t, app, harness.FinanceViewer)
	fv.goTo("/documents/1")
	if fv.has(`[data-testid=verify-now]`) || !fv.has(`[data-testid=view-draft]`) {
		t.Fatal("finance viewer: want a read-only view of the draft, not Verify now")
	}
	fv.clickNav(`[data-testid=view-draft]`)
	if fv.has(`[data-testid=correct-form]`) || fv.has(`[data-testid=lines-form]`) || !fv.has(`[data-testid=lines]`) {
		t.Fatal("finance viewer should see the draft without the forms")
	}
}

// TestBrowser_ResolveAndApproveInvoice (ADR 0010): a reviewer walks the
// verification screens (document → supplier → invoice content → review),
// resolving the supplier (new) and every line on the per-line form:
// printed SKUs prefill, a SKU-less pack line gets its SKU and conversion
// typed in, a sample is excluded. The reviewer cannot approve; an approver does, and sees exact
// unit costs; the supplier page shows the relationships the invoice opened.
func TestBrowser_ResolveAndApproveInvoice(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartApp()
	e.Extracted(extractiontest.ApprovableInvoice("BR-1"), "invoice")

	rv := open(t, app, harness.Reviewer)
	rv.goTo("/documents/1")
	rv.clickNav(`[data-testid=verify-now]`)

	// Screen 2: supplier. Nothing matches, so "new" is preselected with the printed name.
	if !rv.pg().MustElement(`[data-testid=supplier-new]`).MustProperty("checked").Bool() {
		t.Fatal("new supplier not preselected")
	}
	if got := rv.pg().MustElement(`[data-testid=supplier-name]`).MustProperty("value").String(); got != "Example Alloy Parts Co., Ltd." {
		t.Fatalf("new supplier name prefilled %q", got)
	}
	rv.fill(`[data-testid=supplier-name]`, "Example Alloy Parts")
	rv.clickNav(`[data-testid=supplier-submit]`)

	// Screen 3: invoice content.
	if rv.path() != "/documents/1/verify/content" || !rv.has(`[data-testid=approval-saved]`) {
		t.Fatalf("supplier not saved, or not continued to content (%s): %q", rv.path(), rv.text(`[data-testid=approval-error]`))
	}
	line := func(i int, sel string) string {
		return fmt.Sprintf(`[data-testid=line][data-line="%d"] [data-testid=%s]`, i, sel)
	}
	// No suggestion lists: each line asks for what is missing. Printed SKUs
	// prefill the SKU input; the conversion defaults to 1 where the line
	// states no pack (owner decision 2026-12-29), and stays empty for the
	// keychain's "packs".
	if rv.has(`[data-testid=candidate]`) {
		t.Fatal("suggestions are still listed")
	}
	for i, sku := range []string{"PEG-UB-BK", "BRK-UB-CAL-BKT-SV"} {
		if v := rv.pg().MustElement(line(i, "sku")).MustProperty("value").String(); v != sku {
			t.Fatalf("line %d: SKU prefilled %q, want %q", i+1, v, sku)
		}
		if v := rv.pg().MustElement(line(i, "conv")).MustProperty("value").String(); v != "1" {
			t.Fatalf("line %d: conversion %q, want the default 1", i+1, v)
		}
	}
	if v := rv.pg().MustElement(line(2, "conv")).MustProperty("value").String(); v != "" {
		t.Fatalf("line 3 (packs): conversion defaulted to %q", v)
	}
	// The keychain line prints no SKU: the input is empty and flagged.
	if v := rv.pg().MustElement(line(2, "sku")).MustProperty("value").String(); v != "" {
		t.Fatalf("line 3: SKU prefilled %q", v)
	}
	if !rv.has(line(2, "missing")) {
		t.Fatal("line 3: missing SKU not flagged")
	}
	rv.fill(line(2, "sku"), "DM-KEYCH-BK")
	rv.fill(line(2, "conv"), "10")
	// Excluding a line shows the reason and hides the SKU (no script).
	if rv.pg().MustElement(line(3, "reason")).MustVisible() {
		t.Fatal("line 4: reason shown for a stock line")
	}
	rv.check(line(3, "disposition-excluded"), true)
	if !rv.pg().MustElement(line(3, "reason")).MustVisible() || rv.pg().MustElement(line(3, "sku")).MustVisible() {
		t.Fatal("line 4: excluding did not swap the inputs")
	}
	rv.fill(line(3, "reason"), "sample, not stocked")
	rv.clickNav(`[data-testid=lines-submit]`)

	// Screen 4: review. Previews show the unit costs approval would record.
	if rv.path() != "/documents/1/verify/review" {
		t.Fatalf("lines not saved, or not continued to review (%s): %q", rv.path(), rv.text(`[data-testid=approval-error]`))
	}
	if got := strings.Join(rv.texts(`[data-testid=preview-unit-cost]`), " "); got != "8.6900 5.0000 1.0000 —" {
		t.Fatalf("unit cost previews %q", got)
	}
	if !strings.Contains(rv.text(`[data-testid=review-supplier]`), "Example Alloy Parts") {
		t.Fatal("review does not show the chosen supplier")
	}
	if rv.has(`[data-testid=blocking]`) || rv.has(`[data-testid=approve]`) || !rv.has(`[data-testid=needs-approver]`) {
		t.Fatal("resolved draft: want ready, and no save button for a reviewer")
	}
	rv.clickNav(`[data-testid=back]`)
	if rv.path() != "/documents/1/verify/content" {
		t.Fatalf("back from review went to %s", rv.path())
	}

	ap := open(t, app, harness.Approver)
	ap.goTo("/documents/1/verify/review")
	ap.clickNav(`[data-testid=approve]`)
	if !ap.has(`[data-testid=invoice-approved]`) {
		t.Fatalf("not approved: %q", ap.text(`[data-testid=approval-error]`))
	}
	units := ap.texts(`[data-testid=cost-record] [data-testid=unit-cost]`)
	if strings.Join(units, " ") != "8.6900 5.0000 1.0000" {
		t.Fatalf("unit costs %v", units)
	}
	ap.clickNav(`[data-testid=invoice-supplier]`)
	if n := len(ap.texts(`[data-testid=relationship][data-open=true]`)); n != 3 {
		t.Fatalf("open relationships = %d, want 3", n)
	}
	if !strings.Contains(ap.text(`[data-testid=aliases]`), "Example Alloy Parts Co., Ltd.") {
		t.Fatal("printed name not recorded as an alias")
	}
}

// TestBrowser_ViewerCannotWrite: write entry points are hidden and refused.
func TestBrowser_ViewerCannotWrite(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	u := open(t, e.StartApp(), harness.Viewer)
	u.goTo("/skus")
	if u.has(`[data-testid=new-sku]`) {
		t.Fatal("viewer sees the reserve entry point")
	}
	u.goTo("/skus/new")
	if m := u.text(`[data-testid=error-message]`); !strings.Contains(m, "role does not allow") {
		t.Fatalf("viewer reached the form: %q", m)
	}
	u.goTo("/suppliers")
	if u.has(`[data-testid=new-supplier]`) {
		t.Fatal("viewer sees the create-supplier entry point")
	}
}

// TestBrowser_SingleOperatorMode: the deployed default — open the app with
// no sign-in, see who writes are attributed to, and create a supplier.
func TestBrowser_SingleOperatorMode(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartSingleOperatorApp()
	inc := browser.MustIncognito()
	defer func() { _ = inc.Close() }()
	u := &ui{t: t, app: app}
	u.base = inc.MustPage("").WithPanic(func(v interface{}) { u.capture(); t.Fatalf("browser: %v", v) })
	u.goTo("/catalog")
	if got := u.text(`[data-testid=operator]`); !strings.Contains(got, harness.SoleOperator) {
		t.Fatalf("operator shown as %q", got)
	}
	if u.has(`input[name=password]`) || strings.Contains(u.text("header"), "Sign out") {
		t.Fatal("no sign-in UI expected")
	}
	u.goTo("/suppliers/new")
	u.fill(`[data-testid=supplier-name]`, "Solo Supplies")
	u.clickNav(`[data-testid=supplier-submit]`)
	u.reload()
	if u.text(`[data-testid=supplier-title]`) != "Solo Supplies" {
		t.Fatal("supplier not created")
	}
	var actor string
	_ = e.Pool.QueryRow(context.Background(), `SELECT actor FROM audit_events WHERE action='supplier.create'`).Scan(&actor)
	if actor != harness.SoleOperator {
		t.Fatalf("audit actor %q", actor)
	}
}
