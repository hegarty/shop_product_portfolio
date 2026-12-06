// Package composition provides kit/bundle bill-of-materials sources.
//
// The SKU guideline puts the authoritative BOM in the fulfilment provider
// (Handled). No integration with it exists on the platform yet, so the
// production default is None: kits are shown with composition
// "unavailable", never an empty or guessed list. CSVFile reads a BOM export
// in the provider's kit-import layout and is used by the deterministic
// suite; it may be pointed at a provider export only once that export is
// confirmed authoritative (record the decision in an ADR first).
package composition

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
)

// None is the source used when no authoritative BOM feed is configured.
type None struct{}

// Name implements catalog.CompositionSource.
func (None) Name() string { return "none" }

// Available implements catalog.CompositionSource.
func (None) Available() bool { return false }

// Fetch implements catalog.CompositionSource.
func (None) Fetch(context.Context) ([]catalog.KitComponent, error) { return nil, nil }

// CSVFile reads "Kit SKU", "Component SKU", "Component Quantity" columns.
type CSVFile struct {
	Path string
}

// Name implements catalog.CompositionSource.
func (c CSVFile) Name() string { return "bom_csv:" + c.Path }

// Available implements catalog.CompositionSource.
func (CSVFile) Available() bool { return true }

// Fetch implements catalog.CompositionSource.
func (c CSVFile) Fetch(context.Context) ([]catalog.KitComponent, error) {
	f, err := os.Open(c.Path)
	if err != nil {
		return nil, fmt.Errorf("composition: %w", err)
	}
	defer func() { _ = f.Close() }()
	return Parse(f)
}

// Parse reads the kit-import CSV layout. SKUs are kept exactly as written.
func Parse(r io.Reader) ([]catalog.KitComponent, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	header, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("composition: header: %w", err)
	}
	col := map[string]int{}
	for i, h := range header {
		col[strings.TrimSpace(strings.TrimPrefix(h, "\uFEFF"))] = i
	}
	for _, need := range []string{"Kit SKU", "Component SKU", "Component Quantity"} {
		if _, ok := col[need]; !ok {
			return nil, fmt.Errorf("composition: missing column %q", need)
		}
	}
	var out []catalog.KitComponent
	seen := map[[2]string]bool{}
	for line := 2; ; line++ {
		rec, err := cr.Read()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("composition: line %d: %w", line, err)
		}
		kit, comp := rec[col["Kit SKU"]], rec[col["Component SKU"]]
		qty, err := strconv.Atoi(strings.TrimSpace(rec[col["Component Quantity"]]))
		if err != nil || qty <= 0 {
			return nil, fmt.Errorf("composition: line %d: invalid quantity %q", line, rec[col["Component Quantity"]])
		}
		if kit == "" || comp == "" {
			return nil, fmt.Errorf("composition: line %d: blank kit or component SKU", line)
		}
		if seen[[2]string{kit, comp}] {
			return nil, fmt.Errorf("composition: line %d: duplicate component %q in kit %q", line, comp, kit)
		}
		seen[[2]string{kit, comp}] = true
		out = append(out, catalog.KitComponent{KitSKU: kit, ComponentSKU: comp, Quantity: qty})
	}
}
