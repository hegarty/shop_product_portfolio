-- Server-side sessions for OIDC sign-in (docs/adr/0008-oidc-sign-in.md).
-- Expand-only: the previous image ignores this table, so a rollback is an
-- image revert. The browser cookie holds only a random 256-bit session id;
-- this table stores its SHA-256 (id_hash), never the id itself. The ID token
-- is kept server-side only, as the id_token_hint for RP-initiated logout.
CREATE TABLE oidc_sessions (
    id_hash       BYTEA PRIMARY KEY CHECK (octet_length(id_hash) = 32),
    tenant_id     TEXT NOT NULL CHECK (tenant_id <> ''),
    issuer        TEXT NOT NULL CHECK (issuer <> ''),
    subject       TEXT NOT NULL CHECK (subject <> ''),
    display_name  TEXT NOT NULL DEFAULT '',
    roles         TEXT[] NOT NULL DEFAULT '{}',
    csrf          TEXT NOT NULL CHECK (csrf <> ''),
    id_token      TEXT NOT NULL,
    sid           TEXT NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL,
    expires_at    TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_oidc_sessions_expiry ON oidc_sessions (expires_at);
CREATE INDEX idx_oidc_sessions_subject ON oidc_sessions (issuer, subject);
