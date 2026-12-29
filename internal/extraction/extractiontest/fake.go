// Package extractiontest holds the extraction fakes and synthetic invoice
// fixtures for the deterministic suite. No test calls a real model, and
// nothing here is a real document: the fixtures reproduce patterns seen in
// real supplier paperwork (rounded printed unit prices, invoice-level DDP
// freight and a rounding discount, a proforma with a deposit, a SKU whose
// colour code disagrees with the colour column, per-side items, a line
// without any SKU, mixed cells) with invented suppliers and numbers.
package extractiontest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/hegarty/shop_product_portfolio/internal/extraction"
)

// Fixture is a synthetic document and the draft a model returns for it.
type Fixture struct {
	Name      string
	Bytes     []byte
	MediaType string
	Draft     extraction.Draft
}

// SHA is the fixture's content address.
func (f Fixture) SHA() string {
	s := sha256.Sum256(f.Bytes)
	return hex.EncodeToString(s[:])
}

// Fake replays a scripted result per document (keyed by SHA-256): a draft,
// raw bytes, or a failure, in order per call. Unscripted documents fail
// with a non-retryable "unscripted" failure, so a test never silently
// passes on a missing script.
type Fake struct {
	// ID is the model ID reported in outputs ("fake-model" when empty).
	ID      string
	mu      sync.Mutex
	scripts map[string][]any
	calls   map[string]int
}

// Script queues results for a document: extraction.Draft, []byte (raw
// output, possibly invalid) or *extraction.Failure.
func (f *Fake) Script(b []byte, results ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.scripts == nil {
		f.scripts, f.calls = map[string][]any{}, map[string]int{}
	}
	s := sha256.Sum256(b)
	k := hex.EncodeToString(s[:])
	f.scripts[k] = append(f.scripts[k], results...)
}

// Calls reports how many times a document was sent.
func (f *Fake) Calls(b []byte) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := sha256.Sum256(b)
	return f.calls[hex.EncodeToString(s[:])]
}

// Extract implements extraction.Model.
func (f *Fake) Extract(_ context.Context, in extraction.Input) (extraction.Output, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := sha256.Sum256(in.Bytes)
	k := hex.EncodeToString(s[:])
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	n := f.calls[k]
	f.calls[k]++
	q := f.scripts[k]
	if len(q) == 0 {
		return extraction.Output{}, &extraction.Failure{Code: "unscripted", Err: fmt.Errorf("no script for %s", k)}
	}
	r := q[min(n, len(q)-1)]
	id := f.ID
	if id == "" {
		id = "fake-model"
	}
	out := extraction.Output{ModelID: id, Platform: "fake", InputTokens: 1000, OutputTokens: 500}
	switch v := r.(type) {
	case extraction.Draft:
		b, err := json.Marshal(v)
		if err != nil {
			return out, err
		}
		out.Raw = b
		return out, nil
	case []byte:
		out.Raw = v
		return out, nil
	case *extraction.Failure:
		return extraction.Output{}, v
	}
	return out, fmt.Errorf("bad script entry %T", r)
}
