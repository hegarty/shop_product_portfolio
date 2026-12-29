# 0011: Items: variants grouped by SKU family, and where their sales will come from

**Status:** Accepted 2026-12-28 (owner decisions J1–J5). Item pages in production. The ingestor is deployed and backfilled (2026-12-29); the Sales section is step 4 below.

## Context
The owner wants one page per item. An item is a product like foot pegs, sold in several
fitments (Ultra Bee, Light Bee X, Talaria), colours (black, silver) and pack sizes. The
page should show everything known about the item:
- how many are in stock;
- what each unit costs;
- each variation and what it sells for;
- how many have sold, over time and to date;
- what the sales can be attributed to: search, organic, CPC or social.

The service today has a page per Shopify product and a page per variant (inventory item).
An item can span several Shopify products (pegs for different bikes are often separate
products), so neither page is the item.

There is no sales data anywhere in production. shop_ingestor owns orders
(shop_docs `agent-topology.md`), but it is not deployed. Its `order_line_items` also store
only title, quantity and price: no variant ID and no SKU, so a sale can't be tied to an
item.

## Owner decisions (2026-12-28)
| # | Decision |
|---|---|
| J1 | An item is a **SKU family**, grouped across Shopify products. |
| J2 | Sales come from **shop_ingestor, deployed and extended**. This service does not sync orders itself. |
| J3 | Attribution credits the order's **last visit** before purchase. Orders with no recorded visit are "unknown", not "direct". |

## Decision

### Grouping (J1)
`internal/family` reads a SKU as the guideline builds it:

`[namespace-]category-models-item-attributes-[nPK]-[KIT]`

- **The item key** is the namespace, the category and the item tokens. Examples: `PEG`,
  `PEG-BKT`, `BRK-CAL-BKT`, `MXW-SHL`.
- **Variations** are:
  - the models (fitment);
  - colour and material codes: BK, SV, BB, PK, CF, ICF, TI;
  - revisions (`V<n>`), tooth counts (`<n>T`) and plain numbers (sizes);
  - the pack quantity (`1PK` reads as a single unit, D3);
  - `-KIT`.

  Any other token names the item.
- **Not grouped:** blank, protected (`sku-`, `DM-`), lower-case and legacy SKUs (whose first
  segment is not a category). These are listed as such on `/items`, never guessed. They
  keep their inventory item pages. Re-SKUing a legacy variant in Shopify brings it into
  its item on the next sync.
- **Changing the variation set regroups items**, so it needs an amendment here.
- **Computed at read time, nothing stored.** The grouping follows Shopify's current SKUs,
  so there is no migration and no write.

### Pages (read-only)
- `GET /items` lists items with variant and product counts and stock totals, then the
  variants that can't be grouped.
- `GET /items/{key}` shows:
  - the Shopify products the item spans;
  - on hand and available, summed across variants and locations. A level the last
    successful sync did not confirm is counted as stale and shown, not summed. "No data"
    is not zero;
  - the price range;
  - for `finance:read` only, stock value at cost: on hand × unit cost, using the ADR 0010
    precedence, with uncosted and mixed-currency variants flagged;
  - one row per variation: SKU, fitment, variation, product, price, stock and, for
    finance, unit cost with its source badge and estimated gross profit;
  - a Sales section stating that there is no sales source yet.
- The inventory item and product pages link each variant to its item.
- Both routes are GETs under `catalog:read`. `AllowedOperatorWrites` is unchanged.

### Sales and attribution (J2, J3): to be built
Hand-off to the Ingestion Agent (shop_ingestor):
1. **Order lines** gain `variant_id`, `product_id`, `sku` (as sold), the line's discount
   allocation and the refunded quantity.
2. **Orders** gain the last visit from Shopify's `customerJourneySummary.lastVisit`:
   - `source`, `sourceType`, `referrerUrl` and the UTM parameters;
   - `marketingEvent.channel` and `marketingEvent.type`;
   - a derived channel: `search`, `organic`, `cpc`, `social`, `email`, `direct`,
     `referral` or `unknown`, with a versioned classification like the Collective one.
3. **Deployment** (shop_docs SESSION.md known gaps):
   - the Shopify secret, populated by the owner out of band;
   - the `schema_migrations` collision with shop_analytics fixed;
   - an ECR push role and CI release job;
   - manifests in eks-prod-gitops;
   - reconciliation run as a backfill before any webhook is registered.

   History is limited to the last 60 days unless Shopify grants `read_all_orders`.
   Journey data also needs Shopify's protected customer data access.
4. **This service** then reads the ingestor's tables read-only. It adds units sold by
   month, the total to date, net revenue, and a by-channel breakdown to the item page and
   per variation. That needs its own amendment and a grant on the ingestor's tables.

### Amendment 2026-12-28: item names (owner decision J4)
Lists and headings use the item's name rather than its category. The name comes from the
item's Shopify product titles:
- **One product:** its title.
- **Several products:** the words every title shares, in order (case-insensitive longest
  common subsequence). Before comparing, the words of the item's own fitment names are
  dropped (for `UB` that is "UB", "Surron", "Ultra", "Bee"). So "Ultra Bee Foot Pegs" and
  "Light Bee X Foot Pegs" give "Foot Pegs".
- **Nothing shared:** the first title alphabetically, plus "+N more".

The spelled-out category and item segments ("Foot pegs · Bracket") remain as a secondary
label. Names are computed at read time, so renaming a product in Shopify renames the item.

### Amendment 2026-12-28: stock from one location (owner decision J5)
On hand and available on the item pages, and the stock value at cost built from them,
come from **one Shopify location: NJ Warehouse**.
- The location is configuration (`STOCK_LOCATION`, set in eks-prod-gitops), matched to a
  Shopify location name case-insensitively. Unset means all locations (the earlier
  behaviour, and the test default).
- Both pages say which location the numbers cover.
- If the name matches no location, nothing is counted: the pages show "no data", not
  zero, and a notice that lists the real location names.
- The inventory item page still shows every location separately.

### Amendment 2026-12-28: ingestor hand-off, what landed
Steps 1 and 2 are built, merged and recorded in shop_docs
[ADR-0021](https://github.com/hegarty/shop_docs/blob/main/docs/adr/0021-ingestor-order-lines-attribution-and-own-app.md).
Where the build differs from the plan above:
- **Lines** store `current_quantity` (units kept, refunds and removals excluded) rather
  than a refunded quantity, plus `original_total`, `discounts` (all allocations) and
  `net_sales` (after discounts, before tax).
- **Channels** keep paid and organic apart: `paid_search`, `paid_social`, `paid_other`,
  `organic_search`, `organic_social`, `email`, `referral`, `direct`, `unknown`
  (`attribution_version` 1). "Search", "organic", "CPC" and "social" are roll-ups of them.
- **`marketingEvent` is not fetched** (it needs `read_marketing_events`); UTM parameters
  and Shopify's marketing tactic are enough for these channels.
- Only the referrer host and landing path are stored.

Step 3, deployment:
- done: the migrations collision (a table per service), the ingestor's own Shopify app
  with client credentials in `commerce-intel/shopify/devmoto/ingestor`, and its role
  grant (eks-prod#52, applied);
- still to do: push role and CI release job, eks-prod-gitops manifests, the owner's
  Shopify grants (`read_orders`, protected customer data, `read_all_orders`), and the
  backfill.

Step 4 (this service reading the ingestor's tables) is unchanged and still to come.

### Amendment 2026-12-29: ingestor deployed, and the Sales section (step 4)
**Step 3 done (2026-12-29).** shop_ingestor runs as a reconciler CronJob in eks-prod
(eks-prod#53, eks-prod-gitops#41, shop_ingestor#45). Its own Shopify app,
DevMoto-Ingestor, has:
- scopes `read_orders` and `read_products` (variant and product IDs on lines need the
  latter);
- Level 1 protected customer data (orders and the visit journey; no names, emails,
  phones or addresses);
- Read all orders.

The first run backfilled **3,778 orders, none failed**. From then on, each run reads
orders updated in the last 24 hours.

**Step 4, this service (read-only):**
- **Source.** `internal/sales` reads the ingestor's `public.orders`,
  `public.order_line_items`, `public.tenants` and `public.shopify_stores`.
  - Each read runs in a `READ ONLY` transaction, so Postgres refuses any write.
  - Both services sign in with the same RDS credentials (`commerce-intel/db-credentials`),
    so no grant was needed. A dedicated read-only role would be stricter and is left for
    when the services get separate database roles.
- **Which item a line belongs to.** The variant's current SKU in the catalog projection.
  When the catalog doesn't know the variant (deleted in Shopify, or never synced), the
  SKU it was sold under.
  - Re-SKUing a variant moves its history with it, as grouping follows Shopify's current
    SKUs.
  - Lines from variants that are no longer active are listed under the variations by SKU.
- **Units** are those kept: refunded and removed units are excluded, and shown as "more
  ordered".
- **Net sales** are after all discounts, before tax.
  - Shown only with `finance:read`, like the stock value at cost. Units and attribution
    are `catalog:read`.
  - Summed in the item's main currency; orders in another currency are flagged, not summed.
- **Over time.** By calendar month in the tenant's time zone (the ingestor's
  `tenants.timezone`), from the first sale to the current month, empty months included.
  - The last 24 months are listed; earlier months count in the total.
  - Bars are `<meter>` elements, because the CSP blocks inline styles.
- **Attribution.** The ingestor's nine last-visit channels (version 1) with units, share
  and net sales.
  - The owner's terms are roll-ups that overlap by design: search (organic + paid),
    organic (search + social), paid/CPC (search, social, other), social (organic + paid).
  - "Unknown" means Shopify recorded no visit.
- **States, never shown as zero:**
  - no ingestor tables in the database (staging): "no sales source in this environment";
  - backfill not finished (`shopify_stores.backfilled_at` empty): "still loading, totals
    may be partial";
  - an item with no sales: says so.
- **Unchanged.** Still GET routes under `catalog:read`; `AllowedOperatorWrites` is
  unchanged. Nothing is stored here.

### Amendment 2026-12-29: unit cost and gross margin on sales to date (owner decision J6)
The item summary, next to the stock value at cost, shows for `finance:read`:
- **Unit cost:** the range over the item's variants that have one, using the ADR 0010
  precedence (latest approved purchase cost, else Shopify's, unverified), with the sources
  named. When no variant has a cost: "no unit cost".
- **Gross margin on sales to date (J6):** net sales minus units kept × each variant's unit
  cost, in dollars and as a percentage of the net sales it covers.
  - Uses the **current** unit cost, not the cost at the time of each sale, and is before
    freight and duty.
  - Left out and counted, never costed at zero: units sold with no unit cost, under
    variants no longer active, or in another currency. The page names how many.
  - No row without a sales source.

Why PEG showed no cost (2026-12-29): its costs are on the first uploaded document (24
December). It was extracted as an **order confirmation**, which ADR 0010 never approves,
and it was neither corrected nor approved. The only approved document is the wheelsets
proforma. Shopify has no cost for the PEG variants either.

## Consequences
- An item page exists today for every guideline-built SKU family. Coverage depends on how
  many live SKUs follow the guideline. `/items` shows the count ("N of M active variants
  are grouped").
- Sales come from the ingestor (step 4); an environment without its tables says so rather than showing zero.
- Shopify's journey data is partial: no session cookie means no visit. "Unknown" will be
  a real share of orders and is shown as such.

## Verification
Acceptance row J1:
- `TestParse_GroupsByCategoryAndItemNotVariation`;
- `TestItems_GroupVariantsBySKUFamilyAcrossProducts`;
- `TestItemTitle_SharedWordsWithoutFitment`.

Acceptance row J2: `TestItems_StockFromTheConfiguredLocationOnly`.

Both GET routes are in `TestRoutes_ReadsDoNotWriteAndWritesStayInTheirTables`.
