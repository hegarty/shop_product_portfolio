package documents

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// Blobs stores document bytes by key. Keys are content addresses, so Put of
// an existing key is a no-op and objects are never overwritten.
type Blobs interface {
	// Put stores b under key unless an object already exists there.
	Put(ctx context.Context, key, mediaType string, b []byte) error
	Get(ctx context.Context, key string) ([]byte, error)
}

// Key is the content address of a document's bytes.
func Key(tenant, sha string) string { return tenant + "/documents/sha256/" + sha }

// Memory is an in-process Blobs for tests and local development.
type Memory struct {
	mu   sync.Mutex
	objs map[string][]byte
	puts int
}

// Put implements Blobs.
func (m *Memory) Put(_ context.Context, key, _ string, b []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.objs == nil {
		m.objs = map[string][]byte{}
	}
	if _, ok := m.objs[key]; !ok {
		m.objs[key] = bytes.Clone(b)
		m.puts++
	}
	return nil
}

// Get implements Blobs.
func (m *Memory) Get(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objs[key]
	if !ok {
		return nil, fmt.Errorf("blob %s: not found", key)
	}
	return bytes.Clone(b), nil
}

// Puts reports how many objects were written (tests).
func (m *Memory) Puts() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.puts
}

// S3 stores documents in the financial-documents bucket (ADR-0020): bucket
// encryption, versioning and Object Lock retention are bucket settings, so
// this code only writes once per key and sends a SHA-256 checksum (which an
// Object Lock bucket requires and S3 verifies).
type S3 struct {
	Client *s3.Client
	Bucket string
}

// Put implements Blobs.
func (s *S3) Put(ctx context.Context, key, mediaType string, b []byte) error {
	sum := sha256.Sum256(b)
	_, err := s.Client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:            aws.String(s.Bucket),
		Key:               aws.String(key),
		Body:              bytes.NewReader(b),
		ContentLength:     aws.Int64(int64(len(b))),
		ContentType:       aws.String(mediaType),
		ChecksumAlgorithm: s3types.ChecksumAlgorithmSha256,
		ChecksumSHA256:    aws.String(base64.StdEncoding.EncodeToString(sum[:])),
		IfNoneMatch:       aws.String("*"), // never overwrite an existing object
	})
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode() == "PreconditionFailed" {
		return nil // already stored: same key means same bytes
	}
	if err != nil {
		return fmt.Errorf("storing document %s: %w", key, err)
	}
	return nil
}

// Get implements Blobs. The bytes are re-hashed against the key.
func (s *S3) Get(ctx context.Context, key string) ([]byte, error) {
	out, err := s.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.Bucket), Key: aws.String(key)})
	if err != nil {
		return nil, fmt.Errorf("reading document %s: %w", key, err)
	}
	defer func() { _ = out.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(out.Body, MaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading document %s: %w", key, err)
	}
	sum := sha256.Sum256(b)
	if want := key[len(key)-64:]; hex.EncodeToString(sum[:]) != want {
		return nil, fmt.Errorf("document %s: content does not match its address", key)
	}
	return b, nil
}
