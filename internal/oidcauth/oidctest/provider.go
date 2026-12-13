// Package oidctest is a minimal OpenID provider for tests: discovery, JWKS
// and a token endpoint that enforces client authentication and PKCE S256 and
// issues RS256 ID tokens. Tamper/BadSig/NoToken make it misbehave.
package oidctest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// Provider is the fake OpenID provider.
type Provider struct {
	t      testing.TB
	srv    *httptest.Server
	key    *rsa.PrivateKey
	other  *rsa.PrivateKey // signs "bad signature" tokens
	Secret string

	mu      sync.Mutex
	codes   map[string]pending
	Tamper  func(c *Claims)
	BadSig  bool
	NoToken bool
}

type pending struct{ challenge, nonce string }

// Claims are the ID token claims the provider issues.
type Claims struct {
	Issuer   string           `json:"iss"`
	Subject  string           `json:"sub"`
	Audience jwt.Audience     `json:"aud"`
	Expiry   *jwt.NumericDate `json:"exp"`
	IssuedAt *jwt.NumericDate `json:"iat"`
	Nonce    string           `json:"nonce"`
	Azp      string           `json:"azp,omitempty"`
	Name     string           `json:"name,omitempty"`
	Roles    []string         `json:"roles,omitempty"`
	SID      string           `json:"sid,omitempty"`
}

// New starts the provider (closed at test cleanup).
func New(t testing.TB) *Provider {
	t.Helper()
	k1, _ := rsa.GenerateKey(rand.Reader, 2048)
	k2, _ := rsa.GenerateKey(rand.Reader, 2048)
	p := &Provider{t: t, key: k1, other: k2, Secret: "client-secret-value", codes: map[string]pending{}}
	mux := http.NewServeMux()
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	iss := p.srv.URL + "/realms/devmoto"
	mux.HandleFunc("/realms/devmoto/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": iss, "authorization_endpoint": iss + "/auth", "token_endpoint": iss + "/token",
			"jwks_uri": iss + "/certs", "end_session_endpoint": iss + "/logout",
			"code_challenge_methods_supported":      []string{"plain", "S256"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/realms/devmoto/certs", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &p.key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/realms/devmoto/token", p.token)
	return p
}

// Issuer is the provider issuer URL.
func (p *Provider) Issuer() string { return p.srv.URL + "/realms/devmoto" }

// Authorize records an authorization request and returns its code.
func (p *Provider) Authorize(challenge, method, nonce string) string {
	if method != "S256" {
		p.t.Fatalf("code_challenge_method = %q, want S256", method)
	}
	code := base64.RawURLEncoding.EncodeToString([]byte(time.Now().String()))
	p.mu.Lock()
	p.codes[code] = pending{challenge: challenge, nonce: nonce}
	p.mu.Unlock()
	return code
}

func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id, sec, ok := r.BasicAuth()
	if !ok {
		id, sec = r.PostFormValue("client_id"), r.PostFormValue("client_secret")
	}
	if id != "devmoto-app" || sec != p.Secret {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
		return
	}
	p.mu.Lock()
	pd, ok := p.codes[r.PostFormValue("code")]
	delete(p.codes, r.PostFormValue("code")) // single use
	p.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
	if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != pd.challenge {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
		return
	}
	now := time.Now()
	c := Claims{
		Issuer: p.Issuer(), Subject: "6f1c2d3e-0000-4000-8000-00000000abcd", Audience: jwt.Audience{"devmoto-app"},
		Expiry: jwt.NewNumericDate(now.Add(5 * time.Minute)), IssuedAt: jwt.NewNumericDate(now),
		Nonce: pd.nonce, Azp: "devmoto-app", Name: "Pat Viewer", Roles: []string{"viewer", "unrelated-role"}, SID: "sid-1",
	}
	if p.Tamper != nil {
		p.Tamper(&c)
	}
	signKey := p.key
	if p.BadSig {
		signKey = p.other
	}
	signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: signKey}, (&jose.SignerOptions{}).WithHeader("kid", "k1"))
	raw, _ := jwt.Signed(signer).Claims(c).Serialize()
	resp := map[string]any{"access_token": "at", "token_type": "Bearer", "expires_in": 300}
	if !p.NoToken {
		resp["id_token"] = raw
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}
