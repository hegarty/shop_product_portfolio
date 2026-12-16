# 0005: SKU reservations — guideline version, comparison key, reconciliation

**Status:** Accepted 2026-12-06. Guideline governance: shop_docs ADR-0018.
**Amended 2026-12-16:** guideline v1.3; no open decisions; ACC review gate removed.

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

## Amendment (2026-12-15/16): guideline v1.3

- `internal/skuguide` implements v1.3 (shop_docs #25). The owner closed D1–D5 as
  recommended, so nothing is gated: former gates are now written-rule errors and
  `OpenDecisions` is empty.
- **Existing SKUs are frozen,** because the 3PL uses them. Imported legacy SKUs are
  labelled "frozen" and are never rewritten to v1.3. New SKUs follow v1.3.
- **Reservations keep their recorded version.** Those made under v1.2 still say v1.2.
- **ACC needs no extra confirmation (2026-12-16).** The app had required an "I reviewed
  the category" checkbox before reserving an ACC SKU. The owner judged it unwarranted,
  and it was removed (PR #26). The standard's §3 "last resort" note is shown as guidance
  only. Stored inputs that carry `category_reviewed` still decode.
- **GS1 at unit level: undecided.** The owner is waiting on the 3PL. Until it is decided,
  the app neither enforces nor stores GS1 identifiers.
