# 0010: Invoice approval, cost records and supplier relationships (cost intelligence M3)

**Status:** Proposed 2026-12-27. Implements milestone M3 of shop_docs ADR-0020 (accepted
2026-12-17) and its proposal in `shop_docs/docs/cost-intelligence/` (roadmap.md M3,
data-model.md, architecture.md §3–§8, financial-methodology.md §1, §2, §4, §8,
invoice-extraction.md §5). Builds on [0009](0009-financial-documents.md).

## Context
M2 (ADR 0009) turns an uploaded document into a reviewed draft. A draft is unchecked
model output and creates no financial record, so nothing reaches the catalog: Unit Cost
still comes only from Shopify, and the suppliers table is filled only by hand
(workflow 2).

M3 lets a person approve a reviewed draft. Approval writes, in one audited
transaction:
- the invoice;
- its lines, each matched to an inventory item, excluded, or recorded as a charge;
- one cost record per matched line;
- the supplier relationships and SKU mappings the invoice proves.

The catalog then shows approved costs.

Scale: a handful of suppliers (four at the time of writing), dozens of lines per
invoice and a few invoices a month. The design favours explicit choices a reviewer
confirms over clever matching.

### Owner decisions (2026-12-27)
The M3 decisions of the proposal (README.md §3):

| # | Decision |
|---|---|
| B1 | A purchase cost's effective date is the **invoice date**. A goods-received date may be recorded later. It is not part of M3. |
| B2 | **A proforma produces an approved cost, the same as an invoice.** The proposed default was "provisional until marked final"; the owner chose otherwise. A later commercial or revised invoice for the same goods supersedes it explicitly (see "Duplicates and revisions"). |
| B3 | Catalog Unit Cost precedence: **latest approved purchase cost**, labelled "purchase cost (excludes freight and duty)". Landed cost arrives in M4 and will then take precedence. |
| B4 | Shopify's `unitCost` is still shown when no approved cost exists, labelled **"Shopify-entered, unverified"**. |
| B6 | The same person may upload, review and approve. Each role's actor is recorded, and separation can be enforced per tenant later. |
| B9 | A non-USD invoice needs a **manually entered rate, its source and its date** before approval. There is no automatic rate feed. |
| B12 | **Pack, set and per-side conversions are set per supplier mapping at first approval** and reused on later invoices. |

Because of B2 there is no `provisional` cost status in M3. If M4 needs one for landed
cost, it is added then.

## Decision

### New and extended operator write workflows
Each workflow is listed in `AllowedOperatorWrites`, with the tables it may write in
`workflowTables`. ADR-0017 §5's "exactly two" became an enumerated list in ADR-0020 §7.
This ADR adds three workflows and extends one.

| Workflow | Routes | Permission | Writes |
|---|---|---|---|
| `document-resolution` (new) | `POST /documents/{id}/supplier`, `POST /documents/{id}/lines`, `POST /documents/{id}/terms` | `cost:review` | `document_resolutions`, `extraction_edits` (values entered on the line form, amended 2026-12-27), `audit_events` |
| `invoice-approval` (new) | `POST /documents/{id}/approve`, `POST /documents/{id}/reject` | `cost:approve` | `invoices`, `invoice_lines`, `cost_records`, `suppliers`, `supplier_aliases`, `supplier_item_relationships`, `supplier_sku_mappings`, `document_rejections`, `audit_events` |
| `cost-correction` (new) | `POST /cost-records/{id}/correct` | `cost:approve` | `cost_records`, `audit_events` |
| `supplier` (extended) | adds `POST /suppliers/{id}/aliases`, `POST /suppliers/{id}/relationships` | `supplier:write` | adds `supplier_aliases`, `supplier_item_relationships` |

- **Routes stay under `/documents/{id}`.** No invoice row exists until approval. M2
  already reviews at `/documents/{id}`, so the proposal's `/invoices/{id}/…` paths are
  not used.
- **Workflow 2's attach** (`POST /suppliers/{id}/items`) also writes an open,
  non-preferred `supplier_item_relationships` row in the same transaction. That keeps
  one source of truth for "who supplies what".
- **The sync** (not an operator route) also writes `catalog_price_history`.

### Roles
- New Keycloak client role **`cost_approver`**: `catalog:read`, `finance:read`,
  `document:upload`, `cost:review`, **`cost:approve`**, `supplier:write`.
- `admin` gains `cost:approve`.
- Hand-off to `shop_keycloak`:
  - add the role in both realms, staging and prod;
  - add a group `devmoto-cost-approvers` mapped to it;
  - add the role to `devmoto-admins`.

### Review: resolving a draft
Verification is a sequence of screens (owner request, 2026-12-27), each saving as it
goes:
1. **Document** (`/documents/{id}`): what was uploaded and extracted, and **Verify now**.
2. **Supplier** (`/documents/{id}/verify/supplier`): the printed supplier; pick an
   existing supplier or add a new one.
3. **Invoice content** (`…/verify/content`): checks, header, lines with their matches,
   charges, notes, terms and corrections.
4. **Review** (`…/verify/review`): supplier, totals, every line's resolution and the
   unit cost approval would record, the blocking checks (each linked to the screen
   that fixes it); **Back**, or **Save into costs** for an approver.

The steps are read routes (`finance:read`; read-only without `cost:review`). The write
routes are unchanged.

**The invoice content screen asks, it does not suggest** (owner request, 2026-12-27).
Each line is a form: what the line is (a stock item, excluded with a reason, or a
charge), its DevMoto SKU, its units per purchase unit, and its values (supplier part
no., description, colour, quantity, unit, unit price, line total), each flagged when
the invoice does not print it. The text candidates are no longer listed; a
keystroke-filtered search is a later change. Prefills are only deterministic: a
printed SKU, or this supplier's approved mapping (SKU and conversion), and for a
matched item, the conversion last approved for that supplier and item.
- **A SKU the catalog has** fills the line's missing description and colour from the
  item. They are shown, not stored. A value the reviewer changes is stored as a
  correction to that invoice line only (`extraction_edits`, reason "entered on the
  invoice content form", written in the same transaction as the resolutions). The
  catalog is never changed; Shopify stays read-only.
- **A SKU the catalog does not have** is saved with the line and blocks approval
  ("not in the Shopify catalog yet"). Once Shopify has it and a sync runs, the line
  links to the one active item with that SKU and approval can go through. A cost is
  never stored without a catalog item.
- **A conversion may be left blank** while saving. Approval blocks until it is entered.

The review screen (`/documents/{id}`) gains three resolution forms. Each one appends a
row to `document_resolutions`, keyed by extraction and target (`supplier`,
`lines[n]`, `terms`). The newest row per target wins, as `extraction_edits` already
works. A correction (M2) and a resolution are different things:
- a correction changes what the document *says*;
- a resolution records what it *means* for DevMoto.

1. **Supplier.** The reviewer either picks an existing supplier or chooses "create new
   supplier" with a name, prefilled from the draft.
   - The draft supplier name is normalised to an alias key: case-folded, punctuation
     and whitespace collapsed, and a trailing "co ltd" / "company limited" form
     dropped.
   - If the key matches an alias, that supplier is preselected.
   - Nothing about the supplier is guessed beyond that.
2. **Lines.** Each draft line is resolved to exactly one disposition:
   - `matched`: an inventory item plus a conversion (inventory units per purchase unit,
     as a positive integer fraction `n/d`);
   - `excluded`: with a reason, for example "sample, not stocked". Its value counts
     toward the document total but creates no cost record;
   - `charge`: a cost row the model put among the lines (shipping, discount and so on).

   Draft charges are recorded as charges automatically. They are not allocated until
   M4.
3. **Terms.** Only what approval needs and the draft can't supply:
   - for a non-USD invoice, the FX rate, its source and its date;
   - the explicit answer to a possible duplicate (see below).

### Matching ladder (suggestions only)
For each line, candidates are generated deterministically, in this order. The first
rung that produces a candidate preselects it, and the reviewer still confirms.

| Rung | Signal | Preselect? |
|---|---|---|
| 1 | The printed DevMoto SKU equals a current or historical catalog SKU (the existing comparison key) | Yes, **unless** an attribute contradicts it, for example the colour or the SKU colour suffix. That is a **conflict**, and a conflict blocks approval. |
| 2 | An approved `supplier_sku_mappings` row for this supplier and part number (or description key) and variant signature | Yes, with its stored conversion |
| 3 | Description, fitment, colour and size against catalog titles, options and SKU segments | Candidates only, ranked, never preselected |

- **Keys:** a part number is compared without case, punctuation or spaces ("P-9" is
  "p9"); a description by its words; a variant signature by its colour (guideline
  colour codes BK, SV, BB, PK, else the colour word).
- **Dropped from the proposal:** rung 5, LLM re-ranking. A second model call isn't worth
  it at this scale, and rung 3 plus a person is enough. Rung 3 of the proposal ("by
  precedent") is covered by rung 2, because every approval saves a mapping keyed by part
  number or description key.
- **Never preselected:**
  - two candidates on the same rung;
  - an item removed upstream;
  - a mapping that a printed SKU contradicts. The conflict is shown and the mapping is
    not applied.
- **Conversion:**
  - required on every matched line;
  - prefilled from the mapping when one exists;
  - otherwise empty, never defaulted to 1/1. The first time a (supplier, item) pair is
    approved, the reviewer types it in (B12). **Superseded 2026-12-29 (owner decision
    B16, amendment below):** it now defaults to 1 unless the invoice line states a pack.
- **No SKU is created or renamed** by this workflow.

### Approval
`POST /documents/{id}/approve` takes the extraction ID the reviewer saw and an
idempotency key. In one transaction it:
1. **Locks the document** and refuses if:
   - the extraction is not the document's latest;
   - an invoice already exists for it. In that case it returns the existing invoice when
     the idempotency key matches.
2. **Builds the effective draft**: the extraction, plus its newest corrections, plus its
   newest resolutions.
3. **Re-runs every check** from ADR 0009 and the approval checks below, inside the
   transaction against current catalog rows. A single blocking result refuses the
   approval and lists every blocking result.
4. **Writes:**
   - the `invoices` row;
   - one `invoice_lines` row per draft line and per draft charge;
   - one `cost_records` row (`kind = 'purchase'`) per matched line;
   - the supplier, if "create new" was chosen;
   - the alias, if this key is new;
   - an open `supplier_item_relationships` row per (supplier, item) pair that has none
     open;
   - a `supplier_sku_mappings` row per matched line whose (supplier, part number or
     description key, variant signature) has no live mapping;
   - one `audit_events` row, holding the extraction ID, method version and check
     results. It never holds document contents.

**Approval checks** (blocking), in addition to ADR 0009's checks with blocking severity:
- the supplier is resolved;
- the document kind is `invoice`, `proforma`, `revised_invoice` or `credit_note`;
  - `freight_invoice` and `customs_entry` are M4 and are refused with that reason;
  - `order_confirmation`, `quote` and `other` are never approvable;
- `invoice_date` and `invoice_total` parse, and the currency is a known ISO code;
- every money and quantity value used parses as an exact decimal;
  - parsing is deterministic: currency symbols, spaces and thousands separators are
    stripped, and an ambiguous form such as `1.234,50` is refused so the reviewer
    corrects it;
- every line has a disposition:
  - a matched line has an item that exists in the catalog and hasn't been removed, has
    no conflict, has a confirmed conversion, has `quantity > 0`, and has a line total;
- for a non-USD invoice, the FX rate, source and date are set and the rate is positive;
- any possible duplicate is answered.

`POST /documents/{id}/reject` records a reason in `document_rejections`.
- A rejected extraction can't be approved.
- A later manual entry, which is a new extraction, can be.

### Duplicates and revisions
- A **possible duplicate** is an approved invoice from the same supplier with the same
  invoice number. Numbers are compared on the same normalised key as aliases.
- The reviewer must answer it under Terms with one of:
  - "supersedes invoice #n": a revised invoice, or a commercial invoice replacing a
    proforma (B2);
  - "not a duplicate", with a reason.
- **Superseding:**
  - the new `invoices` row references the old one;
  - the old invoice's current cost records are superseded line by line by the new ones,
    matched on inventory item. Records for an item the new invoice doesn't contain stay
    current. The review screen lists them before approval;
  - nothing is updated in place.
- **A credit note** must supersede, or reference, an approved invoice.
  - Its matched lines write `kind = 'credit'` cost records.
  - These reduce the referenced item's cost basis and never edit the original record.

### Cost records and arithmetic (financial-methodology.md §1, §2)
- **Exact arithmetic:** `math/big.Rat` in Go. Postgres stores `NUMERIC`, and no
  `float64` appears anywhere in the money path. A test enforces this for
  `internal/costs`, `internal/matching` and `internal/economics`.
- **The formulas:**
  - `inventory_qty = purchase_qty × n / d`;
  - `unit_cost = (line_total − line_discount) × fx_rate / inventory_qty`.
- **The line total is authoritative.** The difference from the printed unit price is
  an informational check.
- **What is stored:**
  - the inputs, exactly (`NUMERIC` without scale);
  - the unit cost, rounded half away from zero to 6 dp, for the view and for sorting.

  Displays compute from the exact inputs, then round for presentation.
- **Method version:** `purchase-v1`.
- **Effective date:** the invoice date (B1).
- **Append-only:** `invoices`, `invoice_lines`, `cost_records`, `supplier_aliases`,
  `document_resolutions`, `document_rejections` and `catalog_price_history` have triggers
  that refuse `UPDATE` and `DELETE`. A test proves this.
  - Relationships and mappings may be **closed once**: a trigger allows exactly one
    update per row, setting `effective_to` (relationships) or `retired_at` (mappings)
    from NULL, together with who closed it and when. Any other change is refused, and
    so is a second close. A change of state closes the open row and inserts a
    successor.
  - "Current" is always "newest not superseded" (cost records) or "open" (relationships
    and mappings).

**Correction** (`POST /cost-records/{id}/correct`):
- What can change: the item, the conversion or the line total.
- A reason is required.
- It inserts `kind = 'correction'` with `supersedes_id` set, and the original stays
  visible in history.
- Correcting an item or a conversion also retires the mapping that the line created and
  writes a corrected one, so the error isn't repeated on later invoices.

### Suppliers
- `suppliers` gains nullable columns:
  - `legal_name`;
  - `country`;
  - `default_currency`;
  - `status`, which defaults to `active`.
- `supplier_aliases`:
  - one alias key maps to exactly one supplier;
  - aliases can be added by hand (`supplier:write`) or are recorded by approval.
- `supplier_item_relationships`:
  - effective-dated;
  - at most one open relationship per (supplier, item), and at most one open
    *preferred* relationship per item, enforced by partial unique indexes on open rows.
    (The proposal's exclusion constraint needs the `btree_gist` extension, which would
    be a platform change to the shared database; closing rows once gives the same
    guarantee);
  - approval creates open relationships that are not preferred;
  - `POST /suppliers/{id}/relationships` sets a preferred relationship or ends one.
    Either way it inserts a successor row.
- **Backfill:** every `supplier_inventory_items` row becomes an open, non-preferred
  relationship from its `created_at`. The old table stays for the previous image
  (expand/contract, ADR 0007). A later contract migration drops it.

### Price history (written by the sync)
`catalog_price_history` gets one row per variant whenever the sync observes a change in
the list price, the compare-at price or Shopify's `unitCost`.
- History starts at go-live (B15's default; no backfill).
- Margins are calculated at today's price. The table is there so later "as of" views
  have the prices they need.

### Catalog and Financials (architecture.md §8)
- **Unit Cost precedence (B3, B4):**
  1. latest current approved purchase cost: greatest effective date, then approval time;
     labelled with supplier, date and basis;
  2. Shopify `unitCost`, "Shopify-entered, unverified";
  3. "Missing: no trusted cost source".
- Estimated gross profit and margin use that cost. A purchase basis is labelled "before
  freight and duty".
- **Who sees costs:** cost columns stay `finance:read` only, as ADR 0009 already enforces.
- **The catalog list** gains:
  - a status badge;
  - the preferred supplier;
  - the date of the latest approved cost;
  - filters for missing cost and for supplier.
- **The inventory item page** gains a **Financials** section (`finance:read`):
  - the current cost with every input expanded: invoice, line, conversion, FX, method;
  - supplier relationships over time;
  - the cost history, including corrections and supersessions, each linked to its
    source document;
  - price history.
- **The supplier page** gains aliases, relationships over time, and the approved
  invoices.

### Published view
`product_portfolio.v_approved_unit_costs` exposes the current approved cost per
(item, supplier). Columns are as in architecture.md §5, without the landed columns,
which M4 adds as new columns.
- Columns are append-only. A breaking change needs a new view name.
- The `SELECT` grant to `shop_analytics`'s database role is a platform follow-up: the
  service still uses one shared role (ADR 0002).

### Not in M3
- Landed cost, freight, duty and charge allocation, and kits: M4.
- The JSON cost API: added when a consumer exists.
- LLM re-ranking.
- Received dates.
- Any write to Shopify (ADR-0017, ADR-0020 §3).

## Consequences
- **Migration 0005** (expand-only):
  - new tables:
    - `document_resolutions`;
    - `document_rejections`;
    - `invoices`;
    - `invoice_lines`;
    - `cost_records`;
    - `supplier_aliases`;
    - `supplier_item_relationships`;
    - `supplier_sku_mappings`;
    - `catalog_price_history`;
  - the nullable `suppliers` columns;
  - the append-only triggers;
  - the view;
  - the backfill.

  The previous image ignores all of it. Rollback: revert the promotion; the tables stay
  unused.
- **Code:**
  - `internal/matching`: the ladder and alias keys;
  - `internal/costs`: exact arithmetic, approval and correction;
  - the Unit Cost precedence in `internal/economics`;
  - the resolution and approval UI;
  - the Financials section;
  - the sync's price history.
- **Tests:**
  - every acceptance row in roadmap.md M3 maps to named checks in
    `docs/acceptance-matrix.md`;
  - `AllowedOperatorWrites` and `workflowTables` grow as above;
  - the append-only test, the no-float test, idempotent approval under concurrency, and
    a browser approval run on a synthetic invoice.
- **Hand-offs:**
  - `shop_keycloak`: the `cost_approver` role and groups. The owner merges and applies.
  - Platform: the `shop_analytics` view grant, when that service is deployed.
- **No new infrastructure:** no new bucket, IAM, model call or worker.
- **The repo's CLAUDE.md** changes "exactly two operator write workflows" to "only
  the workflows enumerated in `AllowedOperatorWrites`, each added by an ADR".

## Amendment 2026-12-29: conversion defaults to 1; quantities in colour cells (owner decision B16)
From the first real order confirmation (42 product lines), at the owner's request:
- **Units per purchase unit default to 1 (B16).** For a matched line with no conversion
  entered:
  1. the conversion last approved for this supplier and item, if any;
  2. otherwise **1**, unless the invoice line states a pack: a pack quantity above 1, or
     a pack-type unit of measure (box, carton, case, pack, dozen, bag, bundle, roll,
     lot). A stated pack must still be entered, and approval is blocked until it is.

  The form shows the default and where it came from. It isn't stored until the line is
  saved or approved, and approval records it like an entered conversion. This replaces
  B12's "never defaulted": most lines are one-to-one, and stating the exceptions keeps
  the risk of a wrong default to lines that print no unit at all.
- **Quantities in colour cells.** Supplier sheets often print the quantity after the
  colour ("Black 80"). When a colour ends with a number equal to the line's quantity,
  the review reads the colour without it and labels the field with the printed value.
  - Deterministic, at read time; the stored extraction is unchanged.
  - Never applied to a field the reviewer corrected, or to a number that isn't the
    line's quantity ("Grey 2" on a line of 10 stays).
  - Applies to documents already extracted, so colour checks against the item use the
    real colour.

## Amendment 2026-12-29: only the required fields block (owner decisions B17–B20)
From the first real invoice (Jinhua Fengmo, 2026-11-19: 42 lines, no invoice number,
titled "ORDER INFORMATION"), which showed 44 blocking checks. The owner wants to address
no more than one to three things per invoice. After this change that invoice needs three:
line 5 (no SKU) and lines 10–11 (the supplier swapped the Black and Silver SKUs).

- **B17: an invoice with no printed number is numbered by its date.** `YYYYMMDD` from
  the invoice date (`20261119`). When approved invoices of the tenant already carry it,
  the next is `-1`, then `-2`, one above the highest suffix in use. It is assigned at
  review and approval time from approved invoices and stored like a printed number. The
  value is marked `calculated`, and an info check says it was filled.
- **B18: only a stock line's required fields block.**
  - A **matched** line needs its name, SKU (a catalog item), unit price, quantity and
    line total.
  - An excluded or charge line needs none of them: its quantity and line-total checks
    become info.
  - Header values approval stores but the invoice doesn't print are filled, marked
    `calculated` and noted as info:
    - invoice date: the upload date;
    - currency: USD;
    - invoice total: the line totals plus charges.
  - A missing supplier name is a warning; the supplier is chosen on the review page.
  - Placeholder cells (`/`, `-`, `—`, `N/A`, `none`) are read as not printed,
    deterministically at read time, never over a reviewer's correction.
  - **Kept blocking:** a printed total, subtotal or quantity total that doesn't
    reconcile, and line arithmetic beyond print rounding. A mismatch is how a missed or
    misread line is caught.
  - Rounded printed unit prices are one info note per invoice, not one per line.
- **B19: every upload is an invoice.** The upload page is only used for invoices. The
  prompt (`prompt-v5`, ADR 0009) ignores the title when choosing the kind. A draft
  whose kind isn't approvable (`order_confirmation`, `quote`, `other`) is reviewed as an
  `invoice`, with an info note naming what the model read. A reviewer's correction of
  the kind is kept.
- **B20: unambiguous lines are matched without a click.** A line nobody saved is matched
  when the ladder preselects an item: its printed SKU, or this supplier's approved mapping,
  names exactly one active catalog item and no color, SKU or mapping conflict contradicts
  it. Nothing is stored until approval; the line shows "matched by SKU", and approval
  records the method (`sku` or `mapping`) as before. A line with no SKU, an unknown SKU
  or a conflict still blocks, and its message says which.

Each rule is listed with where it is enforced in `docs/extraction-rules.md`.
