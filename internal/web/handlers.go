package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/costs"
	"github.com/hegarty/shop_product_portfolio/internal/economics"
	"github.com/hegarty/shop_product_portfolio/internal/reservations"
	"github.com/hegarty/shop_product_portfolio/internal/skuguide"
	"github.com/hegarty/shop_product_portfolio/internal/suppliers"
)

func pageParam(r *http.Request) int {
	p, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || p < 1 {
		return 1
	}
	return p
}

type pager struct {
	Page, Pages, Total int
	Base               string
	Sep                string // "?" or "&": how ?page= joins Base
}

func newPager(page, total, size int, base string) pager {
	pages := (total + size - 1) / size
	if pages < 1 {
		pages = 1
	}
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	return pager{Page: page, Pages: pages, Total: total, Base: base, Sep: sep}
}

// ---- catalog ----

func (s *Server) catalogList(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	page := pageParam(r)
	var f catalog.ProductFilter
	base := "/catalog"
	fin := s.FinanceEnabled && sess.Operator.Can(auth.FinanceRead)
	if fin {
		// Filters (ADR 0010) need cost visibility: they reveal costs.
		q := r.URL.Query()
		f.MissingCost = q.Get("cost") == "missing"
		f.SupplierID, _ = strconv.ParseInt(q.Get("supplier"), 10, 64)
		if f.MissingCost || f.SupplierID > 0 {
			base = fmt.Sprintf("/catalog?cost=%s&supplier=%d", url.QueryEscape(q.Get("cost")), f.SupplierID)
		}
	}
	rows, total, err := s.Catalog.ListProductsFiltered(r.Context(), f, page, s.PageSize)
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	data := map[string]any{"Products": rows, "Pager": newPager(page, total, s.PageSize, base), "Finance": fin, "Filter": f}
	if fin {
		if data["SupplierOptions"], err = s.Suppliers.List(r.Context()); err != nil {
			s.internal(w, r, sess, err)
			return
		}
	}
	s.render(w, r, sess, http.StatusOK, "catalog", data)
}

type variantView struct {
	catalog.VariantDetail
	Margin      economics.Margin
	KitCost     economics.KitCost
	Suppliers   []suppliers.Supplier
	HasBOM      bool
	CostSource  string
	CostStatus  string // economics.Source*
	MarginLabel string
}

func marginLabel(m economics.Margin) string {
	switch m.Status {
	case economics.OK:
		return fmt.Sprintf("%s %s (%s%%)", m.GrossProfit, m.Currency, m.MarginPct)
	case economics.MissingCost:
		return "no cost — no trusted cost source for this item"
	case economics.MissingPrice:
		return "no price"
	case economics.CurrencyMismatch:
		return "not calculated — cost and price are in different currencies"
	case economics.ZeroPrice:
		return "price is zero"
	}
	return string(m.Status)
}

func (s *Server) productDetail(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id, ok := toGID("Product", r.PathValue("id"))
	if !ok {
		s.fail(w, r, sess, http.StatusNotFound, "No such product.")
		return
	}
	p, err := s.Catalog.GetProduct(r.Context(), id)
	if errors.Is(err, catalog.ErrNotFound) {
		s.fail(w, r, sess, http.StatusNotFound, "No such product.")
		return
	}
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	sync, err := s.Catalog.Sync(r.Context())
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	// Cost precedence (ADR 0010, B3/B4) for every variant and kit component.
	var ids []string
	for _, v := range p.Variants {
		ids = append(ids, v.InventoryItemID)
		for _, c := range v.Components {
			if c.InventoryItemID != "" {
				ids = append(ids, c.InventoryItemID)
			}
		}
	}
	approved, err := s.approvedCosts(r.Context(), ids)
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	recOf := func(id string) *costs.CostRecord {
		if c, ok := approved[id]; ok {
			return &c
		}
		return nil
	}
	var views []variantView
	for _, v := range p.Variants {
		vv := variantView{VariantDetail: v, HasBOM: len(v.Components) > 0}
		unit, label := pickCost(recOf(v.InventoryItemID), economics.Amount{Value: v.Cost, Currency: v.CostCur})
		vv.CostStatus = unit.Source
		vv.Margin, err = economics.UnitMargin(economics.Amount{Value: v.Price, Currency: v.PriceCur}, unit.Amount)
		if err != nil {
			s.internal(w, r, sess, err)
			return
		}
		vv.MarginLabel = marginLabel(vv.Margin)
		switch unit.Source {
		case economics.SourceApproved:
			vv.Cost, vv.CostCur, vv.CostSource = display(unit.Value), unit.Currency, label
			if vv.Margin.Status == economics.OK {
				vv.MarginLabel += " — before freight and duty"
			}
		case economics.SourceShopify:
			vv.CostSource = label + "; observed " + when(v.CostObservedAt)
		}
		if vv.HasBOM {
			comps := make([]economics.Component, 0, len(v.Components))
			vv.Components = append([]catalog.ComponentDetail(nil), v.Components...)
			for i, c := range vv.Components {
				cu, _ := pickCost(recOf(c.InventoryItemID), economics.Amount{Value: c.Cost, Currency: c.CostCur})
				comps = append(comps, economics.Component{SKU: c.ComponentSKU, Quantity: c.Quantity, Cost: cu.Amount, Resolved: c.InventoryItemID != ""})
				vv.Components[i].Cost, vv.Components[i].CostCur = cu.Value, cu.Currency
				if cu.Source == economics.SourceApproved {
					vv.Components[i].Cost = display(cu.Value)
				}
			}
			if vv.KitCost, err = economics.SumKit(comps, true); err != nil {
				s.internal(w, r, sess, err)
				return
			}
		}
		if vv.Suppliers, err = s.Suppliers.ForItem(r.Context(), v.InventoryItemID); err != nil {
			s.internal(w, r, sess, err)
			return
		}
		views = append(views, vv)
	}
	s.render(w, r, sess, http.StatusOK, "product", map[string]any{"Product": p, "Variants": views, "CompositionFeed": sync.CompositionStatus == "available"})
}

func (s *Server) itemDetail(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id, ok := toGID("InventoryItem", r.PathValue("id"))
	if !ok {
		s.fail(w, r, sess, http.StatusNotFound, "No such inventory item.")
		return
	}
	item, err := s.Catalog.Item(r.Context(), id)
	if errors.Is(err, catalog.ErrNotFound) {
		s.fail(w, r, sess, http.StatusNotFound, "No such inventory item.")
		return
	}
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	states, hist, err := s.Catalog.Inventory(r.Context(), id)
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	sups, err := s.Suppliers.ForItem(r.Context(), id)
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	data := map[string]any{"Item": item, "States": states, "History": hist, "Suppliers": sups}
	if err := s.itemFinancials(r, sess, id, data); err != nil {
		s.internal(w, r, sess, err)
		return
	}
	s.render(w, r, sess, http.StatusOK, "item", data)
}

// ---- workflow 1: SKU reservation ----

func (s *Server) skuList(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	list, err := s.Reservations.List(r.Context(), 200)
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	s.render(w, r, sess, http.StatusOK, "skus", map[string]any{"Reservations": list, "DocURL": skuguide.DocURL})
}

type skuFormData struct {
	Input          skuguide.Input
	OtherModels    string
	ItemText       string
	AttrText       string
	Note           string
	IdempotencyKey string
	Preview        *skuguide.Result
	Conflict       *reservations.Conflict
	Error          string
	Categories     []skuguide.Code
	Models         []skuguide.Code
	Abbreviations  []skuguide.Code
	Decisions      []skuguide.Decision
	Closed         []skuguide.Decision
	DocURL         string
}

func (s *Server) newSKUForm() skuFormData {
	return skuFormData{IdempotencyKey: newKey(), Categories: skuguide.Categories, Models: skuguide.Models,
		Abbreviations: skuguide.Abbreviations, Decisions: skuguide.OpenDecisions, Closed: skuguide.ClosedDecisions, DocURL: skuguide.DocURL}
}

func (s *Server) skuForm(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	s.render(w, r, sess, http.StatusOK, "sku_form", s.newSKUForm())
}

func readSKUForm(r *http.Request, d *skuFormData) {
	f := r.PostForm
	d.Input = skuguide.Input{
		Namespace: f.Get("namespace"), Category: f.Get("category"),
		Models:  append(f["models"], strings.Fields(strings.ReplaceAll(f.Get("other_models"), ",", " "))...),
		Item:    []string{f.Get("item")},
		PackQty: 0, Kit: f.Get("kit") == "on", KitBOMConfirmed: f.Get("kit_bom_confirmed") == "on",
		Attributes: []string{f.Get("attributes")},
	}
	if n, err := strconv.Atoi(strings.TrimSpace(f.Get("pack_qty"))); err == nil {
		d.Input.PackQty = n
	}
	d.OtherModels, d.ItemText, d.AttrText = f.Get("other_models"), f.Get("item"), f.Get("attributes")
	d.Note = strings.TrimSpace(f.Get("note"))
	d.IdempotencyKey = f.Get("idempotency_key")
	if d.IdempotencyKey == "" {
		d.IdempotencyKey = newKey()
	}
}

func (s *Server) skuPreview(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	d := s.newSKUForm()
	readSKUForm(r, &d)
	res, conflict, err := s.Reservations.Preview(r.Context(), d.Input)
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	d.Input, d.Preview, d.Conflict = res.Input, &res, conflict
	s.render(w, r, sess, http.StatusOK, "sku_form", d)
}

func (s *Server) skuReserve(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	d := s.newSKUForm()
	readSKUForm(r, &d)
	res, created, err := s.Reservations.Reserve(r.Context(), reservations.Request{Input: d.Input, Note: d.Note, IdempotencyKey: d.IdempotencyKey, Actor: sess.Operator.ID})
	if err == nil {
		s.Log.Info("sku reserved", "operator", sess.Operator.ID, "reservation", res.ID, "created", created)
		q := "?created=1"
		if !created {
			q = "?repeat=1"
		}
		http.Redirect(w, r, fmt.Sprintf("/skus/%d%s", res.ID, q), http.StatusSeeOther)
		return
	}
	var c *reservations.Conflict
	switch {
	case errors.As(err, &c):
		d.Conflict = c
	case errors.Is(err, reservations.ErrNotReservable):
		d.Error = "This SKU cannot be reserved yet — see the issues below."
	case errors.Is(err, reservations.ErrIdempotencyMismatch):
		d.Error = err.Error()
		d.IdempotencyKey = newKey()
	default:
		s.internal(w, r, sess, err)
		return
	}
	pr := skuguide.Build(d.Input)
	d.Input, d.Preview = pr.Input, &pr
	s.render(w, r, sess, http.StatusConflict, "sku_form", d)
}

func (s *Server) skuDetail(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, r, sess, http.StatusNotFound, "No such reservation.")
		return
	}
	res, err := s.Reservations.Get(r.Context(), id)
	if err != nil {
		s.fail(w, r, sess, http.StatusNotFound, "No such reservation.")
		return
	}
	s.render(w, r, sess, http.StatusOK, "sku", map[string]any{"R": res, "Created": r.URL.Query().Get("created") == "1",
		"Repeat": r.URL.Query().Get("repeat") == "1", "DocURL": skuguide.DocURL})
}

// ---- workflow 2: suppliers ----

func (s *Server) supplierList(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	list, err := s.Suppliers.List(r.Context())
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	s.render(w, r, sess, http.StatusOK, "suppliers", map[string]any{"Suppliers": list})
}

func (s *Server) supplierForm(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	s.render(w, r, sess, http.StatusOK, "supplier_form", map[string]any{"IdempotencyKey": newKey()})
}

func (s *Server) supplierCreate(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	f := r.PostForm
	sup, created, err := s.Suppliers.Create(r.Context(), suppliers.CreateRequest{Name: f.Get("name"), ContactEmail: f.Get("contact_email"),
		Notes: f.Get("notes"), IdempotencyKey: f.Get("idempotency_key"), Actor: sess.Operator.ID})
	if err == nil {
		s.Log.Info("supplier created", "operator", sess.Operator.ID, "supplier", sup.ID, "created", created)
		http.Redirect(w, r, fmt.Sprintf("/suppliers/%d?created=%t", sup.ID, created), http.StatusSeeOther)
		return
	}
	data := map[string]any{"IdempotencyKey": f.Get("idempotency_key"), "Name": f.Get("name"), "ContactEmail": f.Get("contact_email"), "Notes": f.Get("notes")}
	switch {
	case errors.Is(err, suppliers.ErrInvalid), errors.Is(err, suppliers.ErrDuplicateName):
		data["Error"] = err.Error()
	case errors.Is(err, suppliers.ErrIdempotencyMismatch):
		data["Error"], data["IdempotencyKey"] = err.Error(), newKey()
	default:
		if strings.Contains(err.Error(), "idempotency key") {
			data["Error"], data["IdempotencyKey"] = "This form has expired. Submit it again.", newKey()
			break
		}
		s.internal(w, r, sess, err)
		return
	}
	s.render(w, r, sess, http.StatusUnprocessableEntity, "supplier_form", data)
}

func (s *Server) supplierDetail(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, r, sess, http.StatusNotFound, "No such supplier.")
		return
	}
	sup, err := s.Suppliers.Get(r.Context(), id)
	if errors.Is(err, suppliers.ErrNotFound) {
		s.fail(w, r, sess, http.StatusNotFound, "No such supplier.")
		return
	}
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	items, err := s.Suppliers.Items(r.Context(), id)
	if err != nil {
		s.internal(w, r, sess, err)
		return
	}
	linked := map[string]bool{}
	for _, it := range items {
		linked[it.InventoryItemID] = true
	}
	data := map[string]any{"Supplier": sup, "Items": items, "Linked": linked, "CanWrite": sess.Operator.Can(auth.SupplierWrite)}
	if sess.Operator.Can(auth.SupplierWrite) {
		page := pageParam(r)
		picker, total, err := s.Catalog.ListItems(r.Context(), page, s.PageSize)
		if err != nil {
			s.internal(w, r, sess, err)
			return
		}
		data["Picker"], data["Pager"] = picker, newPager(page, total, s.PageSize, fmt.Sprintf("/suppliers/%d", id))
	}
	q := r.URL.Query()
	data["Created"], data["Attached"], data["Already"], data["Error"] = q.Get("created") == "true", q.Get("attached"), q.Get("already"), q.Get("error")
	data["Notice"] = q.Get("notice")
	if s.FinanceEnabled {
		// ADR 0010: aliases, relationships over time, approved invoices.
		if data["Aliases"], err = s.Suppliers.Aliases(r.Context(), id); err != nil {
			s.internal(w, r, sess, err)
			return
		}
		if data["Relationships"], err = s.Suppliers.Relationships(r.Context(), id); err != nil {
			s.internal(w, r, sess, err)
			return
		}
		if sess.Operator.Can(auth.FinanceRead) {
			if data["Invoices"], err = s.Costs.SupplierInvoices(r.Context(), id); err != nil {
				s.internal(w, r, sess, err)
				return
			}
		}
		data["Finance"] = true
	}
	s.render(w, r, sess, http.StatusOK, "supplier", data)
}

func (s *Server) supplierAttach(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, r, sess, http.StatusNotFound, "No such supplier.")
		return
	}
	var ids []string
	for _, n := range r.PostForm["item"] {
		g, ok := toGID("InventoryItem", n)
		if !ok {
			s.fail(w, r, sess, http.StatusBadRequest, "Invalid inventory item.")
			return
		}
		ids = append(ids, g)
	}
	page, _ := strconv.Atoi(r.PostFormValue("page"))
	if page < 1 {
		page = 1
	}
	back := fmt.Sprintf("/suppliers/%d?page=%d", id, page) // built only from integers: same-site
	attached, already, err := s.Suppliers.Attach(r.Context(), id, ids, sess.Operator.ID)
	switch {
	case err == nil:
		s.Log.Info("supplier items attached", "operator", sess.Operator.ID, "supplier", id, "attached", len(attached), "already", len(already))
		http.Redirect(w, r, fmt.Sprintf("%s&attached=%d&already=%d", back, len(attached), len(already)), http.StatusSeeOther) //nolint:gosec // back is "/suppliers/<int>?page=<int>"
	case errors.Is(err, suppliers.ErrNotFound):
		s.fail(w, r, sess, http.StatusNotFound, "No such supplier.")
	case errors.Is(err, suppliers.ErrInvalid), errors.Is(err, suppliers.ErrUnknownItems):
		http.Redirect(w, r, back+"&error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
	default:
		s.internal(w, r, sess, err)
	}
}
