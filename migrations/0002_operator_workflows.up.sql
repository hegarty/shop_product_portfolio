-- The two operator-facing write workflows (SKU reservation, supplier +
-- inventory item links) and the audit trail every operator write produces
-- in the same transaction.

CREATE TABLE audit_events (
    id            BIGSERIAL PRIMARY KEY,
    tenant_id     TEXT NOT NULL CHECK (tenant_id <> ''),
    actor         TEXT NOT NULL CHECK (actor <> ''),
    action        TEXT NOT NULL,       -- sku.reserve | supplier.create | supplier.attach_items | sku.reconcile
    entity_type   TEXT NOT NULL,
    entity_id     TEXT NOT NULL,
    detail        JSONB NOT NULL DEFAULT '{}',
    occurred_at   TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_audit_tenant_time ON audit_events (tenant_id, occurred_at DESC);

CREATE TABLE sku_reservations (
    id                          BIGSERIAL PRIMARY KEY,
    tenant_id                   TEXT NOT NULL CHECK (tenant_id <> ''),
    sku                         TEXT NOT NULL,
    sku_key                     TEXT NOT NULL,
    guideline_version           TEXT NOT NULL,
    inputs                      JSONB NOT NULL,   -- the attributes the SKU was generated from
    note                        TEXT NOT NULL DEFAULT '',
    status                      TEXT NOT NULL CHECK (status IN ('reserved', 'matched', 'conflict')),
    reserved_by                 TEXT NOT NULL,
    reserved_at                 TIMESTAMPTZ NOT NULL,
    idempotency_key             TEXT NOT NULL CHECK (idempotency_key <> ''),
    matched_variant_id          TEXT,
    matched_inventory_item_id   TEXT,
    matched_at                  TIMESTAMPTZ,
    conflict_candidates         JSONB,
    status_changed_at           TIMESTAMPTZ NOT NULL,
    UNIQUE (tenant_id, idempotency_key),
    -- Local uniqueness, enforced by the database, not only by a pre-check.
    UNIQUE (tenant_id, sku_key),
    CHECK ((status = 'matched') = (matched_inventory_item_id IS NOT NULL))
);

CREATE TABLE suppliers (
    id               BIGSERIAL PRIMARY KEY,
    tenant_id        TEXT NOT NULL CHECK (tenant_id <> ''),
    name             TEXT NOT NULL CHECK (btrim(name) <> ''),
    name_key         TEXT NOT NULL,
    contact_email    TEXT NOT NULL DEFAULT '',
    notes            TEXT NOT NULL DEFAULT '',
    created_by       TEXT NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL,
    idempotency_key  TEXT NOT NULL CHECK (idempotency_key <> ''),
    UNIQUE (tenant_id, name_key),
    UNIQUE (tenant_id, idempotency_key)
);

-- Links are keyed on Shopify's stable inventory item ID, never a SKU or
-- title, so they survive SKU and title changes. Many-to-many.
CREATE TABLE supplier_inventory_items (
    tenant_id          TEXT NOT NULL,
    supplier_id        BIGINT NOT NULL REFERENCES suppliers (id),
    inventory_item_id  TEXT NOT NULL,
    created_by         TEXT NOT NULL,
    created_at         TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (tenant_id, supplier_id, inventory_item_id),
    FOREIGN KEY (tenant_id, inventory_item_id) REFERENCES catalog_inventory_items (tenant_id, inventory_item_id)
);
CREATE INDEX idx_supplier_items_item ON supplier_inventory_items (tenant_id, inventory_item_id);
