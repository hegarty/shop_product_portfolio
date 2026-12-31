package documents_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/documents"
	"github.com/hegarty/shop_product_portfolio/internal/extraction/extractiontest"
	"github.com/hegarty/shop_product_portfolio/internal/harness"
)

// pages reads every page of f, limit at a time, calling between after
// each page but the last.
func pages(t *testing.T, s *documents.Store, f documents.DocumentFilter, limit int, between func()) []int64 {
	t.Helper()
	var ids []int64
	var after *documents.DocumentCursor
	for range 20 {
		page, next, err := s.Page(context.Background(), f, after, limit)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) > limit {
			t.Fatalf("page of %d, limit %d", len(page), limit)
		}
		for _, d := range page {
			ids = append(ids, d.ID)
		}
		if next == nil {
			return ids
		}
		if between != nil {
			between()
		}
		after = next
	}
	t.Fatal("paging did not end")
	return nil
}

// TestDocumentsPage_KeysetOrderFilterAndConcurrentUploads: pages follow
// the list order (newest upload first, the higher ID on a tie) with no
// repeats or gaps; an upload between pages does not shift them; the
// status filter keeps the documents with that operator status; a bad
// limit or status is refused.
func TestDocumentsPage_KeysetOrderFilterAndConcurrentUploads(t *testing.T) {
	e := harness.New(t)
	s := e.Docs()
	ctx := context.Background()
	// Five uploads, two pairs sharing an instant, so the ID breaks ties.
	add := func(number string) {
		f := extractiontest.ApprovableInvoice(number)
		e.Model.Script(f.Bytes, f.Draft)
		upload(t, s, f, "key-"+number)
	}
	for i := range 5 {
		add(fmt.Sprintf("PG-%d", i))
		if i%2 == 1 {
			e.Clock.Advance(time.Minute)
		}
	}
	all, err := s.List(ctx, 200)
	if err != nil || len(all) != 5 {
		t.Fatalf("list: %d, %v", len(all), err)
	}
	var want []int64
	for _, d := range all {
		want = append(want, d.ID)
	}
	for _, limit := range []int{1, 2, 5, 200} {
		if got := pages(t, s, documents.DocumentFilter{}, limit, nil); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("limit %d: %v, want %v", limit, got, want)
		}
	}

	// A newer upload between pages lands before the cursor: later pages
	// neither repeat nor skip.
	n := 0
	got := pages(t, s, documents.DocumentFilter{}, 2, func() {
		n++
		e.Clock.Advance(time.Minute)
		add(fmt.Sprintf("PG-new-%d", n))
	})
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("with uploads between pages: %v, want %v", got, want)
	}

	// Extract everything, then upload two more: they are the queued ones.
	e.Drain()
	add("PG-q1")
	add("PG-q2")
	for status, count := range map[string]int{"queued": 2, "extracted": 5 + n, "extraction failed": 0} {
		ids := pages(t, s, documents.DocumentFilter{Status: status}, 3, nil)
		if len(ids) != count {
			t.Errorf("%s: %d documents, want %d", status, len(ids), count)
		}
		for _, id := range ids {
			if d, _ := s.Get(ctx, id); d.Status() != status {
				t.Errorf("%s filter returned a %s document", status, d.Status())
			}
		}
	}

	for _, bad := range []struct {
		f     documents.DocumentFilter
		limit int
	}{{documents.DocumentFilter{}, 0}, {documents.DocumentFilter{}, documents.MaxPage + 1}, {documents.DocumentFilter{Status: "approved"}, 10}} {
		if _, _, err := s.Page(ctx, bad.f, nil, bad.limit); !errors.Is(err, documents.ErrInvalid) {
			t.Errorf("%+v limit %d: %v", bad.f, bad.limit, err)
		}
	}
}
