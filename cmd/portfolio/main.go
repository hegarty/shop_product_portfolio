// Command portfolio serves the Product Portfolio UI.
package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/hegarty/shop_platform/otelx"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hegarty/shop_product_portfolio/internal/api"
	"github.com/hegarty/shop_product_portfolio/internal/auth"
	"github.com/hegarty/shop_product_portfolio/internal/catalog"
	"github.com/hegarty/shop_product_portfolio/internal/costs"
	"github.com/hegarty/shop_product_portfolio/internal/oidcauth"
	"github.com/hegarty/shop_product_portfolio/internal/operators"
	"github.com/hegarty/shop_product_portfolio/internal/reservations"
	"github.com/hegarty/shop_product_portfolio/internal/runtime"
	"github.com/hegarty/shop_product_portfolio/internal/sales"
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
	var oidcClient *oidcauth.Client
	switch cfg.AuthMode {
	case "single-operator":
		authn, err = auth.NewSingleOperator(cfg.OperatorID, cfg.OperatorName)
		log.Info("auth: single-operator mode (no sign-in)", "operator", cfg.OperatorID)
	case "oidc":
		if oidcClient, err = newOIDC(ctx, cfg, sec, pool); err != nil {
			return err
		}
		authn = auth.NewExternal(oidcClient)
		log.Info("auth: OIDC sign-in", "issuer", cfg.OIDCIssuer, "client_id", cfg.OIDCClientID)
	default:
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
		Names:        &operators.Directory{Pool: pool, Tenant: cfg.Tenant, Log: log},
		Reservations: &reservations.Store{Pool: pool, Tenant: cfg.Tenant, Now: time.Now},
		Suppliers:    &suppliers.Store{Pool: pool, Tenant: cfg.Tenant, Now: time.Now},
		// shop_ingestor's orders, read-only (ADR 0011 step 4).
		Sales: &sales.Reader{Pool: pool, Tenant: cfg.Tenant},
		// A sync every SYNC_INTERVAL_MINUTES; flag data stale after missing three.
		StaleAfter:   time.Duration(cfg.SyncIntervalMinutes*3) * time.Minute,
		AllowedHosts: cfg.AllowedHosts,
		OIDC:         oidcClient,
	}
	srv.StockLocation = cfg.StockLocation
	log.Info("item stock location", "location", cfg.StockLocation)
	if cfg.FinanceEnabled {
		if srv.Documents, err = cfg.DocumentStore(ctx, pool); err != nil {
			return err
		}
		srv.Costs = &costs.Store{Pool: pool, Docs: srv.Documents, Tenant: cfg.Tenant, Now: time.Now}
		srv.FinanceEnabled = true
		srv.ExtractionModels = cfg.ExtractionModels
		log.Info("financial documents enabled", "bucket", cfg.DocumentsBucket, "extraction_models", cfg.ExtractionModels)
	}
	if cfg.APIEnabled {
		srv.API = &api.Server{Now: time.Now, Log: log, Catalog: srv.Catalog, Costs: srv.Costs, Suppliers: srv.Suppliers,
			Finance: srv.FinanceEnabled, StaleAfter: srv.StaleAfter, StockLocation: srv.StockLocation, Sales: srv.Sales,
			Reservations: srv.Reservations, ExtractionModels: srv.ExtractionModels}
		log.Info("json api enabled", "prefix", api.Prefix)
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

// newOIDC reads the client secret and session key (Secrets Manager via Pod
// Identity; never logged) and discovers the provider. Discovery failing at
// start is fatal on purpose: a pod that cannot validate tokens must not
// become ready.
func newOIDC(ctx context.Context, cfg runtime.Config, sec *runtime.Secrets, pool *pgxpool.Pool) (*oidcauth.Client, error) {
	var client struct {
		ClientSecret string `json:"client_secret"`
	}
	if err := sec.JSON(ctx, cfg.OIDCClientSecretID, "OIDC_CLIENT_JSON", &client); err != nil {
		return nil, err
	}
	var session struct {
		SessionKey string `json:"session_key"`
	}
	if err := sec.JSON(ctx, cfg.SessionSecretID, "SESSION_JSON", &session); err != nil {
		return nil, err
	}
	key, err := base64.StdEncoding.DecodeString(session.SessionKey)
	if err != nil {
		return nil, errors.New("session_key must be base64")
	}
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return oidcauth.New(dctx, oidcauth.Config{
		Issuer: cfg.OIDCIssuer, ClientID: cfg.OIDCClientID, ClientSecret: client.ClientSecret,
		BaseURL: cfg.AppBaseURL, SessionKey: key, Tenant: cfg.Tenant,
		InsecureCookies: os.Getenv("SESSION_COOKIE_INSECURE") == "1",
	}, &oidcauth.PGStore{Pool: pool, Tenant: cfg.Tenant})
}
