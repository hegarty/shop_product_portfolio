package sales

import (
	"math/big"
	"sort"
	"strconv"

	"github.com/hegarty/shop_product_portfolio/internal/economics"
)

// An item's sales as the item page shows them (ADR 0011 step 4): the
// totals, the last Months months, the channels and their roll-ups, and
// the units sold under variants the catalog no longer has. Net amounts
// are for finance:read only; the caller decides what to show.

// Months is how many months the monthly table shows (newest last).
const Months = 24

// Summary is an item's sales, ready to show.
type Summary struct {
	Available  bool
	Loading    bool   // the ingestor's backfill hasn't finished: totals may be partial
	Backfilled string // when it finished
	Units      int    // kept
	Removed    int    // ordered but refunded or removed
	Net        string // finance only
	Currency   string
	Mixed      bool
	First      string
	Last       string
	Months     []MonthRow
	Earlier    int // months before the ones shown
	MaxUnits   int
	Channels   []ChannelRow
	Rollups    []ChannelRow // search, organic, paid (CPC), social: overlapping views of Channels
	Retired    []SKURow     // sold under variants the catalog no longer has
	// RetiredUnits totals Retired's units.
	RetiredUnits int
}

// MonthRow is one month of the monthly table.
type MonthRow struct {
	Month   string // YYYY-MM
	Label   string
	Units   int
	Removed int
	Net     string
}

// ChannelRow is one channel, or one roll-up of channels.
type ChannelRow struct {
	Code, Label string
	Units       int
	Share       string // of units
	Net         string
}

// SKURow is the sales under one retired SKU.
type SKURow struct {
	SKU string // as shown: a variant the catalog still has says "(no longer active)"
	// Code is the SKU alone; Inactive is true when the catalog still has
	// the variant but it is no longer active.
	Code     string
	Inactive bool
	Units    int
	Net      string
}

// Money is an amount to 2 places; nil is zero.
func Money(r *big.Rat) string {
	if r == nil {
		return economics.Format(new(big.Rat), 2)
	}
	return economics.Format(r, 2)
}

// share is n as a whole percentage of of.
func share(n, of int) string {
	if of == 0 {
		return "—"
	}
	return strconv.Itoa(int(float64(n)*100/float64(of)+0.5)) + "%"
}

// Summarize builds an item's summary. active are the item's active
// variant IDs: sales under any other variant, and lines whose variant the
// catalog never knew, are listed by SKU as retired.
func Summarize(it Item, active []string) *Summary {
	v := &Summary{Available: it.Available}
	if !it.Available {
		return v
	}
	v.Loading = it.Backfilled == nil
	if it.Backfilled != nil {
		v.Backfilled = it.Backfilled.Format("2 Jan 2006")
	}
	v.Units, v.Removed = it.Total.Units, it.Total.Ordered-it.Total.Units
	v.Net, v.Currency, v.Mixed = Money(it.Total.Net), it.Currency, it.Total.Mixed
	if it.First != nil {
		v.First, v.Last = it.First.Format("2 Jan 2006"), it.Last.Format("2 Jan 2006")
	}
	months := it.Months
	if len(months) > Months {
		v.Earlier = len(months) - Months
		months = months[len(months)-Months:]
	}
	for _, m := range months {
		v.Months = append(v.Months, MonthRow{Month: m.Start.Format("2006-01"), Label: m.Start.Format("Jan 2006"), Units: m.Units, Removed: m.Ordered - m.Units, Net: Money(m.Net)})
		v.MaxUnits = max(v.MaxUnits, m.Units)
	}
	by := map[string]Channel{}
	for _, c := range it.Channels {
		by[c.Code] = c
		v.Channels = append(v.Channels, ChannelRow{Code: c.Code, Label: c.Label, Units: c.Units, Share: share(c.Units, v.Units), Net: Money(c.Net)})
	}
	for _, r := range Rollups {
		sum := ChannelRow{Code: r.Code, Label: r.Label}
		net := new(big.Rat)
		for _, c := range r.Of {
			sum.Units += by[c].Units
			if by[c].Net != nil {
				net.Add(net, by[c].Net)
			}
		}
		sum.Share, sum.Net = share(sum.Units, v.Units), Money(net)
		v.Rollups = append(v.Rollups, sum)
	}
	isActive := map[string]bool{}
	for _, id := range active {
		isActive[id] = true
	}
	retired := map[string]*SKURow{}
	nets := map[string]*big.Rat{}
	addRetired := func(k, code string, inactive bool, t Totals) {
		if retired[k] == nil {
			retired[k], nets[k] = &SKURow{SKU: k, Code: code, Inactive: inactive}, new(big.Rat)
		}
		retired[k].Units += t.Units
		if t.Net != nil {
			nets[k].Add(nets[k], t.Net)
		}
	}
	for id, t := range it.ByVariant {
		if !isActive[id] {
			addRetired(it.VariantSKU[id]+" (no longer active)", it.VariantSKU[id], true, t)
		}
	}
	for sku, t := range it.BySKU {
		addRetired(sku, sku, false, t)
	}
	for k, r := range retired {
		v.RetiredUnits += r.Units
		r.Net = Money(nets[k])
		v.Retired = append(v.Retired, *r)
	}
	sort.Slice(v.Retired, func(i, j int) bool { return v.Retired[i].SKU < v.Retired[j].SKU })
	return v
}

// Rollups are overlapping views of the channels: each sums the channels
// listed in Of.
var Rollups = []struct {
	Code, Label string
	Of          []string
}{
	{"search", "Search (organic and paid)", []string{"organic_search", "paid_search"}},
	{"organic", "Organic (search and social)", []string{"organic_search", "organic_social"}},
	{"paid", "Paid / CPC (search, social, other)", []string{"paid_search", "paid_social", "paid_other"}},
	{"social", "Social (organic and paid)", []string{"organic_social", "paid_social"}},
}
