DROP VIEW IF EXISTS v_approved_unit_costs;
DROP TABLE IF EXISTS catalog_price_history;
DROP TABLE IF EXISTS supplier_sku_mappings;
DROP TABLE IF EXISTS supplier_item_relationships;
DROP TABLE IF EXISTS supplier_aliases;
DROP TABLE IF EXISTS cost_records;
DROP TABLE IF EXISTS invoice_lines;
DROP TABLE IF EXISTS invoices;
DROP TABLE IF EXISTS document_rejections;
DROP TABLE IF EXISTS document_resolutions;
ALTER TABLE suppliers DROP COLUMN IF EXISTS status, DROP COLUMN IF EXISTS default_currency,
    DROP COLUMN IF EXISTS country, DROP COLUMN IF EXISTS legal_name;
DROP FUNCTION IF EXISTS close_once();
DROP FUNCTION IF EXISTS refuse_change();
