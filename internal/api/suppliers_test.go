package api_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/hegarty/shop_product_portfolio/internal/api"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
	"github.com/hegarty/shop_product_portfolio/internal/reservations"
	"github.com/hegarty/shop_product_portfolio/internal/skuguide"
	"github.com/hegarty/shop_product_portfolio/internal/suppliers"
)

// TestAPI_GuidelineAndReservations (ADR 0012, K4): the guideline is the
// version and tables skuguide applies; reservations page newest first by
// key and carry their input; an unknown one is a 404. Responses match the
// spec.
func TestAPI_GuidelineAndReservations(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	app := e.StartApp()
	viewer := app.Login(t, harness.Viewer)
	get := func(path string) (reply, []byte) { return call(t, viewer.Client, app.URL, "GET", path, nil) }

	res, body := get("/api/v1/sku-guideline")
	g := decode[api.SKUGuideline](t, res, body)
	if g.Version != skuguide.Version || g.DocUrl != skuguide.DocURL || len(g.Categories) != len(skuguide.Categories) ||
		len(g.Models) != len(skuguide.Models) || g.Models[0].Code != skuguide.Models[0].Code || len(g.ClosedDecisions) != len(skuguide.ClosedDecisions) ||
		g.ClosedDecisions[0].Decided == nil || g.OpenDecisions == nil {
		t.Errorf("guideline: %s", body)
	}

	st := app.Server.Reservations
	var want []int64
	for _, attr := range []string{"200", "203", "210"} {
		r, _, err := st.Reserve(context.Background(), reservations.Request{Input: skuguide.Input{Category: "BRK", Models: []string{"UB"}, Item: []string{"RTR"}, Attributes: []string{attr}},
			Note: "note " + attr, IdempotencyKey: attr, Actor: harness.Reserver})
		if err != nil {
			t.Fatal(err)
		}
		want = append([]int64{r.ID}, want...)
	}
	var got []int64
	path := "/api/v1/sku-reservations?limit=2"
	for range 10 {
		res, body := get(path)
		page := decode[api.SKUReservationPage](t, res, body)
		for _, r := range page.Items {
			got = append(got, r.Id)
		}
		if page.NextCursor == nil {
			break
		}
		path = "/api/v1/sku-reservations?limit=2&cursor=" + *page.NextCursor
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("reservations %v, want %v", got, want)
	}
	res, body = get(fmt.Sprintf("/api/v1/sku-reservations/%d", want[0]))
	r := decode[api.SKUReservation](t, res, body)
	if r.Sku != "BRK-UB-RTR-210" || r.Status != api.Reserved || r.Input.Category != "BRK" || r.Input.Attributes[0] != "210" ||
		r.GuidelineVersion != skuguide.Version || r.Note == nil || *r.Note != "note 210" || r.Match != nil || len(r.Conflicts) != 0 {
		t.Errorf("reservation: %s", body)
	}
	res, body = get("/api/v1/sku-reservations/999999")
	problem(t, res, body, http.StatusNotFound, "not_found")
	res, body = get("/api/v1/sku-reservations/x")
	problem(t, res, body, http.StatusBadRequest, "bad_request")
	for p, code := range map[string]string{"/api/v1/sku-reservations?limit=0": "invalid_page", "/api/v1/sku-reservations?cursor=nope": "invalid_cursor"} {
		res, body = get(p)
		problem(t, res, body, http.StatusBadRequest, code)
	}
	res, body = get("/api/v1/no-such-thing")
	problem(t, res, body, http.StatusNotFound, "not_found")
}

// TestAPI_SupplierReads (ADR 0012, K4): suppliers and their items for
// every reader; aliases and relationships where cost intelligence is on;
// invoices only to finance:read (a 403 problem otherwise). An unknown
// supplier is a 404 on every sub-resource.
func TestAPI_SupplierReads(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	inv := approveBracket(t, e)
	app := e.StartApp()
	if _, _, err := app.Server.Suppliers.Create(context.Background(), suppliers.CreateRequest{Name: "Zeta Fasteners", ContactEmail: "orders@example.com",
		IdempotencyKey: "z", Actor: harness.Editor}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := app.Server.Suppliers.Attach(context.Background(), inv.SupplierID, []string{fixtures.ItemKeychn}, harness.Editor); err != nil {
		t.Fatal(err)
	}
	viewer, fin := app.Login(t, harness.Viewer), app.Login(t, harness.FinanceViewer)
	get := func(c *harness.Client, path string) (reply, []byte) {
		return call(t, c.Client, app.URL, "GET", path, nil)
	}
	base := fmt.Sprintf("/api/v1/suppliers/%d", inv.SupplierID)

	res, body := get(viewer, "/api/v1/suppliers")
	list := decode[api.SupplierList](t, res, body)
	if len(list.Items) != 2 || list.Items[0].Name != "Example Alloy Parts" || list.Items[1].Name != "Zeta Fasteners" ||
		list.Items[1].ContactEmail == nil || list.Items[0].ItemCount != 1 {
		t.Errorf("suppliers: %s", body)
	}
	res, body = get(viewer, base)
	if s := decode[api.SupplierRecord](t, res, body); s.Id != inv.SupplierID || s.CreatedBy == "" {
		t.Errorf("supplier: %s", body)
	}
	res, body = get(viewer, base+"/items")
	if items := decode[api.SupplierItemList](t, res, body); len(items.Items) != 1 || items.Items[0].InventoryItemId != num(fixtures.ItemKeychn) ||
		items.Items[0].Sku == nil || items.Items[0].LinkedBy != harness.Editor {
		t.Errorf("supplier items: %s", body)
	}
	res, body = get(viewer, base+"/relationships")
	rels := decode[api.SupplierRelationshipList](t, res, body)
	if len(rels.Items) != 3 || rels.Items[0].EffectiveTo != nil || rels.Items[0].SourceInvoiceId == nil || *rels.Items[0].SourceInvoiceId != inv.ID {
		t.Errorf("relationships: %s", body)
	}
	res, body = get(viewer, base+"/aliases")
	decode[api.SupplierAliasList](t, res, body)

	res, body = get(viewer, base+"/invoices")
	problem(t, res, body, http.StatusForbidden, "forbidden")
	res, body = get(fin, base+"/invoices")
	invs := decode[api.SupplierInvoiceList](t, res, body)
	if len(invs.Items) != 1 || invs.Items[0].Id != inv.ID || invs.Items[0].Number != "FIN-1" || invs.Items[0].Total.Amount == "" ||
		invs.Items[0].Date.String() != "2026-11-03" || invs.Items[0].ApprovedBy != harness.Approver {
		t.Errorf("invoices: %s", body)
	}

	for _, sub := range []string{"", "/items", "/aliases", "/relationships", "/invoices"} {
		res, body = get(fin, "/api/v1/suppliers/999999"+sub)
		problem(t, res, body, http.StatusNotFound, "not_found")
	}

	res, body = get(viewer, "/api/v1/extraction-models")
	if m := decode[api.ExtractionModelList](t, res, body); len(m.Items) != 2 || m.Items[0].Id != "fake-model" || !m.Items[0].Default || m.Items[1].Default {
		t.Errorf("models: %s", body)
	}

	// Without cost intelligence: no aliases, relationships, invoices or models.
	app.Server.API.Finance = false
	for _, sub := range []string{"/aliases", "/relationships", "/invoices"} {
		res, body = get(fin, base+sub)
		problem(t, res, body, http.StatusNotFound, "finance_disabled")
	}
	res, body = get(viewer, "/api/v1/extraction-models")
	if m := decode[api.ExtractionModelList](t, res, body); len(m.Items) != 0 || !strings.Contains(string(body), `"items":[]`) {
		t.Errorf("models without finance: %s", body)
	}
}
