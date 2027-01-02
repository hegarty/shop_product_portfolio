# SESSION.md — running context for the Product Portfolio Agent

Read [`docs/agent-brief.md`](docs/agent-brief.md) first. Update this file at the end of
every session that changes state. Public repo: no store data, no secrets.

**Last updated: 2027-01-02** (staging and production run `v20270102-cc99b9dc7b6a` with `API_ENABLED=true`: the read-only JSON API of ADR 0012 step 6a, on top of invoice rules B17–B20, `prompt-v5`, item sales, unit cost and gross margin; schema version 7.)

## API rollout and step 6b: guideline, reservations, suppliers (2027-01-02)
**Rollout of 6a (checked live):**
- `eks-prod` was recreated at 11:00 on 2027-01-02, so the kubeconfig was refreshed.
- `v20270102-cc99b9dc7b6a` (`main` at `cc99b9d`, #65–#70) is arm64, checked in ECR. It
  has no migration.
- **Staging:** eks-prod-gitops#53 sets the image and `API_ENABLED=true`. Flux applied
  `e71707a`. Signed out, `/readyz` is 200, `/api/v1/session` and `/api/v1/products` are
  401 `unauthenticated` problems, and `/catalog` still redirects to sign-in.
- **Production:** eks-prod-gitops#54, the same image and switch. Flux applied `d3b7d9f`.
  The web, the extract worker and the sync CronJob run the new digest. Signed out, the
  same checks pass. The owner has no staging account, so the signed-in check is the
  owner's, in production.

**What 6b adds:**
- **Read operations:**
  - `GET /sku-guideline` (`skuguide` version, tables and decisions);
  - `GET /sku-reservations` (cursor, newest first) and `GET /sku-reservations/{id}`;
  - `GET /suppliers`, `/suppliers/{id}` and `/suppliers/{id}/items`;
  - `/suppliers/{id}/aliases` and `/relationships` (only with `FINANCE_ENABLED`, else a
    404 `finance_disabled`, as on the page);
  - `/suppliers/{id}/invoices` (`finance:read`);
  - `GET /extraction-models`.
- **Domain:** `reservations.ListAfter` (keyset on `(reserved_at, id)`),
  `reservations.ErrNotFound` and `ErrInvalidPage`.
- **Problems:** an unknown `/api/v1` path is now a 404 problem, not the plain-text 404.
- **Still to come:** `POST /sku-reservations:preview` arrives with the first API writes
  (step 9, which brings the CSRF check); 6c is bearer tokens.
- **`make verify`:** pass.
- **Tests:** `TestAPI_GuidelineAndReservations`, `TestAPI_SupplierReads`,
  `TestListAfter_PagesNewestFirst`; the role test and the reads-don't-write test cover
  the new routes. Matrix K4 updated.

## API step 6a: read-only catalog, items and sales (2027-01-01; behind `API_ENABLED`; not deployed)
Source: ADR 0012, plan section 2.2 and section 8 step 6. Step 6 is split in three:
- **6a (this):** catalog, items, sales, sync status;
- **6b:** SKU guideline, reservations, suppliers;
- **6c:** bearer tokens for machine clients.

What 6a adds:
- **New operations in `api/openapi.yaml`:**
  - `GET /products` (cursor over `catalog.ProductsAfter`; `cost=missing` and `supplier=`
    need `finance:read`, else a 403 `finance_filter`);
  - `GET /products/{id}`, `GET /inventory-items/{id}`, `GET /inventory-items/{id}/history`;
  - `GET /sync-status`;
  - `GET /items` (cursor and `q=`), `GET /items/{key}`, `GET /items/{key}/sales`.
- **Same rules as the pages:** handlers call the same domain code, so the pages and the
  API agree:
  - `valuation.Value`, `valuation.Kit` and `valuation.Reader.Item` for costs;
  - `items.GroupVariants`, `ApplyCosts` and `GrossMarginOf` for items;
  - `sales.Summarize` for sales.

  Cost fields, financials, net sales and the gross margin appear only with
  `finance:read`, and are left out rather than null.
- **Cursors** are opaque: base64url JSON of the store's keyset cursor. A foreign cursor
  is a 400 `invalid_cursor`.
- **Small domain additions:**
  - `valuation.Item.Margin`;
  - `sales.MonthRow.Month` (`YYYY-MM`), and `sales.SKURow.Code` and `Inactive` (machine
    fields beside the display labels);
  - `items.Group.Matches` (the `q` search).
- **Not in 6a:** the list of ungrouped (loose) SKUs on `/items`. It's additive later.
- **New tests:** `TestAPI_CatalogReads`, `TestAPI_ItemsAndSales`,
  `TestAPI_EveryRouteByRole` (every route × every role, and no session). Every response
  is validated against the spec. The reads-don't-write test covers every new route.
  Matrix K4 and K5 are updated.
- **Test fix: `internal/sales` leaked one embedded Postgres per run.** It had no
  `TestMain`, so `testenv.Main` never stopped it.
  - 24 orphaned instances, dating from 2026-12-29, used up the machine's System V shared
    memory (`kern.sysv.shmmni` = 32), so `initdb` failed in later runs.
  - I stopped them (SIGTERM; they were temp-dir test databases with no parent) and added
    the `TestMain`. A full run now leaves none.
- **`make verify`:** pass.

## API step 5: the API skeleton (2026-12-31; off unless `API_ENABLED=true`; not deployed)
Source: ADR 0012 and the plan's section 8 step 5.
- **`api/openapi.yaml`** (OpenAPI 3.1, hand-written): `GET /session`, the `Problem`,
  `Decimal` and `Money` schemas. Each operation carries `x-permission` (and, for a write,
  `x-workflow`).
- **Generation:** `internal/api/api.gen.go` from `oapi-codegen` v2.9.0 (`std-http`,
  strict server, models), committed. It's a `go tool` in `go.mod`; regenerate with
  `go generate ./internal/api`.
- **`internal/api`:**
  - `Routes()` lists each operation with its permission and workflow;
  - `GetSession` returns the operator, roles, permissions, `expiresAt` and the CSRF token;
  - `WriteProblem` and `Classify` map each typed domain error to one RFC 9457 code.
- **`internal/web`:**
  - API routes join the route table as `Route{API: true}`, so the host check, sign-in and
    permission apply;
  - API failures are problems, and no session is a 401, not a redirect;
  - `Handler()` refuses an API route that isn't GET until the CSRF-header path lands with
    the first write (step 9).
- **`auth.Session.Expires`:** from the signed cookie and the OIDC session store. It's
  zero in single-operator mode.
- **`API_ENABLED`** (`runtime.Config.APIEnabled`): off by default, so production is
  unchanged until eks-prod-gitops sets it. The harness turns it on.
- **Dependencies:** `oapi-codegen` v2.9.0 (tool and codegen library), `kin-openapi`
  v0.154.0 (spec loading and response validation in tests), `oapi-codegen/runtime`
  v1.10.1, `go.yaml.in/yaml/v4` (tests).
- **Deferred:**
  - the TypeScript client, to step 7, when `web/` exists;
  - bearer tokens for machine clients, to step 6 with the read-only API (K5);
  - `X-App-Version`, to step 7 with the version banner.
- **New tests:**
  - `TestAPI_SpecMatchesRoutes`, `TestAPI_SpecLint`, `TestAPI_GeneratedCodeIsCurrent`;
  - `TestAPI_Session`, which validates every response against the spec;
  - `TestClassify_EveryDomainErrorHasOneCode`;
  - `TestRoutes_MutationSurface` gains `AllowedAPIWrites` (empty) and the API-off check,
    and the reads-don't-write test includes `/api/v1/session`.

  Matrix K1, K2, K3 and K6 are filled.
- **`make verify`:** pass.

## ADR 0012 accepted: a JSON API and an app front end (2026-12-31; docs only)
Source: `shop_docs/docs/plans/api-and-app-frontend.md`, section 8 step 1 and section 9.1.
- **Owner decisions D1–D12, all as recommended** (2026-12-31), recorded in
  [ADR 0012](docs/adr/0012-json-api-and-app-front-end.md):
  - D1 `Idempotency-Key` on every API `POST`, `api_idempotency` for writes without a key;
  - D2 `If-Match` with the review version on API review writes and approval;
  - D3 job run ids and history;
  - D4 read-only machine clients, none until a named consumer;
  - D5 12 h absolute sessions;
  - D6 sync status read-only;
  - D7 the document stays a download;
  - D8 today's tokens, owner sign-off on the design page;
  - D9 `web/` in this repo;
  - D10 go-rod;
  - D11 Node in `make verify` (`verify-go` for Go-only work);
  - D12 `net/http` + `oapi-codegen` + `kin-openapi`.
- **Matrix:** section K (K1–K10) reserved for the API and the app, one row per check the
  steps will add; they name no tests yet. New row G3.
- **New test:** `TestADRs_IndexedWithStatus` (every ADR is in the README index and has a
  status line).
- **Next:** step 5, the API skeleton behind `API_ENABLED`.
- **Confirmed against production (2026-12-31):** `STOCK_LOCATION` = `NJ Warehouse` matches
  a real Shopify location (a read-only query through `catalog.ActiveVariants` found it).
- **`make verify`:** pass.

## API step 4: keyset paging for products and documents (2026-12-30, no behavior change; not deployed)
Source: `shop_docs/docs/plans/api-and-app-frontend.md`, section 2.3 and section 8 step 4.
Step 3 merged as #66. No ADR.
- **`catalog.Reader.ProductsAfter(ctx, filter, after, limit)`:** pages in the list order,
  `lower(title)` then product ID, by key: `(lower(p.title), p.product_id) > (…)`. It
  returns the next `ProductCursor{Title, ID}`, or nil on the last page.
  - `ListProductsFiltered` and `ProductsAfter` share one query builder, so the filters
    (`MissingCost`, `SupplierID`) and the row are the same. The catalog page keeps page
    and offset.
- **`documents.Store.Page(ctx, filter, after, limit)`:** newest first, then the higher ID,
  by key. It returns the next `DocumentCursor{UploadedAt, ID}`.
  - `DocumentFilter.Status` filters by the operator status `Document.Status()` shows;
    `documents.Statuses` maps each to its job state. An unknown status is `ErrInvalid`.
  - `List(limit)` (the documents page, 200) runs the same query with no cursor.
- **Limits:** 1 to `MaxPage` (200) in both, else `ErrInvalid`. Encoding the cursor as an
  opaque string is the API's (step 5).
- **Unchanged:** routes, `AllowedOperatorWrites`, page output. No HTTP or browser test
  changed.
- **New tests (integration):** `TestProductsAfter_KeysetMatchesListOrder` (titles that
  differ only in case; products synced between pages),
  `TestDocumentsPage_KeysetOrderFilterAndConcurrentUploads` (ties on upload time; uploads
  between pages; status filter). Mapped to A2.
- **`make verify`:** pass. `golangci-lint` is not installed locally, so CI's lint job
  checks it.

## API step 3: valuation, items and sales roll-ups moved into the domain (2026-12-30, no behavior change; not deployed)
Source: `shop_docs/docs/plans/api-and-app-frontend.md`, section 8 step 3. Step 2 merged
as #65. No ADR.
- **`internal/valuation` (new):** the cost precedence and labels (ADR 0010, B3/B4), the
  unit margin label and its "before freight and duty" suffix.
  - `Value`, `Cost`, `Shown`, `Display`, `MarginLabel`.
  - `Kit` costs a kit's components.
  - `Reader.Item` builds an inventory item's financials.
  - The product, inventory-item and item pages call it; `pickCost`, `marginLabel`,
    `display` and `itemFinancials`' composition are gone from `internal/web`.
- **`internal/items` (new):** grouping by SKU family, the title rule, totals,
  `ApplyCosts` (stock value, cost range), `AttachSales`, `GrossMarginOf` and `Sorted`.
  - `TestItemTitle_SharedWordsWithoutFitment` moved with `Title`, with its name and cases
    unchanged.
  - `internal/web/margin.go` is removed.
- **`sales.Summarize`:** the 24-month window, channel roll-ups and retired-SKU folding.
  `itemSales` in `web` now only reads and attaches.
- **`suppliers.ErrMissingKey`** replaces the handler's match on the error text
  "idempotency key". It still covers a missing actor, as before.
- **Unchanged:** routes, `AllowedOperatorWrites`, page output. No HTTP or browser test
  changed.
- **New tests:** `TestValue_PrecedenceAndLabels`, `TestKit_ComponentsByPrecedence`,
  `TestGroupVariants_TotalsAndLoose`, `TestApplyCosts_ValueRangeAndMargin`,
  `TestSummarize_WindowRollupsAndRetired`, plus `ErrMissingKey` cases in
  `TestSuppliers_CreateValidatesAndIsIdempotent`. Mapped to I14, J1, J3 and J4.
- **`make verify`:** pass. `golangci-lint` is not installed locally, so CI's lint job
  checks it.

## API step 2: review and correction logic moved into the domain (2026-12-30, no behavior change; not deployed)
Source: shop_docs#35 (draft plan `docs/plans/api-and-app-frontend.md`, section 8 step 2).
No ADR: nothing a user sees, no route, no write workflow changes.
- **Moved:**
  - **Review lines:** `costs.Review.Lines()` (`internal/costs/lines.go`) is the per-line
    view model. It covers SKU and source, automatic and pending matches, conflicts,
    conversion and source, field provenance and the preview unit cost.
    - The template reads it directly; `reviewView`, `previewCost` and `lineView` are gone
      from `internal/web`.
    - The default conversion is one function, `defaultConversion`, shared with `load`.
    - `Conversion.Input` replaces `convInput`.
  - **Corrections:** `extraction.Correct` (`internal/extraction/correct.go`) decodes the
    draft, applies earlier edits, parses the path, reads the old value, validates and
    stores.
    - It runs against a small `CorrectionStore` interface. Bad input comes back as a
      `*CorrectionError`.
    - It lives in `extraction`, not `documents`, because `extraction` already imports
      `documents` (worker), so `documents.Correct` would be an import cycle.
  - **Item references:** `matching.Index.Lookup` with `ErrNoSuchSKU`, `ErrNoSuchItem` and
    `*AmbiguousSKUError`, plus `Item.Ref`, `Label` and `Color`.
  - **Re-extract:** `documents.Reextract(ctx, id, model, allowed, actor)` refuses a model
    not configured with `ErrModelNotAllowed`, before the document is looked up.
  - **Blocking count:** `costs.BlockedError.Blocking()`.
- **Unchanged:** handler messages, status codes and redirects; `AllowedOperatorWrites`
  and the route table. No test in `internal/web` or `acceptance/` changed.
- **Tests:**
  - new: `TestLines_*`, `TestCorrect_*`, `TestLookup_ItemReferences`,
    `TestBlockedError_CountsBlocking`, `TestConversion_Input`, all mapped in the
    acceptance matrix (H5, I2, I9, I12);
  - `TestReextract_NewDraftWithTheChosenModel` now also covers the allow-list.
- **`make verify`:** baseline pass on `main` `ab3e6f2`; pass after the change.

## Only required fields block (2026-12-29, #61, ADR 0010 B17–B20, `prompt-v5`; in production 2026-12-29)
Owner request: no more than one to three things to address per invoice. Document 1
(Jinhua Fengmo, 2026-11-19, 42 lines, re-extracted by Sonnet 5.6) showed 44 blocking checks.
- **Read-only production query** (diagnostic pod, deleted with its configmap after): 40
  of the 42 printed SKUs are live catalog SKUs. Line 5 (LED strobe) prints `/` for both
  SKUs. Lines 10 and 11 are swapped by the supplier: the Black row prints `…-SV`, the
  Silver row `…-BK`. Catalog: 584 variants, 580 live.
- **Built:**
  - B17: an unnumbered invoice is numbered `YYYYMMDD`, then `-1`, `-2`;
  - B18: only a stock line's name, SKU, unit price, quantity and line total block.
    Missing date, currency and total are filled and marked calculated. Placeholders are
    missing. Reconciliation mismatches still block. One rounding note per invoice;
  - B19: every upload is an invoice, whatever its title (prompt and review);
  - B20: a line whose SKU or approved mapping names one item without conflict is matched
    with no click, shown as "matched by SKU";
  - unresolved lines say why (no SKU, unknown SKU, the conflict);
  - the checks heading counts what needs the reviewer;
  - `docs/extraction-rules.md` lists every rule and where it is enforced.
- **Expected on document 1 after deploy** (from the query, not yet seen on the page):
  three blockers, lines 5, 10 and 11.
- **`make verify`:** pass.
- **Rollout (`v20261229-70596ebb540d`, `sha256:0c24f938…`):**
  - staging eks-prod-gitops#51: Flux Ready, healthz/readyz 200, no warning or error
    logs, Keycloak postdeploy all 22 checks passed;
  - production #52: Flux Ready, web and extract rolled out, live-smoke all ok, no
    warning or error logs, tagged `promoted-v20261229-70596ebb540d`.
- **Owner next:** open document 1's review (no re-extract needed); it should show three
  things: line 5, lines 10 and 11. Not yet confirmed on the page.

## Color name alone (2026-12-29, #60, ADR 0009 amendment, `prompt-v4`; in production 2026-12-29)
- **Rollout (`v20261229-d5a6f8e9b9ab`):** staging eks-prod-gitops#49 (healthz/readyz 200,
  postdeploy all 22 checks passed); production #50 (live-smoke all ok, no warning or
  error logs, tagged `promoted-v20261229-d5a6f8e9b9ab`). The owner then re-extracted
  document 1 with Sonnet 5.6 (extraction 4, `prompt-v4`; extraction 3 was Fable 5.2,
  `prompt-v3`).
- **Asked for**, on document 1's review: show "Color", and read a color like "Black (black
  pedal)" as "Black". The owner then re-extracts document 1.
- **Built:**
  - `prompt-v4`: color is the color name alone, in title case, with the printed cell as
    the evidence; inferred from the description or SKU only when named plainly;
    otherwise missing with a note;
  - `TidyColours` also drops a bracketed note that repeats the color, after removing a
    trailing quantity;
  - "Color" (US spelling) on the review and in the conflict messages.
- **Tests:** row I19 updated, `TestPrompt_ColorIsTheNameAlone`. **`make verify`
  (2026-12-29): PASS.**

## Re-extract with a chosen model (2026-12-29, #59, ADR 0009 amendment; in production 2026-12-29)
- **Rollout (`v20261229-e20e2590f1d7`, `sha256:c83fa7bb…`):**
  - staging eks-prod-gitops#46: schema 7, healthz/readyz 200, no warning or error logs,
    Keycloak postdeploy all 22 checks passed;
  - production #48: Flux Ready, schema 7, live-smoke all ok, no warning or error logs,
    tagged `promoted-v20261229-e20e2590f1d7`. The worker and web log
    `["us.anthropic.claude-sonnet-5-6","us.anthropic.claude-fable-5-2"]`.
- **Fable 5.2 preconditions:**
  - every Fable model requires Bedrock data retention `aws_review`. The management
    account was set to it in us-east-1, us-east-2 and us-west-2 (owner decision): AWS
    may keep inputs and outputs up to 30 days for review inside AWS, not shared with
    Anthropic;
  - landingzone#6 (applied) lets the invoker role call Fable 5.2;
  - a test call succeeded.
- **CI:** eks-prod-gitops `validate` failed three times on schema downloads from
  raw.githubusercontent.com (no validation errors) and the ruleset blocked the merge.
  #47 caches schemas and retries download-only failures.
- **Why:** document 1 was extracted by Nova 2 Lite on 24 Dec, before Sonnet 5.6, and
  shows Nova's documented faults. Nothing could run it again. The owner wants to try
  Claude Fable.
- **Built:**
  - `POST /documents/{id}/reextract`, for documents not approved and not in progress.
    The old extractions are kept; corrections and line decisions are not carried over.
    Audited.
  - Model picker from `EXTRACTION_MODELS`, default first. The worker routes each job to
    its model's Bedrock client and refuses others (`model_not_allowed`).
  - Migration 0007: `document_jobs.model_id`.
- **Tests:** row I20. **`make verify` (2026-12-29): PASS.**
- **Owner:** each extra model needs the landingzone invoker role to allow it.

## Review: colour quantities and default conversion (2026-12-29, #57, ADR 0010 B16; in production 2026-12-29)
- **Rollout of #56 and #57 (`v20261229-21194177533a`):** staging eks-prod-gitops#44
  (healthz/readyz 200, postdeploy all 22 checks passed); production #45 (live-smoke all
  ok, no warning or error logs, tagged `promoted-v20261229-21194177533a`).
- **Asked for**, on document 1's review: drop the quantity that follows the colour
  ("Black 80"), and default units per purchase unit to 1 unless the invoice makes it clear
  or it is entered.
- **Built:**
  - `extraction.TidyColours`: at read time, a trailing number equal to the line's quantity
    is removed and the field is labelled "printed as …, quantity removed". It never
    touches corrections.
  - The conversion defaults to the last approved one for the supplier and item, else 1,
    unless the line states a pack (pack quantity above 1, or a box/carton/case/pack/dozen…
    unit). A stated pack blocks approval until it is entered, and the message names the
    pack.
- **Tests:** row I19 (new), I2 updated; `TestBrowser_ResolveAndApproveInvoice` now
  expects the default. **`make verify` (2026-12-29): PASS.**

## Item unit cost and gross margin (2026-12-29, #56, ADR 0011 J6; in production 2026-12-29)
- **Asked for:** DevMoto's unit cost and the gross margin in dollars and percent, near the
  stock value at cost.
- **Built (finance only):**
  - the unit cost range with its sources;
  - gross margin on sales to date: net sales − units kept × the current unit cost, as $
    and %. Units without a cost are left out and counted.
- **Why PEG showed "missing":** checked against production with read-only SELECTs from a
  temporary pod, deleted afterwards. PEG's costs are on document 1 (24 Dec), extracted as
  an order confirmation, which can't be approved (ADR 0010). It is still unreviewed. The
  only approved document is the wheelsets proforma (`alice20261108-1`). No PEG variant
  has a Shopify cost. **Owner:** correct document 1's kind if it is an invoice or
  proforma, then approve it.
- **Tests:** row J4. **`make verify` (2026-12-29): PASS.**

## Item sales (2026-12-29, #54, ADR 0011 step 4; in production 2026-12-29)
- **Rollout (`v20261229-d2941f68915e`, `sha256:eef04608…`):**
  - staging eks-prod-gitops#42: healthz/readyz 200, no warning or error logs, Keycloak
    postdeploy all 22 checks passed;
  - production #43: Flux Ready, web and extract on the image, live-smoke all ok, no
    warning or error logs, tagged `promoted-v20261229-d2941f68915e`.
- **Not checked by me:** the signed-in item page itself (OIDC). The owner checks
  `/items/PEG`. Staging's database has no ingestor tables, so staging shows "no sales
  source in this environment".
- **Ingestor deployed (step 3):**
  - shop_ingestor#45: DB credentials from Secrets Manager, tenant registration,
    throttling, backfill until a clean full run, and the release job;
  - eks-prod#53 (applied): push role and promoted-image rule; eks-lifecycle#32 retains
    the role;
  - eks-prod-gitops#41: the reconciler CronJob, every 30 minutes.

  Shopify setup took four tries, each failing at start-up or on the first query:
  1. app not installed;
  2. Level 1 protected customer data not granted;
  3. `read_products` missing (variant IDs on lines);
  4. the updated scopes needed approving in the store.

  First run: **3,778 orders, 0 failed, backfill complete**.
- **Built here:**
  - `internal/sales` reads the ingestor's tables in a `READ ONLY` transaction;
  - the item page's Sales section: units to date and by month, the channel mix with
    search / organic / paid (CPC) / social roll-ups, units per variation, and SKUs no
    longer active;
  - net sales for `finance:read` only.

  The rules are in the ADR 0011 amendment of 2026-12-29.
- **Tests:** row J3 (`TestItemSales_UnitsNetSalesMonthsAndChannels`,
  `TestItems_SalesFromTheIngestor`). `internal/sales/salestest` creates the ingestor's
  columns in test databases. **`make verify` (2026-12-29): PASS.**
- **Staging** has no ingestor tables, so it will show "no sales source in this
  environment".

## Sales source: shop_ingestor work (2026-12-28, shop_docs ADR-0021)
Option 1 from ADR 0011 (extend and deploy the ingestor). All merged; the ingestor is **not deployed**.
- **shop_ingestor#42:** order lines with variant, product, SKU, kept quantity, discounts and net sales; each order's last visit with a versioned channel. Fixed two existing faults: lines were never written, and the line query was over Shopify's cost limit.
- **shop_platform#37, shop_ingestor#43, shop_analytics#29:** a migrations table per service (`db.MigrateTable`), closing the shared `schema_migrations` collision (open item 6 below).
- **shop_ingestor#44:** its own Shopify app, using client credentials from `commerce-intel/shopify/devmoto/ingestor` (populated by the owner). Requires `read_orders` and refuses write scopes at start-up.
- **eks-prod#52, applied 2026-12-28:** the secret was imported (shell only, value untouched) and the ingestor role reads it; both units plan clean.
- **Next:** ingestor push role and CI release job; eks-prod-gitops manifests; the owner's Shopify grants; backfill. Then this repo: a read grant on `orders`/`order_line_items` and the Sales section (ADR 0011 step 4, its own amendment).
- No code changed in this repo; ADR 0011 gained the hand-off amendment and is now Accepted. **`make verify` (2026-12-28): PASS.**

## Item stock from NJ Warehouse (2026-12-28, #52, ADR 0011 J5; in production 2026-12-28)
- **Asked for:** on hand and available on the item pages from the NJ Warehouse location only.
- **Built:**
  - `STOCK_LOCATION` (a Shopify location name, case-insensitive) limits the item totals and the stock value. Unset means all locations.
  - The pages state the location. An unknown name counts nothing and lists the real location names.
  - Set in eks-prod-gitops for staging and production with the promotion.
- **Tests:** row J2. **`make verify` (2026-12-28): PASS**; golangci-lint: 0 issues.
- **Rollout (`v20261228-c7eae8d74beb`):** staging eks-prod-gitops#39 (healthz/readyz 200, Keycloak postdeploy 22/22); production #40 (live-smoke all ok, no error logs, promoted tag present). Both log `item stock location` = `NJ Warehouse`. Confirmed 2026-12-31 that the name matches a real Shopify location.
- **Item names (#51)** are in production as `v20261228-3df3efcbd433` (staging eks-prod-gitops#37 with postdeploy 22/22; production #38 with live-smoke all ok).

## Item names (2026-12-28, `feat/item-names`, ADR 0011 amendment J4)
- **Asked for:** `/items` should show the item's name, not its category.
- **Decision J4:** an item is named by the words its product titles share, after dropping its fitment names ("Foot Pegs"). One product keeps its title; nothing shared gives the first title and "+N more". The category stays as a column.
- **Tests:** `TestItemTitle_SharedWordsWithoutFitment`, row J1 updated. **`make verify` (2026-12-28): PASS**; golangci-lint: 0 issues.

## Items by SKU family (2026-12-28, #50, ADR 0011; in production 2026-12-28)
- **Rollout:**
  - staging eks-prod-gitops#35: healthz/readyz 200, Keycloak postdeploy 22/22 (after an SSO re-login);
  - production #36: live-smoke all ok, no error logs, tagged `promoted-v20261228-4cfdb1aa29c2`.
- **Asked for:** one page per item (e.g. pegs) with stock, unit costs, variations (fitment, colour), prices, sales over time and to date, and attribution (search, organic, CPC, social).
- **Owner decisions:** J1 item = SKU family across Shopify products; J2 sales from shop_ingestor, deployed and extended (no order sync here); J3 attribution credits the last visit.
- **Built (read-only, nothing stored):**
  - `internal/family` reads guideline SKUs. The item key is namespace + category + item tokens; models, colour/material, revision, size, pack and kit are variations. Blank, protected and legacy SKUs are not grouped.
  - `GET /items` and `GET /items/{key}` show stock totals (stale levels flagged, not summed), price range, per-variation rows and, for finance, unit cost, margin and stock value at cost.
  - The inventory item and product pages link to their item.
- **Not built:** sales and attribution. The page says there is no source. ADR 0011 lists the ingestor hand-off: variant/SKU/discount/refunds on order lines, last-visit journey and channel on orders, and the deployment gaps from shop_docs SESSION.md.
- **Unknown until deployed:** how many live SKUs follow the guideline. `/items` shows "N of M active variants are grouped".
- **Tests:** row J1. **`make verify` (2026-12-28): PASS**; golangci-lint: 0 issues.
- **#49 rollout (2026-12-28):** staging eks-prod-gitops#31 (schema 6, healthz 200, Keycloak postdeploy 22/22), production #32 (live-smoke all ok, no error logs). The images workflow tagged `promoted-v20261228-3ee0274fd72d`.

## Names and revision (2026-12-28, `feat/names-and-revision`)
- **From the first real approval** (invoice #1, a proforma): the page said "rev <invoice number>" and "by <Keycloak UUID>".
- **Revision:**
  - the prompt is now `prompt-v3`: revision only when a revision marker is printed;
  - a revision that repeats the invoice number gets a warning and is stored as none;
  - pages hide it, invoice #1 included (it is append-only, so it is not rewritten).
- **Names:** migration 0006 adds `operator_names`, upserted at OIDC sign-in and seeded from existing sessions. The `who` template function shows the name with the ID on hover; configured operators use their configured names.
- **Tests:** new rows I17 and I18. **`make verify` (2026-12-28): PASS**; golangci-lint: 0 issues.

## Deploy and image retention (2026-12-28)
- **Rollout of #47:** staging and production both moved to `v20261227-38a2003436bf` (`sha256:a25e85f0…`).
  - Staging first, eks-prod-gitops#29: health 200; the shop_keycloak staging postdeploy passed 22/22.
  - Then production, eks-prod-gitops#28: web and extract rolled out; `live-smoke.sh` with `EXPECT_IMAGE` all ok; no errors in the logs.
  - The owner authorised both merges.
- **Incident:** `eks-lifecycle up` stalled in the apps stage on `Deployment/devmoto-staging/shop-product-portfolio status: 'Failed'` (`Init:ImagePullBackOff`).
  - Staging had been left pinned to `v20261215-523e07fd4ea1`, because recent promotions moved production only.
  - The ECR lifecycle rule "keep the last 10 `v*` images" had expired that image.
  - The old pod ran from the node's cache; the recreated cluster couldn't pull it.
- **Lesson:** a second tag alone does not protect an image. An image matches a `tagPrefixList` rule if any of its tags matches. What protects it is a higher-priority rule: per the ECR docs, "an image that matches the tagging requirements of a rule cannot be expired … by a rule with a lower priority". A lifecycle preview confirmed it.
- **Fix, applied and merged with the owner's authorisation:**
  - **eks-prod#51:** new rule 1 keeps up to 200 `promoted-*` images, on the shop-product-portfolio, keycloak and keycloak-reconciler repositories. It also adds two GitHub OIDC roles for eks-prod-gitops:
    - `ecr-check`: PRs and main, describe only;
    - `ecr-promote`: main only, re-tag only, no layer upload.
  - **eks-prod-gitops#30:** a new `images` workflow with `scripts/images.sh`.
    - *check* (every PR and every push to main) fails if a pinned digest is gone from ECR.
    - *protect* (main) tags each pinned image `promoted-<tag>`. The first run tagged the current app and Keycloak pins.
- **Process from now on:** promote staging (`apps/devmoto-staging`) in the same change as production. `kubectl` needs `aws eks update-kubeconfig --name eks-prod` after a cluster recreate.


## Invoice content form (2026-12-27, #47, in production 2026-12-28)
- **Owner request:** remove the suggestion and match columns; ask for each line's missing values instead. A known SKU inherits its values, which can be overwritten. Keystroke search comes later.
- **Owner decisions:** a SKU not in the catalog is saved and holds approval until a sync brings the item in; an overwritten value changes this invoice line only.
- Each line is a card: "this line is" (stock item / excluded / charge, inputs swap with CSS `:has`), DevMoto SKU, units per purchase unit, and the line values (flagged "not printed", "from catalog" or ✎).
- Changed values are stored as `extraction_edits` in the same transaction as the resolutions, so workflow 5 now also writes `extraction_edits` (surface test, ADR 0010 and brief updated). `LineChoice` gains `sku`; no migration.
- **`make verify` (2026-12-27): PASS.** golangci-lint: 0 issues. New row I16; I12 updated.

## M3: invoice approval and costs (ADR 0010, accepted 2026-12-27)
- **Owner decisions (2026-12-27):**
  - B1, B3, B4, B6, B9 and B12: the proposed defaults;
  - **B2: a proforma is approved like an invoice** (not provisional);
  - all of M3 in one milestone.

  Recorded in shop_docs#29. ADR in #39.
- **PR 1, approval core** (`feat/m3-approval-core`):
  - migration 0005;
  - `internal/matching`: the ladder and keys;
  - `internal/costs`: resolve, approve, reject, correct and reads, with exact
    arithmetic;
  - supplier aliases and effective-dated relationships; workflow 2's attach now opens
    a relationship.
  - **Change from the ADR draft:** no `btree_gist`. Instead, partial unique indexes on
    open rows, plus a close-once trigger on relationships and mappings. The ADR is
    updated to match.
  - **Bug found and fixed:** `extraction.ParseAmount` read `1.234,50` as 1.2345. Decimal
    commas are now refused everywhere.
- **`make verify` (2026-12-27): PASS.** New acceptance rows I1–I11 and F1 (backfill).
- **PR 2, review and approval UI** (#41, stacked on #40):
  - routes and forms;
  - the `cost:approve` permission and the `cost_approver` role;
  - the supplier page;
  - every new write route exercised over HTTP;
  - a browser test of resolve → approve.
- **PR 3, catalog side** (`feat/m3-catalog-costs`, stacked on #41):
  - cost precedence (B3/B4) on product and kit costs;
  - catalog list coverage, preferred supplier, and filters (missing cost, supplier);
  - the item page's Financials section;
  - price history written by the sync.
- **Keycloak hand-off:** shop_keycloak#8 adds the `cost_approver` role and the
  `devmoto-cost-approvers` group. The owner merges it and promotes it (staging, then
  prod).
- **`make verify` (2026-12-27, after PR 3): PASS.** Acceptance rows I1–I15.
  `golangci-lint` (latest): 0 issues.
- **Merged and rolled out 2026-12-27** (owner asked for merge and rollout):
  - **#40, #43 and #42.** #41 was closed by GitHub when #40's branch was deleted; it
    was reopened as #43. Release `v20261227-d0bb5f09da40`
    (`sha256:2c0249e2…6d95`, arm64 checked).
  - **shop_keycloak#8**, release `v20261227-7a62adce2245`. Staging went first
    (eks-prod-gitops#24). `make verify-postdeploy` against staging: 22 passed, 0
    failed, run locally (CI is outside the allow-list). Then prod (#25); the reconcile
    job completed.
  - **eks-prod-gitops#26:** web and extract are running `d0bb5f09da40`, and migrate
    reported "schema at version 5".
  - **`scripts/live-smoke.sh`: all ok,** after a fix in this PR. It sent
    `Host: localhost`, which OIDC mode refuses with 421 by design, so it had not passed
    since OIDC sign-in. It now sends the deployment's `ALLOWED_HOSTS` host.
- **Not verified:**
  - an approval in production: the owner needs to be in `devmoto-cost-approvers`;
  - matching quality on real invoices (to check privately).

## Extraction model and access (2026-12-24 to 2026-12-27)
- **Model comparison on the first real invoice (owner's file, kept out of Git):** Nova 2
  Lite misread it. Claude Sonnet 5.5 and 5.6 read all 42 lines and passed the checks.
- **Member accounts are refused Anthropic models** ("not available for this account";
  an AWS Support case is the owner's to raise). The management account can invoke them.
- **Owner decision:** extraction calls Bedrock through a role in the management account
  (ADR 0009 amendment 2026-12-24).
  - PRs: landingzone#4, eks-prod#49, #37 and eks-prod-gitops#23, all merged and applied.
- **2026-12-27: first production extraction failed** with `rejected_AccessDenied` on the
  AssumeRole.
  - Cause: `eks-lifecycle up` recreates the pod role, and a trust policy that names a
    role is bound to that role's unique ID.
  - Fix, landingzone#5 (merged and applied): trust the eks-prod account and pin the
    role with an `aws:PrincipalArn` condition.
  - The operator retry then extracted (16.5 s, 4 lines).

## Cost intelligence (ADR-0020 accepted 2026-12-17; M2 built 2026-12-18)
- **Proposal and decision:** shop_docs PR #28 (merged) — `docs/cost-intelligence/`
  and ADR-0020. Owner decisions:
  - B5: costs visible to finance roles only;
  - B10: documents kept for at least 2 years (Object Lock, governance mode, no
    automatic deletion);
  - B14: Bedrock. The model was Claude Opus 5.5; on 2026-12-18 the owner switched to Amazon
    Nova 2 Lite (ADR 0009 amendment);
  - B16: browser upload only.

  B1–B4, B6–B9, B11–B13 and B15 remain open and block later milestones.
- **M2 (this repo, ADR 0009):**
  - document upload (S3, content-addressed, deduplicated by SHA-256);
  - extraction worker `cmd/extract`: Bedrock via the Anthropic Go SDK (later replaced
    by Converse and Nova 2 Lite; see below)
    Bedrock client, schema-constrained, decoded strictly again;
  - retries, operator retry, manual entry;
  - review page with deterministic checks and append-only corrections;
  - new roles `finance_viewer` and `cost_reviewer`; viewers no longer see costs;
  - migration 0004; feature flag `FINANCE_ENABLED`.

  No financial records yet (M3).
- **`make verify` (2026-12-18): PASS**, 15 test packages. The first full run stopped only
  on gofmt of one test file.
  - Bugs found while testing: multipart uploads failed the CSRF check, because
    `ParseForm` leaves `PostForm` set without reading a multipart body. Fixed: uploads
    are parsed explicitly, and an oversize upload returns 413.
  - `TestBrowser_CatalogBrowseAndDetail` now signs in as `finance_viewer` (B5).
  - CI lint (gosec) found a real gap: multipart parsing was bounded only on the
    upload route. Every POST is now limited (1 MB for forms), and multipart is parsed
    only on upload routes (`TestForms_BodiesBounded`). The other four findings are
    annotated false positives: the sandboxed attachment, and redirects to integer-ID
    paths.
  - `make verify` rerun after the fix: PASS.
- **Not verified:** the live model (Bedrock access not enabled yet); field accuracy on
  real documents (to check privately, outside Git); golangci-lint and govulncheck
  locally (not installed; CI runs them).
- **Merged as #27 (2026-12-18).** The first `ci` run on main failed only because CI
  could not download the embedded-Postgres binary ("no version found matching 16.9.0").
  A rerun passed, and the release job pushed `v20261218-ab9248a32ab7`
  (`sha256:5cc2dba8…d939a9`).
- **Deployed 2026-12-18.** The owner asked me to merge and apply; I did it with the
  owner's SSO session.
  - **shop_keycloak#6** (finance roles and groups). Its smoke test needed the two new
    groups added to the expected list. Staging went first (eks-prod-gitops#17), then
    production (#18). Staging `make verify-postdeploy`: 22 of 22 passed, run locally,
    because the CI run got 403 from the edge allow-list, which excludes GitHub runners.
  - **eks-lifecycle#28** merged.
  - **eks-prod#47:** `s3/financial_documents` applied (7 resources). Object Lock
    confirmed: governance mode, 730 days. Then `pod_identity/product_portfolio`. The
    policy was replaced, not updated, because its description changed; the role was
    without a policy for a few seconds.
  - **eks-prod-gitops#16:** web and `shop-product-portfolio-extract` are running
    `ab9248a32ab7`, with schema at version 4. `/healthz` and `/readyz` return 200;
    `/documents` redirects to sign-in.
- **Still open:**
  - **First real upload:** superseded by the switch to Nova 2 Lite (see above). The Nova
    image is now promoted (eks-prod-gitops#20); upload one real document (kept out of
    Git) after the next `up`.
  - **Group membership:** nobody is in `devmoto-finance-viewers` or
    `devmoto-cost-reviewers` yet. Operators who should see costs need adding in the
    console. Admins are unaffected.
  - **Startup race:** the worker polled one second before the migration finished and
    logged `document_jobs does not exist` once, then recovered. Small fix: have it wait
    for the schema version, as `/readyz` does.
  - **Keycloak CI post-deploy:** `postdeploy-staging.yml` can't pass while the edge
    allow-list excludes GitHub runners. Either allow the runner IP ranges or document a
    local run as the gate.

- **Two samples the owner supplied** were read locally only and are not in any repo.
  The synthetic fixtures (`internal/extraction/extractiontest`) reproduce their
  patterns.

## Extraction model: Amazon Nova 2 Lite (2026-12-18)
- **Owner decision:** Nova 2 Lite instead of Claude Opus 5.5. The client is now Bedrock
  Converse, model-agnostic, so switching models is configuration
  (`EXTRACTION_MODEL=us.amazon.nova-2-lite-v1:0`). `EXTRACTION_EFFORT` is gone, and the
  Anthropic SDK dependency is removed.
- **Live checks** (owner's SSO session; synthetic PDFs only, cost a few cents):
  - Nova model access was already enabled. PDF document blocks are accepted, though
    Bedrock lists only text, image and video as inputs.
  - The full tool schema gives `malformed_tool_use` with 0 tokens, because Bedrock
    compiles tool schemas into a grammar with a size limit. Splitting into three section
    calls, run concurrently and merged, works. The tool schema also has `$ref` inlined
    and no nullable types.
  - Synthetic proforma: strict decode and every check passed; about 9 s, 11k input and
    3k output tokens. It missed the planted colour/SKU conflict, and its one note
    mixed the planted instruction up with the deposit line.
  - Size: 10 MB accepted, 19 MB rejected (`ValidationException`). `MaxBytes` is now
    15 MB.
- **`make verify` (2026-12-18): PASS**, 15 packages. New: `TestBedrock_*` and
  `TestToolSchema_FitsBedrockGrammar` (matrix H8). The opt-in live test
  `-tags bedrocklive TestLive_Extract` is listed under "Outside the deterministic
  suite".
- **Infrastructure follow-ups:**
  - eks-prod: IAM `bedrock:InvokeModel` on the inference profile and its foundation
    models in us-east-1, us-east-2 and us-west-2, replacing `bedrock-mantle`;
  - gitops: `EXTRACTION_MODEL`, and worker egress to
    `bedrock-runtime.us-east-1.amazonaws.com`.
- **Still unmeasured:** accuracy on real supplier documents. Run the live test on them
  (kept outside Git).
- **Merged, applied and promoted (2026-12-21; the owner asked for each step):**
  - **#29** merged. CI passed on main; release `v20261221-4510871af22f`
    (`sha256:a3e9648d…22a0`).
  - **eks-prod#48** merged and applied with the owner's SSO session. Result: 0 added,
    1 changed, 0 destroyed. Updated in place, so unlike #47 there was no gap without a
    policy. Statements checked afterwards: `InvokeExtractionProfile` and
    `InvokeExtractionModelViaProfile`; the `bedrock-mantle` statement is gone. The
    cluster was down, but the Pod Identity role exists, so the apply did not need it.
  - **eks-prod-gitops#20** merged (`5339a37`). It sets the image, `EXTRACTION_MODEL`,
    and the worker's egress to `bedrock-runtime.us-east-1.amazonaws.com`. The render
    shows 4 containers on the new digest.
- **Not running yet:** the cluster is down. The next `eks-lifecycle up` deploys it.
  Until #20 merged, the pinned image (`ab9248a`) used the Mantle client, which the new
  IAM no longer allows, so it could not have extracted.
- **After the next `up`:**
  - upload one real invoice (kept out of Git) at `/documents`, and check that a draft
    appears;
  - run `scripts/live-smoke.sh`.

## Keycloak CVE-2026-127227 (2026-12-21/22)
- **The CVE:** Critical, CVSS 9.6. After an identity-provider broker login, Keycloak
  doesn't record which user completed the flow. Someone with a brokered account can log
  in as any local user, realm admins included, with no password or MFA. Fixed upstream
  in 26.8.3 (keycloak#56244). We ran 26.8.2, so the version was affected.
- **Exposure:** neither realm config (staging or prod, `devmoto` or `master`) defines
  an identity provider, so there was no brokered account to start from.
  keycloak-config-cli doesn't manage identity providers, though, so one added in the
  console would not show up in config. Not checked live, because the cluster is down.
  Nothing was running, so nothing was exposed.
- **Remediation, at the owner's request:**
  - shop_keycloak#7 (merged, `5599aff`): Keycloak 26.8.4, the latest release, which also
    fixes about 20 more CVEs. keycloak-config-cli stays at 6.6.0-26.8.1, the newest
    26.8 build. `make verify` passed; CI build, govulncheck and `images` (two-node local
    smoke) passed.
  - Release `v20261221-5599aff583e5`: keycloak `sha256:245440d1…a86c`, reconciler
    `sha256:3e1f3690…d8d1e1`.
  - eks-prod-gitops#21 (staging, `5e14b60`) and #22 (prod, `3a73aa9`) merged. `main`
    renders both environments on the new digests.
- **Gate skipped, on the owner's decision:** prod was promoted without
  `make verify-postdeploy` on staging, which can't run while the cluster is down, so
  prod never starts on the vulnerable version. The prod kustomization comment says so.
- **After the next `up`:**
  - run `make verify-postdeploy` against staging, locally (the allow-list blocks CI);
  - confirm in the console that neither realm has an identity provider.

## Open items (2026-12-16)
- **GS1 at unit level:** undecided. The owner asked the 3PL and is waiting for an answer.
  Nothing is implemented for it (ADR 0005 amendment).
- **Promote PR #26's image:** done with M2 (eks-prod-gitops#16, 2026-12-18).
- **CLAUDE.md** still says "Exactly two operator write workflows". ADR 0009 added two,
  so there are four. Suggested wording for the owner: "only the workflows in
  `AllowedOperatorWrites`; adding one needs an ADR and test changes".
- **Live checks still to do:**
  - logout round trip;
  - `make verify-postdeploy`;
  - audit attribution of a write under the Keycloak subject;
  - the allow-list from outside (403 from another address, eks-prod #45 test plan).
- **Before a second user:** a live check with a `devmoto-viewers` account, then retire
  the `single-operator` and `operators` modes (ADR 0003 amendment 2026-12-16).
- **Follow-ups:** check the session key at startup and before deploy; OIDC back-channel
  logout; enrol the owner's YubiKey as a second passkey.

## Failed `up` on 2026-12-15 (fixed)
- `eks-lifecycle up` failed at `us-east-1/workloads/identity/edge`. AWS WAF rejected the
  IP set description, because WAFv2 descriptions can't contain parentheses. The text came
  from `edge/public_alb` v1.1.0, and its mocked tests didn't catch it.
- **Fix:** terraform #36 released `edge/public_alb` v1.1.1, which removes the parentheses
  and adds a test checking AWS's description pattern. eks-prod #45 bumped the pin.
- The failed run had already created the ALB, listeners and rules, but no WAF or DNS
  records. The owner's next `up` (2026-12-16) adopted them, and the app answered at
  `https://app.devmoto.us` (`/healthz` 200 from the owner's address).

## SKU guideline v1.3 (2026-12-15; merged as #24, promoted in eks-prod-gitops #15)

- The owner froze every existing SKU (the 3PL uses them) and closed D1–D5 as
  recommended. The shop_docs edition is v1.3 (shop_docs #25, merged).
- `internal/skuguide` now implements v1.3:
  - `Version` is 1.3;
  - categories gain `HDW`;
  - fitment codes gain YZ, TUT, RTM, TL, MX, RID, MAC and FAL. The `Models` order is
    the §4 order, pinned append-only by `TestModelOrderIsAppendOnly`;
  - former gates are now written-rule errors: unapproved codes and `RTR` as fitment
    (D1), models out of order (D2), `1PK` (D3), non-MXW namespaces (D4), and TL combined
    with XXX or MX;
  - `OpenDecisions` is empty and `ClosedDecisions` is shown on the form;
  - imported legacy SKUs are labelled "frozen".
- Reservations made under v1.2 keep their recorded version.
- `DocURL` now points to the GitHub Pages copy of the guideline:
  <https://hegarty.github.io/shop_docs/sku-guideline/current.html>.
- `make verify` passed on 2026-12-15, covering unit, integration and browser tests.
- Image `v20261215-523e07fd4ea1` (`sha256:f785b012…`) was promoted to staging and
  production in `eks-prod-gitops` #15. It also carries the x/crypto and aws-sdk bumps,
  and no migrations. It rolls out on the next `eks-lifecycle up`.
- **Live checks after the owner's `up` (2026-12-16):** the owner signed in at
  `https://app.devmoto.us` as their Keycloak user with a passkey. `/auth/me` showed the
  production issuer and `roles: ["admin"]`. The SKU form shows v1.3. Still to check:
  logout (the RP-initiated round trip) and `make verify-postdeploy`.
- **Passkeys are per account and per site.** The owner's YubiKey was refused because it
  isn't enrolled for their user in realm `devmoto`. Recommended: add it as a second
  passkey (account console → Account security → Signing in), so losing one device
  doesn't lock the only admin out.

## PR #26 (2026-12-16, merged)
- **Go 1.26.10 → 1.26.12:** Trivy failed the `docker` job on every branch with five HIGH
  stdlib CVEs (CVE-2026-97044/97047/97048/97049/97053).
- **`/skus` links the SKU Construction Standard:** it is the only SKU page a viewer can
  open. Covered by `TestSKUList_LinksGuidelineForViewers` (matrix row B1).
- **ACC review gate removed:** the owner judged it unwarranted. The §3 "last resort" note
  stays as guidance only; the shop_docs §3 text still says "review before assigning".
- `make verify` passed on go1.26.12, both with and without the ACC change. CI: `build`,
  `docker`, `govulncheck`, `lint` and `trufflehog` pass.
- Next: the image-promotion PR in eks-prod-gitops, prepared for the owner.

## OIDC sign-in live in production (2026-12-14)
- `eks-prod-gitops` #12 (merge `466bd8b`) added `components/portfolio-oidc` and image
  `v20261213-bf8a8abeacc1` (`sha256:9d304d37…`). `AUTH_MODE=oidc` serves at
  `https://app.devmoto.us` with issuer `https://auth.devmoto.us/realms/devmoto` and client
  `devmoto-app`. **Deployed mode is no longer single-operator.**
- **Live checks (2026-12-14):**
  - `/healthz` returns 200.
  - `/` and `/auth/me` return 303 to `/auth/login`, which redirects to Keycloak with PKCE
    S256 and the exact callback `https://app.devmoto.us/auth/callback`.
  - The owner signed in with a passkey (realm `devmoto`).
- **Rollout finding:**
  - The first OIDC pod crash-looped with `session_key must be base64`. The component
    reuses `session_key` from `commerce-intel/product-portfolio/devmoto-operators`, and
    that value was never valid base64; single-operator mode never read it.
  - The old pod kept serving. The key was rotated to 32 random bytes (version
    `623ae5c9`; the value was never printed), and the rollout completed.
  - Staging uses its own session secret, so the staging check couldn't catch this.
  - Follow-up: validate the session key at startup and in a pre-deploy check, so it
    fails before the rollout.
- **Edge:** from the next `eks-lifecycle up`, the public hostnames answer only the
  owner's allow-listed address plus the cluster NAT (shop_docs ADR-0019 amendment
  2026-12-14).
- **Roles already come from Keycloak:** realm groups grant `devmoto-app` client roles
  (`devmoto-viewers` → `viewer`; `devmoto-operators` → `viewer`, `sku_reserver`,
  `supplier_editor`; `devmoto-admins` → `admin`). The app keeps only the roles it knows,
  and refuses sign-in (403) when none are left. The owner is in `devmoto-admins`.
- **Before a second user:** a live check with a `devmoto-viewers` account (writes
  refused). Then retire the dormant `operators` and `single-operator` modes (an ADR 0003
  amendment).
- Not verified live yet: the RP-initiated logout round trip, `/auth/me` contents, and
  audit attribution of a write under the OIDC identity.

## OIDC sign-in (2026-12-08; merged to main 2026-12-13)
`AUTH_MODE=oidc` added (ADR 0008; platform shop_docs ADR-0019, Keycloak at
`auth.devmoto.us`): PKCE S256 code flow (coreos/go-oidc), server-side sessions
(migration 0003 `oidc_sessions`, expand-only), `__Host-` Lax cookies, CSRF logout with
RP-initiated logout, `/auth/me`. **Deployed mode is still single-operator.** Switching
production is the prepared eks-prod-gitops component `apps/commerce-intel/components/
portfolio-oidc`, to include only after staging passes shop_keycloak `make
verify-postdeploy` and a real user has enrolled a passkey.
- `make verify` (2026-12-08): **PASS**, all 13 packages incl. acceptance (browser) and
  the new `internal/oidcauth` (fake provider) + `TestOIDC_SignInAuthorizeLogout`
  (real handler, embedded Postgres). First run failed only on the acceptance-matrix
  mapping (new tests unmapped; rows D1c/D1d added). The integration test caught a real
  bug: insecure-cookie (local) mode read the `__Host-` cookie names.
- `make verify` (2026-12-13, before merge): **PASS**. Keycloak staging is live at
  `https://auth.staging.devmoto.us` (eks-prod-gitops #7); the app's staging wiring
  (`apps/devmoto-staging`) is the next gitops PR.
- Not done: deployed check against real Keycloak (needs staging), back-channel logout,
  RDS CA in the image (DB TLS is `require`, as before).

## Repository decision
Dedicated repo `hegarty/shop_product_portfolio` (ADR 0001; platform ADR-0017 in
shop_docs). Published 2026-12-06 (public).

## Auth decision (2026-12-06)
The owner is the only person with cluster access, so password sign-in is deferred:
`AUTH_MODE=single-operator` is deployed (no sign-in, writes audited as `OPERATOR_ID`;
CSRF, same-origin and a localhost-only Host check stay). Password mode remains in the
code, tested, behind `AUTH_MODE=operators`. **Before anyone else gets cluster access,
switch modes or move to SSO** — ADR 0003 amendment.

## Governance (github_policy-as-code, ADR-0011)
- Enrolled with the shared `security-policy.yaml` plus the usual local override
  `enforcement: active` (this account isn't on GitHub Enterprise; never committed).
  Plan → review → apply → verify; see "Governance log" below for the result.
- **Controller finding:** it recognises Go CI only by a literal `go test`/`go build` in a
  workflow, and installs its own `ci.yml` with create-*or-update*. Our CI ran
  `make verify`, so the first plan proposed overwriting `ci.yml` with a generic one. Fixed
  here by spelling out the same steps in the `build` job (kept equal to `make verify` by
  `TestCI_MatchesMakeVerify`). The controller should also recognise make-based CI and
  never overwrite an existing `ci.yml` — open in github_policy-as-code.

## Implemented
- Catalog sync (`cmd/sync`): read-only Shopify adapter (own app, 3 read scopes, write
  scopes refused), projection keyed on GIDs, SKU history, change-point inventory
  observations (on_hand / available), kit composition from an authoritative BOM source
  only (production: none → "unavailable"), reservation reconciliation. One transaction.
- UI (`cmd/portfolio`): single-operator mode (password sign-in dormant, ADR 0003), catalog list with pagination and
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

## Governance log
- **2026-12-06** plan (fingerprint 911d553c485f) → apply → verify: **compliant, no findings**.
  Checked independently against the GitHub API: ruleset `main-trunk-protection` active on
  `main` (PR, signed commits, no force-push/deletion, linear history, required checks
  `trufflehog` + `build`, admin-role bypass); secret scanning + push protection on;
  Dependabot alerts + security updates on; CodeQL default setup configured.
- Not taking effect despite `apply` reporting OK: secret-scanning **validity checks** stay
  disabled (github_policy-as-code known gap #2 — GitHub returns 200 without changing it).
- PR #9 (Go 1.26.10, explicit CI steps) merged just before enrolment, with all checks green.
- CodeQL default setup came back `configured` with **no languages** (another silent no-op
  that `verify` doesn't catch), so nothing was analysed; set to `go` via the API. Its first
  analysis flagged the sign-in `next` redirect check (go/bad-redirect-check). The stated
  pattern was already covered, but it led to a real gap: browsers strip tabs/newlines, so
  `/\t/evil` became `//evil`. `safeNext` now rejects control characters and whitespace,
  checks the second character, and parses the URL; `TestSafeNext` covers these cases.

## Rollout status: deployed 2026-12-08
Live: `v20261207-1056dcaf75fd@sha256:18bd13f3…` (linux/arm64), single-operator mode,
Flux Kustomization `flux-system/commerce-intel`. Migrations at version 2. First sync
(01:45 UTC): 211 products, 584 variants, 1,902 observations inserted, composition
unavailable, 0 reservations. `scripts/live-smoke.sh` with `EXPECT_IMAGE` set: all checks
pass. The image with the numeric `USER` (#15) isn't built yet: #15's merge got a GitHub 502
and no CI run fired; it ships with the next merge to `main` (the manifests already set
UID 65532).

### Pre-deploy record (2026-12-06, end of day)
Merged to `main` (nothing applied to the cluster's apps yet):
- `eks-prod` #30, #31, #32: ECR repo `commerce-intel/shop-product-portfolio`, both secret
  units, Pod Identity role `eks-prod-shop-product-portfolio`, and the account GitHub OIDC
  provider `us-east-1/account/github_oidc` (modules `github_oidc/provider|role` v1.0.0,
  hegarty/terraform#26).
- `eks-lifecycle` #12, #14: ECR repo, both secrets and the OIDC provider retained across `down`.
- `eks-prod-gitops` #2, #3: `apps/commerce-intel/` manifests, `AUTH_MODE=single-operator`,
  `OPERATOR_ID=owner`; still **not** wired into `clusters/eks-prod`.
- `shop_docs` #15, #16, #17: ADR-0017/0018, topology, guideline, ADR-0013 amendment.

Live AWS state, checked read-only 2026-12-06:
- RDS `commerce-intel`: available, PostgreSQL 16.13, `db.t4g.micro`, encrypted, private,
  deletion protection; DB `commerce_intel`; never connected to by any app yet.
- Both secrets were **created by hand** (with values) on 2026-12-06 and **imported into
  Terraform state** the same day (eks-prod#31 documents the import). `plan` on each:
  in-place description update only; secret values untouched.
- Not yet created (next `eks-lifecycle up`): ECR repo, Pod Identity role, GitHub OIDC
  provider. No OIDC provider existed in the account; all app ECR repos are empty.

### Update 2026-12-07/08: release pipeline live
- OIDC provider applied by hand; `up` created the ECR repo, Pod Identity role and push role
  `github-shop-product-portfolio-ecr-push`. #13 (release job) merged.
- First release run refused: this repo uses GitHub's **immutable OIDC subject**
  (`repo:hegarty@1572067/shop_product_portfolio@1485946124:ref:refs/heads/main`). Fixed in
  the role's trust (eks-prod#37, `github_oidc/role` v1.1.0); re-run pushed
  `v20261207-4bbd341cb8b5`.
- **That image is amd64-only and eks-prod is arm64-only** (Karpenter pool requires arm64;
  system nodes t4g). Never promote `v20261207-4bbd341cb8b5`. The release job now runs on
  `ubuntu-24.04-arm` and refuses to push a non-arm64 image. The `build`/`docker` jobs still
  run on amd64 (the Go suite is architecture-independent; the release image is scanned
  by Trivy on arm64 before push).
- #14 merged; `v20261207-1056dcaf75fd` (`sha256:18bd13f3…`, linux/arm64) promoted in
  eks-prod-gitops#5. Both pods failed `CreateContainerConfigError`: `runAsNonRoot` can't
  verify the named `USER nonroot`. No container started (no migration ran). Fixed in the
  manifests (eks-prod-gitops#6, `runAsUser/runAsGroup: 65532`) and here (numeric `USER`,
  `TestDockerfile_NumericUser`). `container-smoke.sh` can't catch this: plain Docker doesn't
  enforce runAsNonRoot.
- #6 and #15 merged; Flux Ready at eks-prod-gitops `99c3820`; first sync succeeded and
  `live-smoke.sh` passed (2026-12-08 01:45 UTC).

## Unresolved dependencies (owner)
1. Run `eks-lifecycle up` (or `--only` the five units: `account/github_oidc`,
   `ecr/shop-product-portfolio`, both `secrets/*portfolio*`, `pod_identity/product_portfolio`).
2. ~~Create and install `DevMoto-ProductPortfolio`~~ and ~~store its credentials~~ — done
   2026-12-06. The first sync verifies the granted scopes. The operators secret holds a
   value but is unused in single-operator mode.
3. Push path (2026-12-07): the `release` job is in `ci.yml` (runs on `main` after
   `build` + `docker`; GitHub OIDC → role `github-shop-product-portfolio-ecr-push`; tag
   `v<commit-date>-<sha12>`; rescans the exact image; job summary prints the promotion
   snippet). The role unit is in eks-prod. Order to go live: owner applies
   `account/github_oidc` by hand (the pipeline is denied identity-plane changes) → pipeline
   `up` (creates ECR repo, push role, Pod Identity) → merge the release-job PR → first
   image → promotion PR in eks-prod-gitops.
4. SKU guideline decisions D1–D5 (shop_docs `docs/sku-guideline/current.html` §16).
5. Authoritative kit BOM feed from Handled — none; composition shows unavailable.
6. Platform: dedicated DB roles per service, network policies for `commerce-intel`. (The
   shared `public.schema_migrations` collision was fixed 2026-12-28, shop_docs ADR-0021.
   Item sales read the ingestor's tables with the shared credentials, in READ ONLY
   transactions; a read-only role would replace that.)

## Findings worth remembering
- Session cookies use `Max-Age`, not `Expires`: with the fixed test clock the browser
  discarded an `Expires` cookie — the same failure a skewed server clock would cause.
- `CREATE SCHEMA IF NOT EXISTS` races under concurrent migrators; the advisory lock is
  taken first.
- Live catalog evidence (2026-12-06): 584 variants — 227 category-first, 165 `sku-`,
  68 `DM-`, 40 `MXW-`, 26 model-first kits, 58 other legacy; 0 blank; 0 case duplicates.
