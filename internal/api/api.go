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
)

// Prefix is where the API is served; the spec's server URL.
const Prefix = "/api/v1"

// Server holds the API's dependencies.
type Server struct {
	Now func() time.Time
	Log *slog.Logger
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
