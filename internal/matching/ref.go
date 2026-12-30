package matching

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// How a reviewer names an item in a form or a request: its current SKU, or
// "id:<n>" (the numeric part of its inventory item GID) for an item
// without one.

const itemGIDPrefix = "gid://shopify/InventoryItem/"

var (
	// ErrNoSuchSKU: no active catalog item has the SKU (yet). A reviewer
	// may still save it on an invoice line; approval waits for the sync.
	ErrNoSuchSKU = errors.New("no active item has that SKU")
	// ErrNoSuchItem: an id:<n> reference names no indexed item.
	ErrNoSuchItem = errors.New("no inventory item with that ID")

	refDigits = regexp.MustCompile(`^\d{1,20}$`)
	gidNumber = regexp.MustCompile(`^gid://shopify/[A-Za-z]+/(\d+)$`)
)

// AmbiguousSKUError: more than one active item has the SKU; the reviewer
// must name one by id:<n>.
type AmbiguousSKUError struct {
	SKU   string
	Items int
}

func (e *AmbiguousSKUError) Error() string {
	return fmt.Sprintf("SKU %q names %d items; use id:<number>", e.SKU, e.Items)
}

// Ref is how a form names the item: its current SKU, or id:<n>.
func (it Item) Ref() string {
	if it.SKU != "" {
		return it.SKU
	}
	n := ""
	if m := gidNumber.FindStringSubmatch(it.ID); m != nil {
		n = m[1]
	}
	return "id:" + n
}

// Label is the item's product and variant title, marked when removed.
func (it Item) Label() string {
	l := it.ProductTitle
	if it.VariantTitle != "" && it.VariantTitle != "Default Title" {
		l += " — " + it.VariantTitle
	}
	if it.Removed {
		l += " (removed)"
	}
	return l
}

// Color is the item's Color option, as Shopify reports it.
func (it Item) Color() string {
	for name, v := range it.Options {
		if n := strings.ToLower(name); n == "color" || n == "colour" {
			return v
		}
	}
	return ""
}

// Lookup reads an item reference typed by a reviewer: a current SKU of an
// active item, or id:<n> for any indexed item. It returns the item's ID,
// or ErrNoSuchItem, ErrNoSuchSKU or an *AmbiguousSKUError.
func (ix *Index) Lookup(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if n, ok := strings.CutPrefix(ref, "id:"); ok {
		if refDigits.MatchString(n) {
			if _, found := ix.Item(itemGIDPrefix + n); found {
				return itemGIDPrefix + n, nil
			}
		}
		return "", ErrNoSuchItem
	}
	switch ids := ix.ByCurrentSKU(ref); len(ids) {
	case 1:
		return ids[0], nil
	case 0:
		return "", ErrNoSuchSKU
	default:
		return "", &AmbiguousSKUError{SKU: ref, Items: len(ids)}
	}
}
