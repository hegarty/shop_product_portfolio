// Package harness wires the deterministic test environment: an isolated
// migrated database, the synthetic Shopify fake, the kit BOM fixture, a
// fixed clock, and a syncer using the real read-only adapter. Integration
// and browser acceptance tests build on it.
package harness

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/composition"
	"github.com/hegarty/shop_product_portfolio/internal/costs"
	"github.com/hegarty/shop_product_portfolio/internal/documents"
	"github.com/hegarty/shop_product_portfolio/internal/extraction"
	"github.com/hegarty/shop_product_portfolio/internal/extraction/extractiontest"
	"github.com/hegarty/shop_product_portfolio/internal/fixtures"
	"github.com/hegarty/shop_product_portfolio/internal/shopify"
	"github.com/hegarty/shop_product_portfolio/internal/shopify/shopifyfake"
	"github.com/hegarty/shop_product_portfolio/internal/suppliers"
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
	// Financial documents (M2): in-memory blobs and a scripted model.
	Blobs *documents.Memory
	Model *extractiontest.Fake
	// StockLocation is passed to apps started afterwards (STOCK_LOCATION).
	StockLocation string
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
		T: t, Pool: pool, Shop: shop, Clock: clock, Blobs: &documents.Memory{}, Model: &extractiontest.Fake{},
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

// Docs returns the document store over the in-memory blobs.
func (e *Env) Docs() *documents.Store {
	return &documents.Store{Pool: e.Pool, Blobs: e.Blobs, Tenant: Tenant, Now: e.Clock.Now}
}

// Worker returns an extraction worker using the scripted model. log may be
// nil (discarded).
func (e *Env) Worker(log *slog.Logger) *extraction.Worker {
	if log == nil {
		log = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	return &extraction.Worker{Docs: e.Docs(), Model: e.Model, Log: log}
}

// Drain runs the worker until no job is ready now.
func (e *Env) Drain() {
	e.T.Helper()
	w := e.Worker(nil)
	for {
		ran, err := w.RunOnce(context.Background())
		if err != nil {
			e.T.Fatalf("worker: %v", err)
		}
		if !ran {
			return
		}
	}
}

// Costs returns the cost store (ADR 0010) over Docs.
func (e *Env) Costs() *costs.Store {
	return &costs.Store{Pool: e.Pool, Docs: e.Docs(), Tenant: Tenant, Now: e.Clock.Now}
}

// Suppliers returns the supplier store.
func (e *Env) Suppliers() *suppliers.Store {
	return &suppliers.Store{Pool: e.Pool, Tenant: Tenant, Now: e.Clock.Now}
}

// Extracted uploads a fixture, scripts the fake model with its draft and
// runs the worker, returning the document ID.
func (e *Env) Extracted(f extractiontest.Fixture, declared string) int64 {
	e.T.Helper()
	e.Model.Script(f.Bytes, f.Draft)
	d, _, err := e.Docs().Upload(context.Background(), documents.UploadRequest{
		Bytes: f.Bytes, Filename: f.Name + ".pdf", DeclaredType: declared, IdempotencyKey: "upload-" + f.Name, Actor: Reviewer})
	if err != nil {
		e.T.Fatalf("upload %s: %v", f.Name, err)
	}
	e.Drain()
	return d.ID
}

// Reader returns a catalog reader.
func (e *Env) Reader() *catalog.Reader { return &catalog.Reader{Pool: e.Pool, Tenant: Tenant} }
