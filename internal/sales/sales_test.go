package sales_test

import (
	"os"
	"testing"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/economics"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
	"github.com/hegarty/shop_product_portfolio/internal/sales"
	"github.com/hegarty/shop_product_portfolio/internal/sales/salestest"
	"github.com/hegarty/shop_product_portfolio/internal/testenv"
)

// TestMain stops the shared embedded Postgres when the package's tests
// end; without it each run left one running.
func TestMain(m *testing.M) { os.Exit(testenv.Main(m)) }

// TestItemSales_UnitsNetSalesMonthsAndChannels (ADR 0011 step 4): an
// item's sales are its lines whose variant's current SKU, or for a variant
// the catalog doesn't know the SKU sold, is in the family. Units are those
// kept (refunds excluded); net sales sum only the item's main currency and
// flag the rest; months follow the tenant's time zone and include empty
// months up to now; channels are the ingestor's last-visit channels.
func TestItemSales_UnitsNetSalesMonthsAndChannels(t *testing.T) {
	e := harness.New(t)
	e.Sync()
	r := &sales.Reader{Pool: e.Pool, Tenant: harness.Tenant}
	now := e.Clock.Now() // 2026-12-01

	// No ingestor tables in this database: unavailable, not zero.
	if s, err := r.ItemSales(t.Context(), "PEG", now); err != nil || s.Available {
		t.Fatalf("without the ingestor's tables: %+v, %v", s, err)
	}

	salestest.Install(t, e.Pool, harness.Tenant, "America/New_York")
	ny, _ := time.LoadLocation("America/New_York")
	day := func(y int, m time.Month, d, h int) time.Time { return time.Date(y, m, d, h, 0, 0, 0, ny) }
	salestest.Order(t, e.Pool, harness.Tenant, "o1", day(2026, 10, 5, 12), "USD", "organic_search",
		salestest.Line{VariantID: fixtures.VarPegBlack, SKU: "PEG-UB-BK", Ordered: 2, Kept: 2, Net: "160.00"})
	// 23:30 on 31 October in New York is November in UTC: counted in October.
	salestest.Order(t, e.Pool, harness.Tenant, "o2", time.Date(2026, 10, 31, 23, 30, 0, 0, ny), "USD", "paid_search",
		salestest.Line{VariantID: fixtures.VarPegSilv, SKU: "PEG-UB-SV", Ordered: 1, Kept: 0, Net: "0.00"})
	// A deleted variant: grouped by the SKU sold. The other item's line is not counted.
	salestest.Order(t, e.Pool, harness.Tenant, "o3", day(2026, 11, 15, 9), "USD", "paid_social",
		salestest.Line{SKU: "PEG-UB-CF", Ordered: 1, Kept: 1, Net: "95.50"},
		salestest.Line{SKU: "BRK-CAL-UB-BKT", Ordered: 5, Kept: 5, Net: "500.00"})
	// Sold under an old SKU; the catalog now says PEG-UB-BK, so it counts here.
	salestest.Order(t, e.Pool, harness.Tenant, "o4", day(2026, 11, 20, 9), "USD", "unknown",
		salestest.Line{VariantID: fixtures.VarPegBlack, SKU: "OLD-123", Ordered: 3, Kept: 3, Net: "240.00"})
	// Another currency: units counted, net sales flagged, not summed.
	salestest.Order(t, e.Pool, harness.Tenant, "o5", day(2026, 11, 21, 9), "CAD", "direct",
		salestest.Line{VariantID: fixtures.VarPegBlack, SKU: "PEG-UB-BK", Ordered: 1, Kept: 1, Net: "100.00"})
	// Another tenant's order never counts.
	if _, err := e.Pool.Exec(t.Context(), `INSERT INTO public.tenants VALUES ('other', 'other', 'UTC')`); err != nil {
		t.Fatal(err)
	}
	salestest.Order(t, e.Pool, "other", "x1", day(2026, 11, 2, 9), "USD", "email",
		salestest.Line{VariantID: fixtures.VarPegBlack, SKU: "PEG-UB-BK", Ordered: 9, Kept: 9, Net: "900.00"})

	before := testenv.Count(t, e.Pool, "public.order_line_items")
	s, err := r.ItemSales(t.Context(), "PEG", now)
	if err != nil {
		t.Fatal(err)
	}
	if after := testenv.Count(t, e.Pool, "public.order_line_items"); after != before {
		t.Errorf("reading changed the ingestor's lines: %d -> %d", before, after)
	}
	if !s.Available || s.Backfilled != nil || s.Currency != "USD" {
		t.Fatalf("%+v", s)
	}
	if s.Total.Units != 7 || s.Total.Ordered != 8 || economics.Format(s.Total.Net, 2) != "495.50" || !s.Total.Mixed {
		t.Errorf("total: units %d ordered %d net %s mixed %v", s.Total.Units, s.Total.Ordered, economics.Format(s.Total.Net, 2), s.Total.Mixed)
	}
	if len(s.Months) != 3 || s.Months[0].Start.Month() != time.October || s.Months[0].Units != 2 || s.Months[0].Ordered != 3 ||
		s.Months[1].Units != 5 || s.Months[2].Start.Month() != time.December || s.Months[2].Units != 0 {
		t.Errorf("months: %+v", s.Months)
	}
	want := map[string]int{"organic_search": 2, "paid_search": 0, "paid_social": 1, "unknown": 3, "direct": 1, "email": 0}
	for _, c := range s.Channels {
		if n, ok := want[c.Code]; ok && c.Units != n {
			t.Errorf("channel %s: %d units, want %d", c.Code, c.Units, n)
		}
	}
	if len(s.Channels) != len(sales.Channels) {
		t.Errorf("every channel is listed: %d", len(s.Channels))
	}
	if v := s.ByVariant[fixtures.VarPegBlack]; v.Units != 6 || economics.Format(v.Net, 2) != "400.00" {
		t.Errorf("by variant: %+v", v)
	}
	if v := s.BySKU["PEG-UB-CF"]; v.Units != 1 {
		t.Errorf("deleted variant by SKU: %+v", s.BySKU)
	}
	if s.First == nil || s.First.Day() != 5 || s.Last == nil || s.Last.Day() != 21 {
		t.Errorf("first %v last %v", s.First, s.Last)
	}

	salestest.Backfilled(t, e.Pool, harness.Tenant, now)
	if s, _ := r.ItemSales(t.Context(), "PEG", now); s.Backfilled == nil {
		t.Error("backfill time not read")
	}
	if s, _ := r.ItemSales(t.Context(), "MXW-SHL", now); !s.Available || s.Total.Units != 0 || len(s.Months) != 0 {
		t.Errorf("an item with no sales: %+v", s)
	}
}
