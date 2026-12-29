package web

import (
	"math/big"
	"net/http"
	"sort"
	"strconv"

	"github.com/hegarty/shop_product_portfolio/internal/economics"
	"github.com/hegarty/shop_product_portfolio/internal/sales"
)

// Item sales (ADR 0011 step 4), read-only from shop_ingestor's tables.
// Units and attribution are shown under catalog:read; net sales amounts
// only with finance:read, like the stock value at cost.

// salesMonths is how many months the monthly table shows (newest last).
const salesMonths = 24

type salesView struct {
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
	Months     []salesMonth
	Earlier    int // months before the ones shown
	MaxUnits   int
	Channels   []salesChannel
	Rollups    []salesChannel // search, organic, paid (CPC), social: overlapping views of Channels
	Retired    []salesSKU     // sold under variants the catalog no longer has
	// RetiredUnits totals Retired's units.
	RetiredUnits int
}

type salesMonth struct {
	Label   string
	Units   int
	Removed int
	Net     string
}

type salesChannel struct {
	Code, Label string
	Units       int
	Share       string // of units
	Net         string
}

type salesSKU struct {
	SKU   string
	Units int
	Net   string
}

func money(r *big.Rat) string {
	if r == nil {
		return economics.Format(new(big.Rat), 2)
	}
	return economics.Format(r, 2)
}

func share(n, of int) string {
	if of == 0 {
		return "—"
	}
	return strconv.Itoa(int(float64(n)*100/float64(of)+0.5)) + "%"
}

// itemSales reads an item's sales and attaches them to the group's
// variants. A failure to read is an error, never shown as zero.
func (s *Server) itemSales(r *http.Request, g *itemGroup) (*salesView, error) {
	if s.Sales == nil {
		return &salesView{}, nil
	}
	it, err := s.Sales.ItemSales(r.Context(), g.Key, s.Now())
	if err != nil {
		return nil, err
	}
	v := &salesView{Available: it.Available}
	if !it.Available {
		return v, nil
	}
	v.Loading = it.Backfilled == nil
	if it.Backfilled != nil {
		v.Backfilled = it.Backfilled.Format("2 Jan 2006")
	}
	v.Units, v.Removed = it.Total.Units, it.Total.Ordered-it.Total.Units
	v.Net, v.Currency, v.Mixed = money(it.Total.Net), it.Currency, it.Total.Mixed
	if it.First != nil {
		v.First, v.Last = it.First.Format("2 Jan 2006"), it.Last.Format("2 Jan 2006")
	}
	months := it.Months
	if len(months) > salesMonths {
		v.Earlier = len(months) - salesMonths
		months = months[len(months)-salesMonths:]
	}
	for _, m := range months {
		v.Months = append(v.Months, salesMonth{Label: m.Start.Format("Jan 2006"), Units: m.Units, Removed: m.Ordered - m.Units, Net: money(m.Net)})
		v.MaxUnits = max(v.MaxUnits, m.Units)
	}
	by := map[string]sales.Channel{}
	for _, c := range it.Channels {
		by[c.Code] = c
		v.Channels = append(v.Channels, salesChannel{Code: c.Code, Label: c.Label, Units: c.Units, Share: share(c.Units, v.Units), Net: money(c.Net)})
	}
	for _, r := range []struct {
		code, label string
		of          []string
	}{
		{"search", "Search (organic and paid)", []string{"organic_search", "paid_search"}},
		{"organic", "Organic (search and social)", []string{"organic_search", "organic_social"}},
		{"paid", "Paid / CPC (search, social, other)", []string{"paid_search", "paid_social", "paid_other"}},
		{"social", "Social (organic and paid)", []string{"organic_social", "paid_social"}},
	} {
		sum := salesChannel{Code: r.code, Label: r.label}
		net := new(big.Rat)
		for _, c := range r.of {
			sum.Units += by[c].Units
			if by[c].Net != nil {
				net.Add(net, by[c].Net)
			}
		}
		sum.Share, sum.Net = share(sum.Units, v.Units), money(net)
		v.Rollups = append(v.Rollups, sum)
	}
	for i := range g.Variants {
		gv := &g.Variants[i]
		t, ok := it.ByVariant[gv.VariantID]
		gv.SalesReported = true
		if ok {
			gv.Sold, gv.SoldNet = t.Units, money(t.Net)
			gv.soldNetRat, gv.soldNetCur, gv.soldNetMix = t.Net, it.Currency, t.Mixed
		} else {
			gv.SoldNet = money(nil)
		}
	}
	active := map[string]bool{}
	for _, gv := range g.Variants {
		active[gv.VariantID] = true
	}
	// Variants the catalog knows but that are no longer active, and lines
	// whose variant it never knew, are listed by SKU.
	retired := map[string]*salesSKU{}
	nets := map[string]*big.Rat{}
	addRetired := func(k string, t sales.Totals) {
		if retired[k] == nil {
			retired[k], nets[k] = &salesSKU{SKU: k}, new(big.Rat)
		}
		retired[k].Units += t.Units
		if t.Net != nil {
			nets[k].Add(nets[k], t.Net)
		}
	}
	for id, t := range it.ByVariant {
		if !active[id] {
			addRetired(it.VariantSKU[id]+" (no longer active)", t)
		}
	}
	for sku, t := range it.BySKU {
		addRetired(sku, t)
	}
	for k, r := range retired {
		v.RetiredUnits += r.Units
		r.Net = money(nets[k])
		v.Retired = append(v.Retired, *r)
	}
	sort.Slice(v.Retired, func(i, j int) bool { return v.Retired[i].SKU < v.Retired[j].SKU })
	return v, nil
}
