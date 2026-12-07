# 0004: Read-only Shopify adapter and catalog projection (interim source)

**Status:** Accepted 2026-12-06. Superseded in part when shop_ingestor's ADR-0016 catalog
and inventory state exist (handover below).

## Context
The existing Shopify-backed ingestion path does not provide the catalog: ADR-0016 is
unbuilt, and `shop_backup` snapshots are daily history that must not become live state
(ADR-0015) and lack inventory item IDs.

## Decision
- Own Dev Dashboard app `DevMoto-ProductPortfolio`, scopes `read_products`,
  `read_inventory`, `read_locations`; client-credentials grant each run; credentials in
  `commerce-intel/shopify/devmoto-portfolio`.
- Read-only by construction: `Query` refuses any document containing `mutation` or
  `subscription` before any request; the documents sent are a fixed list
  (`shopify.Queries`); the token exchange fails if any `write_*` scope was granted. The
  synthetic fake records any violation and every harness test fails on one.
- A CronJob (every 15 min) reads the full catalog and applies it in one transaction:
  upserts keyed on product/variant/inventory-item GIDs, `removed_at` instead of deletes,
  SKU history, refuses an empty catalog.
- Exact imported values are stored (`sku` as-is; blank → NULL, flagged, never assigned).

## Implementation status
- **2026-12-06:** the owner created the Dev Dashboard app `DevMoto-ProductPortfolio` and
  installed it on the store. The owner created `commerce-intel/shopify/devmoto-portfolio`
  by hand with `{"client_id", "client_secret"}`; it was then imported into the eks-prod
  unit's Terraform state (eks-prod#31), so Terraform manages the secret but never its value.
- Granted scopes are not inspected by hand. Every sync's token exchange checks them
  (`shopify.CheckScopes`) and fails before reading anything if a required read scope is
  missing or any `write_*` scope is present, so the first sync run is the scope check.
  Changing scopes later needs a reinstall (as for `DevMoto-BackUps`, shop_docs ADR-0015).

## Handover
When the ingestor maintains `products`/`product_variants`/`inventory_levels` and emits
`catalog.*`/`inventory.changed`, implement `catalog.Source` over those, switch the sync,
retire the app and its secret, and update shop_docs agent-topology.md.
