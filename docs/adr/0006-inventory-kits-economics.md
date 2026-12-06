# 0006: Inventory observations, kit composition and economics

**Status:** Accepted 2026-12-06.

## Inventory
- No authoritative stock history exists on the platform (ADR-0016 unbuilt; backups are
  daily snapshots). The catalog sync already reads levels, so it records them — no
  additional poller. Product Portfolio owns these observations until the handover in
  ADR 0004.
- Stored as change points per item × location × metric (`on_hand`, `available` — never
  combined) with source, source `updatedAt`, first observed and last confirmed. Unchanged
  re-observation only advances `last_confirmed_at` (idempotent).
- A metric Shopify did not report is not recorded (never a zero). States shown: reported
  (incl. a reported 0), *not reported since…* (stale), *no data*.

## Kits
- Composition only from an authoritative BOM (`catalog.CompositionSource`). Production
  default is `composition.None` → kits show "composition unavailable". A `-KIT` suffix is
  labelled as naming only. `KIT_BOM_CSV` may point at a provider export only after an ADR
  confirms it is authoritative.
- Components resolve to stable inventory item IDs by comparison key; unresolved ones are
  shown as such; composition rows are replaced each sync.

## Economics
- Price: Shopify variant price (shop currency). Cost: Shopify `inventoryItem.unitCost`,
  with provenance and observation time; missing cost shown explicitly.
- Exact decimals (`math/big.Rat`); gross profit 2 dp and margin 1 dp, half away from zero.
  No figure on currency mismatch, missing input or zero price. Kit cost = Σ qty × unit
  cost; incomplete when any component is unresolved, uncosted or in another currency.
- Estimates only; invoice costs and realized P&L are out of scope.
