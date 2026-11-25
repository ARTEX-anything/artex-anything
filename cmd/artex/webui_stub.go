package main

// webui_stub.go — documentation of the embedded-UI build seam. This file
// contains no code and no //go:embed directive; it exists so the contract
// lives next to the binary's other build concerns.
//
// Contract:
//
//   - `go build ./...` (no tags) never embeds the UI: the UI is an optional
//     convenience, not the product's defining feature (plan, Stage B). A
//     source checkout without webui/ builds clean.
//   - `-tags embedui` embeds the built UI into `artex serve`'s static
//     handler. The embed directive and the UI-serving handler live in
//     internal/server (webui_embed.go with `//go:build embedui`,
//     `//go:embed all:internal.../webui/dist` under that package; the
//     `all:` prefix keeps Next's `_next/` assets). Without the tag,
//     internal/server/webui_stub.go serves 404s — this is the build the
//     test suite compiles.
//   - scripts/build.sh implements the gate: when webui/ has a package.json
//     AND npm is on PATH, it builds the UI (npm ci && npm run build),
//     stages the export where the embed expects it, and builds with
//     -tags embedui; otherwise it produces the plain binary. Never both —
//     an embedui build with an empty staged dist fails loudly at compile
//     time instead of shipping an empty UI.
