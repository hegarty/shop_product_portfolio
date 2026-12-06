// Package shopify is Product Portfolio's read-only adapter to Shopify's
// GraphQL Admin API. It can only send query operations: Query refuses any
// document containing a mutation or subscription before it reaches the
// network, and the acceptance suite fails if a request carrying one is ever
// observed (see TestAdapter_NeverMutates).
//
// Shopify is the system of record for products, variants, SKUs, prices and
// costs. This service never writes to it; operators create products and
// variants in Shopify's own admin.
package shopify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// APIVersion is the Admin API version the queries were checked against.
const APIVersion = "2026-10"

const maxAttempts = 6

var shopPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*\.myshopify\.com$`)

// ErrNotReadOnly is returned for any document that is not a pure query.
var ErrNotReadOnly = errors.New("shopify: adapter is read-only; refusing a non-query GraphQL operation")

// Client sends read-only GraphQL queries to one shop.
type Client struct {
	endpoint string
	token    string
	http     *http.Client
	sleep    func(context.Context, time.Duration) error
}

// New returns a client for shop ("<name>.myshopify.com").
func New(shop, token string, hc *http.Client) (*Client, error) {
	if !shopPattern.MatchString(shop) {
		return nil, fmt.Errorf("shopify: invalid shop domain %q", shop)
	}
	return NewWithEndpoint(fmt.Sprintf("https://%s/admin/api/%s/graphql.json", shop, APIVersion), token, hc)
}

// NewWithEndpoint targets an explicit GraphQL endpoint (tests use a fake).
func NewWithEndpoint(endpoint, token string, hc *http.Client) (*Client, error) {
	if token == "" {
		return nil, errors.New("shopify: empty access token")
	}
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{endpoint: endpoint, token: token, http: hc, sleep: sleepCtx}, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

var (
	commentRe  = regexp.MustCompile(`#[^\n]*`)
	stringRe   = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
	operatorRe = regexp.MustCompile(`\b(mutation|subscription)\b`)
)

// IsReadOnly reports whether a GraphQL document contains only query
// operations (named or shorthand). It is deliberately conservative: the
// words "mutation" or "subscription" anywhere outside strings and comments
// make the document non-read-only.
func IsReadOnly(doc string) bool {
	d := stringRe.ReplaceAllString(commentRe.ReplaceAllString(doc, ""), `""`)
	if operatorRe.MatchString(d) {
		return false
	}
	t := strings.TrimSpace(d)
	return strings.HasPrefix(t, "query") || strings.HasPrefix(t, "{")
}

type gqlRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables,omitempty"`
}

type gqlResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []struct {
		Message    string `json:"message"`
		Extensions struct {
			Code string `json:"code"`
		} `json:"extensions"`
	} `json:"errors"`
	Extensions struct {
		Cost struct {
			RequestedQueryCost float64 `json:"requestedQueryCost"`
			ThrottleStatus     struct {
				CurrentlyAvailable float64 `json:"currentlyAvailable"`
				RestoreRate        float64 `json:"restoreRate"`
			} `json:"throttleStatus"`
		} `json:"cost"`
	} `json:"extensions"`
}

// Query runs a read-only query and decodes "data" into out, waiting out
// throttling and retrying transient failures.
func (c *Client) Query(ctx context.Context, query string, vars map[string]any, out any) error {
	if !IsReadOnly(query) {
		return ErrNotReadOnly
	}
	body, err := json.Marshal(gqlRequest{Query: query, Variables: vars})
	if err != nil {
		return err
	}
	backoff := time.Second
	for attempt := 1; ; attempt++ {
		data, retry, wait, err := c.do(ctx, body)
		if err == nil {
			if err := json.Unmarshal(data, out); err != nil {
				return fmt.Errorf("shopify: decoding data: %w", err)
			}
			return nil
		}
		if !retry || attempt >= maxAttempts {
			return err
		}
		if wait <= 0 {
			wait, backoff = backoff, backoff*2
		}
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

func (c *Client) do(ctx context.Context, body []byte) (json.RawMessage, bool, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, false, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Shopify-Access-Token", c.token)
	res, err := c.http.Do(req)
	if err != nil {
		return nil, true, 0, fmt.Errorf("shopify: request failed: %w", redactURL(err))
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return nil, true, 0, fmt.Errorf("shopify: reading response: %w", err)
	}
	switch {
	case res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500:
		return nil, true, 0, fmt.Errorf("shopify: HTTP %d", res.StatusCode)
	case res.StatusCode != http.StatusOK:
		return nil, false, 0, fmt.Errorf("shopify: HTTP %d", res.StatusCode)
	}
	var gr gqlResponse
	if err := json.Unmarshal(raw, &gr); err != nil {
		return nil, false, 0, fmt.Errorf("shopify: decoding response: %w", err)
	}
	if len(gr.Errors) > 0 {
		for _, e := range gr.Errors {
			if e.Extensions.Code == "THROTTLED" {
				return nil, true, throttleWait(gr), errors.New("shopify: throttled")
			}
		}
		return nil, false, 0, fmt.Errorf("shopify: GraphQL error: %s", gr.Errors[0].Message)
	}
	if len(gr.Data) == 0 || string(gr.Data) == "null" {
		return nil, false, 0, errors.New("shopify: response has no data")
	}
	return gr.Data, false, 0, nil
}

func throttleWait(gr gqlResponse) time.Duration {
	c := gr.Extensions.Cost
	if c.ThrottleStatus.RestoreRate <= 0 || c.RequestedQueryCost <= 0 {
		return 0
	}
	missing := c.RequestedQueryCost - c.ThrottleStatus.CurrentlyAvailable
	if missing <= 0 {
		return time.Second
	}
	return time.Duration(missing/c.ThrottleStatus.RestoreRate*float64(time.Second)) + 500*time.Millisecond
}

// redactURL drops the URL from transport errors (it names the shop, and a
// future token-in-URL mistake must never reach a log).
func redactURL(err error) error {
	var ue interface{ Unwrap() error }
	if errors.As(err, &ue) {
		if inner := ue.Unwrap(); inner != nil {
			return inner
		}
	}
	return err
}
