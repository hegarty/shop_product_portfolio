// Command sync runs one catalog sync (deployed as a Kubernetes CronJob):
// read the full catalog from Shopify (read-only), apply it to the
// projection, record inventory observations, refresh kit composition, and
// reconcile SKU reservations.
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/composition"
	"github.com/hegarty/shop_product_portfolio/internal/runtime"
	"github.com/hegarty/shop_product_portfolio/internal/shopify"
	"github.com/hegarty/shop_product_portfolio/internal/syncer"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "sync:", err)
		os.Exit(1)
	}
}

type clientCredentials struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

func run() error {
	log := runtime.Logger("shop-product-portfolio-sync")
	cfg, err := runtime.Load(true, false)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	var sec *runtime.Secrets
	if cfg.NeedsAWS() {
		if sec, err = runtime.NewSecrets(ctx); err != nil {
			return err
		}
	}
	var cc clientCredentials
	if err := sec.JSON(ctx, cfg.ShopifySecretID, "SHOPIFY_CREDENTIALS_JSON", &cc); err != nil {
		return err
	}
	hc := &http.Client{Timeout: 30 * time.Second}
	token, err := shopify.ExchangeClientCredentials(ctx, cfg.ShopDomain, cc.ClientID, cc.ClientSecret, hc)
	if err != nil {
		return err
	}
	client, err := shopify.New(cfg.ShopDomain, token, hc)
	if err != nil {
		return err
	}
	pool, err := cfg.ConnectDB(ctx, sec)
	if err != nil {
		return err
	}
	defer pool.Close()

	var comp catalog.CompositionSource = composition.None{}
	if cfg.KitBOMCSV != "" {
		comp = composition.CSVFile{Path: cfg.KitBOMCSV}
	}
	s := &syncer.Syncer{Pool: pool, Tenant: cfg.Tenant, Source: &shopify.Source{Client: client, Now: time.Now}, Composition: comp, Now: time.Now}
	res, err := s.Run(ctx)
	if err != nil {
		log.Error("sync failed", "run", res.RunID, "error", err)
		return err
	}
	log.Info("sync succeeded", "run", res.RunID, "products", res.Products, "variants", res.Variants,
		"observations_inserted", res.ObservationsInserted, "observations_confirmed", res.ObservationsConfirmed,
		"composition", res.CompositionStatus, "reservations_matched", res.ReservationsMatched, "reservations_conflicted", res.ReservationsConflicted)
	return nil
}
