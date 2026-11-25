//go:build embedui

// webui_embed.go: the embedded-UI build (optional convenience, NOT the
// product's defining feature — plain `artex serve` runs fine without it).
// Built with `-tags embedui` after copying the Next static export into
// internal/server/webui/dist (scripts/build.sh does the copy; the dist
// directory must exist for the embed to compile).
package server

import (
	"embed"
	"io/fs"
	"net/http"
)

// webuiDist holds the statically-exported frontend. The `all:` prefix is
// required so Next's `_next/` asset directory (leading underscore) is
// included (embed's default pattern skips underscore-prefixed names).
//
//go:embed all:webui/dist
var webuiDist embed.FS

// builtInUI serves the embedded SPA with the ARTEX resolution order.
func builtInUI() http.Handler {
	root, err := fs.Sub(webuiDist, "webui/dist")
	if err != nil {
		panic(err)
	}
	return newUIHandler(root)
}
