// Command migrate applies (or rolls back) Product Portfolio's migrations in
// the product_portfolio schema. In the cluster it runs as the web pod's
// init container; concurrent runs are serialized by an advisory lock.
// Never run it against production from a laptop.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/hegarty/shop_product_portfolio/internal/dbx"
	"github.com/hegarty/shop_product_portfolio/internal/runtime"
)

func main() {
	direction := flag.String("direction", "up", "up | down")
	steps := flag.Int("steps", 1, "migrations to roll back (down only)")
	flag.Parse()
	if err := run(*direction, *steps); err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		os.Exit(1)
	}
}

func run(direction string, steps int) error {
	cfg, err := runtime.Load(false, false)
	if err != nil {
		return err
	}
	ctx := context.Background()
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
	switch direction {
	case "up":
		err = dbx.MigrateUp(ctx, pool)
	case "down":
		err = dbx.MigrateDown(ctx, pool, steps)
	default:
		return fmt.Errorf("unknown direction %q", direction)
	}
	if err != nil {
		return err
	}
	v, err := dbx.CurrentVersion(ctx, pool)
	if err != nil {
		return err
	}
	fmt.Printf("product_portfolio schema at version %d\n", v)
	return nil
}
