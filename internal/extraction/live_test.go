//go:build bedrocklive

// Live check against Amazon Bedrock. Never part of `make verify`; it calls a
// real model and costs money. Run with AWS credentials for the account:
//
//	BEDROCK_LIVE_DOCS=/path/outside/repo/a.pdf,/path/b.jpg \
//	  go test -tags bedrocklive -run TestLive_Extract -v ./internal/extraction/
//
// Documents are read from paths outside the repository and are never
// written anywhere; the test prints the decoded draft and its checks.
package extraction_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/documents"
	"github.com/hegarty/shop_product_portfolio/internal/extraction"
)

func TestLive_Extract(t *testing.T) {
	paths := os.Getenv("BEDROCK_LIVE_DOCS")
	if paths == "" {
		t.Skip("BEDROCK_LIVE_DOCS not set")
	}
	region, model := os.Getenv("AWS_REGION"), os.Getenv("EXTRACTION_MODEL")
	if region == "" {
		region = "us-east-1"
	}
	if model == "" {
		model = "us.amazon.nova-2-lite-v1:0"
	}
	ctx := context.Background()
	m, err := extraction.NewBedrock(ctx, region, model, os.Getenv("EXTRACTION_ROLE_ARN"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range strings.Split(paths, ",") {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		mt, err := documents.Sniff(b)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		start := time.Now()
		out, err := m.Extract(cctx, extraction.Input{Bytes: b, MediaType: mt})
		cancel()
		if err != nil {
			t.Errorf("%s (%d bytes): %v", p, len(b), err)
			continue
		}
		d, err := extraction.Decode(out.Raw)
		if err != nil {
			t.Errorf("%s: draft failed strict decode: %v\n%s", p, err, out.Raw)
			continue
		}
		pretty, _ := json.MarshalIndent(d, "", " ")
		t.Logf("%s: %d bytes, %s, in=%d out=%d tokens\n%s", p, len(b), time.Since(start).Round(time.Millisecond), out.InputTokens, out.OutputTokens, pretty)
		for _, c := range extraction.Run(d) {
			t.Logf("  check %-16s %-8s %s %s", c.Name, c.Severity, c.Path, c.Message)
		}
	}
}
