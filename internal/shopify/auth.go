package shopify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// RequiredScopes are the read-only scopes the adapter needs. The token
// exchange fails if the store granted fewer, and also if it granted any
// write_* scope: the app must not be able to mutate Shopify.
var RequiredScopes = []string{"read_products", "read_inventory", "read_locations"}

// ExchangeClientCredentials obtains a 24-hour Admin API token with the
// client credentials grant (the same flow shop_backup uses, ADR-0015) for
// the Product Portfolio's own Dev Dashboard app.
func ExchangeClientCredentials(ctx context.Context, shop, clientID, clientSecret string, hc *http.Client) (string, error) {
	if !shopPattern.MatchString(shop) {
		return "", fmt.Errorf("shopify: invalid shop domain %q", shop)
	}
	return ExchangeAt(ctx, fmt.Sprintf("https://%s/admin/oauth/access_token", shop), clientID, clientSecret, hc)
}

// ExchangeAt performs the exchange against an explicit endpoint.
func ExchangeAt(ctx context.Context, endpoint, clientID, clientSecret string, hc *http.Client) (string, error) {
	if clientID == "" || clientSecret == "" {
		return "", errors.New("shopify: empty client ID or secret")
	}
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {clientID}, "client_secret": {clientSecret}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("shopify: token exchange request failed: %w", redactURL(err))
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("shopify: reading token response: %w", err)
	}
	var body struct {
		AccessToken string `json:"access_token"`
		Scope       string `json:"scope"`
		Error       string `json:"error"`
	}
	_ = json.Unmarshal(raw, &body)
	if res.StatusCode != http.StatusOK || body.AccessToken == "" {
		msg := fmt.Sprintf("shopify: token exchange failed: HTTP %d", res.StatusCode)
		if body.Error != "" {
			msg += ": " + body.Error
		}
		return "", errors.New(msg)
	}
	if err := CheckScopes(body.Scope); err != nil {
		return "", err
	}
	return body.AccessToken, nil
}

// CheckScopes verifies a granted scope list: every required read scope is
// present and no write scope is.
func CheckScopes(granted string) error {
	have := map[string]bool{}
	var writes []string
	for _, s := range strings.Split(granted, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		have[s] = true
		if strings.HasPrefix(s, "write_") || strings.HasPrefix(s, "unauthenticated_write_") {
			writes = append(writes, s)
		}
	}
	if len(writes) > 0 {
		return fmt.Errorf("shopify: the app was granted write scopes %v; Product Portfolio must be read-only — remove them from the app", writes)
	}
	var missing []string
	for _, s := range RequiredScopes {
		if !have[s] {
			missing = append(missing, s)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("shopify: the app lacks scopes %v (granted %q)", missing, granted)
	}
	return nil
}
