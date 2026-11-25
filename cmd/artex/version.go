package main

// Version is the artex version string. Release builds override it at link
// time:
//
//	go build -ldflags "-X github.com/artex-anything/artex-anything/cmd/artex.Version=v1.2.3" ./cmd/artex
//
// scripts/build.sh injects `git describe` output; source builds report the
// default below.
var Version = "dev"
