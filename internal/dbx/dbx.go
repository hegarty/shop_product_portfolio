// Package dbx connects to Postgres inside Product Portfolio's own schema and
// applies its migrations.
//
// The service shares the platform's RDS database (commerce_intel) but keeps
// every table, including its schema_migrations bookkeeping, in the
// product_portfolio schema. shop_platform/db's runner records versions in an
// unqualified schema_migrations table; putting this service's tables on its
// own search_path keeps its version numbers from colliding with other
// services' (see docs/adr/0002).
package dbx

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/hegarty/shop_platform/db"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hegarty/shop_product_portfolio/migrations"
)

// Schema is the Postgres schema that holds every Product Portfolio table.
const Schema = "product_portfolio"

// migrationLockID is the advisory lock key serializing concurrent migrators
// (e.g. two pods' init containers). Arbitrary but fixed.
const migrationLockID int64 = 0x5050_4f52_5446 // "PPORTF"

// Config holds non-secret connection parameters. The password is passed
// separately so a Config can be logged.
type Config struct {
	Host     string
	Port     int
	Database string
	User     string
	// SSLMode defaults to "require", as shop_platform/db uses in production.
	// Tests against a local embedded Postgres use "disable".
	SSLMode  string
	MaxConns int32
}

// Connect opens a pool whose sessions use search_path=product_portfolio.
func Connect(ctx context.Context, cfg Config, password string) (*pgxpool.Pool, error) {
	if cfg.SSLMode == "" {
		cfg.SSLMode = "require"
	}
	if cfg.MaxConns == 0 {
		cfg.MaxConns = 10
	}
	u := url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(cfg.User, password),
		Host:   fmt.Sprintf("%s:%d", cfg.Host, cfg.Port),
		Path:   "/" + cfg.Database,
	}
	q := url.Values{}
	q.Set("sslmode", cfg.SSLMode)
	u.RawQuery = q.Encode()

	pc, err := pgxpool.ParseConfig(u.String())
	if err != nil {
		return nil, errors.New("dbx: invalid connection config") // never echo the DSN (it holds the password)
	}
	pc.MaxConns = cfg.MaxConns
	pc.MaxConnLifetime = 30 * time.Minute
	pc.ConnConfig.RuntimeParams["search_path"] = Schema
	pc.ConnConfig.RuntimeParams["application_name"] = "shop_product_portfolio"

	pool, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		return nil, fmt.Errorf("dbx: create pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("dbx: ping: %w", err)
	}
	return pool, nil
}

// Load returns the embedded migrations.
func Load() ([]db.Migration, error) { return db.LoadMigrations(migrations.FS) }

// LatestVersion is the highest embedded migration version — what /readyz
// expects the database to be at.
func LatestVersion() (int, error) {
	ms, err := Load()
	if err != nil {
		return 0, err
	}
	if len(ms) == 0 {
		return 0, nil
	}
	return ms[len(ms)-1].Version, nil
}

// withLock runs fn while holding the migration advisory lock on a dedicated
// connection, after making sure the schema exists.
func withLock(ctx context.Context, pool *pgxpool.Pool, fn func() error) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("dbx: acquire: %w", err)
	}
	defer conn.Release()
	// Lock first: CREATE SCHEMA IF NOT EXISTS is not safe under concurrency.
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", migrationLockID); err != nil {
		return fmt.Errorf("dbx: lock: %w", err)
	}
	defer func() { _, _ = conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", migrationLockID) }()
	if _, err := conn.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+Schema); err != nil {
		return fmt.Errorf("dbx: create schema: %w", err)
	}
	return fn()
}

// MigrateUp applies all pending migrations (idempotent, serialized).
func MigrateUp(ctx context.Context, pool *pgxpool.Pool) error {
	ms, err := Load()
	if err != nil {
		return err
	}
	return withLock(ctx, pool, func() error { return db.Migrate(ctx, pool, ms) })
}

// MigrateUpTo applies migrations up to and including version (used by the
// upgrade test to stand up an older schema).
func MigrateUpTo(ctx context.Context, pool *pgxpool.Pool, version int) error {
	ms, err := Load()
	if err != nil {
		return err
	}
	var sub []db.Migration
	for _, m := range ms {
		if m.Version <= version {
			sub = append(sub, m)
		}
	}
	return withLock(ctx, pool, func() error { return db.Migrate(ctx, pool, sub) })
}

// MigrateDown rolls back the most recent steps migrations.
func MigrateDown(ctx context.Context, pool *pgxpool.Pool, steps int) error {
	ms, err := Load()
	if err != nil {
		return err
	}
	return withLock(ctx, pool, func() error { return db.Rollback(ctx, pool, ms, steps) })
}

// CurrentVersion is the highest applied version (0 if none).
func CurrentVersion(ctx context.Context, pool *pgxpool.Pool) (int, error) {
	var v int
	err := pool.QueryRow(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&v)
	if err != nil {
		return 0, fmt.Errorf("dbx: current version: %w", err)
	}
	return v, nil
}
