// Command portfolio serves the Product Portfolio UI.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/hegarty/shop_platform/otelx"

	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/reservations"
	"github.com/hegarty/shop_product_portfolio/internal/runtime"
	"github.com/hegarty/shop_product_portfolio/internal/suppliers"
	"github.com/hegarty/shop_product_portfolio/internal/web"
)

// version is set at build time (-ldflags "-X main.version=...").
var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "portfolio:", err)
		os.Exit(1)
	}
}

func run() error {
	log := runtime.Logger("shop-product-portfolio")
	cfg, err := runtime.Load(false, true)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if cfg.OTelEndpoint != "" {
		shutdown, err := otelx.Bootstrap(ctx, otelx.Config{ServiceName: "shop-product-portfolio", ServiceVersion: version, Endpoint: cfg.OTelEndpoint, Insecure: true})
		if err != nil {
			log.Warn("telemetry disabled", "error", err)
		} else {
			defer func() { _ = shutdown(context.Background()) }()
		}
	}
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

	var authn *auth.Authenticator
	if cfg.AuthMode == "single-operator" {
		authn, err = auth.NewSingleOperator(cfg.OperatorID, cfg.OperatorName)
		log.Info("auth: single-operator mode (no sign-in)", "operator", cfg.OperatorID)
	} else {
		var ac auth.Config
		if err := sec.JSON(ctx, cfg.OperatorsSecretID, "OPERATORS_JSON", &ac); err != nil {
			return err
		}
		authn, err = auth.New(ac, time.Now)
	}
	if err != nil {
		return err
	}
	if os.Getenv("SESSION_COOKIE_INSECURE") == "1" { // local plain-HTTP development only
		authn.SecureCookie = false
	}
	srv := &web.Server{
		Auth: authn, Pool: pool, Now: time.Now, Log: log,
		Catalog:      &catalog.Reader{Pool: pool, Tenant: cfg.Tenant},
		Reservations: &reservations.Store{Pool: pool, Tenant: cfg.Tenant, Now: time.Now},
		Suppliers:    &suppliers.Store{Pool: pool, Tenant: cfg.Tenant, Now: time.Now},
		// A sync every SYNC_INTERVAL_MINUTES; flag data stale after missing three.
		StaleAfter:   time.Duration(cfg.SyncIntervalMinutes*3) * time.Minute,
		AllowedHosts: cfg.AllowedHosts,
	}
	h, err := srv.Handler()
	if err != nil {
		return err
	}
	hs := &http.Server{Addr: cfg.ListenAddr, Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- hs.ListenAndServe() }()
	log.Info("listening", "addr", cfg.ListenAddr, "tenant", cfg.Tenant, "version", version)
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return hs.Shutdown(sctx)
}
