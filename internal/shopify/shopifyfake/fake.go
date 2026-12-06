// Package shopifyfake is a controlled, synthetic stand-in for Shopify's
// GraphQL Admin API and token endpoint. It serves only the documents the
// adapter declares (shopify.Queries) from mutable in-memory state, records
// every request, and records a violation for any request that is not a
// read-only query — the acceptance suite fails on any violation.
package shopifyfake

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/shopify"
)

// Token is the fake's access token.
const Token = "fake-shopify-token" //nolint:gosec // synthetic token accepted only by this in-process fake

// Server is a running fake.
type Server struct {
	*httptest.Server

	mu         sync.Mutex
	state      catalog.Snapshot
	requests   []string
	violations []string
	// GrantedScopes is what the token endpoint reports.
	GrantedScopes string
	// FailNext makes the next N GraphQL requests return HTTP 500.
	FailNext int
}

// New starts a fake serving a deep copy of state.
func New(state catalog.Snapshot) *Server {
	s := &Server{state: clone(state), GrantedScopes: "read_products,read_inventory,read_locations"}
	mux := http.NewServeMux()
	mux.HandleFunc("/admin/oauth/access_token", s.token)
	mux.HandleFunc("/admin/api/"+shopify.APIVersion+"/graphql.json", s.graphql)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.violations = append(s.violations, "unexpected path "+r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		http.NotFound(w, r)
	})
	s.Server = httptest.NewServer(mux)
	return s
}

// GraphQLURL is the endpoint to give shopify.NewWithEndpoint.
func (s *Server) GraphQLURL() string {
	return s.URL + "/admin/api/" + shopify.APIVersion + "/graphql.json"
}

// TokenURL is the client-credentials endpoint.
func (s *Server) TokenURL() string { return s.URL + "/admin/oauth/access_token" }

// Violations lists every non-read-only or unexpected request seen.
func (s *Server) Violations() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.violations...)
}

// Requests returns every GraphQL document received.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

// Update mutates the fake's state (simulating an operator editing Shopify).
func (s *Server) Update(fn func(*catalog.Snapshot)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.state)
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	_ = r.ParseForm()
	if r.Form.Get("grant_type") != "client_credentials" || r.Form.Get("client_id") == "" || r.Form.Get("client_secret") == "" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_request"}`)
		return
	}
	s.mu.Lock()
	scopes := s.GrantedScopes
	s.mu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": Token, "scope": scopes, "expires_in": 86399})
}

func (s *Server) graphql(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var req struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	_ = json.Unmarshal(raw, &req)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req.Query)
	if r.Method != http.MethodPost || r.Header.Get("X-Shopify-Access-Token") != Token {
		s.violations = append(s.violations, "unauthenticated or non-POST request")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !shopify.IsReadOnly(req.Query) {
		s.violations = append(s.violations, "non-read-only document: "+req.Query)
		http.Error(w, "mutations are not allowed", http.StatusBadRequest)
		return
	}
	if s.FailNext > 0 {
		s.FailNext--
		http.Error(w, "transient", http.StatusInternalServerError)
		return
	}
	after := -1
	if a, ok := req.Variables["after"].(string); ok {
		after, _ = strconv.Atoi(a)
	}
	var data any
	switch req.Query {
	case shopify.QueryShop:
		data = map[string]any{"shop": map[string]any{"currencyCode": s.state.ShopCurrency}}
	case shopify.QueryLocations:
		nodes := make([]any, 0, len(s.state.Locations))
		for _, l := range s.state.Locations {
			nodes = append(nodes, map[string]any{"id": l.ID, "name": l.Name, "isActive": l.IsActive})
		}
		data = map[string]any{"locations": pageOf(nodes, after, 100)}
	case shopify.QueryProducts:
		nodes := make([]any, 0, len(s.state.Products))
		for _, p := range s.state.Products {
			nodes = append(nodes, map[string]any{"id": p.ID, "handle": p.Handle, "title": p.Title, "vendor": p.Vendor, "productType": p.ProductType, "status": p.Status})
		}
		data = map[string]any{"products": pageOf(nodes, after, 50)}
	case shopify.QueryVariants:
		var nodes []any
		for _, p := range s.state.Products {
			for _, v := range p.Variants {
				nodes = append(nodes, variantJSON(p.ID, v))
			}
		}
		data = map[string]any{"productVariants": pageOf(nodes, after, 10)}
	default:
		s.violations = append(s.violations, "undeclared document: "+req.Query)
		http.Error(w, "unknown document", http.StatusBadRequest)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func pageOf(nodes []any, after, size int) map[string]any {
	start := after + 1
	if start > len(nodes) {
		start = len(nodes)
	}
	end := start + size
	if end > len(nodes) {
		end = len(nodes)
	}
	pi := map[string]any{"hasNextPage": end < len(nodes), "endCursor": nil}
	if end > start {
		pi["endCursor"] = strconv.Itoa(end - 1)
	}
	return map[string]any{"nodes": nodes[start:end], "pageInfo": pi}
}

func variantJSON(productID string, v catalog.Variant) map[string]any {
	var sku any = ""
	if v.SKU != nil {
		sku = *v.SKU
	}
	opts := v.Options
	if opts == nil {
		opts = []catalog.Option{}
	}
	var cost any
	if c := v.InventoryItem.UnitCost; c != nil {
		cost = map[string]any{"amount": c.Amount, "currencyCode": c.Currency}
	}
	levels := []any{}
	for _, l := range v.InventoryItem.Levels {
		qs := []any{}
		if l.Available != nil {
			qs = append(qs, map[string]any{"name": "available", "quantity": *l.Available})
		}
		if l.OnHand != nil {
			qs = append(qs, map[string]any{"name": "on_hand", "quantity": *l.OnHand})
		}
		var upd any
		if l.UpdatedAt != nil {
			upd = l.UpdatedAt.UTC().Format(time.RFC3339)
		}
		levels = append(levels, map[string]any{"location": map[string]any{"id": l.LocationID}, "updatedAt": upd, "quantities": qs})
	}
	var price any
	if v.Price != "" {
		price = v.Price
	}
	return map[string]any{
		"id": v.ID, "title": v.Title, "position": v.Position, "sku": sku, "price": price,
		"product":         map[string]any{"id": productID},
		"selectedOptions": opts,
		"inventoryItem": map[string]any{
			"id": v.InventoryItem.ID, "tracked": v.InventoryItem.Tracked, "unitCost": cost,
			"inventoryLevels": map[string]any{"nodes": levels, "pageInfo": map[string]any{"hasNextPage": false}},
		},
	}
}

func clone(s catalog.Snapshot) catalog.Snapshot {
	b, err := json.Marshal(s)
	if err != nil {
		panic(fmt.Sprintf("shopifyfake: clone: %v", err))
	}
	var out catalog.Snapshot
	if err := json.Unmarshal(b, &out); err != nil {
		panic(fmt.Sprintf("shopifyfake: clone: %v", err))
	}
	return out
}

// FindVariant returns a pointer into state for the variant with sku (exact).
func FindVariant(s *catalog.Snapshot, sku string) *catalog.Variant {
	for pi := range s.Products {
		for vi := range s.Products[pi].Variants {
			v := &s.Products[pi].Variants[vi]
			if v.SKU != nil && *v.SKU == sku {
				return v
			}
		}
	}
	return nil
}

// FindProduct returns a pointer into state for the product with id.
func FindProduct(s *catalog.Snapshot, id string) *catalog.Product {
	for pi := range s.Products {
		if s.Products[pi].ID == id {
			return &s.Products[pi]
		}
	}
	return nil
}
