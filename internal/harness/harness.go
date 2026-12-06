// Package harness wires the deterministic test environment: an isolated
// migrated database, the synthetic Shopify fake, the kit BOM fixture, a
// fixed clock, and a syncer using the real read-only adapter. Integration
// and browser acceptance tests build on it.
package harness

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/composition"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/shopify"
	"github.com/hegarty/shop_product_portfolio/internal/shopify/shopifyfake"
	"github.com/hegarty/shop_product_portfolio/internal/syncer"
	"github.com/hegarty/shop_product_portfolio/internal/testenv"
)

// Tenant is the synthetic tenant.
const Tenant = "synthetic"

// Env is one test's environment.
type Env struct {
	T      testing.TB
	Pool   *pgxpool.Pool
	Shop   *shopifyfake.Server
	Clock  *testenv.Clock
	Syncer *syncer.Syncer
}

// New builds an environment with the fixture catalog and BOM.
func New(t testing.TB) *Env {
	t.Helper()
	pool := testenv.MigratedDB(t)
	shop := shopifyfake.New(fixtures.Catalog())
	t.Cleanup(func() {
		if v := shop.Violations(); len(v) > 0 {
			t.Errorf("Shopify fake recorded read-only violations: %v", v)
		}
		shop.Close()
	})
	clock := testenv.NewClock()
	client, err := shopify.NewWithEndpoint(shop.GraphQLURL(), shopifyfake.Token, shop.Client())
	if err != nil {
		t.Fatal(err)
	}
	return &Env{
		T: t, Pool: pool, Shop: shop, Clock: clock,
		Syncer: &syncer.Syncer{
			Pool: pool, Tenant: Tenant, Now: clock.Now,
			Source:      &shopify.Source{Client: client, Now: clock.Now},
			Composition: composition.CSVFile{Path: fixtures.MustExist(fixtures.KitsCSVPath())},
		},
	}
}

// Sync advances the clock a minute and runs a sync, failing the test on error.
func (e *Env) Sync() syncer.Result {
	e.T.Helper()
	e.Clock.Advance(time.Minute)
	r, err := e.Syncer.Run(context.Background())
	if err != nil {
		e.T.Fatalf("sync: %v", err)
	}
	return r
}

// Reader returns a catalog reader.
func (e *Env) Reader() *catalog.Reader { return &catalog.Reader{Pool: e.Pool, Tenant: Tenant} }
