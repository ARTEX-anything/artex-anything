//go:build !embedui

// webui_stub.go: the plain build (no -tags embedui). There is no UI in the
// binary: non-API paths 404. This is the default build and the one the test
// suite compiles.
package server

import "net/http"

// builtInUI answers 404 for every non-API path.
func builtInUI() http.Handler { return stubUI() }
