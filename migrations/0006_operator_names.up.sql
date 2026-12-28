-- Display names for the operator IDs recorded on every write (audit events,
-- invoices, cost records, suppliers, …). In OIDC mode an operator ID is the
-- identity provider's subject (a UUID); pages show this name instead, with
-- the ID kept on hover. Written at sign-in from the ID token's name (or
-- preferred_username); the newest sign-in wins. Expand-only: the previous
-- image ignores this table.
CREATE TABLE operator_names (
    tenant_id     TEXT NOT NULL CHECK (tenant_id <> ''),
    operator_id   TEXT NOT NULL CHECK (operator_id <> ''),
    display_name  TEXT NOT NULL CHECK (display_name <> ''),
    updated_at    TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (tenant_id, operator_id)
);
-- Seed from the sessions that still exist (newest first per subject).
INSERT INTO operator_names (tenant_id, operator_id, display_name, updated_at)
SELECT DISTINCT ON (tenant_id, subject) tenant_id, subject, display_name, created_at
FROM oidc_sessions WHERE display_name <> ''
ORDER BY tenant_id, subject, created_at DESC;
