package main

// embed_dev.go — the dev exemplar pack as embedded content, the seed source
// for `artex init`.
//
// Two embedded sources, two different mechanisms (see each for why):
//
//   - devPackFS = examples.Dev: a //go:embed filesystem of the pack bundle
//     (pack.yaml, prompts/, policies/), directed in
//     examples/dev_embed.go — the directive must live next to the tree it
//     embeds (embed patterns cannot reach above their package directory).
//   - examples.TinyrepoFixture: the testdata/tinyrepo workdir as content
//     constants — a nested module under a testdata directory is invisible
//     to both go:embed and package imports (examples/tinyrepo_fixture.go).
//
// This file is the CLI's single import point for both, so the rest of the
// subcommands never reference the examples package.

import (
	"github.com/artex-anything/artex-anything/examples"
)

// devPackFS is the dev pack bundle: manifest, prompts, policies.
var devPackFS = examples.Dev

// devWorkdirFS is the dev pack's golden-run workdir (testdata/tinyrepo).
var devWorkdirFS = examples.TinyrepoFixture

// devPackName is the pack directory `artex init` seeds under PacksDir.
const devPackName = "dev"
