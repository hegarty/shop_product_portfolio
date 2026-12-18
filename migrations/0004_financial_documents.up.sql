-- Financial source documents and their extraction drafts (milestone M2,
-- shop_docs ADR-0020, docs/adr/0009-financial-documents.md).
-- Expand-only: the previous image ignores these tables.
--
-- Nothing here is financial data yet. Extractions are untrusted drafts;
-- approved cost records arrive in M3. Document bytes live in S3, addressed
-- by SHA-256; this schema never stores them.

CREATE TABLE documents (
    id                 BIGSERIAL PRIMARY KEY,
    tenant_id          TEXT NOT NULL CHECK (tenant_id <> ''),
    sha256             CHAR(64) NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    blob_key           TEXT NOT NULL CHECK (blob_key <> ''),
    size_bytes         BIGINT NOT NULL CHECK (size_bytes > 0),
    media_type         TEXT NOT NULL CHECK (media_type IN ('application/pdf', 'image/jpeg', 'image/png', 'image/webp')),
    original_filename  TEXT NOT NULL,
    declared_type      TEXT NOT NULL CHECK (declared_type IN ('invoice', 'proforma', 'credit_note', 'revised_invoice',
                                                              'freight_invoice', 'customs_entry', 'other')),
    uploaded_by        TEXT NOT NULL CHECK (uploaded_by <> ''),
    uploaded_at        TIMESTAMPTZ NOT NULL,
    idempotency_key    TEXT NOT NULL CHECK (idempotency_key <> ''),
    -- A byte-identical upload is the same document.
    UNIQUE (tenant_id, sha256),
    UNIQUE (tenant_id, idempotency_key)
);
CREATE INDEX idx_documents_tenant_uploaded ON documents (tenant_id, uploaded_at DESC);

-- The work queue (the one mutable table in this area). One row per
-- document; attempts are counted on it and each transition is audited.
CREATE TABLE document_jobs (
    id             BIGSERIAL PRIMARY KEY,
    tenant_id      TEXT NOT NULL CHECK (tenant_id <> ''),
    document_id    BIGINT NOT NULL REFERENCES documents (id),
    status         TEXT NOT NULL CHECK (status IN ('queued', 'running', 'succeeded', 'failed')),
    attempts       INT NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    max_attempts   INT NOT NULL CHECK (max_attempts > 0),
    not_before     TIMESTAMPTZ NOT NULL,
    lease_until    TIMESTAMPTZ,
    error_code     TEXT,
    created_at     TIMESTAMPTZ NOT NULL,
    updated_at     TIMESTAMPTZ NOT NULL,
    UNIQUE (document_id)
);
CREATE INDEX idx_document_jobs_ready ON document_jobs (status, not_before);

-- One row per extraction run (model or manual). Append-only.
CREATE TABLE document_extractions (
    id              BIGSERIAL PRIMARY KEY,
    tenant_id       TEXT NOT NULL CHECK (tenant_id <> ''),
    document_id     BIGINT NOT NULL REFERENCES documents (id),
    source          TEXT NOT NULL CHECK (source IN ('model', 'manual')),
    model_id        TEXT NOT NULL DEFAULT '',
    model_platform  TEXT NOT NULL DEFAULT '',
    prompt_version  TEXT NOT NULL DEFAULT '',
    schema_version  TEXT NOT NULL CHECK (schema_version <> ''),
    detected_kind   TEXT NOT NULL DEFAULT '',
    raw_output      JSONB NOT NULL,          -- schema-valid draft, untrusted
    input_tokens    INT,
    output_tokens   INT,
    created_by      TEXT NOT NULL CHECK (created_by <> ''),
    created_at      TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_document_extractions_doc ON document_extractions (document_id, id DESC);

-- Reviewer corrections to a draft. Append-only: the effective value of a
-- path is the newest edit, and the extracted value is never overwritten.
CREATE TABLE extraction_edits (
    id              BIGSERIAL PRIMARY KEY,
    tenant_id       TEXT NOT NULL CHECK (tenant_id <> ''),
    extraction_id   BIGINT NOT NULL REFERENCES document_extractions (id),
    path            TEXT NOT NULL CHECK (path <> ''),
    old_value       TEXT,
    new_value       TEXT,
    reason          TEXT NOT NULL CHECK (btrim(reason) <> ''),
    edited_by       TEXT NOT NULL CHECK (edited_by <> ''),
    edited_at       TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_extraction_edits_extraction ON extraction_edits (extraction_id, id);
