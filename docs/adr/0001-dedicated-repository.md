# 0001: A dedicated repository and its ownership boundaries

**Status:** Accepted 2026-12-06. Platform record: shop_docs ADR-0017.

## Context
No existing repository fit: `shop_ingestor` is a headless event pipeline whose catalog
work (ADR-0016) is unbuilt; `shop_analytics` is a job framework; `shop_backup` is a Lambda
that must never write RDS. Product Portfolio owns a schema, a UI, two operator write
workflows and its own release.

## Decision
`hegarty/shop_product_portfolio` owns:
- **Authoritative:** SKU reservations, suppliers, supplier ↔ inventory item links, the
  audit trail of those writes, and (interim, ADR 0004/0006) inventory observations.
- **Projection only:** products, variants, inventory items, locations, prices, costs —
  Shopify is the system of record.
- **Operator writes:** exactly two workflows (reserve SKU; create supplier + attach
  items). Enforced by `TestRoutes_MutationSurface`.
- **Never writes:** Shopify, other services' tables, S3, Redpanda.

## Consequences
New workflows (e.g. invoice-cost approval, shop_docs `invoice-cost-integration.md`) need
an ADR here, a platform ADR if boundaries move, and updates to the acceptance matrix.
