package sales_test

import (
	"math/big"
	"testing"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/sales"
)

// TestSummarize_WindowRollupsAndRetired: the last 24 months are shown and
// the earlier ones counted; roll-ups sum their channels; sales under a
// variant that is not active, and under a SKU the catalog never knew,
// are listed by SKU and totalled.
func TestSummarize_WindowRollupsAndRetired(t *testing.T) {
	if s := sales.Summarize(sales.Item{}, nil); s.Available || s.Units != 0 {
		t.Errorf("unavailable: %+v", s)
	}
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	var months []sales.Month
	for i := range 26 {
		months = append(months, sales.Month{Start: start.AddDate(0, i, 0), Totals: sales.Totals{Units: i, Ordered: i + 1}})
	}
	back := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	it := sales.Item{
		Available: true, Backfilled: &back, Currency: "USD",
		Total:  sales.Totals{Units: 10, Ordered: 12, Net: big.NewRat(255, 2)},
		Months: months,
		Channels: []sales.Channel{
			{Code: "organic_search", Label: "Organic search", Totals: sales.Totals{Units: 4, Net: big.NewRat(40, 1)}},
			{Code: "paid_search", Label: "Paid search", Totals: sales.Totals{Units: 3, Net: big.NewRat(30, 1)}},
			{Code: "direct", Label: "Direct", Totals: sales.Totals{Units: 3}},
		},
		ByVariant:  map[string]sales.Totals{"v1": {Units: 6}, "v9": {Units: 2, Net: big.NewRat(5, 1)}},
		BySKU:      map[string]sales.Totals{"OLD-SKU": {Units: 1}},
		VariantSKU: map[string]string{"v1": "PEG-UB-BK", "v9": "PEG-UB-RD"},
	}
	s := sales.Summarize(it, []string{"v1"})
	if !s.Available || s.Loading || s.Backfilled != "1 Dec 2026" || s.Units != 10 || s.Removed != 2 || s.Net != "127.50" {
		t.Errorf("totals: %+v", s)
	}
	if len(s.Months) != sales.Months || s.Earlier != 2 || s.Months[0].Label != "Mar 2024" || s.Months[0].Month != "2024-03" || s.MaxUnits != 25 || s.Months[0].Removed != 1 {
		t.Errorf("window: %d months, %d earlier, first %+v, max %d", len(s.Months), s.Earlier, s.Months[0], s.MaxUnits)
	}
	if s.Channels[0].Share != "40%" || s.Channels[2].Net != "0.00" {
		t.Errorf("channels: %+v", s.Channels)
	}
	search := s.Rollups[0]
	if search.Code != "search" || search.Units != 7 || search.Share != "70%" || search.Net != "70.00" || len(s.Rollups) != 4 {
		t.Errorf("roll-ups: %+v", s.Rollups)
	}
	if len(s.Retired) != 2 || s.Retired[0].SKU != "OLD-SKU" || s.Retired[1].SKU != "PEG-UB-RD (no longer active)" || s.Retired[1].Code != "PEG-UB-RD" || !s.Retired[1].Inactive || s.Retired[0].Inactive || s.Retired[1].Net != "5.00" || s.RetiredUnits != 3 {
		t.Errorf("retired: %+v, %d", s.Retired, s.RetiredUnits)
	}
}
