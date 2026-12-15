// Package sql embeds the invariant queries for binaries that run without the repository.
package sql

import "embed"

// FS holds this directory's SQL files.
//
//go:embed *.sql invariants
var FS embed.FS
