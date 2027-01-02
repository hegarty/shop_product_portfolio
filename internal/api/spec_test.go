package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers/legacy"
	"github.com/oapi-codegen/oapi-codegen/v2/pkg/codegen"
	"github.com/oapi-codegen/oapi-codegen/v2/pkg/util"
	"go.yaml.in/yaml/v4"

	"github.com/hegarty/shop_product_portfolio/internal/api"
	"github.com/hegarty/shop_product_portfolio/internal/auth"
)

const specPath = "../../api/openapi.yaml"

func init() {
	openapi3filter.RegisterBodyDecoder("application/problem+json", openapi3filter.JSONBodyDecoder)
}

func loadSpec(t *testing.T) *openapi3.T {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromFile(specPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		t.Fatalf("api/openapi.yaml is not a valid OpenAPI document: %v", err)
	}
	return doc
}

// operations lists the spec's operations as "METHOD /api/v1/path".
func operations(doc *openapi3.T) map[string]*openapi3.Operation {
	out := map[string]*openapi3.Operation{}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			out[method+" "+api.Prefix+path] = op
		}
	}
	return out
}

func ext(op *openapi3.Operation, name string) string {
	s, _ := op.Extensions[name].(string)
	return s
}

// TestAPI_SpecMatchesRoutes (ADR 0012): every operation in the spec is a
// route and every route is in the spec, with the same method, path,
// permission (x-permission) and workflow (x-workflow).
func TestAPI_SpecMatchesRoutes(t *testing.T) {
	doc := loadSpec(t)
	if len(doc.Servers) != 1 || doc.Servers[0].URL != api.Prefix {
		t.Errorf("servers = %v, want one at %s", doc.Servers, api.Prefix)
	}
	ops := operations(doc)
	routes := map[string]api.Route{}
	for _, rt := range (&api.Server{}).Routes() {
		key := rt.Method + " " + rt.Pattern
		if _, dup := routes[key]; dup {
			t.Errorf("route %s is listed twice", key)
		}
		routes[key] = rt
		op, ok := ops[key]
		if !ok {
			t.Errorf("route %s is not in api/openapi.yaml", key)
			continue
		}
		if got := ext(op, "x-permission"); got != string(rt.Perm) {
			t.Errorf("%s: spec x-permission %q, route requires %q", key, got, rt.Perm)
		}
		if got := ext(op, "x-workflow"); got != rt.Workflow {
			t.Errorf("%s: spec x-workflow %q, route workflow %q", key, got, rt.Workflow)
		}
	}
	for key := range ops {
		if _, ok := routes[key]; !ok {
			t.Errorf("spec operation %s has no route", key)
		}
	}
}

// TestAPI_SpecLint (ADR 0012): no JSON numbers anywhere (money and
// quantities are decimal strings; counts are integers); every operation
// names a known permission and has an operationId; a write names its
// workflow, and a read names none.
func TestAPI_SpecLint(t *testing.T) {
	doc := loadSpec(t)
	raw, err := doc.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	walk(tree, "", func(path string, typ any) {
		if typ == "number" || (isList(typ) && slices.Contains(typ.([]any), any("number"))) {
			t.Errorf("%s: type number; use the Decimal string (money, quantities) or integer (counts)", path)
		}
	})
	known := map[string]bool{}
	for _, ps := range auth.Roles {
		for _, p := range ps {
			known[string(p)] = true
		}
	}
	for key, op := range operations(doc) {
		if !known[ext(op, "x-permission")] {
			t.Errorf("%s: x-permission %q is not a permission", key, ext(op, "x-permission"))
		}
		if op.OperationID == "" {
			t.Errorf("%s has no operationId", key)
		}
		write := !strings.HasPrefix(key, "GET ")
		if wf := ext(op, "x-workflow"); write && wf == "" {
			t.Errorf("%s writes but names no x-workflow", key)
		} else if !write && wf != "" {
			t.Errorf("%s is a read but names x-workflow %q", key, wf)
		}
	}
}

func isList(v any) bool { _, ok := v.([]any); return ok }

// walk calls f with every "type" value in the document.
func walk(v any, path string, f func(path string, typ any)) {
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			if k == "type" {
				f(path, c)
			}
			walk(c, path+"/"+k, f)
		}
	case []any:
		for _, c := range x {
			walk(c, path+"/[]", f)
		}
	}
}

// TestAPI_GeneratedCodeIsCurrent: api.gen.go is what oapi-codegen makes of
// api/openapi.yaml with internal/api/oapi-codegen.yaml (run
// `go generate ./internal/api` after changing the spec).
func TestAPI_GeneratedCodeIsCurrent(t *testing.T) {
	b, err := os.ReadFile("oapi-codegen.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		codegen.Configuration `yaml:",inline"`
		Output                string `yaml:"output"`
	}
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	opts := cfg.UpdateDefaults()
	if err := opts.Validate(); err != nil {
		t.Fatal(err)
	}
	swagger, err := util.LoadSwaggerWithOverlay(specPath, util.LoadSwaggerWithOverlayOpts{Strict: true})
	if err != nil {
		t.Fatal(err)
	}
	want, err := codegen.Generate(swagger, opts)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(cfg.Output)
	if err != nil {
		t.Fatal(err)
	}
	// Run as a library, the generator names the calling module in its
	// header line; the committed file names oapi-codegen.
	header := regexp.MustCompile(`(?m)^// Code generated by .* DO NOT EDIT\.$`)
	if !strings.Contains(string(got), "// Code generated by github.com/oapi-codegen/oapi-codegen/v2 ") {
		t.Errorf("%s was not generated by oapi-codegen", cfg.Output)
	}
	if header.ReplaceAllString(string(got), "") != header.ReplaceAllString(want, "") {
		t.Fatalf("%s is stale: run `go generate ./internal/api`", cfg.Output)
	}
}

// validate checks a response against the spec (ADR 0012): every API test
// response must match its operation.
func validate(t *testing.T, base string, req *http.Request, res *http.Response, body []byte) {
	t.Helper()
	doc := loadSpec(t)
	doc.Servers = openapi3.Servers{{URL: base + api.Prefix}}
	router, err := legacy.NewRouter(doc)
	if err != nil {
		t.Fatal(err)
	}
	route, params, err := router.FindRoute(req)
	if err != nil {
		if res.StatusCode == http.StatusNotFound { // a path the API does not have: the caller checks the problem
			return
		}
		t.Fatalf("%s %s is not in the spec: %v", req.Method, req.URL.Path, err)
	}
	in := &openapi3filter.RequestValidationInput{Request: req, PathParams: params, Route: route,
		Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc, IncludeResponseStatus: true}}
	out := &openapi3filter.ResponseValidationInput{RequestValidationInput: in, Status: res.StatusCode, Header: res.Header,
		Body: io.NopCloser(bytes.NewReader(body)), Options: in.Options}
	if err := openapi3filter.ValidateResponse(context.Background(), out); err != nil {
		t.Errorf("%s %s → %d does not match the spec: %v\n%s", req.Method, req.URL.Path, res.StatusCode, err, body)
	}
}
