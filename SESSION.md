# SESSION.md — running context for the Product Portfolio Agent

Read [`docs/agent-brief.md`](docs/agent-brief.md) first. Update this file at the end of
every session that changes state. Public repo: no store data, no secrets.

**Last updated: 2026-12-06** (initial build).

## Repository decision
Dedicated repo `hegarty/shop_product_portfolio` (ADR 0001; platform ADR-0017 in
shop_docs). Published 2026-12-06 (public). **Not yet in `github_policy-as-code`** — the
owner adds it so branch protection and required checks apply.

## Implemented
- Catalog sync (`cmd/sync`): read-only Shopify adapter (own app, 3 read scopes, write
  scopes refused), projection keyed on GIDs, SKU history, change-point inventory
  observations (on_hand / available), kit composition from an authoritative BOM source
  only (production: none → "unavailable"), reservation reconciliation. One transaction.
- UI (`cmd/portfolio`): sign-in (operators secret), catalog list with pagination and
  kind badges (standalone / multi-variant / kit / "-KIT name, no BOM" / blank SKU), product
  detail (variants, SKU namespace, price, cost + provenance, margin, suppliers, SKU
  history, kit components + kit cost), inventory item page (current states, history).
- Workflow 1 — reserve SKU: preview with guideline v1.2 issues/gates, collision checks
  (catalog incl. retired SKUs, reservations), idempotent submit, copy button, reservation
  page with match/conflict state.
- Workflow 2 — suppliers: create (idempotent, unique name), attach inventory items from a
  paginated picker (no duplicate links), links shown with current SKU/title.
- Schema in `product_portfolio` (migrations 0001–0002), audit trail for every write.

## Verification
- **Command:** `make verify` (provisions embedded Postgres 16.9 and go-rod's pinned
  Chromium revision 1321438; runs every test with `-race`).
- **2026-12-06:** `make verify-twice` from clean state — **run 1 PASS, run 2 PASS**
  (13 packages, 44 tests incl. 5 browser tests; ~60 s wall time each after the first
  download).
- First CI run on `main` (2026-12-06): `build` (= `make verify` on ubuntu-latest) and
  `govulncheck` passed; `docker` failed — Trivy found 26 HIGH stdlib CVEs in Go 1.26.0 —
  fixed by building with Go 1.26.10 (`toolchain go1.26.10`, image `golang:1.26.10-bookworm`;
  local Trivy 0.68.1: 0 HIGH/CRITICAL); `lint` (golangci-lint `latest`) flagged an
  unparsed `page` value in a redirect (fixed) and cookie false positives (annotated).
- `golangci-lint` latest: 0 issues. `scripts/container-smoke.sh`: PASS (image 72 MB;
  init migration → v2; /healthz, /readyz 200; sign-in; down 1 → /readyz 503; up → 200).
- **Verified with fixtures only:** Shopify (synthetic fake), kit BOM (synthetic CSV),
  operators, database (embedded / container Postgres).
- **Verified live:** nothing in production. Live inputs used read-only: the 2026-12-06
  `shop_backup` snapshot (catalog evidence for the guideline review — aggregates only,
  nothing committed), `terragrunt plan` of the new ECR/secret units, cluster status
  (ACTIVE).

## Rollout status: not deployed
Prepared as open PRs (nothing merged, applied or deployed):
- `eks-prod` `feat/product-portfolio`: ECR repo, secret shells
  `commerce-intel/shopify/devmoto-portfolio` and `commerce-intel/product-portfolio/devmoto-operators`
  (both plan: 1–2 to add), Pod Identity role (plans after the secrets exist).
- `eks-lifecycle` `feat/retain-product-portfolio`: ECR + both secrets retained across `down`
  (`graph` checked).
- `eks-prod-gitops` `feat/shop-product-portfolio`: `apps/commerce-intel/` manifests
  (kubeconform-valid for k8s 1.37), not wired into `clusters/eks-prod`; `validate.sh` now
  also checks `apps/*`.
- `shop_docs` `docs/product-portfolio`: ADR-0017/0018, agent topology, versioned guideline
  (v1.1, v1.2), invoice-cost integration point, SESSION update.

## Unresolved dependencies (owner)
1. Add this repo to `github_policy-as-code`; review/merge the PRs: shop_docs#15,
   eks-prod#30, eks-lifecycle#12, eks-prod-gitops#2.
2. Create Dev Dashboard app `DevMoto-ProductPortfolio` (read_products, read_inventory,
   read_locations only), install it, populate its secret; populate the operators secret.
3. Apply the eks-prod units via eks-lifecycle (never by an agent).
4. Image push path (ADR-0013 OIDC roles) — platform gap blocking every app.
5. SKU guideline decisions D1–D5 (shop_docs `docs/sku-guideline/current.html` §16).
6. Authoritative kit BOM feed from Handled — none; composition shows unavailable.
7. Platform: shared `public.schema_migrations` collision (ingestor/analytics), dedicated
   DB roles per service, network policies for `commerce-intel`.

## Findings worth remembering
- Session cookies use `Max-Age`, not `Expires`: with the fixed test clock the browser
  discarded an `Expires` cookie — the same failure a skewed server clock would cause.
- `CREATE SCHEMA IF NOT EXISTS` races under concurrent migrators; the advisory lock is
  taken first.
- Live catalog evidence (2026-12-06): 584 variants — 227 category-first, 165 `sku-`,
  68 `DM-`, 40 `MXW-`, 26 model-first kits, 58 other legacy; 0 blank; 0 case duplicates.
