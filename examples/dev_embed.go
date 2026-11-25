// Package examples exposes the repository's example packs as embedded
// filesystems, so installed `artex` binaries can seed a fresh data
// directory (`artex init`) from the exact tree shipped in the repo.
//
// The go:embed directive lives here, next to the trees it embeds: embed
// patterns can only reach files inside the directive's own package
// directory, and cmd/artex sits two levels up. cmd/artex/embed_dev.go
// re-exports the FS as the single import point for the CLI.
package examples

import "embed"

// Dev is the examples/dev reference pack (manifest, prompts, policies, and
// the testdata/tinyrepo fixture repo), embedded verbatim. `all:` keeps the
// embed working regardless of dot-prefixed files in the tree.
//
//go:embed all:dev
var Dev embed.FS
