-- Invoice approval, cost records and supplier relationships (milestone M3,
-- docs/adr/0010-invoice-approval-and-costs.md). Expand-only: the previous
-- image ignores every table here, and the new suppliers columns are
-- nullable or defaulted.
--
-- Financial history is append-only. Triggers refuse UPDATE and DELETE on
-- every table below, except the two "close once" columns: a relationship's
-- effective_to and a mapping's retired_at may be set once, from NULL, and
-- nothing else on those rows may change.

CREATE FUNCTION refuse_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append-only (% refused)', TG_TABLE_NAME, TG_OP USING ERRCODE = 'check_violation';
END $$;

-- Allows exactly one UPDATE per row: setting the closing columns from NULL.
CREATE FUNCTION close_once() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    o jsonb := to_jsonb(OLD) - TG_ARGV[0] - TG_ARGV[1] - TG_ARGV[2];
    n jsonb := to_jsonb(NEW) - TG_ARGV[0] - TG_ARGV[1] - TG_ARGV[2];
BEGIN
    IF TG_OP <> 'UPDATE' OR o <> n OR to_jsonb(OLD) ->> TG_ARGV[0] IS NOT NULL OR to_jsonb(NEW) ->> TG_ARGV[0] IS NULL THEN
        RAISE EXCEPTION '% rows can only be closed once (% refused)', TG_TABLE_NAME, TG_OP USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END $$;

ALTER TABLE suppliers
    ADD COLUMN legal_name        TEXT,
    ADD COLUMN country           CHAR(2),
    ADD COLUMN default_currency  CHAR(3),
    ADD COLUMN status            TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'inactive'));

-- What a reviewer decided a draft means for DevMoto (supplier, per-line
-- disposition, terms). The newest row per (extraction, target) wins.
CREATE TABLE document_resolutions (
    id             BIGSERIAL PRIMARY KEY,
    tenant_id      TEXT NOT NULL CHECK (tenant_id <> ''),
    document_id    BIGINT NOT NULL REFERENCES documents (id),
    extraction_id  BIGINT NOT NULL REFERENCES document_extractions (id),
    target         TEXT NOT NULL CHECK (target ~ '^(supplier|terms|lines\[[0-9]+\])$'),
    value          JSONB NOT NULL,
    created_by     TEXT NOT NULL CHECK (created_by <> ''),
    created_at     TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_document_resolutions_extraction ON document_resolutions (extraction_id, target, id);

CREATE TABLE document_rejections (
    id             BIGSERIAL PRIMARY KEY,
    tenant_id      TEXT NOT NULL CHECK (tenant_id <> ''),
    document_id    BIGINT NOT NULL REFERENCES documents (id),
    extraction_id  BIGINT NOT NULL REFERENCES document_extractions (id) UNIQUE,
    reason         TEXT NOT NULL CHECK (btrim(reason) <> ''),
    rejected_by    TEXT NOT NULL CHECK (rejected_by <> ''),
    rejected_at    TIMESTAMPTZ NOT NULL
);

-- One per approved extraction.
CREATE TABLE invoices (
    id                     BIGSERIAL PRIMARY KEY,
    tenant_id              TEXT NOT NULL CHECK (tenant_id <> ''),
    document_id            BIGINT NOT NULL REFERENCES documents (id),
    extraction_id          BIGINT NOT NULL REFERENCES document_extractions (id) UNIQUE,
    supplier_id            BIGINT NOT NULL REFERENCES suppliers (id),
    kind                   TEXT NOT NULL CHECK (kind IN ('invoice', 'proforma', 'revised_invoice', 'credit_note')),
    supplier_invoice_no    TEXT NOT NULL CHECK (supplier_invoice_no <> ''),
    number_key             TEXT NOT NULL CHECK (number_key <> ''),
    revision               TEXT,
    invoice_date           DATE NOT NULL,
    currency               CHAR(3) NOT NULL,
    incoterm               TEXT,
    purchase_order_ref     TEXT,
    subtotal               NUMERIC,
    invoice_total          NUMERIC NOT NULL,
    fx_rate                NUMERIC CHECK (fx_rate > 0),
    fx_rate_date           DATE,
    fx_source              TEXT,
    supersedes_invoice_id  BIGINT REFERENCES invoices (id) UNIQUE,   -- revision, or the invoice replacing a proforma
    credits_invoice_id     BIGINT REFERENCES invoices (id),          -- credit notes only
    duplicate_note         TEXT,
    checks                 JSONB NOT NULL,
    method_version         TEXT NOT NULL,
    approved_by            TEXT NOT NULL CHECK (approved_by <> ''),
    approved_at            TIMESTAMPTZ NOT NULL,
    idempotency_key        TEXT NOT NULL CHECK (idempotency_key <> ''),
    UNIQUE (tenant_id, idempotency_key),
    CHECK ((currency = 'USD') OR (fx_rate IS NOT NULL AND fx_rate_date IS NOT NULL AND btrim(COALESCE(fx_source, '')) <> '')),
    CHECK ((kind = 'credit_note') = (credits_invoice_id IS NOT NULL))
);
CREATE INDEX idx_invoices_supplier_number ON invoices (tenant_id, supplier_id, number_key);

-- Every draft line and charge, as approved.
CREATE TABLE invoice_lines (
    id                   BIGSERIAL PRIMARY KEY,
    tenant_id            TEXT NOT NULL CHECK (tenant_id <> ''),
    invoice_id           BIGINT NOT NULL REFERENCES invoices (id),
    source               TEXT NOT NULL CHECK (source IN ('line', 'charge')),
    position             INT NOT NULL CHECK (position >= 1),
    disposition          TEXT NOT NULL CHECK (disposition IN ('matched', 'excluded', 'charge')),
    inventory_item_id    TEXT,
    supplier_part_no     TEXT,
    devmoto_sku_printed  TEXT,
    description          TEXT,
    attributes           JSONB NOT NULL DEFAULT '{}',
    purchase_qty         NUMERIC,
    purchase_uom         TEXT,
    unit_price_printed   TEXT,
    line_discount        NUMERIC,
    line_total           NUMERIC,
    charge_kind          TEXT,
    conv_numerator       INT CHECK (conv_numerator > 0),
    conv_denominator     INT CHECK (conv_denominator > 0),
    match_method         TEXT,
    exclusion_reason     TEXT,
    UNIQUE (invoice_id, source, position),
    CHECK ((disposition = 'matched') = (inventory_item_id IS NOT NULL)),
    CHECK (disposition <> 'matched' OR (conv_numerator IS NOT NULL AND conv_denominator IS NOT NULL AND purchase_qty > 0 AND line_total IS NOT NULL)),
    CHECK (disposition <> 'excluded' OR btrim(COALESCE(exclusion_reason, '')) <> ''),
    CHECK (disposition <> 'charge' OR charge_kind IS NOT NULL)
);
CREATE INDEX idx_invoice_lines_item ON invoice_lines (tenant_id, inventory_item_id);

-- One per matched line, plus corrections and credits that supersede one.
-- "Current" = not superseded by any other row.
CREATE TABLE cost_records (
    id                 BIGSERIAL PRIMARY KEY,
    tenant_id          TEXT NOT NULL CHECK (tenant_id <> ''),
    kind               TEXT NOT NULL CHECK (kind IN ('purchase', 'correction', 'credit')),
    inventory_item_id  TEXT NOT NULL,
    supplier_id        BIGINT NOT NULL REFERENCES suppliers (id),
    invoice_id         BIGINT NOT NULL REFERENCES invoices (id),
    invoice_line_id    BIGINT NOT NULL REFERENCES invoice_lines (id),
    effective_date     DATE NOT NULL,
    recorded_at        TIMESTAMPTZ NOT NULL,
    currency           CHAR(3) NOT NULL,
    fx_rate            NUMERIC CHECK (fx_rate > 0),
    purchase_qty       NUMERIC NOT NULL CHECK (purchase_qty > 0),
    conv_numerator     INT NOT NULL CHECK (conv_numerator > 0),
    conv_denominator   INT NOT NULL CHECK (conv_denominator > 0),
    inventory_qty      NUMERIC NOT NULL CHECK (inventory_qty > 0),
    line_total         NUMERIC NOT NULL,
    unit_cost          NUMERIC(20, 6) NOT NULL,
    shop_currency      CHAR(3) NOT NULL,
    reason             TEXT,
    method_version     TEXT NOT NULL,
    supersedes_id      BIGINT REFERENCES cost_records (id) UNIQUE,
    approved_by        TEXT NOT NULL CHECK (approved_by <> ''),
    approved_at        TIMESTAMPTZ NOT NULL,
    -- A purchase supersedes only when its invoice revises an earlier one.
    CHECK (kind = 'purchase' OR supersedes_id IS NOT NULL),
    CHECK (kind = 'purchase' OR btrim(COALESCE(reason, '')) <> ''),
    CHECK ((currency = shop_currency) OR fx_rate IS NOT NULL)
);
CREATE INDEX idx_cost_records_item ON cost_records (tenant_id, inventory_item_id, effective_date DESC, approved_at DESC);

CREATE TABLE supplier_aliases (
    tenant_id           TEXT NOT NULL CHECK (tenant_id <> ''),
    alias_key           TEXT NOT NULL CHECK (alias_key <> ''),
    alias               TEXT NOT NULL CHECK (btrim(alias) <> ''),
    supplier_id         BIGINT NOT NULL REFERENCES suppliers (id),
    source_document_id  BIGINT REFERENCES documents (id),
    created_by          TEXT NOT NULL CHECK (created_by <> ''),
    created_at          TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (tenant_id, alias_key)
);

-- Effective-dated. A row is closed once (effective_to set) and a successor
-- inserted; at most one open row per pair and one open preferred per item.
CREATE TABLE supplier_item_relationships (
    id                 BIGSERIAL PRIMARY KEY,
    tenant_id          TEXT NOT NULL CHECK (tenant_id <> ''),
    supplier_id        BIGINT NOT NULL REFERENCES suppliers (id),
    inventory_item_id  TEXT NOT NULL,
    preferred          BOOLEAN NOT NULL,
    effective_from     DATE NOT NULL,
    effective_to       DATE CHECK (effective_to >= effective_from),
    source_invoice_id  BIGINT REFERENCES invoices (id),
    created_by         TEXT NOT NULL CHECK (created_by <> ''),
    created_at         TIMESTAMPTZ NOT NULL,
    closed_by          TEXT,
    closed_at          TIMESTAMPTZ,
    CHECK ((effective_to IS NULL) = (closed_by IS NULL) AND (closed_by IS NULL) = (closed_at IS NULL)),
    FOREIGN KEY (tenant_id, inventory_item_id) REFERENCES catalog_inventory_items (tenant_id, inventory_item_id)
);
CREATE UNIQUE INDEX uq_relationship_open ON supplier_item_relationships (tenant_id, supplier_id, inventory_item_id) WHERE effective_to IS NULL;
CREATE UNIQUE INDEX uq_relationship_preferred ON supplier_item_relationships (tenant_id, inventory_item_id) WHERE effective_to IS NULL AND preferred;
CREATE INDEX idx_relationships_item ON supplier_item_relationships (tenant_id, inventory_item_id);

-- (supplier, part number or description key, variant signature) → item and
-- conversion, reused on later invoices. Retired once, never edited.
CREATE TABLE supplier_sku_mappings (
    id                             BIGSERIAL PRIMARY KEY,
    tenant_id                      TEXT NOT NULL CHECK (tenant_id <> ''),
    supplier_id                    BIGINT NOT NULL REFERENCES suppliers (id),
    match_key                      TEXT NOT NULL CHECK (match_key ~ '^(part|desc):.+'),
    signature                      TEXT NOT NULL,
    inventory_item_id              TEXT NOT NULL,
    conv_numerator                 INT NOT NULL CHECK (conv_numerator > 0),
    conv_denominator               INT NOT NULL CHECK (conv_denominator > 0),
    approved_from_invoice_line_id  BIGINT NOT NULL REFERENCES invoice_lines (id),
    created_by                     TEXT NOT NULL CHECK (created_by <> ''),
    created_at                     TIMESTAMPTZ NOT NULL,
    retired_at                     TIMESTAMPTZ,
    retired_by                     TEXT,
    retire_reason                  TEXT,
    CHECK ((retired_at IS NULL) = (retired_by IS NULL) AND (retired_by IS NULL) = (retire_reason IS NULL))
);
CREATE UNIQUE INDEX uq_mapping_live ON supplier_sku_mappings (tenant_id, supplier_id, match_key, signature) WHERE retired_at IS NULL;

-- Written by the sync when a variant's price or Shopify unitCost changes.
CREATE TABLE catalog_price_history (
    id                  BIGSERIAL PRIMARY KEY,
    tenant_id           TEXT NOT NULL CHECK (tenant_id <> ''),
    variant_id          TEXT NOT NULL,
    inventory_item_id   TEXT NOT NULL,
    price               NUMERIC,
    price_currency      TEXT,
    unit_cost           NUMERIC,
    unit_cost_currency  TEXT,
    observed_at         TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_price_history_variant ON catalog_price_history (tenant_id, variant_id, observed_at DESC, id DESC);
CREATE INDEX idx_price_history_item ON catalog_price_history (tenant_id, inventory_item_id, observed_at DESC);

CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON document_resolutions FOR EACH ROW EXECUTE FUNCTION refuse_change();
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON document_rejections FOR EACH ROW EXECUTE FUNCTION refuse_change();
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON invoices FOR EACH ROW EXECUTE FUNCTION refuse_change();
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON invoice_lines FOR EACH ROW EXECUTE FUNCTION refuse_change();
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON cost_records FOR EACH ROW EXECUTE FUNCTION refuse_change();
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON supplier_aliases FOR EACH ROW EXECUTE FUNCTION refuse_change();
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON catalog_price_history FOR EACH ROW EXECUTE FUNCTION refuse_change();
CREATE TRIGGER close_once BEFORE UPDATE OR DELETE ON supplier_item_relationships FOR EACH ROW
    EXECUTE FUNCTION close_once('effective_to', 'closed_by', 'closed_at');
CREATE TRIGGER close_once BEFORE UPDATE OR DELETE ON supplier_sku_mappings FOR EACH ROW
    EXECUTE FUNCTION close_once('retired_at', 'retired_by', 'retire_reason');

-- Workflow 2's links become open, non-preferred relationships from the day
-- they were made. supplier_inventory_items stays for the previous image.
INSERT INTO supplier_item_relationships (tenant_id, supplier_id, inventory_item_id, preferred, effective_from, created_by, created_at)
SELECT tenant_id, supplier_id, inventory_item_id, false, (created_at AT TIME ZONE 'UTC')::date, created_by, created_at
FROM supplier_inventory_items;

-- Published contract (ADR 0010, architecture.md §5): the current approved
-- cost per (item, supplier). Columns are append-only; a breaking change
-- needs a new view name. Landed columns arrive in M4.
CREATE VIEW v_approved_unit_costs AS
SELECT DISTINCT ON (c.tenant_id, c.inventory_item_id, c.supplier_id)
    c.tenant_id, c.inventory_item_id, c.supplier_id, c.effective_date, c.approved_at,
    c.shop_currency AS currency, c.unit_cost AS purchase_unit_cost, c.method_version, c.id AS cost_record_id
FROM cost_records c
WHERE NOT EXISTS (SELECT 1 FROM cost_records s WHERE s.supersedes_id = c.id)
ORDER BY c.tenant_id, c.inventory_item_id, c.supplier_id, c.effective_date DESC, c.approved_at DESC, c.id DESC;
