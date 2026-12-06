# shop_product_portfolio

Operator catalog view and the two catalog write workflows for the commerce-intel
platform: browse the Shopify catalog (standalone products, multi-variant products, kits),
see inventory history and estimated unit economics, **reserve new SKUs** that follow the
[DevMoto SKU Construction Standard](https://github.com/hegarty/shop_docs/tree/main/docs/sku-guideline),
and **record suppliers** of inventory items. Shopify stays the system of record; this
service never writes to it.

Why it's built this way: [shop_docs ADR-0017](https://github.com/hegarty/shop_docs/blob/main/docs/adr/0017-product-portfolio-service.md)
and [`docs/adr/`](docs/adr/README.md). Working on it (human or agent):
[`docs/agent-brief.md`](docs/agent-brief.md), then [`SESSION.md`](SESSION.md).

## How it runs
```
CronJob /app/sync (15 min) ── read-only GraphQL ──► Shopify
      │ one transaction: projection, SKU history, inventory observations,
      ▼ kit composition (authoritative BOM only), reservation reconciliation
RDS commerce_intel, schema product_portfolio
      ▲
Deployment /app/portfolio (init: /app/migrate) ◄── kubectl port-forward ◄── operator
```

## Development
```bash
make verify          # the whole deterministic suite (provisions Postgres + Chromium itself)
make verify-twice    # twice from clean state, before a release
scripts/container-smoke.sh   # image + probes + migration/rollback path (needs Docker)
```
Run locally against your own throwaway Postgres:
```bash
export TENANT_ID=local DATABASE_HOST=localhost DATABASE_NAME=pp DATABASE_USER=postgres \
       DATABASE_PASSWORD=... DATABASE_SSLMODE=disable SESSION_COOKIE_INSECURE=1 \
       OPERATORS_JSON='{"session_key":"<base64 32 bytes>","operators":[{"id":"me","name":"Me","password_hash":"<go run ./cmd/hashpw>","roles":["admin"]}]}'
go run ./cmd/migrate && go run ./cmd/portfolio
```

## Configuration
| Variable | Purpose |
|---|---|
| `TENANT_ID` | Tenant (e.g. `devmoto`) |
| `DATABASE_SECRET_ID` | RDS secret (`commerce-intel/db-credentials`); local: `DATABASE_HOST/PORT/NAME/USER/PASSWORD` |
| `OPERATORS_SECRET_ID` | Operators + session key secret (web) |
| `SHOPIFY_SHOP_DOMAIN`, `SHOPIFY_CREDENTIALS_SECRET_ID` | Shop and read-only app credentials (sync) |
| `KIT_BOM_CSV` | Authoritative kit BOM export; unset in production (composition unavailable) |
| `SYNC_INTERVAL_MINUTES` | Used to flag stale data (3 missed syncs) |
| `OTEL_EXPORTER_OTLP_ENDPOINT`, `LOG_LEVEL` | Telemetry, logging |
