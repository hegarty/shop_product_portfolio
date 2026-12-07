package auth

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func cfg(t *testing.T) Config {
	h, _ := bcrypt.GenerateFromPassword([]byte("a-long-enough-password"), bcrypt.MinCost)
	return Config{
		SessionKey: base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")),
		Operators:  []Operator{{ID: "ana", Name: "Ana", PasswordHash: string(h), Roles: []string{"sku_reserver"}}},
	}
}

func roundTrip(a *Authenticator, o Operator) *http.Request {
	w := httptest.NewRecorder()
	a.IssueCookie(w, o)
	r := httptest.NewRequest("GET", "/", nil)
	for _, c := range w.Result().Cookies() {
		r.AddCookie(c)
	}
	return r
}

func TestAuth_LoginSessionAndRoles(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a, err := New(cfg(t), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Login("ana", "wrong"); ok {
		t.Fatal("wrong password accepted")
	}
	if _, ok := a.Login("nobody", "a-long-enough-password"); ok {
		t.Fatal("unknown operator accepted")
	}
	o, ok := a.Login("ana", "a-long-enough-password")
	if !ok || !o.Can(SKUReserve) || o.Can(SupplierWrite) {
		t.Fatalf("login/roles: %v %+v", ok, o)
	}
	r := roundTrip(a, o)
	s, ok := a.FromRequest(r)
	if !ok || s.Operator.ID != "ana" || !s.ValidCSRF(s.CSRF) || s.ValidCSRF("") || s.ValidCSRF("x") {
		t.Fatalf("session: %v %+v", ok, s)
	}
	c, _ := r.Cookie(CookieName)
	if !c.HttpOnly && c.MaxAge == 0 {
		t.Log("cookie attributes are only visible on the response")
	}

	// Tampering with the payload breaks the signature.
	tampered := httptest.NewRequest("GET", "/", nil)
	enc, sig, _ := strings.Cut(c.Value, ".")
	tampered.AddCookie(&http.Cookie{Name: CookieName, Value: enc + "x." + sig})
	if _, ok := a.FromRequest(tampered); ok {
		t.Fatal("tampered cookie accepted")
	}
	// Expiry is enforced server-side.
	now = now.Add(13 * time.Hour)
	if _, ok := a.FromRequest(r); ok {
		t.Fatal("expired session accepted")
	}
	// Removing an operator revokes their session.
	now = now.Add(-13 * time.Hour)
	b, _ := New(Config{SessionKey: cfg(t).SessionKey, Operators: []Operator{{ID: "bo", PasswordHash: cfg(t).Operators[0].PasswordHash, Roles: []string{"viewer"}}}}, func() time.Time { return now })
	if _, ok := b.FromRequest(r); ok {
		t.Fatal("session of a removed operator accepted")
	}
}

func TestAuth_CookieAttributes(t *testing.T) {
	a, _ := New(cfg(t), time.Now)
	w := httptest.NewRecorder()
	a.IssueCookie(w, Operator{ID: "ana"})
	c := w.Result().Cookies()[0]
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.MaxAge != int((12*time.Hour).Seconds()) || !c.Expires.IsZero() {
		t.Fatalf("cookie attributes %+v", c)
	}
}

func TestAuth_ConfigValidation(t *testing.T) {
	bad := []Config{
		{SessionKey: "short", Operators: cfg(t).Operators},
		{SessionKey: cfg(t).SessionKey},
		{SessionKey: cfg(t).SessionKey, Operators: []Operator{{ID: "x", PasswordHash: "plaintext", Roles: []string{"viewer"}}}},
		{SessionKey: cfg(t).SessionKey, Operators: []Operator{{ID: "x", PasswordHash: "$2a$x", Roles: []string{"root"}}}},
	}
	for i, c := range bad {
		if _, err := New(c, time.Now); err == nil {
			t.Errorf("config %d accepted", i)
		}
	}
	if _, err := HashPassword("short"); err == nil {
		t.Error("short password hashed")
	}
}

func TestAuth_SingleOperatorMode(t *testing.T) {
	for _, bad := range []string{"", "has space", "a:b"} {
		if _, err := NewSingleOperator(bad, ""); err == nil {
			t.Errorf("operator id %q accepted", bad)
		}
	}
	a, err := NewSingleOperator("owner", "")
	if err != nil {
		t.Fatal(err)
	}
	s, ok := a.FromRequest(httptest.NewRequest("GET", "/", nil))
	if !ok || !a.SingleOperator() || s.Operator.ID != "owner" || s.Operator.Name != "owner" {
		t.Fatalf("session %+v ok=%v", s, ok)
	}
	if !s.Operator.Can(SKUReserve) || !s.Operator.Can(SupplierWrite) {
		t.Fatal("the sole operator must be able to run both workflows")
	}
	if s.CSRF == "" || !s.ValidCSRF(s.CSRF) || s.ValidCSRF("guess") {
		t.Fatal("CSRF must still be required")
	}
	if _, ok := a.Login("owner", "anything"); ok {
		t.Fatal("no password sign-in in single-operator mode")
	}
	b, _ := NewSingleOperator("owner", "")
	if s2, _ := b.FromRequest(httptest.NewRequest("GET", "/", nil)); s2.CSRF == s.CSRF {
		t.Fatal("CSRF token must be random per process")
	}
}
