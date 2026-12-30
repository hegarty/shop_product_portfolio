# 0009: Financial documents and extraction drafts (cost intelligence M2)

**Status:** Accepted 2026-12-18; amended 2026-12-18 (extraction model: Amazon Nova 2
Lite, see "Amendment"). Implements milestone M2 of shop_docs ADR-0020 (accepted
2026-12-17) and its proposal in `shop_docs/docs/cost-intelligence/`.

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
- The size limit is 15 MB. The file travels base64-encoded; on Bedrock Converse a 10 MB
  PDF was accepted and a 19 MB one rejected (live check, 2026-12-18).
- Browser upload only (owner decision B16).

### Extraction
- Amazon Bedrock (owner decision B14), model **Amazon Nova 2 Lite** (owner decision
  2026-12-18, see "Amendment"), through the Bedrock **Converse API** with the pod's IAM
  role.
  - `EXTRACTION_MODEL` is a model or inference profile ID; the default is
    `us.amazon.nova-2-lite-v1:0`, the US cross-region profile. Nova 2 Lite has no
    in-region endpoint in us-east-1, so requests may run in us-east-1, us-east-2 or
    us-west-2.
  - Nova 2 Lite has no schema-constrained output. The draft comes back as the input of
    one forced tool call, `record_extraction`. The worker never executes it; it only
    reads the input.
  - Bedrock compiles each tool schema into a grammar, and the full draft schema is over
    the grammar's limit. So the document is sent once per section group, concurrently:
    document and supplier; header; lines, charges and notes. The results are merged.
  - The tool schema has `$ref` references inlined and no nullable types; `""` and `0`
    stand for "not printed" and are mapped back to null.
- The merged output is decoded strictly in Go. Unknown or missing fields and
  out-of-range enums are rejected. With no constrained decoding on the model side, this
  is the only shape guarantee.
- Drafts store `model_id`, `prompt_version` (`prompt-v5` since 2026-12-29: every upload is an invoice whatever its title, placeholders are missing, no invented invoice number; `prompt-v4` since 2026-12-29: color is the color name alone; `prompt-v3` since 2026-12-28: revision is only a printed revision marker, never the invoice number again), `schema_version`, and token
  counts summed across the section calls.
- Bank and payment details are not in the schema.

### Failures
- **Retried automatically** with backoff (1, 2, 4 minutes; 3 attempts): schema-invalid
  output, a missing tool call, `malformed_tool_use`, throttling, server errors, timeouts,
  and authorisation errors (so fixing IAM or model access later heals queued jobs).
- **Not retried automatically:** content filtering, `max_tokens`, or a request the API
  rejects (`ValidationException`, for example a file over its size limit).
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
    and `bedrock:InvokeModel` on the approved inference profile and its foundation
    models;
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

## Amendment 2026-12-18: Amazon Nova 2 Lite instead of Claude
**Decision.** The owner chose Amazon Nova 2 Lite over Claude Opus 5.5 for invoice
parsing. Bedrock is unchanged (B14). The client moved from the Anthropic SDK's Bedrock
Mantle client to Bedrock's model-agnostic Converse API, so changing the model is now a
configuration change.

**What the live checks found (2026-12-18, synthetic documents only):**
- Nova 2 Lite is the only Nova 2 model in the account that reads documents. Model access
  was already enabled.
- Bedrock reports Nova 2 Lite's inputs as text, image and video only, but Converse
  accepted PDF document blocks.
- The full schema as one tool failed with `malformed_tool_use` and 0 tokens. Section
  groups work.
- On a synthetic proforma with rounded unit prices, freight, a discount, a deposit and
  a planted instruction, the draft passed strict decode and every check. Speed: about
  9 s, 11k input and 3k output tokens across three calls.
  - Nova did not note a deliberate colour and SKU conflict.
  - Nova did not act on the planted instruction, but its one note mixed that text up
    with the deposit line.
- Size: 10 MB accepted, 19 MB rejected. The upload limit is now 15 MB.

**Consequences:**
- IAM moves from `bedrock-mantle:CreateInference` to `bedrock:InvokeModel` on
  `inference-profile/us.amazon.nova-2-lite-v1:0` and its foundation model in us-east-1,
  us-east-2 and us-west-2.
- The worker's egress moves from `bedrock-mantle.us-east-1.api.aws` to
  `bedrock-runtime.us-east-1.amazonaws.com`.
- `EXTRACTION_EFFORT` is removed.
- Accuracy on real supplier documents is unmeasured. Run
  `go test -tags bedrocklive -run TestLive_Extract` on real documents kept outside the
  repository before relying on drafts. Expect more review corrections than the
  proposal assumed for Claude.
- The model's earliest end-of-life date listed by AWS ("no sooner than 2026-12-02") has
  passed, and no end-of-life date is set. Watch for a deprecation notice.

## Amendment 2026-12-24: Claude Sonnet 5.6, called from the management account
**Decision.** The owner moved extraction to Claude Sonnet 5.6
(`us.anthropic.claude-sonnet-5-6`) after the first real invoice. The model is called
through a role in the AWS management account (907815944224). Nova 2 Lite stays
configured as the fallback.

**Why.** On the first real supplier document (42 product lines plus subtotal,
shipping, discount and total rows; owner's file, kept out of Git), measured with
`TestLive_Extract`:
- **Nova 2 Lite:** 46 lines (the footer rows as items), the buyer's address as the
  supplier's, quantities left in the colour cells, "/" kept as a SKU, and the
  swapped SKUs on two lines not noted. The prompt already forbade the first three.
- **Qwen3-VL 235B:** doesn't accept PDFs. From page images it returned no lines and
  no charges.
- **Sonnet 5.5 and 5.6:**
  - 42 lines; quantity, subtotal and total checks all pass;
  - colours split from quantities; "/" recorded as missing; wrapped part numbers
    rejoined; shipping recorded as kind "shipping";
  - the SKU colour conflict on lines 10 and 11 noted.

  About 2.5 min and 45k input / 33–38k output tokens across the three calls,
  roughly $0.45 per invoice at Anthropic list price.

**Why the management account.** In eks-prod (and the ops and eks-dev accounts), every
Anthropic and xAI model is refused with "not available for this account". That holds
even after the use-case form, an accepted Marketplace agreement, and
`GetFoundationModelAvailability` reporting everything available. An AWS Support case
is open. The management account invokes the same models. AWS advises against
workloads in the management account; the owner accepted that, on the condition that
the role there can only invoke the model.

**How:**
- **Management-account role:** `eks-prod-portfolio-extraction-bedrock` (landingzone
  `management_account/baseline/bedrock-extraction-invoker`). It allows only
  `bedrock:InvokeModel` on the Sonnet 5.6 US inference profile, and on its foundation
  model in us-east-1, us-east-2 and us-west-2 through that profile. It is assumable
  only by the portfolio's Pod Identity role, from inside the organization.
- **eks-prod:** the pod role may assume that one role. Its Nova statements stay.
- **App:**
  - `EXTRACTION_ROLE_ARN` (optional): model calls use the assumed role; nothing else
    does.
  - Request shape by model family. Claude on Bedrock rejects a forced tool choice
    and `temperature`, so Claude calls use `auto` tool choice, no temperature, and a
    64K output cap per call. A reply with no tool call is the existing retryable
    `no_tool_call`. Strict `Decode` is unchanged and still the only guarantee of
    shape.
- **Gitops:** `EXTRACTION_MODEL`, `EXTRACTION_ROLE_ARN`, and worker egress to
  `sts.us-east-1.amazonaws.com`.
- **Rollback:** set `EXTRACTION_MODEL` back to Nova and unset `EXTRACTION_ROLE_ARN`.

**Consequences:**
- A production dependency lives in the management account. Move it to eks-prod
  (remove the role and the variable) once AWS enables Anthropic models there.
- Sonnet 5.6's Bedrock price has not been confirmed. Check the first month's bill.
- One invoice is a sample of one. Keep reviewing drafts, and run the live test on
  documents from other suppliers.

## Amendment 2026-12-29: re-extract a document, with a chosen model
**Why.** Document 1 was extracted on 24 December by Nova 2 Lite, before the switch to
Sonnet 5.6. It carries Nova's known faults: footer rows as lines, quantities in colour
cells, "/" as a SKU. There was no way to run it again: Retry only re-queues a failed
job, and uploading the same file returns the existing document. The owner also wants
to try other models, for example Claude Fable, without changing the default first.

**Decision.**
- **Re-extract** (`POST /documents/{id}/reextract`, workflow `document-upload`,
  permission `document:upload`).
  - Allowed for a document that has no approved invoice and isn't queued or being
    extracted. Rejected documents may be re-extracted.
  - It re-queues the document's job with the chosen model. The new draft is stored as a
    new extraction next to the old ones, which stay, and the review moves to it.
  - Corrections and line decisions belong to an extraction, so they are not carried
    over. The page says so.
  - Audited as `document.reextract` with the model.
  - Approved documents are changed by correction (ADR 0010), never by re-extraction.
- **Model choice.**
  - `EXTRACTION_MODELS` (comma-separated) lists the models besides `EXTRACTION_MODEL`,
    the default. The web app offers only those, default first, and refuses anything
    else.
  - The worker keeps one Bedrock client per listed model, all with the same
    `EXTRACTION_ROLE_ARN`. A job naming a model it doesn't have fails
    `model_not_allowed`, without retry.
  - `document_jobs.model_id` (migration 0007) records the requested model; NULL means
    the default. The extraction records the model that answered, as before.
- **Each extra model must also be allowed** by the management-account invoker role
  (landingzone `bedrock-extraction-invoker`). The owner applies that change.

## Amendment 2026-12-29: color is the color name alone (`prompt-v4`)
Owner request, from document 1's review, where colors came out as "Black 80" and
"Black (black pedal)".
- **Prompt `prompt-v4`.** `color` is the color name alone, in title case ("Black").
  - This is the one exception to "copy exactly": when the color cell also holds a
    quantity, a description or a repeat, only the color is recorded. Presence is
    `explicit` and the whole cell is kept as the evidence.
  - With no color cell, a color named plainly by the description or SKU is recorded with
    presence `inferred`.
  - When the color is unclear, it is left missing with a note.
- **Deterministic tidy at read time** (`extraction.TidyColours`), so drafts already
  extracted are read the same way:
  - a trailing number equal to the line's quantity is removed;
  - then a bracketed note that repeats the color is dropped ("Black (black pedal)" is
    "Black"; "Black (matte)" stays).

  The printed value is shown next to the field, and a reviewer's correction is never
  changed.
- **The review shows "Color"** (US spelling), as do the conflict messages.

## Amendment 2026-12-29: every upload is an invoice (`prompt-v5`)
Owner decision B19 (ADR 0010): only invoices are uploaded here. `prompt-v5` adds three
rules:
- ignore the title when choosing `document.kind`. Use `invoice`; use `proforma`,
  `revised_invoice` or `credit_note` only when the document says so;
- a cell holding only a placeholder (`/`, `-`, `N/A`) is `missing`;
- never build an invoice number from the date or anything else. A missing number is
  numbered at approval (B17).

The same three rules are also enforced deterministically at review (ADR 0010), so drafts
from earlier prompts get them too.
