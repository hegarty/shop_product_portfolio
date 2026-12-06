-- Catalog projection: Product Portfolio's read-only copy of Shopify's
-- products, variants, inventory items and locations, written only by the
-- catalog sync (cmd/sync). Shopify is the system of record; nothing here is
-- edited by an operator. Identity is Shopify's stable GIDs, never SKU or title.
--
-- Every table carries tenant_id (ADR-0007). There is deliberately no foreign
-- key to public.tenants: that table belongs to shop_ingestor, which is not
-- deployed yet, and a cross-schema FK would make this service's migrations
-- depend on another service's release (see docs/adr/0002).

CREATE TABLE sync_runs (
    id                   BIGSERIAL PRIMARY KEY,
    tenant_id            TEXT NOT NULL CHECK (tenant_id <> ''),
    source               TEXT NOT NULL,
    started_at           TIMESTAMPTZ NOT NULL,
    finished_at          TIMESTAMPTZ,
    status               TEXT NOT NULL CHECK (status IN ('running', 'succeeded', 'failed')),
    products_seen        INT NOT NULL DEFAULT 0,
    variants_seen        INT NOT NULL DEFAULT 0,
    composition_source   TEXT NOT NULL DEFAULT 'none',
    composition_status   TEXT NOT NULL DEFAULT 'unavailable'
        CHECK (composition_status IN ('available', 'unavailable', 'failed')),
    reservations_matched INT NOT NULL DEFAULT 0,
    reservations_conflicted INT NOT NULL DEFAULT 0,
    error                TEXT
);
CREATE INDEX idx_sync_runs_tenant_started ON sync_runs (tenant_id, started_at DESC);

CREATE TABLE catalog_locations (
    tenant_id      TEXT NOT NULL CHECK (tenant_id <> ''),
    location_id    TEXT NOT NULL,            -- gid://shopify/Location/...
    name           TEXT NOT NULL,
    is_active      BOOLEAN NOT NULL,
    first_seen_at  TIMESTAMPTZ NOT NULL,
    last_seen_at   TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (tenant_id, location_id)
);

CREATE TABLE catalog_products (
    tenant_id      TEXT NOT NULL CHECK (tenant_id <> ''),
    product_id     TEXT NOT NULL,            -- gid://shopify/Product/...
    handle         TEXT NOT NULL,
    title          TEXT NOT NULL,
    vendor         TEXT NOT NULL,
    product_type   TEXT NOT NULL,
    status         TEXT NOT NULL,            -- ACTIVE | DRAFT | ARCHIVED
    first_seen_at  TIMESTAMPTZ NOT NULL,
    last_seen_at   TIMESTAMPTZ NOT NULL,
    removed_at     TIMESTAMPTZ,              -- set when a full sync no longer sees it; never deleted
    PRIMARY KEY (tenant_id, product_id)
);
CREATE INDEX idx_catalog_products_browse ON catalog_products (tenant_id, lower(title), product_id);

CREATE TABLE catalog_inventory_items (
    tenant_id           TEXT NOT NULL CHECK (tenant_id <> ''),
    inventory_item_id   TEXT NOT NULL,       -- gid://shopify/InventoryItem/...
    tracked             BOOLEAN NOT NULL,
    -- Shopify's inventoryItem.unitCost, exactly as the API returns it.
    unit_cost           NUMERIC,
    unit_cost_currency  TEXT,
    cost_observed_at    TIMESTAMPTZ,
    first_seen_at       TIMESTAMPTZ NOT NULL,
    last_seen_at        TIMESTAMPTZ NOT NULL,
    removed_at          TIMESTAMPTZ,
    PRIMARY KEY (tenant_id, inventory_item_id)
);

CREATE TABLE catalog_variants (
    tenant_id           TEXT NOT NULL CHECK (tenant_id <> ''),
    variant_id          TEXT NOT NULL,       -- gid://shopify/ProductVariant/...
    product_id          TEXT NOT NULL,
    inventory_item_id   TEXT NOT NULL,
    title               TEXT NOT NULL,
    position            INT NOT NULL,
    options             JSONB NOT NULL DEFAULT '[]',
    -- The SKU exactly as Shopify holds it (case, punctuation, whitespace).
    -- NULL when Shopify's SKU is blank — blank is flagged, never assigned.
    sku                 TEXT,
    -- Comparison key from the SKU guideline's uniqueness rule (trim +
    -- uppercase). Used only for collision checks; never displayed as the SKU.
    sku_key             TEXT,
    price               NUMERIC,
    price_currency      TEXT,
    first_seen_at       TIMESTAMPTZ NOT NULL,
    last_seen_at        TIMESTAMPTZ NOT NULL,
    removed_at          TIMESTAMPTZ,
    PRIMARY KEY (tenant_id, variant_id),
    UNIQUE (tenant_id, inventory_item_id),
    FOREIGN KEY (tenant_id, product_id) REFERENCES catalog_products (tenant_id, product_id),
    FOREIGN KEY (tenant_id, inventory_item_id) REFERENCES catalog_inventory_items (tenant_id, inventory_item_id)
);
CREATE INDEX idx_catalog_variants_product ON catalog_variants (tenant_id, product_id, position);
CREATE INDEX idx_catalog_variants_sku_key ON catalog_variants (tenant_id, sku_key);

-- Every distinct SKU value an inventory item has carried, so a SKU change
-- in Shopify is visible and links keyed on the stable ID can be explained.
CREATE TABLE catalog_sku_history (
    id                  BIGSERIAL PRIMARY KEY,
    tenant_id           TEXT NOT NULL CHECK (tenant_id <> ''),
    inventory_item_id   TEXT NOT NULL,
    sku                 TEXT,                -- exact value; NULL = blank
    sku_key             TEXT,                -- comparison key (see catalog_variants.sku_key)
    first_observed_at   TIMESTAMPTZ NOT NULL,
    last_observed_at    TIMESTAMPTZ NOT NULL,
    FOREIGN KEY (tenant_id, inventory_item_id) REFERENCES catalog_inventory_items (tenant_id, inventory_item_id)
);
CREATE INDEX idx_sku_history_item ON catalog_sku_history (tenant_id, inventory_item_id, first_observed_at DESC);
-- A SKU an item has ever carried stays taken: the guideline forbids
-- repurposing an SKU for a different physical item.
CREATE INDEX idx_sku_history_key ON catalog_sku_history (tenant_id, sku_key);

-- Kit / bundle composition from an authoritative BOM feed only. Kept apart
-- from catalog_variants on purpose: a product's variants are alternatives,
-- a kit's components are inventory items consumed together.
CREATE TABLE kit_components (
    tenant_id                    TEXT NOT NULL CHECK (tenant_id <> ''),
    kit_inventory_item_id        TEXT NOT NULL,
    component_sku                TEXT NOT NULL,   -- exactly as the feed states it
    component_inventory_item_id  TEXT,            -- NULL when the SKU resolves to no catalog item
    quantity                     INT NOT NULL CHECK (quantity > 0),
    source                       TEXT NOT NULL,
    observed_at                  TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (tenant_id, kit_inventory_item_id, component_sku),
    FOREIGN KEY (tenant_id, kit_inventory_item_id) REFERENCES catalog_inventory_items (tenant_id, inventory_item_id)
);

-- Inventory observations, stored as change points: a new row only when the
-- value changes; an unchanged re-observation advances last_confirmed_at.
-- Re-running a sync with the same data therefore adds nothing.
-- metric: on_hand (physically present) and available (Shopify's
-- available-to-promise) are separate rows, never combined.
CREATE TABLE inventory_observations (
    id                  BIGSERIAL PRIMARY KEY,
    tenant_id           TEXT NOT NULL CHECK (tenant_id <> ''),
    inventory_item_id   TEXT NOT NULL,
    location_id         TEXT NOT NULL,
    metric              TEXT NOT NULL CHECK (metric IN ('on_hand', 'available')),
    quantity            INT NOT NULL,
    source              TEXT NOT NULL,
    source_updated_at   TIMESTAMPTZ,
    first_observed_at   TIMESTAMPTZ NOT NULL,
    last_confirmed_at   TIMESTAMPTZ NOT NULL,
    sync_run_id         BIGINT REFERENCES sync_runs (id),
    FOREIGN KEY (tenant_id, inventory_item_id) REFERENCES catalog_inventory_items (tenant_id, inventory_item_id),
    FOREIGN KEY (tenant_id, location_id) REFERENCES catalog_locations (tenant_id, location_id),
    UNIQUE (tenant_id, inventory_item_id, location_id, metric, source, first_observed_at)
);
CREATE INDEX idx_inventory_obs_latest
    ON inventory_observations (tenant_id, inventory_item_id, location_id, metric, source, first_observed_at DESC);
