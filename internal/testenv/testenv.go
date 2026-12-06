// Package testenv provisions isolated dependencies for the deterministic
// suite: a pinned embedded Postgres (same major version as the RDS
// instance) per test binary, and a freshly created, migrated database per
// test. Nothing here talks to a shared or live system.
package testenv

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ep "github.com/fergusstrange/embedded-postgres"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hegarty/shop_product_portfolio/internal/dbx"
)

// PostgresVersion matches RDS commerce-intel's engine major version (16).
const PostgresVersion = ep.V16

const (
	user     = "portfolio"
	password = "test-only-password"
)

var (
	mu      sync.Mutex
	started *ep.EmbeddedPostgres
	port    uint32
	dbSeq   atomic.Int64
)

// Main wraps a package's TestMain: it starts Postgres lazily on first use
// and always stops it, returning the tests' exit code.
func Main(m *testing.M) int {
	code := m.Run()
	mu.Lock()
	defer mu.Unlock()
	if started != nil {
		if err := started.Stop(); err != nil {
			fmt.Fprintln(os.Stderr, "testenv: stopping postgres:", err)
			if code == 0 {
				code = 1
			}
		}
		started = nil
	}
	return code
}

func freePort() (uint32, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	return uint32(l.Addr().(*net.TCPAddr).Port), nil //nolint:gosec // TCP ports fit in uint16
}

func ensureStarted(t testing.TB) {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	if started != nil {
		return
	}
	p, err := freePort()
	if err != nil {
		t.Fatalf("testenv: free port: %v", err)
	}
	runtime, err := os.MkdirTemp("", "portfolio-pg-")
	if err != nil {
		t.Fatalf("testenv: temp dir: %v", err)
	}
	cfg := ep.DefaultConfig().
		Version(PostgresVersion).
		Port(p).
		Username(user).Password(password).Database("postgres").
		RuntimePath(filepath.Join(runtime, "rt")).
		DataPath(filepath.Join(runtime, "data")).
		StartTimeout(60 * time.Second).
		Logger(nil)
	pg := ep.NewDatabase(cfg)
	if err := pg.Start(); err != nil {
		t.Fatalf("testenv: start embedded postgres %s: %v", PostgresVersion, err)
	}
	started, port = pg, p
}

// Config returns connection settings for database name.
func Config(name string) dbx.Config {
	return dbx.Config{Host: "127.0.0.1", Port: int(port), Database: name, User: user, SSLMode: "disable", MaxConns: 20}
}

// Password is the throwaway password of the embedded instance.
func Password() string { return password }

// NewDatabase creates an empty database and returns its name. It is dropped
// when the test ends.
func NewDatabase(t testing.TB) string {
	t.Helper()
	ensureStarted(t)
	ctx := context.Background()
	admin, err := dbx.Connect(ctx, Config("postgres"), password)
	if err != nil {
		t.Fatalf("testenv: connect admin: %v", err)
	}
	defer admin.Close()
	name := fmt.Sprintf("t_%d_%d", os.Getpid(), dbSeq.Add(1))
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("testenv: create database: %v", err)
	}
	t.Cleanup(func() {
		a, err := dbx.Connect(context.Background(), Config("postgres"), password)
		if err != nil {
			return
		}
		defer a.Close()
		_, _ = a.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
	})
	return name
}

// Pool opens a pool on database name, closed when the test ends.
func Pool(t testing.TB, name string) *pgxpool.Pool {
	t.Helper()
	p, err := dbx.Connect(context.Background(), Config(name), password)
	if err != nil {
		t.Fatalf("testenv: connect %s: %v", name, err)
	}
	t.Cleanup(p.Close)
	return p
}

// MigratedDB returns a pool on a fresh, fully migrated database.
func MigratedDB(t testing.TB) *pgxpool.Pool {
	t.Helper()
	p := Pool(t, NewDatabase(t))
	if err := dbx.MigrateUp(context.Background(), p); err != nil {
		t.Fatalf("testenv: migrate: %v", err)
	}
	return p
}

// Clock is a fixed, manually advanced clock.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// NewClock starts at a fixed instant.
func NewClock() *Clock {
	return &Clock{now: time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)}
}

// Now returns the current fake time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the clock forward.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// Count returns SELECT count(*) for a table in the product_portfolio schema.
func Count(t testing.TB, p *pgxpool.Pool, table string) int {
	t.Helper()
	if strings.ContainsAny(table, " ;'\"") {
		t.Fatalf("bad table %q", table)
	}
	var n int
	if err := p.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}
