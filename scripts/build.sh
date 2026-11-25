#!/usr/bin/env bash
# build.sh — release builder for the `artex` CLI.
#
# Produces, per platform, dist/<os>-<arch>/artex(.exe) (the layout
# .github/workflows/release.yml archives per platform) plus dist/SHA256SUMS.
#
#   1. CGO_ENABLED=0 cross-build matrix (sqlite driver is pure-Go
#      modernc.org/sqlite; no C toolchain anywhere in the chain):
#      windows/amd64, linux/amd64, linux/arm64, darwin/arm64.
#   2. Version injection: `git describe --tags` when available, else "dev",
#      linked into cmd/artex.Version via -ldflags -X.
#   3. Optional embedded-UI build (-tags embedui): only when webui/ has a
#      buildable frontend (package.json) AND npm is available — the
#      embedded UI is an optional convenience, never the product's defining
#      feature. Without it, plain binaries. Never both: an embedui build
#      with an empty webui/dist must fail at compile time (see
#      cmd/artex/webui_stub.go), not ship an empty UI.
#
# Targets: ARTEX_TARGETS env override ("os/arch os/arch ..."), else the
# full matrix. Works from any cwd; keeps the Go toolchain on PATH even from
# non-interactive shells (same bootstrap as verify.sh).
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

if ! command -v go >/dev/null 2>&1 && [ -d "/c/Program Files/Go/bin" ]; then
    PATH="/c/Program Files/Go/bin:$PATH"
fi
command -v go >/dev/null 2>&1 || { echo "build.sh: 'go' not found on PATH" >&2; exit 1; }

# Default release matrix; override with ARTEX_TARGETS="linux/amd64 ..." .
TARGETS="${ARTEX_TARGETS:-windows/amd64 linux/amd64 linux/arm64 darwin/arm64}"

# Version: tag-accurate when git history exists, else the source default.
# -X main.Version targets the package-main var directly (the full
# import-path form is unreliable across linker versions for cmd packages).
version="$(git -C "$root" describe --tags --always --dirty 2>/dev/null || echo dev)"
ldflags="-s -w -X main.Version=${version}"

# --- optional embedded-UI build ------------------------------------------------
tags=()
if [ -f "$root/webui/package.json" ] && command -v npm >/dev/null 2>&1; then
    echo "==> webui build (npm ci && npm run build)"
    # The webui build produces its static export in webui/dist; the server's
    # embedui-tagged embed reads it from internal/server/webui/dist, so
    # stage a copy there (see internal/server/webui_embed.go).
    (cd "$root/webui" && npm ci && npm run build)
    rm -rf "$root/internal/server/webui/dist"
    mkdir -p "$root/internal/server/webui"
    cp -r "$root/webui/dist" "$root/internal/server/webui/dist"
    tags=(-tags embedui)
else
    if [ -f "$root/webui/package.json" ]; then
        echo "==> webui/ is buildable but npm is unavailable: building WITHOUT the embedded UI"
    else
        echo "==> no buildable webui/: building WITHOUT the embedded UI (plain binaries)"
    fi
fi

# --- cross-build matrix ----------------------------------------------------------
rm -rf "$root/dist"
mkdir -p "$root/dist"

fail=0
for target in $TARGETS; do
    os="${target%/*}"
    arch="${target#*/}"
    name="artex"
    [ "$os" = "windows" ] && name="artex.exe"
    out="dist/${os}-${arch}"
    echo "==> building ${target} -> ${out}/${name}"
    if ! CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -ldflags "$ldflags" "${tags[@]+"${tags[@]}"}" \
        -o "$out/$name" ./cmd/artex; then
        echo "build.sh: build failed for ${target}" >&2
        fail=1
        continue
    fi
done

# --- checksums --------------------------------------------------------------------
echo "==> SHA256SUMS"
# Paths as written (dist/<os>-<arch>/artex...) so `sha256sum -c` works from
# dist/ or the repo root alike.
( cd "$root" && find dist -type f \( -name artex -o -name artex.exe \) -print0 \
    | sort -z \
    | xargs -0 sha256sum > dist/SHA256SUMS )
cat "$root/dist/SHA256SUMS"

if [ "$fail" -ne 0 ]; then
    echo "build.sh: FAILED (see above)" >&2
    exit 1
fi
echo "build.sh: OK (${version})"
