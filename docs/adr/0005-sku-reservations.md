# 0005: SKU reservations — guideline version, comparison key, reconciliation

**Status:** Accepted 2026-12-06. Guideline governance: shop_docs ADR-0018.

## Decision
- `internal/skuguide` implements exactly the guideline version in shop_docs
  `docs/sku-guideline/CURRENT` (v1.2). Written rules are errors; open decisions D1–D4 are
  gates (previewable, not reservable); D5 is informational. Examples are test fixtures only.
- **Comparison key:** trimmed, upper-cased. A proposal collides with any SKU any catalog
  item has *ever* carried (`catalog_sku_history`, so retired SKUs are never repurposed) and
  with every reservation. Strictest reading of "validate uniqueness".
- **Local uniqueness is transactional:** reserve and reconciliation share a per-tenant
  advisory lock; `UNIQUE(tenant_id, sku_key)` backs it. Duplicate form submissions are
  idempotent by a per-form key; same key with different values is refused.
- **Shopify can't be reserved.** On each sync, a reservation whose key matches exactly one
  active variant becomes `matched` to that variant's stable IDs (kept if the SKU later
  changes); more than one → `conflict` with candidates, attached to none; resolved
  automatically when the duplicate is fixed. Reconciliation is audited as
  `system:catalog-sync`.
- Each reservation stores its inputs and `guideline_version`.

## Consequences
No release/cancel workflow (out of scope: exactly two write workflows). A reservation never
claimed in Shopify stays `reserved`.
