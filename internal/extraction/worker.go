package extraction

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/documents"
)

// Worker drains the extraction queue. It writes only jobs and draft
// extractions (documents.Store.Succeed/Fail); it holds no Shopify
// credentials and cannot approve anything.
type Worker struct {
	Docs *documents.Store
	// Model is the default model; Models are the others a re-extraction
	// may ask for, by model ID (ADR 0009 amendment 2026-12-29). A job
	// naming a model in neither fails without retry.
	Model   Model
	ModelID string
	Models  map[string]Model
	Log     *slog.Logger
	// Lease is how long a claimed job is held before another worker may
	// take it over (a crashed worker's job is picked up again).
	Lease time.Duration
	// Timeout bounds one model call.
	Timeout time.Duration
}

// RunOnce processes at most one ready job. ran=false when the queue is
// empty. A job failure is recorded on the job and is not an error here.
func (w *Worker) RunOnce(ctx context.Context) (ran bool, err error) {
	lease, timeout := w.Lease, w.Timeout
	if lease == 0 {
		lease = 15 * time.Minute
	}
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	job, ok, err := w.Docs.Claim(ctx, lease)
	if err != nil || !ok {
		return false, err
	}
	start := time.Now()
	// Logs carry IDs, codes, sizes and token counts only: never document
	// bytes, extracted values, prompts or model output.
	log := w.Log.With("document_id", job.Document.ID, "job_id", job.ID, "attempt", job.Attempt)

	fail := func(f *Failure) (bool, error) {
		log.Warn("extraction failed", "error_code", f.Code, "will_retry", f.Retryable, "duration_ms", time.Since(start).Milliseconds())
		return true, w.Docs.Fail(ctx, job, f.Code, f.Retryable)
	}
	b, err := w.Docs.Bytes(ctx, job.Document)
	if err != nil {
		return fail(&Failure{Code: "blob_read", Retryable: true, Err: err})
	}
	model := w.Model
	if job.ModelID != "" && job.ModelID != w.ModelID {
		m, ok := w.Models[job.ModelID]
		if !ok {
			return fail(&Failure{Code: "model_not_allowed", Retryable: false, Err: errors.New("model " + job.ModelID + " is not configured")})
		}
		model = m
	}
	log = log.With("requested_model", job.ModelID)
	mctx, cancel := context.WithTimeout(ctx, timeout)
	out, err := model.Extract(mctx, Input{Bytes: b, MediaType: job.Document.MediaType})
	cancel()
	if err != nil {
		var f *Failure
		if !errors.As(err, &f) {
			f = &Failure{Code: "model", Retryable: true, Err: err}
		}
		return fail(f)
	}
	draft, err := Decode(out.Raw)
	if err != nil {
		return fail(&Failure{Code: "schema_invalid", Retryable: true, Err: err})
	}
	in, outTok := out.InputTokens, out.OutputTokens
	id, err := w.Docs.Succeed(ctx, job, documents.NewExtraction{
		ModelID: out.ModelID, ModelPlatform: out.Platform, PromptVersion: PromptVersion, SchemaVersion: SchemaVersion,
		DetectedKind: draft.Document.Kind, Raw: out.Raw, InputTokens: &in, OutputTokens: &outTok,
	})
	if err != nil {
		return true, err
	}
	log.Info("extracted", "extraction_id", id, "lines", len(draft.Lines), "input_tokens", in, "output_tokens", outTok,
		"duration_ms", time.Since(start).Milliseconds())
	return true, nil
}

// Run polls until ctx ends.
func (w *Worker) Run(ctx context.Context, idle time.Duration) error {
	for {
		ran, err := w.RunOnce(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			w.Log.Error("worker", "error", err)
		}
		if ran && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(idle):
		}
	}
}
