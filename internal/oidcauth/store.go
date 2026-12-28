package oidcauth

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGStore keeps sessions in product_portfolio.oidc_sessions (migration
// 0003). Expired rows are purged opportunistically on Create.
type PGStore struct {
	Pool   *pgxpool.Pool
	Tenant string
}

// Create implements Store.
func (p *PGStore) Create(ctx context.Context, s Stored) error {
	if _, err := p.Pool.Exec(ctx, `DELETE FROM oidc_sessions WHERE expires_at < $1`, s.CreatedAt); err != nil {
		return err
	}
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `INSERT INTO oidc_sessions
		(id_hash, tenant_id, issuer, subject, display_name, roles, csrf, id_token, sid, created_at, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		s.IDHash, p.Tenant, s.Issuer, s.Subject, s.Name, s.Roles, s.CSRF, s.IDToken, s.SID, s.CreatedAt, s.ExpiresAt); err != nil {
		return err
	}
	// The name pages show for this operator ID (migration 0006).
	if s.Name != "" {
		if _, err := tx.Exec(ctx, `INSERT INTO operator_names (tenant_id, operator_id, display_name, updated_at)
			VALUES ($1,$2,$3,$4)
			ON CONFLICT (tenant_id, operator_id) DO UPDATE SET display_name = EXCLUDED.display_name, updated_at = EXCLUDED.updated_at`,
			p.Tenant, s.Subject, s.Name, s.CreatedAt); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// Get implements Store.
func (p *PGStore) Get(ctx context.Context, idHash []byte, now time.Time) (Stored, bool, error) {
	s := Stored{IDHash: idHash}
	err := p.Pool.QueryRow(ctx, `SELECT issuer, subject, display_name, roles, csrf, id_token, sid, created_at, expires_at
		FROM oidc_sessions WHERE id_hash = $1 AND tenant_id = $2 AND expires_at > $3`, idHash, p.Tenant, now).
		Scan(&s.Issuer, &s.Subject, &s.Name, &s.Roles, &s.CSRF, &s.IDToken, &s.SID, &s.CreatedAt, &s.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Stored{}, false, nil
	}
	return s, err == nil, err
}

// Delete implements Store.
func (p *PGStore) Delete(ctx context.Context, idHash []byte) (Stored, bool, error) {
	s := Stored{IDHash: idHash}
	err := p.Pool.QueryRow(ctx, `DELETE FROM oidc_sessions WHERE id_hash = $1 AND tenant_id = $2
		RETURNING issuer, subject, id_token`, idHash, p.Tenant).Scan(&s.Issuer, &s.Subject, &s.IDToken)
	if errors.Is(err, pgx.ErrNoRows) {
		return Stored{}, false, nil
	}
	return s, err == nil, err
}

// MemStore is an in-memory Store for tests and local development.
type MemStore struct {
	mu sync.Mutex
	m  map[string]Stored
}

// Create implements Store.
func (m *MemStore) Create(_ context.Context, s Stored) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.m == nil {
		m.m = map[string]Stored{}
	}
	m.m[string(s.IDHash)] = s
	return nil
}

// Get implements Store.
func (m *MemStore) Get(_ context.Context, h []byte, now time.Time) (Stored, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.m[string(h)]
	if !ok || !s.ExpiresAt.After(now) {
		return Stored{}, false, nil
	}
	return s, true, nil
}

// Delete implements Store.
func (m *MemStore) Delete(_ context.Context, h []byte) (Stored, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.m[string(h)]
	delete(m.m, string(h))
	return s, ok, nil
}

// Len reports the number of stored sessions (tests).
func (m *MemStore) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.m)
}
