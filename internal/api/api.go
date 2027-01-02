// Package api is Product Portfolio's JSON API under /api/v1 (ADR 0012).
// api/openapi.yaml is the source of truth; the types and the per-operation
// wrappers in api.gen.go are generated from it. Handlers here only decode,
// call the domain, map errors to problems and encode: business rules stay in
// the domain packages, shared with the HTML pages.
//
// The API does not route requests itself. Routes lists every operation with
// the permission and workflow it needs, and internal/web serves them through
// its route table, so the host check, sign-in, permission and CSRF
// middleware are the same as the pages'. TestAPI_SpecMatchesRoutes checks
// this list against the spec.
package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/costs"
	"github.com/hegarty/shop_product_portfolio/internal/reservations"
	"github.com/hegarty/shop_product_portfolio/internal/sales"
	"github.com/hegarty/shop_product_portfolio/internal/suppliers"
)

// Prefix is where the API is served; the spec's server URL.
const Prefix = "/api/v1"

// Server holds the API's dependencies.
type Server struct {
	Now       func() time.Time
	Log       *slog.Logger
	Catalog   *catalog.Reader
	Costs     *costs.Store
	Suppliers *suppliers.Store
	// Finance serves cost fields and filters to finance:read
	// (FINANCE_ENABLED, ADR 0009/0010); Costs must then be set.
	Finance bool
	// StockLocation (STOCK_LOCATION) is the location item stock covers; ""
	// for all.
	StockLocation string
	// Sales reads shop_ingestor's orders, read-only (ADR 0011); nil means
	// no sales source.
	Sales *sales.Reader
	// Reservations is SKU reservation workflow 1's store.
	Reservations *reservations.Store
	// ExtractionModels are the models a document can be extracted with,
	// the default first (EXTRACTION_MODELS).
	ExtractionModels []string
	// StaleAfter marks the catalog stale when the last successful sync is
	// older than this (default 2 h).
	StaleAfter time.Duration
}

// finance reports whether the session sees costs.
func (s *Server) finance(sess *auth.Session) bool {
	return s.Finance && s.Costs != nil && sess.Operator.Can(auth.FinanceRead)
}

// Route is one API operation.
type Route struct {
	Method, Pattern string
	Perm            auth.Permission
	// Workflow is the operator workflow a write is (AllowedOperatorWrites);
	// "" for a read.
	Workflow string
	Handle   func(w http.ResponseWriter, r *http.Request, sess *auth.Session)
}

// Routes is every operation in api/openapi.yaml.
func (s *Server) Routes() []Route {
	h := s.handler()
	return []Route{
		{Method: "GET", Pattern: Prefix + "/session", Perm: auth.CatalogRead, Handle: with(h.GetSession)},
		{Method: "GET", Pattern: Prefix + "/products", Perm: auth.CatalogRead, Handle: with(h.ListProducts)},
		{Method: "GET", Pattern: Prefix + "/products/{id}", Perm: auth.CatalogRead, Handle: with(h.GetProduct)},
		{Method: "GET", Pattern: Prefix + "/inventory-items/{id}", Perm: auth.CatalogRead, Handle: with(h.GetInventoryItem)},
		{Method: "GET", Pattern: Prefix + "/inventory-items/{id}/history", Perm: auth.CatalogRead, Handle: with(h.GetInventoryHistory)},
		{Method: "GET", Pattern: Prefix + "/sync-status", Perm: auth.CatalogRead, Handle: with(h.GetSyncStatus)},
		{Method: "GET", Pattern: Prefix + "/items", Perm: auth.CatalogRead, Handle: with(h.ListItems)},
		{Method: "GET", Pattern: Prefix + "/items/{key}", Perm: auth.CatalogRead, Handle: with(h.GetItem)},
		{Method: "GET", Pattern: Prefix + "/items/{key}/sales", Perm: auth.CatalogRead, Handle: with(h.GetItemSales)},
		{Method: "GET", Pattern: Prefix + "/sku-guideline", Perm: auth.CatalogRead, Handle: with(h.GetSKUGuideline)},
		{Method: "GET", Pattern: Prefix + "/sku-reservations", Perm: auth.CatalogRead, Handle: with(h.ListSKUReservations)},
		{Method: "GET", Pattern: Prefix + "/sku-reservations/{id}", Perm: auth.CatalogRead, Handle: with(h.GetSKUReservation)},
		{Method: "GET", Pattern: Prefix + "/suppliers", Perm: auth.CatalogRead, Handle: with(h.ListSuppliers)},
		{Method: "GET", Pattern: Prefix + "/suppliers/{id}", Perm: auth.CatalogRead, Handle: with(h.GetSupplier)},
		{Method: "GET", Pattern: Prefix + "/suppliers/{id}/items", Perm: auth.CatalogRead, Handle: with(h.ListSupplierItems)},
		{Method: "GET", Pattern: Prefix + "/suppliers/{id}/aliases", Perm: auth.CatalogRead, Handle: with(h.ListSupplierAliases)},
		{Method: "GET", Pattern: Prefix + "/suppliers/{id}/relationships", Perm: auth.CatalogRead, Handle: with(h.ListSupplierRelationships)},
		{Method: "GET", Pattern: Prefix + "/suppliers/{id}/invoices", Perm: auth.FinanceRead, Handle: with(h.ListSupplierInvoices)},
		{Method: "GET", Pattern: Prefix + "/extraction-models", Perm: auth.CatalogRead, Handle: with(h.ListExtractionModels)},
	}
}

// handler is the generated wrapper over the strict handlers: it binds the
// request to the operation's types and writes the typed response. Request
// and response errors become problems.
func (s *Server) handler() *ServerInterfaceWrapper {
	strict := NewStrictHandlerWithOptions(handlers{s}, nil, StrictHTTPServerOptions{
		RequestErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			WriteProblem(w, r, http.StatusBadRequest, "bad_request", err.Error())
		},
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			s.WriteError(w, r, err)
		},
	})
	return &ServerInterfaceWrapper{Handler: strict, ErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
		WriteProblem(w, r, http.StatusBadRequest, "bad_request", err.Error())
	}}
}

// with passes the session to the generated handler through the context.
func with(h http.HandlerFunc) func(http.ResponseWriter, *http.Request, *auth.Session) {
	return func(w http.ResponseWriter, r *http.Request, sess *auth.Session) {
		h(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, sess)))
	}
}

type sessionKey struct{}

// session is the request's session; the route table guarantees one.
func session(ctx context.Context) *auth.Session {
	s, _ := ctx.Value(sessionKey{}).(*auth.Session)
	if s == nil {
		return &auth.Session{}
	}
	return s
}

// handlers implements StrictServerInterface.
type handlers struct{ s *Server }

var _ StrictServerInterface = handlers{}
