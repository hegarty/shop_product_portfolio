package documents_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/documents"
	"github.com/hegarty/shop_product_portfolio/internal/extraction"
	"github.com/hegarty/shop_product_portfolio/internal/extraction/extractiontest"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
	"github.com/hegarty/shop_product_portfolio/internal/testenv"
)

func TestMain(m *testing.M) { os.Exit(testenv.Main(m)) }

func upload(t *testing.T, s *documents.Store, f extractiontest.Fixture, key string) (documents.Document, bool) {
	t.Helper()
	d, created, err := s.Upload(context.Background(), documents.UploadRequest{
		Bytes: f.Bytes, Filename: f.Name + ".pdf", DeclaredType: "invoice", IdempotencyKey: key, Actor: "reviewer"})
	if err != nil {
		t.Fatalf("upload %s: %v", f.Name, err)
	}
	return d, created
}

func TestSniff(t *testing.T) {
	cases := map[string]string{"%PDF-1.7\n": documents.PDF, "\xFF\xD8\xFF\xE0": documents.JPEG, "\x89PNG\r\n\x1a\n...": documents.PNG,
		"RIFF\x00\x00\x00\x00WEBPVP8 ": documents.WEBP}
	for in, want := range cases {
		if got, err := documents.Sniff([]byte(in)); err != nil || got != want {
			t.Errorf("Sniff(%q) = %q, %v", in, got, err)
		}
	}
	for in, want := range map[string]error{"": documents.ErrEmpty, "<svg onload=alert(1)>": documents.ErrUnsupported,
		"\x00\x00\x00\x18ftypheic": documents.ErrUnsupported, "<html>%PDF-": documents.ErrUnsupported} {
		if _, err := documents.Sniff([]byte(in)); !errors.Is(err, want) {
			t.Errorf("Sniff(%q) err = %v, want %v", in, err, want)
		}
	}
	if _, err := documents.Sniff(make([]byte, documents.MaxBytes+1)); !errors.Is(err, documents.ErrTooLarge) {
		t.Errorf("oversize: %v", err)
	}
	for in, want := range map[string]string{"../../etc/passwd": "passwd", `C:\Users\x\inv 1.pdf`: "inv 1.pdf", "a\x00b\nc.pdf": "abc.pdf", "": "document"} {
		if got := documents.CleanFilename(in); got != want {
			t.Errorf("CleanFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestUpload_DuplicateDetectionAndAudit: a byte-identical upload is the
// same document (no second blob, row, job or audit event); a resubmitted
// form with a different file is refused; each upload is audited.
func TestUpload_DuplicateDetectionAndAudit(t *testing.T) {
	e := harness.New(t)
	s := e.Docs()
	a := extractiontest.RoundedPricesDDP()
	d1, created := upload(t, s, a, "k1")
	if !created || d1.Status() != "queued" || d1.MediaType != documents.PDF || d1.SHA256 != a.SHA() {
		t.Fatalf("first upload: %+v created=%v", d1, created)
	}
	d2, created := upload(t, s, a, "k2")
	if created || d2.ID != d1.ID {
		t.Fatalf("same bytes, new form: created=%v id=%d want %d", created, d2.ID, d1.ID)
	}
	if n := e.Blobs.Puts(); n != 1 {
		t.Errorf("blob writes = %d, want 1", n)
	}
	for tb, want := range map[string]int{"documents": 1, "document_jobs": 1, "audit_events": 1} {
		if got := testenv.Count(t, e.Pool, tb); got != want {
			t.Errorf("%s = %d, want %d", tb, got, want)
		}
	}
	_, _, err := s.Upload(context.Background(), documents.UploadRequest{Bytes: extractiontest.ProformaSets().Bytes,
		Filename: "x.pdf", DeclaredType: "proforma", IdempotencyKey: "k1", Actor: "reviewer"})
	if !errors.Is(err, documents.ErrIdempotencyMismatch) {
		t.Errorf("same form key, different file: %v", err)
	}
	if _, _, err := s.Upload(context.Background(), documents.UploadRequest{Bytes: a.Bytes, Filename: "x", DeclaredType: "receipt",
		IdempotencyKey: "k3", Actor: "r"}); err == nil {
		// Same bytes short-circuit before the type check would be wrong: the
		// type is validated first.
		t.Error("unknown declared type accepted")
	}
	var detail string
	if err := e.Pool.QueryRow(context.Background(), `SELECT detail::text FROM audit_events WHERE action='document.upload'`).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, a.SHA()) || strings.Contains(detail, "Example Alloy") {
		t.Errorf("audit detail should carry the hash, never content: %s", detail)
	}
}

// TestWorker_ExtractsPDFAndImage: drafts are stored with model, prompt and
// schema versions and token counts; nothing financial is created.
func TestWorker_ExtractsPDFAndImage(t *testing.T) {
	e := harness.New(t)
	s := e.Docs()
	for _, f := range []extractiontest.Fixture{extractiontest.RoundedPricesDDP(), extractiontest.ScanImage()} {
		e.Model.Script(f.Bytes, f.Draft)
		upload(t, s, f, f.Name)
	}
	e.Drain()
	list, err := s.List(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range list {
		if d.Status() != "extracted" {
			t.Errorf("%s: status %s (%s)", d.OriginalFilename, d.Status(), d.JobError)
		}
		x, err := s.LatestExtraction(context.Background(), d.ID)
		if err != nil {
			t.Fatal(err)
		}
		if x.Source != "model" || x.PromptVersion != extraction.PromptVersion || x.SchemaVersion != extraction.SchemaVersion ||
			x.ModelID != "fake-model" || x.InputTokens == nil || *x.InputTokens != 1000 {
			t.Errorf("extraction metadata: %+v", x)
		}
		if _, err := extraction.Decode(x.Raw); err != nil {
			t.Errorf("stored draft does not decode: %v", err)
		}
	}
	if list[0].MediaType != documents.JPEG && list[1].MediaType != documents.JPEG {
		t.Error("image document not stored as JPEG")
	}
}

// TestWorker_FailureRetryAndManualEntry: a schema-invalid response retries
// with backoff; when attempts run out the job fails and waits for an
// operator; Retry re-queues it; manual entry starts an empty draft.
// Non-retryable failures (a refusal) fail at once.
func TestWorker_FailureRetryAndManualEntry(t *testing.T) {
	e := harness.New(t)
	s := e.Docs()
	f := extractiontest.ProformaSets()
	e.Model.Script(f.Bytes, []byte(`{"not":"a draft"}`), []byte(`{"not":"a draft"}`), []byte(`{"not":"a draft"}`), f.Draft)
	d, _ := upload(t, s, f, "p")
	for attempt := 1; attempt <= 3; attempt++ {
		e.Drain()
		got, _ := s.Get(context.Background(), d.ID)
		if got.JobError != "schema_invalid" || got.JobAttempts != attempt {
			t.Fatalf("attempt %d: %+v", attempt, got)
		}
		if attempt < 3 && got.Status() != "retrying" {
			t.Fatalf("attempt %d should be re-queued: %s", attempt, got.Status())
		}
		e.Clock.Advance(10 * time.Minute) // past the backoff
	}
	got, _ := s.Get(context.Background(), d.ID)
	if got.Status() != "extraction failed" {
		t.Fatalf("after 3 attempts: %s", got.Status())
	}
	e.Drain()
	if n := e.Model.Calls(f.Bytes); n != 3 {
		t.Errorf("a failed job was retried without an operator: %d calls", n)
	}
	if err := s.Retry(context.Background(), d.ID, "reviewer"); err != nil {
		t.Fatal(err)
	}
	if err := s.Retry(context.Background(), d.ID, "reviewer"); !errors.Is(err, documents.ErrNotRetryable) {
		t.Errorf("retrying a queued job: %v", err)
	}
	e.Drain()
	if got, _ := s.Get(context.Background(), d.ID); got.Status() != "extracted" {
		t.Fatalf("after operator retry: %s", got.Status())
	}

	// A refusal is not retried automatically; manual entry is then offered.
	g := extractiontest.Injection()
	e.Model.Script(g.Bytes, &extraction.Failure{Code: "refused", Err: errors.New("declined")})
	d2, _ := upload(t, s, g, "g")
	e.Drain()
	if got, _ := s.Get(context.Background(), d2.ID); got.Status() != "extraction failed" || got.JobAttempts != 1 {
		t.Fatalf("refusal: %+v", got)
	}
	skel, _ := json.Marshal(extraction.Skeleton())
	id1, err := s.StartManual(context.Background(), d2.ID, skel, extraction.SchemaVersion, "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	id2, _ := s.StartManual(context.Background(), d2.ID, skel, extraction.SchemaVersion, "reviewer")
	if id1 != id2 {
		t.Error("manual entry started twice")
	}
	if got, _ := s.Get(context.Background(), d2.ID); got.Status() != "manual entry" {
		t.Errorf("status %s", got.Status())
	}
	if _, err := s.StartManual(context.Background(), d.ID, skel, extraction.SchemaVersion, "reviewer"); !errors.Is(err, documents.ErrInvalid) {
		t.Errorf("manual entry on an extracted document: %v", err)
	}
}

// TestWorker_ExpiredLeaseIsReclaimed: a worker that dies mid-job leaves a
// lease; once it expires another worker takes the job.
func TestWorker_ExpiredLeaseIsReclaimed(t *testing.T) {
	e := harness.New(t)
	s := e.Docs()
	f := extractiontest.ScanImage()
	e.Model.Script(f.Bytes, f.Draft)
	upload(t, s, f, "i")
	j, ok, err := s.Claim(context.Background(), 5*time.Minute)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, ok, _ := s.Claim(context.Background(), 5*time.Minute); ok {
		t.Fatal("a leased job was claimed twice")
	}
	e.Clock.Advance(6 * time.Minute)
	j2, ok, err := s.Claim(context.Background(), 5*time.Minute)
	if err != nil || !ok || j2.ID != j.ID || j2.Attempt != 2 {
		t.Fatalf("reclaim: %+v %v %v", j2, ok, err)
	}
}

// TestWorker_LogsCarryNoDocumentContent: the worker's logs hold IDs,
// codes and counts only — never supplier names, values or filenames.
func TestWorker_LogsCarryNoDocumentContent(t *testing.T) {
	e := harness.New(t)
	s := e.Docs()
	const canary = "CANARY-7f3a-SECRET-VALUE"
	f := extractiontest.RoundedPricesDDP()
	f.Draft.Supplier["name"] = extractiontest.V(canary)
	f.Draft.Lines[0]["description"] = extractiontest.V(canary)
	e.Model.Script(f.Bytes, []byte(`{"supplier":"`+canary+`"}`), f.Draft)
	if _, _, err := s.Upload(context.Background(), documents.UploadRequest{Bytes: f.Bytes, Filename: canary + ".pdf",
		DeclaredType: "invoice", IdempotencyKey: "c", Actor: "reviewer"}); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w := e.Worker(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	for i := 0; i < 2; i++ {
		e.Clock.Advance(10 * time.Minute)
		if _, err := w.RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(buf.String(), `"msg":"extracted"`) || !strings.Contains(buf.String(), "schema_invalid") {
		t.Fatalf("expected a failure then a success in the log:\n%s", buf.String())
	}
	if strings.Contains(buf.String(), canary) {
		t.Fatalf("document content reached the log:\n%s", buf.String())
	}
}

// TestCorrections_AppendOnly: corrections need a reason, target the latest
// extraction only, and never change the stored draft.
func TestCorrections_AppendOnly(t *testing.T) {
	e := harness.New(t)
	s := e.Docs()
	f := extractiontest.ProformaSets()
	e.Model.Script(f.Bytes, f.Draft)
	d, _ := upload(t, s, f, "p")
	e.Drain()
	x, _ := s.LatestExtraction(context.Background(), d.ID)
	nv := "$310.00"
	req := documents.EditRequest{DocumentID: d.ID, ExtractionID: x.ID, Path: "lines[0].unit_price", NewValue: &nv, Actor: "reviewer"}
	if err := s.AddEdit(context.Background(), req); !errors.Is(err, documents.ErrInvalid) {
		t.Errorf("correction without a reason: %v", err)
	}
	req.Reason = "price on the commercial invoice"
	if err := s.AddEdit(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	req.ExtractionID = x.ID + 999
	if err := s.AddEdit(context.Background(), req); !errors.Is(err, documents.ErrInvalid) {
		t.Errorf("correction to a stale extraction: %v", err)
	}
	x2, _ := s.LatestExtraction(context.Background(), d.ID)
	if !bytes.Equal(x.Raw, x2.Raw) {
		t.Error("stored draft changed")
	}
	if n := testenv.Count(t, e.Pool, "extraction_edits"); n != 1 {
		t.Errorf("edits = %d", n)
	}
}
