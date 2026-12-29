// Command extract is the financial-document extraction worker
// (docs/adr/0009-financial-documents.md). It claims queued documents,
// sends each to the configured model on Amazon Bedrock (Converse API) and stores the schema-valid draft.
// It writes only the job queue and draft extractions; it cannot approve
// anything and has no Shopify credentials.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/extraction"
	"github.com/hegarty/shop_product_portfolio/internal/runtime"
)

// version is set at build time (-ldflags "-X main.version=...").
var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "extract:", err)
		os.Exit(1)
	}
}

func run() error {
	log := runtime.Logger("shop-product-portfolio-extract")
	cfg, err := runtime.Load(false, false)
	if err != nil {
		return err
	}
	if cfg.AWSRegion == "" {
		return fmt.Errorf("AWS_REGION is required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	var sec *runtime.Secrets
	if cfg.NeedsAWS() {
		if sec, err = runtime.NewSecrets(ctx); err != nil {
			return err
		}
	}
	pool, err := cfg.ConnectDB(ctx, sec)
	if err != nil {
		return err
	}
	defer pool.Close()
	docs, err := cfg.DocumentStore(ctx, pool)
	if err != nil {
		return err
	}
	model, err := extraction.NewBedrock(ctx, cfg.AWSRegion, cfg.ExtractionModel, cfg.ExtractionRoleARN)
	if err != nil {
		return err
	}
	// Re-extraction may ask for another configured model (ADR 0009
	// amendment 2026-12-29); each is called with the same role.
	others := map[string]extraction.Model{}
	for _, id := range cfg.ExtractionModels[1:] {
		if others[id], err = extraction.NewBedrock(ctx, cfg.AWSRegion, id, cfg.ExtractionRoleARN); err != nil {
			return err
		}
	}
	log.Info("extraction worker started", "model", cfg.ExtractionModel, "models", cfg.ExtractionModels, "cross_account", cfg.ExtractionRoleARN != "", "bucket", cfg.DocumentsBucket, "version", version)
	w := &extraction.Worker{Docs: docs, Model: model, ModelID: cfg.ExtractionModel, Models: others, Log: log}
	return w.Run(ctx, 10*time.Second)
}
