package main

// serve.go — `artex serve`: the HTTP server + API over the engine.
//
// internal/server is deliberately config-package-agnostic: it consumes a
// Deps struct of primitives, and this file is the one place that maps
// config.Config onto it (the mapping internal/server's package comment
// documents):
//
//	DataDir←cfg.DataDir  PacksDir←cfg.PacksDir()  Addr←cfg.ServerAddr
//	Model←cfg.Model      BaseURL←cfg.BaseURL      Version←link-time Version
//	WorkDir←the seeded dev pack's tinyrepo (the default agents' workdir)
//	NewProvider←newProvider (flag/env/config model + BaseURL precedence)
//
// serveFn stays a package var (the server adapter, overridable in tests)
// so the dispatch test can observe the exact config handed to the server
// without opening a port.

import (
	"fmt"
	"path/filepath"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/internal/config"
	"github.com/artex-anything/artex-anything/internal/server"
)

// serveFn is the server entry point; the default is the internal/server
// adapter below (tests override it).
var serveFn = serveWithServer

// serveWithServer maps the resolved config onto server.Deps and runs the
// HTTP server (blocking until ListenAndServe returns).
func serveWithServer(cfg *config.Config) error {
	deps := server.Deps{
		DataDir:     cfg.DataDir,
		PacksDir:    cfg.PacksDir(),
		UserMCPPath: cfg.MCPServersPath(),
		Addr:        cfg.ServerAddr,
		Model:       cfg.Model,
		BaseURL:     cfg.BaseURL,
		Version:     Version,
		WorkDir:     serveWorkDir(cfg),
		NewProvider: func() (llm.Provider, error) {
			return newProvider(cfg, "")
		},
	}
	return server.Run(deps)
}

// serveWorkDir is the default agents' working directory for server-created
// tasks: the seeded dev pack's tinyrepo fixture when present (the `artex
// init` layout), else empty (the server falls back per-task).
func serveWorkDir(cfg *config.Config) string {
	dir := filepath.Join(cfg.PackDir(devPackName), "testdata", "tinyrepo")
	if dirExists(dir) {
		return dir
	}
	return ""
}

// runServe implements `artex serve [-addr <addr>]`.
func runServe(args []string) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	fs := newFlagSet("serve")
	addr := fs.String("addr", "", fmt.Sprintf("listen address (default: $ARTEX_SERVER_ADDR, else config.json server_addr, else %s)", config.DefaultServerAddr))
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *addr != "" {
		// Flags beat the env/file layers (documented precedence).
		cfg.ServerAddr = *addr
	}
	if err := cfg.EnsureDirs(); err != nil {
		return err
	}
	return serveFn(cfg)
}
