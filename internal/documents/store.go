package documents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Errors.
var (
	ErrNotFound            = errors.New("document not found")
	ErrInvalid             = errors.New("invalid request")
	ErrIdempotencyMismatch = errors.New("this form was already submitted with a different file; reload and try again")
	ErrNotRetryable        = errors.New("only a failed extraction can be retried")
	ErrNoExtraction        = errors.New("this document has no extraction to correct yet")
	ErrNotReextractable    = errors.New("only a document that is not approved and not being extracted can be re-extracted")
	ErrModelNotAllowed     = errors.New("choose one of the configured extraction models")
)

// WorkerActor is the audit actor for the extraction worker.
const WorkerActor = "system:extract-worker"

// Document is a stored document's metadata and processing state.
type Document struct {
	ID               int64
	SHA256           string
	BlobKey          string
	SizeBytes        int64
	MediaType        string
	OriginalFilename string
	DeclaredType     string
	UploadedBy       string
	UploadedAt       time.Time
	JobStatus        string // queued | running | succeeded | failed
	JobAttempts      int
	JobError         string
	JobModel         string // the model a re-extraction asked for; "" = default
	ExtractionCount  int
}

// Status is what the operator sees.
func (d Document) Status() string {
	switch d.JobStatus {
	case "queued":
		if d.JobAttempts > 0 {
			return "retrying"
		}
		return "queued"
	case "running":
		return "extracting"
	case "succeeded":
		return "extracted"
	case "failed":
		if d.ExtractionCount > 0 {
			return "manual entry"
		}
		return "extraction failed"
	}
	return d.JobStatus
}

// Extraction is one extraction run.
type Extraction struct {
	ID            int64
	DocumentID    int64
	Source        string // model | manual
	ModelID       string
	ModelPlatform string
	PromptVersion string
	SchemaVersion string
	DetectedKind  string
	Raw           json.RawMessage
	InputTokens   *int
	OutputTokens  *int
	CreatedBy     string
	CreatedAt     time.Time
}

// Edit is a reviewer's correction to one path of an extraction.
type Edit struct {
	ID       int64
	Path     string
	OldValue *string
	NewValue *string
	Reason   string
	EditedBy string
	EditedAt time.Time
}

// Store persists documents for one tenant.
type Store struct {
	Pool   *pgxpool.Pool
	Blobs  Blobs
	Tenant string
	Now    func() time.Time
	// MaxAttempts per extraction job (default 3).
	MaxAttempts int
}

// UploadRequest is one upload form.
type UploadRequest struct {
	Bytes          []byte
	Filename       string
	DeclaredType   string
	IdempotencyKey string
	Actor          string
}

// Upload stores the bytes (content-addressed) and records the document with
// a queued extraction job, audited, in one transaction. A byte-identical
// file returns the existing document with created=false; nothing new is
// written.
func (s *Store) Upload(ctx context.Context, req UploadRequest) (Document, bool, error) {
	media, err := Sniff(req.Bytes)
	if err != nil {
		return Document{}, false, err
	}
	if !slices.Contains(DeclaredTypes, req.DeclaredType) {
		return Document{}, false, fmt.Errorf("%w: choose a document type", ErrInvalid)
	}
	if req.IdempotencyKey == "" || req.Actor == "" {
		return Document{}, false, errors.New("documents: idempotency key and actor are required")
	}
	sum := sha256.Sum256(req.Bytes)
	sha := hex.EncodeToString(sum[:])
	if d, err := s.bySHA(ctx, sha); err == nil {
		return d, false, nil
	} else if !errors.Is(err, ErrNotFound) {
		return Document{}, false, err
	}
	key := Key(s.Tenant, sha)
	// The object is written before the row commits, so a committed document
	// always has its bytes. An orphaned object (row failed) is harmless: the
	// next upload of the same bytes reuses it.
	if err := s.Blobs.Put(ctx, key, media, req.Bytes); err != nil {
		return Document{}, false, err
	}
	now := s.Now().UTC()
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Document{}, false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO documents (tenant_id, sha256, blob_key, size_bytes, media_type, original_filename,
			declared_type, uploaded_by, uploaded_at, idempotency_key)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT DO NOTHING RETURNING id`,
		s.Tenant, sha, key, len(req.Bytes), media, CleanFilename(req.Filename), req.DeclaredType, req.Actor, now, req.IdempotencyKey).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		_ = tx.Rollback(ctx)
		// A concurrent identical upload, or a resubmitted form.
		if d, e := s.bySHA(ctx, sha); e == nil {
			return d, false, nil
		}
		return Document{}, false, ErrIdempotencyMismatch
	}
	if err != nil {
		return Document{}, false, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO document_jobs (tenant_id, document_id, status, attempts, max_attempts, not_before, created_at, updated_at)
		VALUES ($1,$2,'queued',0,$3,$4,$4,$4)`, s.Tenant, id, s.maxAttempts(), now); err != nil {
		return Document{}, false, err
	}
	if err := s.audit(ctx, tx, req.Actor, "document.upload", id, map[string]any{
		"sha256": sha, "size_bytes": len(req.Bytes), "media_type": media, "declared_type": req.DeclaredType}, now); err != nil {
		return Document{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Document{}, false, err
	}
	d, err := s.Get(ctx, id)
	return d, true, err
}

func (s *Store) maxAttempts() int {
	if s.MaxAttempts > 0 {
		return s.MaxAttempts
	}
	return 3
}

const selectDocument = `SELECT d.id, d.sha256, d.blob_key, d.size_bytes, d.media_type, d.original_filename, d.declared_type,
	d.uploaded_by, d.uploaded_at, COALESCE(j.status,''), COALESCE(j.attempts,0), COALESCE(j.error_code,''), COALESCE(j.model_id,''),
	(SELECT count(*) FROM document_extractions x WHERE x.document_id = d.id)
	FROM documents d LEFT JOIN document_jobs j ON j.document_id = d.id`

func scanDocument(row pgx.Row) (Document, error) {
	var d Document
	err := row.Scan(&d.ID, &d.SHA256, &d.BlobKey, &d.SizeBytes, &d.MediaType, &d.OriginalFilename, &d.DeclaredType,
		&d.UploadedBy, &d.UploadedAt, &d.JobStatus, &d.JobAttempts, &d.JobError, &d.JobModel, &d.ExtractionCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

// Get returns one document.
func (s *Store) Get(ctx context.Context, id int64) (Document, error) {
	return scanDocument(s.Pool.QueryRow(ctx, selectDocument+` WHERE d.tenant_id=$1 AND d.id=$2`, s.Tenant, id))
}

func (s *Store) bySHA(ctx context.Context, sha string) (Document, error) {
	return scanDocument(s.Pool.QueryRow(ctx, selectDocument+` WHERE d.tenant_id=$1 AND d.sha256=$2`, s.Tenant, sha))
}

// List returns the newest documents first.
func (s *Store) List(ctx context.Context, limit int) ([]Document, error) {
	return s.list(ctx, DocumentFilter{}, nil, limit)
}

// MaxPage is the most documents Page returns at once.
const MaxPage = 200

// Statuses are the operator statuses a list can be filtered by (what
// Document.Status returns), each with the job state it is.
var Statuses = map[string]string{
	"queued":            `j.status='queued' AND j.attempts=0`,
	"retrying":          `j.status='queued' AND j.attempts>0`,
	"extracting":        `j.status='running'`,
	"extracted":         `j.status='succeeded'`,
	"manual entry":      `j.status='failed' AND EXISTS (SELECT 1 FROM document_extractions x WHERE x.document_id=d.id)`,
	"extraction failed": `j.status='failed' AND NOT EXISTS (SELECT 1 FROM document_extractions x WHERE x.document_id=d.id)`,
}

// DocumentFilter narrows the documents list.
type DocumentFilter struct {
	// Status keeps the documents whose Status() is this; "" keeps all.
	Status string
}

// DocumentCursor is the position after a document in the list order
// (newest upload first, then the higher ID).
type DocumentCursor struct {
	UploadedAt time.Time
	ID         int64
}

// Page returns up to limit documents matching f after the cursor (nil
// for the first page), newest first, and the cursor of the next page
// (nil on the last). Paging is by key, not offset, so an upload between
// pages neither repeats nor skips a document. limit is 1 to MaxPage; an
// unknown status is ErrInvalid.
func (s *Store) Page(ctx context.Context, f DocumentFilter, after *DocumentCursor, limit int) ([]Document, *DocumentCursor, error) {
	if limit < 1 || limit > MaxPage {
		return nil, nil, ErrInvalid
	}
	out, err := s.list(ctx, f, after, limit+1)
	if err != nil || len(out) <= limit {
		return out, nil, err
	}
	out = out[:limit]
	last := out[limit-1]
	return out, &DocumentCursor{UploadedAt: last.UploadedAt, ID: last.ID}, nil
}

func (s *Store) list(ctx context.Context, f DocumentFilter, after *DocumentCursor, limit int) ([]Document, error) {
	where, args := ` WHERE d.tenant_id=$1`, []any{s.Tenant}
	if f.Status != "" {
		cond, ok := Statuses[f.Status]
		if !ok {
			return nil, ErrInvalid
		}
		where += ` AND ` + cond
	}
	if after != nil {
		args = append(args, after.UploadedAt, after.ID)
		where += fmt.Sprintf(` AND (d.uploaded_at, d.id) < ($%d, $%d)`, len(args)-1, len(args))
	}
	args = append(args, limit)
	rows, err := s.Pool.Query(ctx, selectDocument+where+fmt.Sprintf(` ORDER BY d.uploaded_at DESC, d.id DESC LIMIT $%d`, len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Document
	for rows.Next() {
		d, err := scanDocument(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Bytes returns a document's stored bytes.
func (s *Store) Bytes(ctx context.Context, d Document) ([]byte, error) {
	return s.Blobs.Get(ctx, d.BlobKey)
}

// Retry re-queues a failed extraction with a fresh set of attempts.
func (s *Store) Retry(ctx context.Context, id int64, actor string) error {
	now := s.Now().UTC()
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	tag, err := tx.Exec(ctx, `UPDATE document_jobs SET status='queued', attempts=0, not_before=$3, lease_until=NULL, error_code=NULL, updated_at=$3
		WHERE tenant_id=$1 AND document_id=$2 AND status='failed'`, s.Tenant, id, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		if _, err := s.Get(ctx, id); err != nil {
			return err
		}
		return ErrNotRetryable
	}
	if err := s.audit(ctx, tx, actor, "document.retry", id, nil, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Reextract queues a new extraction of a document with model, which must be
// one of allowed (the configured extraction models; ErrModelNotAllowed
// otherwise, checked before the document is looked up). The existing extractions,
// their corrections and line decisions are kept and not carried over: the
// review moves to the new draft once it is stored. Refused while the
// document is queued or being extracted, and once it is approved (costs
// are then changed by correction, ADR 0010).
func (s *Store) Reextract(ctx context.Context, id int64, model string, allowed []string, actor string) error {
	if !slices.Contains(allowed, model) {
		return ErrModelNotAllowed
	}
	if strings.TrimSpace(model) == "" {
		return ErrInvalid
	}
	now := s.Now().UTC()
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var status string
	err = tx.QueryRow(ctx, `SELECT status FROM document_jobs WHERE tenant_id=$1 AND document_id=$2 FOR UPDATE`, s.Tenant, id).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	var approved bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM invoices WHERE tenant_id=$1 AND document_id=$2)`, s.Tenant, id).Scan(&approved); err != nil {
		return err
	}
	if approved || (status != "succeeded" && status != "failed") {
		return ErrNotReextractable
	}
	if _, err := tx.Exec(ctx, `UPDATE document_jobs SET status='queued', attempts=0, not_before=$3, lease_until=NULL, error_code=NULL,
		model_id=$4, updated_at=$3 WHERE tenant_id=$1 AND document_id=$2`, s.Tenant, id, now, model); err != nil {
		return err
	}
	if err := s.audit(ctx, tx, actor, "document.reextract", id, map[string]any{"model_id": model}, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Job is a claimed extraction job.
type Job struct {
	ID       int64
	Attempt  int // 1-based, this attempt
	Document Document
	// ModelID is the model a re-extraction asked for; "" means the
	// worker's default.
	ModelID string
}

// Claim leases the next ready job (FOR UPDATE SKIP LOCKED, so several
// workers never take the same one). A job whose lease expired (a worker
// died mid-run) is claimable again. ok=false when nothing is ready.
func (s *Store) Claim(ctx context.Context, lease time.Duration) (Job, bool, error) {
	now := s.Now().UTC()
	var j Job
	var docID int64
	err := s.Pool.QueryRow(ctx, `UPDATE document_jobs SET status='running', attempts=attempts+1, lease_until=$2, updated_at=$1
		WHERE id = (SELECT id FROM document_jobs
			WHERE tenant_id=$3 AND ((status='queued' AND not_before <= $1) OR (status='running' AND lease_until < $1))
			ORDER BY not_before, id FOR UPDATE SKIP LOCKED LIMIT 1)
		RETURNING id, attempts, document_id, COALESCE(model_id, '')`, now, now.Add(lease), s.Tenant).Scan(&j.ID, &j.Attempt, &docID, &j.ModelID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	j.Document, err = s.Get(ctx, docID)
	return j, err == nil, err
}

// NewExtraction is the worker's or a reviewer's draft.
type NewExtraction struct {
	Source        string
	ModelID       string
	ModelPlatform string
	PromptVersion string
	SchemaVersion string
	DetectedKind  string
	Raw           json.RawMessage
	InputTokens   *int
	OutputTokens  *int
	Actor         string
}

func (s *Store) insertExtraction(ctx context.Context, tx pgx.Tx, docID int64, x NewExtraction, now time.Time) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO document_extractions (tenant_id, document_id, source, model_id, model_platform, prompt_version,
			schema_version, detected_kind, raw_output, input_tokens, output_tokens, created_by, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) RETURNING id`,
		s.Tenant, docID, x.Source, x.ModelID, x.ModelPlatform, x.PromptVersion, x.SchemaVersion, x.DetectedKind,
		[]byte(x.Raw), x.InputTokens, x.OutputTokens, x.Actor, now).Scan(&id)
	return id, err
}

// Succeed records a model extraction and completes the job, audited.
func (s *Store) Succeed(ctx context.Context, j Job, x NewExtraction) (int64, error) {
	now := s.Now().UTC()
	x.Source, x.Actor = "model", WorkerActor
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	id, err := s.insertExtraction(ctx, tx, j.Document.ID, x, now)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `UPDATE document_jobs SET status='succeeded', lease_until=NULL, error_code=NULL, updated_at=$2 WHERE id=$1`, j.ID, now); err != nil {
		return 0, err
	}
	if err := s.audit(ctx, tx, WorkerActor, "document.extracted", j.Document.ID, map[string]any{
		"extraction_id": id, "attempt": j.Attempt, "model_id": x.ModelID, "schema_version": x.SchemaVersion,
		"input_tokens": x.InputTokens, "output_tokens": x.OutputTokens}, now); err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}

// Fail records a failed attempt. A retryable failure is re-queued with
// exponential backoff until the job's attempts run out; then the job is
// failed and waits for an operator (retry or manual entry). code is a short
// machine code, never document content.
func (s *Store) Fail(ctx context.Context, j Job, code string, retryable bool) error {
	now := s.Now().UTC()
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var maxAttempts int
	if err := tx.QueryRow(ctx, `SELECT max_attempts FROM document_jobs WHERE id=$1 FOR UPDATE`, j.ID).Scan(&maxAttempts); err != nil {
		return err
	}
	status, next := "failed", now
	if retryable && j.Attempt < maxAttempts {
		status = "queued"
		next = now.Add(time.Duration(1<<(j.Attempt-1)) * time.Minute) // 1, 2, 4 … minutes
	}
	if _, err := tx.Exec(ctx, `UPDATE document_jobs SET status=$2, not_before=$3, lease_until=NULL, error_code=$4, updated_at=$5 WHERE id=$1`,
		j.ID, status, next, code, now); err != nil {
		return err
	}
	if err := s.audit(ctx, tx, WorkerActor, "document.extraction_failed", j.Document.ID, map[string]any{
		"attempt": j.Attempt, "error_code": code, "will_retry": status == "queued"}, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// StartManual records an empty draft for an operator to key by hand, after
// the model extraction failed. Returns the existing manual draft if any.
func (s *Store) StartManual(ctx context.Context, docID int64, skeleton json.RawMessage, schemaVersion, actor string) (int64, error) {
	d, err := s.Get(ctx, docID)
	if err != nil {
		return 0, err
	}
	if d.JobStatus != "failed" {
		return 0, fmt.Errorf("%w: manual entry is available once extraction has failed", ErrInvalid)
	}
	if x, err := s.LatestExtraction(ctx, docID); err == nil {
		return x.ID, nil
	}
	now := s.Now().UTC()
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	id, err := s.insertExtraction(ctx, tx, docID, NewExtraction{Source: "manual", SchemaVersion: schemaVersion, Raw: skeleton, Actor: actor}, now)
	if err != nil {
		return 0, err
	}
	if err := s.audit(ctx, tx, actor, "document.manual_entry", docID, map[string]any{"extraction_id": id}, now); err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}

// LatestExtraction returns the newest extraction of a document.
func (s *Store) LatestExtraction(ctx context.Context, docID int64) (Extraction, error) {
	var x Extraction
	var raw []byte
	err := s.Pool.QueryRow(ctx, `SELECT id, document_id, source, model_id, model_platform, prompt_version, schema_version, detected_kind,
			raw_output, input_tokens, output_tokens, created_by, created_at
		FROM document_extractions WHERE tenant_id=$1 AND document_id=$2 ORDER BY id DESC LIMIT 1`, s.Tenant, docID).Scan(
		&x.ID, &x.DocumentID, &x.Source, &x.ModelID, &x.ModelPlatform, &x.PromptVersion, &x.SchemaVersion, &x.DetectedKind,
		&raw, &x.InputTokens, &x.OutputTokens, &x.CreatedBy, &x.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return x, ErrNoExtraction
	}
	x.Raw = raw
	return x, err
}

// Edits returns an extraction's corrections, oldest first.
func (s *Store) Edits(ctx context.Context, extractionID int64) ([]Edit, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, path, old_value, new_value, reason, edited_by, edited_at
		FROM extraction_edits WHERE tenant_id=$1 AND extraction_id=$2 ORDER BY id`, s.Tenant, extractionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Edit
	for rows.Next() {
		var e Edit
		if err := rows.Scan(&e.ID, &e.Path, &e.OldValue, &e.NewValue, &e.Reason, &e.EditedBy, &e.EditedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// EditRequest is one reviewer correction. Path validity is checked by the
// caller against the extraction schema.
type EditRequest struct {
	DocumentID   int64
	ExtractionID int64
	Path         string
	OldValue     *string
	NewValue     *string
	Reason       string
	Actor        string
}

// AddEdit appends a correction to the document's latest extraction. A
// correction to an older extraction is refused: the reviewer must reload.
func (s *Store) AddEdit(ctx context.Context, req EditRequest) error {
	if strings.TrimSpace(req.Reason) == "" {
		return fmt.Errorf("%w: a reason is required for every correction", ErrInvalid)
	}
	if req.NewValue != nil && len(*req.NewValue) > 2000 {
		return fmt.Errorf("%w: value is longer than 2000 characters", ErrInvalid)
	}
	latest, err := s.LatestExtraction(ctx, req.DocumentID)
	if err != nil {
		return err
	}
	if latest.ID != req.ExtractionID {
		return fmt.Errorf("%w: a newer extraction exists; reload the review page", ErrInvalid)
	}
	now := s.Now().UTC()
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `INSERT INTO extraction_edits (tenant_id, extraction_id, path, old_value, new_value, reason, edited_by, edited_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, s.Tenant, req.ExtractionID, req.Path, req.OldValue, req.NewValue, strings.TrimSpace(req.Reason), req.Actor, now); err != nil {
		return err
	}
	// The audit detail names the path, not the values: values are document
	// content and stay in the edits table.
	if err := s.audit(ctx, tx, req.Actor, "document.correct", req.DocumentID, map[string]any{
		"extraction_id": req.ExtractionID, "path": req.Path}, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) audit(ctx context.Context, tx pgx.Tx, actor, action string, id int64, detail map[string]any, at time.Time) error {
	if detail == nil {
		detail = map[string]any{}
	}
	d, _ := json.Marshal(detail)
	_, err := tx.Exec(ctx, `INSERT INTO audit_events (tenant_id, actor, action, entity_type, entity_id, detail, occurred_at)
		VALUES ($1,$2,$3,'document',$4,$5,$6)`, s.Tenant, actor, action, fmt.Sprint(id), d, at)
	return err
}
