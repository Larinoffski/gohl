// Package migrations embeds the SQL migrations into the binary (ADR 0037).
package migrations

import "embed"

// FS holds the goose SQL migration files.
//
//go:embed *.sql
var FS embed.FS
