# Product Portfolio Agent — brief

You are the implementation and maintenance role for `shop_product_portfolio`. This brief
is everything a fresh session needs; it does not assume any earlier conversation. You are
not an autonomous production process: you change code, docs and prepared configuration,
and the owner performs production actions.

## 1. Start here (in order)
1. [`SESSION.md`](../SESSION.md) — current state, last verification result, open work.
2. [`docs/adr/`](adr/README.md) — this service's decisions (0001–0011).
3. shop_docs: [`docs/agent-topology.md`](https://github.com/hegarty/shop_docs/blob/main/docs/agent-topology.md)
   (who owns what across the platform), ADR-0017 (this service), ADR-0018 (SKU guideline),
   and its `SESSION.md`.
4. [`docs/acceptance-matrix.md`](acceptance-matrix.md) — what is verified and by which test.
5. Run `make verify` before changing anything, so you know the baseline.

## 2. What this service owns
| Kind | Data | Where |
|---|---|---|
| Authoritative | SKU reservations, suppliers, supplier ↔ inventory item links, audit events | `product_portfolio.sku_reservations`, `suppliers`, `supplier_inventory_items`, `audit_events` |
| Sign-in (ADR 0008) | Server-side sessions; operator display names for pages (from the ID token at sign-in) | `oidc_sessions`, `operator_names` |
| Authoritative (ADR 0009) | Financial source documents (bytes in S3 `DOCUMENTS_BUCKET`), extraction jobs, untrusted extraction drafts, reviewer corrections | `documents`, `document_jobs`, `document_extractions`, `extraction_edits` |
| Authoritative (interim) | Inventory observations (until shop_ingestor ADR-0016 lands) | `inventory_observations` |
| Projection of Shopify | products, variants, inventory items, locations, prices, unit costs, SKU history | `catalog_*` |
| Projection of a BOM feed | kit components (none in production yet) | `kit_components` |
| Derived, not stored (ADR 0011) | Items: variants grouped by SKU family across products (`/items`) | `internal/family` |

Shopify is the system of record for products, variants, SKUs, prices and costs. Operators
create products in Shopify. **This service never writes to Shopify.**

## 3. Where each input comes from
| Input | Source | Code |
|---|---|---|
| Catalog, prices, costs, stock levels | Shopify GraphQL Admin API `2026-10`, own read-only app `DevMoto-ProductPortfolio`, secret `commerce-intel/shopify/devmoto-portfolio` | `internal/shopify`, `cmd/sync` |
| Kit composition | Authoritative BOM feed (Handled) — **none configured**; `composition.None` in production | `internal/composition` |
| SKU rules | shop_docs `docs/sku-guideline/` (current v1.3) | `internal/skuguide` |
| Operator identity | `AUTH_MODE=single-operator` + `OPERATOR_ID` (deployed); dormant `operators` mode uses secret `commerce-intel/product-portfolio/devmoto-operators` | `internal/auth`, ADR 0003 |
| Database | RDS secret `commerce-intel/db-credentials`, schema `product_portfolio` | `internal/dbx`, `internal/runtime` |

## 4. What can mutate data
| Writer | May write | Guard |
|---|---|---|
| Operator workflow 1 — `POST /skus` (role `sku_reserver`/`admin`; in single-operator mode the one operator holds every role) | `sku_reservations`, `audit_events` | route table + `TestRoutes_*` |
| Operator workflow 2 — `POST /suppliers`, `POST /suppliers/{id}/items`, and (ADR 0010) `POST /suppliers/{id}/aliases`, `POST /suppliers/{id}/relationships` (role `supplier_editor`/`cost_approver`/`admin`) | `suppliers`, `supplier_inventory_items`, `supplier_item_relationships`, `supplier_aliases`, `audit_events` | same |
| Operator workflow 3 — `POST /documents`, `POST /documents/{id}/retry` (role `cost_reviewer`/`admin`) | `documents`, `document_jobs`, `audit_events` (+ S3 object) | same; ADR 0009 |
| Operator workflow 4 — `POST /documents/{id}/manual`, `POST /documents/{id}/corrections` (role `cost_reviewer`/`admin`) | `document_extractions` (manual draft), `extraction_edits`, `audit_events` | same; ADR 0009 |
| Operator workflow 5 — `POST /documents/{id}/supplier`, `/lines`, `/terms`: resolve a draft (role `cost_reviewer`/`cost_approver`/`admin`); the line form also stores the values a reviewer enters as corrections | `document_resolutions`, `extraction_edits`, `audit_events` | same; ADR 0010 |
| Operator workflow 6 — `POST /documents/{id}/approve`, `/reject`: approve a resolved draft into costs (role `cost_approver`/`admin`) | `invoices`, `invoice_lines`, `cost_records`, `suppliers`, `supplier_aliases`, `supplier_item_relationships`, `supplier_sku_mappings`, `document_rejections`, `audit_events` | same; ADR 0010 |
| Operator workflow 7 — `POST /cost-records/{id}/correct` (role `cost_approver`/`admin`) | `cost_records` (superseding row), `supplier_sku_mappings`, `supplier_item_relationships`, `audit_events` | same; ADR 0010 |
| Extraction worker (`cmd/extract`, Deployment) | `document_jobs`, `document_extractions`, audit; reads S3; calls Claude Sonnet 5.6 on Bedrock (Converse) through a management-account role (ADR 0009 amendment 2026-12-24); Nova 2 Lite is the fallback | internal only, not reachable from HTTP |
| Catalog sync (`cmd/sync`, CronJob) | catalog projection, observations, kit components, sync runs; reservation status (reconciliation) + audit | internal only, not reachable from HTTP |
| Migrations (`cmd/migrate`, init container) | schema | advisory lock |
| Everything else (all GETs, `POST /skus/preview`, login/logout) | nothing | `TestRoutes_ReadsDoNotWriteAndWritesStayInTheirTables` |

Never add a write route without an ADR, an `AllowedOperatorWrites` change and a matrix row.

## 5. Verification
- **One command:** `make verify` — gofmt, vet, build, then `go test ./... -race`. It
  provisions its own dependencies: embedded Postgres 16 per test binary (fresh migrated DB
  per test) and the Chromium revision pinned by go-rod in `go.mod`. No Docker, no live
  Shopify (a synthetic fake, `internal/shopify/shopifyfake`), fixed clock
  (`testenv.Clock`). Browser failures write a screenshot + HTML to `artifacts/`.
- Before a release: `make verify-twice` and record both results in SESSION.md.
- Extending: put setup in `internal/harness` (DB + fake + syncer + app + per-role
  logins); synthetic fixtures in `internal/fixtures` and `testdata/` (never real store
  data — the repo is public); browser tests in `acceptance/` act like an operator
  (navigate, fill, click, reload) and use the DB only to assert. Wait on page conditions
  (`MustElement`, `Wait(Eval(...))`), never sleep. Add every new test to the acceptance
  matrix (`TestAcceptanceMatrix_ReferencesRealTests` enforces it).

## 6. Changing the SKU guideline
Guideline changes start in shop_docs (new edition, never edit published ones). Then here,
in one PR: update `skuguide` tables/gates/`Version`, `build_test.go` fixtures, and the
`v1.x` assertions in `acceptance/`. Never derive a rule from examples or from catalog
patterns; an ambiguity becomes a gated open decision until the owner decides.

## 7. Validating a release
1. CI green (required `build` check runs the same steps as `make verify`, spelled out so
   github_policy-as-code recognises it), `make verify-twice` locally.
2. `scripts/container-smoke.sh` — image builds, init migration, `/healthz`, `/readyz`,
   sign-in, rollback path.
3. Owner pushes the image (ECR push role is a platform gap) and opens the promotion PR in
   `eks-prod-gitops` setting tag + digest in `apps/commerce-intel/shop-product-portfolio/`
   (first release also wires `apps/commerce-intel` into `clusters/eks-prod`).
4. After Flux applies: `EXPECT_IMAGE=... scripts/live-smoke.sh` (read-only).
5. Rollback: revert the promotion PR. Migrations are expand/contract, so the old image
   runs on the new schema.
Never apply Terraform, merge promotion PRs, or touch production data yourself.

## 8. Hand-offs
- AWS resources (ECR, secrets, Pod Identity): `eks-prod` → Infrastructure Agent; retention
  across `down`: `eks-lifecycle`.
- Manifests/promotion: `eks-prod-gitops` → Deployment Agent (human merge).
- Guideline text: shop_docs → Documentation Agent.
- Catalog-source handover when ADR-0016 lands: with the Ingestion Agent (ADR 0004 here).

## 9. Before you finish a session
Update SESSION.md (state, exact verification command and result, findings, open work),
add ADRs for durable decisions, update the acceptance matrix, and update shop_docs
`agent-topology.md` if a boundary or hand-off changed.
