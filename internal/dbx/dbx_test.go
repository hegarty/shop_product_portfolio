package dbx_test

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hegarty/shop_product_portfolio/internal/dbx"
	"github.com/hegarty/shop_product_portfolio/internal/testenv"
)

func TestMain(m *testing.M) { os.Exit(testenv.Main(m)) }

var allTables = []string{
	"sync_runs", "catalog_locations", "catalog_products", "catalog_inventory_items",
	"catalog_variants", "catalog_sku_history", "kit_components", "inventory_observations",
	"audit_events", "sku_reservations", "suppliers", "supplier_inventory_items",
}

func tablesIn(t *testing.T, ctx context.Context, name string) map[string]bool {
	t.Helper()
	p := testenv.Pool(t, name)
	rows, err := p.Query(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema = $1`, dbx.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		got[n] = true
	}
	return got
}

// TestMigrations_CleanInstall: an empty database migrates to the latest
// version, every table lands in the product_portfolio schema (none in
// public), and re-running is a no-op.
func TestMigrations_CleanInstall(t *testing.T) {
	ctx := context.Background()
	name := testenv.NewDatabase(t)
	p := testenv.Pool(t, name)
	if err := dbx.MigrateUp(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := dbx.MigrateUp(ctx, p); err != nil {
		t.Fatalf("second MigrateUp: %v", err)
	}
	latest, _ := dbx.LatestVersion()
	if v, _ := dbx.CurrentVersion(ctx, p); v != latest {
		t.Fatalf("version = %d, want %d", v, latest)
	}
	got := tablesIn(t, ctx, name)
	for _, tb := range append(allTables, "schema_migrations") {
		if !got[tb] {
			t.Errorf("table %s missing from schema %s", tb, dbx.Schema)
		}
	}
	var publicTables int
	if err := p.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema='public'`).Scan(&publicTables); err != nil {
		t.Fatal(err)
	}
	if publicTables != 0 {
		t.Errorf("%d tables created in public; everything must live in %s", publicTables, dbx.Schema)
	}
}

// TestMigrations_CoexistsWithOtherServices: another service's
// public.schema_migrations at overlapping versions must not make this
// service skip its own migrations (the platform's shared-table hazard).
func TestMigrations_CoexistsWithOtherServices(t *testing.T) {
	ctx := context.Background()
	name := testenv.NewDatabase(t)
	p := testenv.Pool(t, name)
	if _, err := p.Exec(ctx, `CREATE TABLE public.schema_migrations (version INT PRIMARY KEY, name TEXT NOT NULL, applied_at TIMESTAMPTZ NOT NULL DEFAULT now());
		INSERT INTO public.schema_migrations (version, name) VALUES (1,'create_tenants'),(2,'create_shopify_stores'),(3,'x')`); err != nil {
		t.Fatal(err)
	}
	if err := dbx.MigrateUp(ctx, p); err != nil {
		t.Fatal(err)
	}
	got := tablesIn(t, ctx, name)
	if !got["sku_reservations"] || !got["catalog_products"] {
		t.Fatalf("migrations skipped because of another service's versions: %v", got)
	}
}

// TestMigrations_UpgradeFromPreviousRelease: data written under migration
// 0001 survives upgrading to the latest version, and the full down/up round
// trip works (the rollback path).
func TestMigrations_UpgradeFromPreviousRelease(t *testing.T) {
	ctx := context.Background()
	name := testenv.NewDatabase(t)
	p := testenv.Pool(t, name)
	if err := dbx.MigrateUpTo(ctx, p, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(ctx, `INSERT INTO catalog_products (tenant_id, product_id, handle, title, vendor, product_type, status, first_seen_at, last_seen_at)
		VALUES ('t','gid://shopify/Product/1','h','Kept','V','','ACTIVE',now(),now())`); err != nil {
		t.Fatal(err)
	}
	if err := dbx.MigrateUp(ctx, p); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	if n := testenv.Count(t, p, "catalog_products"); n != 1 {
		t.Fatalf("catalog_products rows after upgrade = %d, want 1", n)
	}
	latest, _ := dbx.LatestVersion()
	if err := dbx.MigrateDown(ctx, p, latest); err != nil {
		t.Fatalf("down: %v", err)
	}
	if v, _ := dbx.CurrentVersion(ctx, p); v != 0 {
		t.Fatalf("after full rollback version = %d", v)
	}
	if err := dbx.MigrateUp(ctx, p); err != nil {
		t.Fatalf("re-up: %v", err)
	}
}

// TestMigrations_ConcurrentMigrators: two pods migrating at once (init
// containers) both succeed and apply each migration once.
func TestMigrations_ConcurrentMigrators(t *testing.T) {
	ctx := context.Background()
	name := testenv.NewDatabase(t)
	p1, p2 := testenv.Pool(t, name), testenv.Pool(t, name)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, pool := range []*pgxpool.Pool{p1, p2} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = dbx.MigrateUp(ctx, pool)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("migrator %d: %v", i, err)
		}
	}
	latest, _ := dbx.LatestVersion()
	if n := testenv.Count(t, p1, "schema_migrations"); n != latest {
		t.Errorf("schema_migrations rows = %d, want %d", n, latest)
	}
}
