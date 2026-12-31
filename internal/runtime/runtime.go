// Package runtime wires configuration, secrets and the database for the
// service's binaries. In a deployed environment every credential comes
// from AWS Secrets Manager through the pod's EKS Pod Identity role; the
// DATABASE_PASSWORD / *_JSON environment fallbacks exist only for local
// development against a throwaway database (never set them in a manifest).
package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/hegarty/shop_platform/config"
	"github.com/hegarty/shop_platform/logging"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hegarty/shop_product_portfolio/internal/dbx"
	"github.com/hegarty/shop_product_portfolio/internal/documents"
)

// Config is the service configuration (no secret values).
type Config struct {
	Tenant            string
	ShopDomain        string
	DatabaseSecretID  string
	ShopifySecretID   string
	OperatorsSecretID string
	// AuthMode: "single-operator" (no sign-in; OperatorID acts),
	// "operators" (sign-in against OperatorsSecretID; ADR 0003) or "oidc"
	// (sign-in through the platform identity provider; ADR 0008).
	AuthMode string
	// OIDC mode (ADR 0008). Secret values come from the *_SECRET_ID secrets.
	OIDCIssuer          string
	OIDCClientID        string
	OIDCClientSecretID  string // JSON {"client_secret": ...}
	SessionSecretID     string // JSON {"session_key": base64(>= 32 bytes)}
	AppBaseURL          string
	OperatorID          string
	OperatorName        string
	AllowedHosts        []string
	KitBOMCSV           string
	ListenAddr          string
	SSLMode             string
	OTelEndpoint        string
	SyncIntervalMinutes int
	// Financial documents (docs/adr/0009). FinanceEnabled serves the
	// document routes; DocumentsBucket is the S3 bucket (ADR-0020).
	FinanceEnabled bool
	// APIEnabled serves the JSON API under /api/v1 (API_ENABLED=true,
	// ADR 0012); off by default.
	APIEnabled bool
	// StockLocation is the Shopify location the item pages total stock
	// for (ADR 0011 J5); "" means all locations.
	StockLocation   string
	DocumentsBucket string
	AWSRegion       string
	// ExtractionModel is a Bedrock model or inference profile ID, called
	// through the Converse API (ADR 0009 amendment 2026-12-18).
	ExtractionModel string
	// ExtractionRoleARN, when set, is the role model calls are made with
	// (assumed from the pod's role; ADR 0009 amendment 2026-12-24).
	ExtractionRoleARN string
	// ExtractionModels are the models a re-extraction may be run with
	// (EXTRACTION_MODELS, comma-separated), the default first. The worker
	// and the web app must list the same models.
	ExtractionModels []string
	// Local-development overrides (used only when the secret IDs are empty).
	localDB dbx.Config
}

// Load reads and validates the environment, reporting every problem at once.
func Load(needShopify, needOperators bool) (Config, error) {
	l := config.NewLoader()
	c := Config{
		Tenant:              l.String("TENANT_ID"),
		DatabaseSecretID:    l.StringDefault("DATABASE_SECRET_ID", ""),
		ShopifySecretID:     l.StringDefault("SHOPIFY_CREDENTIALS_SECRET_ID", ""),
		OperatorsSecretID:   l.StringDefault("OPERATORS_SECRET_ID", ""),
		OIDCIssuer:          l.StringDefault("OIDC_ISSUER", ""),
		OIDCClientID:        l.StringDefault("OIDC_CLIENT_ID", ""),
		OIDCClientSecretID:  l.StringDefault("OIDC_CLIENT_SECRET_ID", ""),
		SessionSecretID:     l.StringDefault("SESSION_SECRET_ID", ""),
		AppBaseURL:          l.StringDefault("APP_BASE_URL", ""),
		OperatorID:          l.StringDefault("OPERATOR_ID", ""),
		OperatorName:        l.StringDefault("OPERATOR_NAME", ""),
		KitBOMCSV:           l.StringDefault("KIT_BOM_CSV", ""),
		ListenAddr:          l.StringDefault("LISTEN_ADDR", ":8080"),
		SSLMode:             l.StringDefault("DATABASE_SSLMODE", "require"),
		OTelEndpoint:        l.StringDefault("OTEL_EXPORTER_OTLP_ENDPOINT", ""),
		SyncIntervalMinutes: l.IntDefault("SYNC_INTERVAL_MINUTES", 15),
		FinanceEnabled:      os.Getenv("FINANCE_ENABLED") == "true",
		APIEnabled:          os.Getenv("API_ENABLED") == "true",
		StockLocation:       strings.TrimSpace(os.Getenv("STOCK_LOCATION")),
		DocumentsBucket:     l.StringDefault("DOCUMENTS_BUCKET", ""),
		AWSRegion:           l.StringDefault("AWS_REGION", ""),
		ExtractionModel:     l.StringDefault("EXTRACTION_MODEL", "us.amazon.nova-2-lite-v1:0"),
		ExtractionRoleARN:   l.StringDefault("EXTRACTION_ROLE_ARN", ""),
	}
	c.ExtractionModels = ModelList(c.ExtractionModel, os.Getenv("EXTRACTION_MODELS"))
	if needShopify {
		c.ShopDomain = l.String("SHOPIFY_SHOP_DOMAIN")
	}
	if needOperators {
		// No default: the auth mode is always an explicit choice.
		c.AuthMode = l.String("AUTH_MODE")
		for _, h := range strings.Split(os.Getenv("ALLOWED_HOSTS"), ",") {
			if h = strings.TrimSpace(h); h != "" {
				c.AllowedHosts = append(c.AllowedHosts, h)
			}
		}
	}
	if c.DatabaseSecretID == "" {
		c.localDB = dbx.Config{
			Host: l.String("DATABASE_HOST"), Port: l.IntDefault("DATABASE_PORT", 5432),
			Database: l.String("DATABASE_NAME"), User: l.String("DATABASE_USER"),
		}
	}
	if err := l.Err(); err != nil {
		return c, err
	}
	var errs []string
	if c.FinanceEnabled && c.DocumentsBucket == "" {
		errs = append(errs, "DOCUMENTS_BUCKET is required when FINANCE_ENABLED=true")
	}
	if needShopify && c.ShopifySecretID == "" && os.Getenv("SHOPIFY_CREDENTIALS_JSON") == "" {
		errs = append(errs, "SHOPIFY_CREDENTIALS_SECRET_ID is required")
	}
	if needOperators {
		switch c.AuthMode {
		case "single-operator":
			if c.OperatorID == "" {
				errs = append(errs, "OPERATOR_ID is required when AUTH_MODE=single-operator")
			}
		case "operators":
			if c.OperatorsSecretID == "" && os.Getenv("OPERATORS_JSON") == "" {
				errs = append(errs, "OPERATORS_SECRET_ID is required when AUTH_MODE=operators")
			}
		case "oidc":
			for name, v := range map[string]string{"OIDC_ISSUER": c.OIDCIssuer, "OIDC_CLIENT_ID": c.OIDCClientID, "APP_BASE_URL": c.AppBaseURL} {
				if v == "" {
					errs = append(errs, name+" is required when AUTH_MODE=oidc")
				}
			}
			if c.OIDCClientSecretID == "" && os.Getenv("OIDC_CLIENT_JSON") == "" {
				errs = append(errs, "OIDC_CLIENT_SECRET_ID is required when AUTH_MODE=oidc")
			}
			if c.SessionSecretID == "" && os.Getenv("SESSION_JSON") == "" {
				errs = append(errs, "SESSION_SECRET_ID is required when AUTH_MODE=oidc")
			}
			if len(c.AllowedHosts) == 0 {
				errs = append(errs, "ALLOWED_HOSTS must name the app's public hostname when AUTH_MODE=oidc")
			}
		default:
			errs = append(errs, fmt.Sprintf("AUTH_MODE must be single-operator, operators or oidc, not %q", c.AuthMode))
		}
	}
	if len(errs) > 0 {
		return c, errors.New(strings.Join(errs, "; "))
	}
	return c, nil
}

// Logger is the platform's JSON logger.
func Logger(service string) *slog.Logger {
	lvl := slog.LevelInfo
	if strings.EqualFold(os.Getenv("LOG_LEVEL"), "debug") {
		lvl = slog.LevelDebug
	}
	return logging.New(service, lvl)
}

// Secrets reads JSON secrets.
type Secrets struct {
	sm *secretsmanager.Client
}

// NewSecrets builds a Secrets Manager client from the default AWS chain
// (Pod Identity in the cluster).
func NewSecrets(ctx context.Context) (*Secrets, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("aws config: %w", err)
	}
	return &Secrets{sm: secretsmanager.NewFromConfig(cfg)}, nil
}

// JSON decodes the secret id into out; envFallback names a local-only
// environment variable used when id is empty. Errors never include values.
func (s *Secrets) JSON(ctx context.Context, id, envFallback string, out any) error {
	var raw string
	switch {
	case id != "":
		if s == nil {
			return fmt.Errorf("secret %s: no Secrets Manager client", id)
		}
		res, err := s.sm.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(id)})
		if err != nil {
			return fmt.Errorf("reading secret %s: %w", id, err)
		}
		if res.SecretString == nil {
			return fmt.Errorf("secret %s has no value (was it populated?)", id)
		}
		raw = *res.SecretString
	case envFallback != "" && os.Getenv(envFallback) != "":
		raw = os.Getenv(envFallback)
	default:
		return fmt.Errorf("no secret configured (%s)", envFallback)
	}
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		return fmt.Errorf("secret %s is not valid JSON of the expected shape", id)
	}
	return nil
}

// NeedsAWS reports whether any secret comes from Secrets Manager.
func (c Config) NeedsAWS() bool {
	return c.DatabaseSecretID != "" || c.ShopifySecretID != "" || c.OperatorsSecretID != "" ||
		c.OIDCClientSecretID != "" || c.SessionSecretID != ""
}

// DocumentStore builds the financial-document store over the S3 bucket,
// using the pod's role (default AWS chain).
func (c Config) DocumentStore(ctx context.Context, pool *pgxpool.Pool) (*documents.Store, error) {
	if c.DocumentsBucket == "" {
		return nil, errors.New("DOCUMENTS_BUCKET is not set")
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("aws config: %w", err)
	}
	return &documents.Store{
		Pool: pool, Tenant: c.Tenant, Now: time.Now,
		Blobs: &documents.S3{Client: s3.NewFromConfig(awsCfg), Bucket: c.DocumentsBucket},
	}, nil
}

// rdsSecret is the rds-postgres module's secret shape.
type rdsSecret struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	DBName   string `json:"dbname"`
}

// ConnectDB opens the pool, from the RDS secret when configured.
func (c Config) ConnectDB(ctx context.Context, s *Secrets) (*pgxpool.Pool, error) {
	if c.DatabaseSecretID != "" {
		var r rdsSecret
		if err := s.JSON(ctx, c.DatabaseSecretID, "", &r); err != nil {
			return nil, err
		}
		return dbx.Connect(ctx, dbx.Config{Host: r.Host, Port: r.Port, Database: r.DBName, User: r.Username, SSLMode: c.SSLMode}, r.Password)
	}
	cfg := c.localDB
	cfg.SSLMode = c.SSLMode
	return dbx.Connect(ctx, cfg, os.Getenv("DATABASE_PASSWORD"))
}

// ModelList is the default model followed by the others listed
// (comma-separated), without blanks or repeats.
func ModelList(def, others string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, m := range append([]string{def}, strings.Split(others, ",")...) {
		if m = strings.TrimSpace(m); m != "" && !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}
