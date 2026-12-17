package migrations

import "embed"

// FS embeds all versioned SQL migration files for Goose.
//
//go:embed *.sql
var FS embed.FS
