package web

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"html/template"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/extraction"
	"github.com/hegarty/shop_product_portfolio/internal/family"
	"github.com/hegarty/shop_product_portfolio/internal/operators"
	"github.com/hegarty/shop_product_portfolio/internal/skuguide"
)

var pageNames = []string{"login", "error", "catalog", "product", "item", "items", "items_detail", "skus", "sku_form", "sku", "suppliers", "supplier_form", "supplier", "documents", "document_form", "document"}

func (s *Server) parse() error {
	if s.Names == nil {
		s.Names = &operators.Directory{}
	}
	if s.Names.Static == nil {
		s.Names.Static = s.Auth.Names()
	}
	funcs := template.FuncMap{
		// who shows an operator ID as its name, keeping the ID on hover.
		"who": func(id string) template.HTML {
			n := s.Names.Name(id)
			if n == id {
				return template.HTML(template.HTMLEscapeString(id)) //nolint:gosec // G203: escaped above
			}
			return template.HTML(`<span class="who" title="` + template.HTMLEscapeString(id) + `">` + template.HTMLEscapeString(n) + `</span>`) //nolint:gosec // G203: both parts escaped
		},
		"num":    num,
		"sameID": extraction.SameIdentifier,
		"when":   when,
		"skuNS":  skuguide.Namespace,
		"skuDoc": func() string { return skuguide.DocURL },
		"itemOf": func(sku string) string {
			if p, ok := family.Parse(sku); ok {
				return p.Key
			}
			return ""
		},
		"itemName":  family.Name,
		"join":      strings.Join,
		"add":       func(a, b int) int { return a + b },
		"metric":    metricLabel,
		"stateText": stateText,
		"list":      func(v ...string) []string { return v },
		"dict": func(kv ...any) map[string]any {
			m := map[string]any{}
			for i := 0; i+1 < len(kv); i += 2 {
				m[fmt.Sprint(kv[i])] = kv[i+1]
			}
			return m
		},
		"contains": func(list []string, v string) bool {
			for _, x := range list {
				if x == v {
					return true
				}
			}
			return false
		},
	}
	s.pages = map[string]*template.Template{}
	for _, p := range pageNames {
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(templateFS, "templates/layout.html", "templates/"+p+".html")
		if err != nil {
			return fmt.Errorf("web: parse %s: %w", p, err)
		}
		s.pages[p] = t
	}
	return nil
}

var gidRe = regexp.MustCompile(`^gid://shopify/[A-Za-z]+/(\d+)$`)

// num returns the numeric tail of a Shopify GID, used in URLs.
func num(gid string) string {
	if m := gidRe.FindStringSubmatch(gid); m != nil {
		return m[1]
	}
	return ""
}

var digits = regexp.MustCompile(`^\d{1,20}$`)

// toGID rebuilds a GID from a URL segment.
func toGID(kind, n string) (string, bool) {
	if !digits.MatchString(n) {
		return "", false
	}
	return "gid://shopify/" + kind + "/" + n, true
}

func when(t any) string {
	switch v := t.(type) {
	case time.Time:
		if v.IsZero() {
			return "—"
		}
		return v.UTC().Format("2006-01-02 15:04 UTC")
	case *time.Time:
		if v == nil {
			return "—"
		}
		return v.UTC().Format("2006-01-02 15:04 UTC")
	}
	return "—"
}

func metricLabel(m string) string {
	switch m {
	case "on_hand":
		return "On hand"
	case "available":
		return "Available to promise"
	}
	return m
}

func stateText(st catalog.LevelState) string {
	switch st.State {
	case "reported":
		return fmt.Sprint(st.Quantity)
	case "not_reported":
		return fmt.Sprintf("not reported since %s (last value %d)", when(st.LastConfirmed), st.Quantity)
	}
	return "no data"
}

// layoutData is what every page's chrome needs.
type layoutData struct {
	Title     string
	Session   *auth.Session
	Sync      catalog.SyncStatus
	Stale     bool
	Guideline string
	Page      any
	CSRF      string
	SignIn    bool // operators mode: show sign-out
	Finance   bool // financial-document routes are served
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, sess *auth.Session, status int, page string, data any) {
	ld := layoutData{Session: sess, Page: data, Guideline: skuguide.Version, SignIn: !s.Auth.SingleOperator(), Finance: s.FinanceEnabled}
	if sess != nil {
		ld.CSRF = sess.CSRF
		if st, err := s.Catalog.Sync(r.Context()); err == nil {
			ld.Sync = st
			ld.Stale = st.LastSuccess == nil || s.Now().Sub(*st.LastSuccess) > s.StaleAfter
		} else {
			s.Log.Error("sync status", "error", err)
		}
	}
	var buf bytes.Buffer
	if err := s.pages[page].Execute(&buf, ld); err != nil {
		s.Log.Error("render", "page", page, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, sess *auth.Session, status int, msg string) {
	s.render(w, r, sess, status, "error", map[string]any{"Status": status, "Message": msg})
}

func (s *Server) internal(w http.ResponseWriter, r *http.Request, sess *auth.Session, err error) {
	s.Log.Error("request failed", "path", r.URL.Path, "error", err)
	s.fail(w, r, sess, http.StatusInternalServerError, "Something went wrong. The error was logged.")
}

// newKey is a fresh idempotency key embedded in each write form.
func newKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
