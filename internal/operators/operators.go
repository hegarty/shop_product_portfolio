// Package operators turns the operator IDs recorded on writes into display
// names for pages. In OIDC mode an ID is the identity provider's subject;
// its name is recorded at sign-in (migration 0006). Configured operators
// (password and single-operator modes) carry their names in configuration.
package operators

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Directory resolves operator IDs to names. Lookups are served from a
// cache refreshed at most every TTL; an unknown ID resolves to itself.
type Directory struct {
	Pool   *pgxpool.Pool
	Tenant string
	Static map[string]string // configured operators: ID → name
	TTL    time.Duration     // default 30s
	Log    *slog.Logger

	mu     sync.Mutex
	names  map[string]string
	loaded time.Time
}

// Name returns the display name for id, or id when none is known.
func (d *Directory) Name(id string) string {
	if d == nil || id == "" {
		return id
	}
	if n := d.Static[id]; n != "" {
		return n
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	ttl := d.TTL
	if ttl == 0 {
		ttl = 30 * time.Second
	}
	if d.Pool != nil && (d.names == nil || time.Since(d.loaded) > ttl || (d.names[id] == "" && time.Since(d.loaded) > time.Second)) {
		d.reload()
	}
	if n := d.names[id]; n != "" {
		return n
	}
	return id
}

func (d *Directory) reload() {
	d.loaded = time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	rows, err := d.Pool.Query(ctx, `SELECT operator_id, display_name FROM operator_names WHERE tenant_id=$1`, d.Tenant)
	if err != nil {
		if d.Log != nil {
			d.Log.Error("operator names", "error", err)
		}
		return
	}
	defer rows.Close()
	m := map[string]string{}
	for rows.Next() {
		var id, n string
		if rows.Scan(&id, &n) == nil {
			m[id] = n
		}
	}
	if rows.Err() == nil {
		d.names = m
	}
}
