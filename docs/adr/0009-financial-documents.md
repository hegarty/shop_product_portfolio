# 0009: Financial documents and extraction drafts (cost intelligence M2)

**Status:** Accepted 2026-12-18. Implements milestone M2 of shop_docs ADR-0020
(accepted 2026-12-17) and its proposal in `shop_docs/docs/cost-intelligence/`.

## Context
ADR-0020 places cost intelligence in this service. M2 covers uploading supplier
documents, storing them durably, and extracting them into drafts a person reviews.
**No financial record is created in M2:** cost records and approval arrive in M3.

ADR-0017 §5 limited this service to two operator write workflows, enforced by
`AllowedOperatorWrites`. This ADR adds two more.

## Decision

### New operator write workflows
Each workflow is listed in `AllowedOperatorWrites`, with the tables it may write
recorded in `workflowTables`.

| Workflow | Routes | Permission | Writes |
|---|---|---|---|
| `document-upload` | `POST /documents`, `POST /documents/{id}/retry` | `document:upload` | `documents`, `document_jobs`, `audit_events` |
| `document-review` | `POST /documents/{id}/manual`, `POST /documents/{id}/corrections` | `cost:review` | `document_extractions` (manual draft), `extraction_edits`, `audit_events` |

The extraction worker (`cmd/extract`) is not a route. It writes only `document_jobs`
and `document_extractions`, plus audit rows as `system:extract-worker`.

### Roles and permissions (owner decision B5)
- New Keycloak client roles:
  - `finance_viewer`: `finance:read`;
  - `cost_reviewer`: `finance:read`, `document:upload`, `cost:review`;
  - `admin` gains all three permissions.
- **Costs, margins and kit cost are now shown only to holders of `finance:read`.**
  - Other roles see "restricted".
  - `/documents` pages require `finance:read`.

### Storage
- Document bytes go to S3 bucket `DOCUMENTS_BUCKET`:
  - the key is `<tenant>/documents/sha256/<hash>`;
  - the write is conditional (`If-None-Match: *`), so an object is never overwritten;
  - a SHA-256 checksum is sent, which S3 verifies (Object Lock requires one);
  - reads re-hash the bytes against the key.
- Retention: Object Lock governance mode with at least 2 years and no automatic
  deletion (owner decision B10). This is a bucket setting, applied by the infrastructure
  hand-off.
- Postgres holds metadata only (migration 0004). A byte-identical upload returns the
  existing document, so no new row, job or audit event is written.

### Upload rules
- The type is sniffed from the leading bytes: PDF, JPEG, PNG or WEBP. HEIC is refused
  with guidance.
- The size limit is 20 MB. The model API takes 32 MB per request and the file travels
  base64-encoded, so 20 MB leaves room.
- Browser upload only (owner decision B16).

### Extraction
- Claude on Amazon Bedrock (owner decision B14), called through the Anthropic Go
  SDK's Bedrock client, with the pod's IAM role.
  - Model `EXTRACTION_MODEL`, default `anthropic.claude-opus-5-5`; effort
    `EXTRACTION_EFFORT`, default `medium`.
  - No tools are offered; the output is constrained to the schema built from
    `internal/extraction` field lists.
- The output is decoded strictly a second time in Go: unknown or missing fields and
  out-of-range enums are rejected.
- Drafts store `model_id`, `prompt_version`, `schema_version` and token counts.
- Bank and payment details are not in the schema.

### Failures
- **Retried automatically** with backoff (1, 2, 4 minutes; 3 attempts): schema-invalid
  output, throttling, server errors, timeouts, and authorisation errors (so enabling
  model access later heals queued jobs).
- **Not retried automatically:** a refusal, `max_tokens`, or another 4xx error.
- A failed job waits for an operator, who can retry it or start manual entry (an empty
  draft keyed by hand).
- A job whose worker died is reclaimed when its lease expires.

### Review
- Corrections are append-only `extraction_edits` rows, each with a required reason. The
  stored draft is never changed; the review page shows the draft with corrections
  replayed over it.
- Only paths in the schema are accepted. A line or charge can be appended at the next
  index.
- Corrections apply only to the latest extraction.

### Deterministic checks
Shown on review; they will gate approval in M3.
- Required fields.
- Line arithmetic. The line total is authoritative. A difference within the printed
  unit price's rounding (half a unit of its last digit × quantity) is informational and
  states the exact unit price; a larger difference blocks.
- Subtotal and total reconciliation:
  - deposit requests are excluded;
  - a discount always reduces the total;
  - a missing total is never reconciled as zero.
- Printed total quantity.
- A warning when the document is a proforma, quote or order confirmation.

### Serving originals
`GET /documents/{id}/file` returns the original bytes as an attachment, with
`Content-Security-Policy: sandbox` and `nosniff`. Originals are never rendered inline
in the app's origin.

The ADR-0020 architecture mentioned presigned URLs. Streaming through the app gives the
same isolation without exposing bucket URLs.

### Logs
The worker logs IDs, error codes, sizes, durations and token counts only. Audit detail
for uploads carries the hash; for corrections it carries the path, never the value.
`TestWorker_LogsCarryNoDocumentContent` enforces this with a canary.

### Feature flag
`FINANCE_ENABLED=true` serves the routes and requires `DOCUMENTS_BUCKET`. When it is
off, no `/documents` route exists.

### Deviation from the ADR-0020 sketch
Per-value evidence stays inside the stored draft JSON, not in a separate
`extraction_values` table. Corrections live in `extraction_edits`.

## Consequences
- **Infrastructure hand-offs** (owner applies):
  - the S3 bucket with Object Lock;
  - IAM on the service's Pod Identity role: S3 `PutObject`/`GetObject` on the bucket,
    and Bedrock invoke on the approved model;
  - Bedrock model access for Claude Opus 5.5;
  - an `eks-lifecycle` retain entry for the bucket;
  - the `extract` Deployment and environment variables in `eks-prod-gitops`;
  - Keycloak client roles and group mappings in `shop_keycloak`.
- Operators in `devmoto-operators` lose cost visibility until they are granted
  `finance_viewer` or `cost_reviewer` through Keycloak groups.
- The live model is never called by `make verify`. Tests use a scripted fake
  (`internal/extraction/extractiontest`) and synthetic fixtures that reproduce the
  observed document patterns.
- Field accuracy on real documents must be checked once Bedrock access is enabled, on
  documents kept outside the repository.
