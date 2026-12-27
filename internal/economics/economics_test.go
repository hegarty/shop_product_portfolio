package economics

import "testing"

func TestUnitMargin(t *testing.T) {
	cases := []struct {
		name        string
		price, cost Amount
		status      Status
		profit, pct string
	}{
		{"exact", Amount{"49.99", "USD"}, Amount{"12.50", "USD"}, OK, "37.49", "75.0"},
		{"sub-cent cost kept exact", Amount{"89.00", "USD"}, Amount{"31.2500", "USD"}, OK, "57.75", "64.9"},
		{"float trap 0.1+0.2", Amount{"0.30", "USD"}, Amount{"0.10", "USD"}, OK, "0.20", "66.7"},
		{"half rounds away from zero", Amount{"8.00", "USD"}, Amount{"7.995", "USD"}, OK, "0.01", "0.1"},
		{"negative margin", Amount{"10.00", "USD"}, Amount{"12.00", "USD"}, OK, "-2.00", "-20.0"},
		{"missing cost", Amount{"10.00", "USD"}, Amount{}, MissingCost, "", ""},
		{"missing price", Amount{}, Amount{"1.00", "USD"}, MissingPrice, "", ""},
		{"currency mismatch", Amount{"39.00", "USD"}, Amount{"20.00", "CAD"}, CurrencyMismatch, "", ""},
		{"zero price", Amount{"0", "USD"}, Amount{"1.00", "USD"}, ZeroPrice, "-1.00", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, err := UnitMargin(c.price, c.cost)
			if err != nil {
				t.Fatal(err)
			}
			if m.Status != c.status || m.GrossProfit != c.profit || m.MarginPct != c.pct {
				t.Fatalf("got %+v, want status=%s profit=%s pct=%s", m, c.status, c.profit, c.pct)
			}
		})
	}
	if _, err := UnitMargin(Amount{"1e3", "USD"}, Amount{"1", "USD"}); err == nil {
		t.Fatal("exponent notation must be rejected")
	}
}

func TestSumKit(t *testing.T) {
	usd := func(v string) Amount { return Amount{v, "USD"} }
	full := []Component{{"A", 1, usd("12.50"), true}, {"B", 2, usd("31.2500"), true}}
	k, _ := SumKit(full, true)
	if k.Status != OK || k.Total != "75.00" || k.Currency != "USD" {
		t.Fatalf("full kit = %+v", k)
	}
	partial := append(full, Component{"C", 1, Amount{}, false})
	k, _ = SumKit(partial, true)
	if k.Status != Incomplete || k.Total != "" || len(k.Missing) != 1 || k.Missing[0] != "C" {
		t.Fatalf("partial kit = %+v", k)
	}
	mixed := append(full, Component{"D", 1, Amount{"3", "CAD"}, true})
	k, _ = SumKit(mixed, true)
	if k.Status != CurrencyMismatch || k.Total != "" {
		t.Fatalf("mixed kit = %+v", k)
	}
	k, _ = SumKit(nil, false)
	if k.Status != Unavailable {
		t.Fatalf("no feed = %+v", k)
	}
}

// TestChooseUnitCost: an approved invoice cost wins over Shopify's cost,
// which is used only when no approved cost exists; nothing is missing-as-zero.
func TestChooseUnitCost(t *testing.T) {
	ap, sh := Amount{Value: "8.69", Currency: "USD"}, Amount{Value: "12.50", Currency: "USD"}
	for _, c := range []struct {
		approved, shopify Amount
		want              string
		value             string
	}{
		{ap, sh, SourceApproved, "8.69"},
		{Amount{}, sh, SourceShopify, "12.50"},
		{ap, Amount{}, SourceApproved, "8.69"},
		{Amount{}, Amount{}, SourceMissing, ""},
	} {
		got := ChooseUnitCost(c.approved, c.shopify)
		if got.Source != c.want || got.Value != c.value {
			t.Errorf("ChooseUnitCost(%v, %v) = %+v, want %s %s", c.approved, c.shopify, got, c.want, c.value)
		}
	}
}
