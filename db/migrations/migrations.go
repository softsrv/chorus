// Package migrations embeds the golang-migrate SQL files in this directory so
// the app binary can apply them (`app migrate`) without the files on disk.
// It imports no chorus package.
package migrations

import "embed"

// FS holds every NNNNNN_name.(up|down).sql file in this directory.
//
//go:embed *.sql
var FS embed.FS
