// Package migrations embeds Product Portfolio's schema migrations. They are
// applied inside the product_portfolio Postgres schema (see internal/dbx),
// which also holds this service's own schema_migrations table.
//
// Rules for new migrations (see docs/agent-brief.md):
//   - every up has a down;
//   - expand/contract: a migration must work with the previous release's
//     binary, so a rollback is only an image revert;
//   - extend internal/dbx's upgrade test when a migration transforms data.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
