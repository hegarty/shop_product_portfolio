// Package documents stores financial source documents (shop_docs ADR-0020,
// docs/adr/0009-financial-documents.md): the bytes in a content-addressed
// blob store, the metadata and processing queue in Postgres. It never
// interprets a document's contents; that is internal/extraction's job, and
// its output stays an untrusted draft.
package documents

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
)

// MaxBytes is the largest accepted upload. The extraction request carries
// the file base64-encoded (4/3 larger). Live check on Bedrock Converse with
// Nova 2 Lite (2026-12-18): a 10 MB PDF was accepted and a 19 MB one was
// rejected as malformed, so 15 MB keeps a margin.
const MaxBytes = 15 << 20

// Media types accepted: what the model reads directly.
const (
	PDF  = "application/pdf"
	JPEG = "image/jpeg"
	PNG  = "image/png"
	WEBP = "image/webp"
)

// DeclaredTypes are the document types an uploader can choose.
var DeclaredTypes = []string{"invoice", "proforma", "credit_note", "revised_invoice", "freight_invoice", "customs_entry", "other"}

// Errors returned to the uploader.
var (
	ErrEmpty       = errors.New("the file is empty")
	ErrTooLarge    = fmt.Errorf("the file is larger than %d MB", MaxBytes>>20)
	ErrUnsupported = errors.New("only PDF, JPEG, PNG and WEBP files are accepted (export HEIC photos as JPEG)")
)

// Sniff identifies the media type from the file's leading bytes, never from
// its name or the browser's Content-Type.
func Sniff(b []byte) (string, error) {
	switch {
	case len(b) == 0:
		return "", ErrEmpty
	case len(b) > MaxBytes:
		return "", ErrTooLarge
	case bytes.HasPrefix(b, []byte("%PDF-")):
		return PDF, nil
	case bytes.HasPrefix(b, []byte{0xFF, 0xD8, 0xFF}):
		return JPEG, nil
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return PNG, nil
	case len(b) >= 12 && bytes.Equal(b[0:4], []byte("RIFF")) && bytes.Equal(b[8:12], []byte("WEBP")):
		return WEBP, nil
	}
	return "", ErrUnsupported
}

// CleanFilename keeps the base name, printable characters only, at most 200
// runes. It is display metadata; storage never uses it.
func CleanFilename(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	var b strings.Builder
	n := 0
	for _, r := range name {
		if !unicode.IsPrint(r) || n >= 200 {
			continue
		}
		b.WriteRune(r)
		n++
	}
	if s := strings.TrimSpace(b.String()); s != "" && s != "." && s != "/" {
		return s
	}
	return "document"
}
