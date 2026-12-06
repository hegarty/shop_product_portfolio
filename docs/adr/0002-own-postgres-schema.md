# 0002: Own Postgres schema in the shared RDS database

**Status:** Accepted 2026-12-06.

## Context
The platform has one RDS instance (`commerce_intel`). `shop_platform/db` records applied
migrations in an unqualified `schema_migrations` table; services that share a schema share
that table and skip each other's overlapping version numbers (found while building this
service; recorded in shop_docs ADR-0017). `public.tenants` belongs to `shop_ingestor`,
which is not deployed.

## Decision
- Every table, including `schema_migrations`, lives in schema `product_portfolio`; pool
  sessions set `search_path=product_portfolio` (`internal/dbx`). `shop_platform/db`'s
  runner is reused unchanged.
- Migrations are serialized by a Postgres advisory lock (two pods' init containers).
- `tenant_id` on every table (ADR-0007) without an FK to `public.tenants`, so this service
  can release independently. Add the FK once the ingestor's schema is deployed.
- Connects with the RDS secret `commerce-intel/db-credentials` (the master user, as every
  service does today). A dedicated least-privilege DB role is a platform follow-up.

## Consequences
Checked by `TestMigrations_CoexistsWithOtherServices` and `TestMigrations_ConcurrentMigrators`.
