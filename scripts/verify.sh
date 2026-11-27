#!/usr/bin/env bash
# verify.sh — the local quality gate for ARTEX-anything.
#
# Runs the same checks as CI (.github/workflows/ci.yml), minus -race:
#   0. tracked binaries: no *.exe/*.dll/*.so/*.dylib in git's index
#   1. gofmt: no unformatted files (alignment/format is enforced, not judged)
#   2. go vet ./...
#   3. go build ./...
#   4. CGO_ENABLED=0 go test -count=1 ./...
#
# `go test -race` runs in CI only: the design machine has no C toolchain
# (CGO_ENABLED=0), and -race requires cgo. See ci.yml for the CI side.
#
# Works from any cwd: resolves the repo root from the script's location.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

# Keep the Go toolchain on PATH even when invoked from non-interactive
# shells (cron, CI without a login profile).
if ! command -v go >/dev/null 2>&1 && [ -d "/c/Program Files/Go/bin" ]; then
    PATH="/c/Program Files/Go/bin:$PATH"
fi
command -v go >/dev/null 2>&1 || { echo "verify.sh: 'go' not found on PATH" >&2; exit 1; }

fail=0

echo "==> tracked binaries (step 0)"
# A committed binary rots instantly and bloats clones forever; also the
# exact check CI runs. Skipped gracefully when git is unavailable (or the
# tree is not a work tree) — gofmt/vet/build/test still apply.
if command -v git >/dev/null 2>&1 && git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    tracked_bins="$(git ls-files | grep -E '\.(exe|dll|so|dylib)$' || true)"
    if [ -n "$tracked_bins" ]; then
        echo "tracked binaries found in git's index:" >&2
        printf '%s\n' "$tracked_bins" >&2
        echo "remove them: git rm --cached <file> (and check .gitignore)" >&2
        fail=1
    else
        echo "    clean"
    fi
else
    echo "    skipped (git unavailable or not a work tree)"
fi

echo "==> embedded UI staging freshness"
# The embedui build embeds internal/server/webui/dist — a STAGED COPY of
# webui/dist (scripts/build.sh refreshes it before building). A stale staged
# copy ships an old UI from a fresh binary with zero test failures — exactly
# the class of mistake a gate exists to catch. Compare the export's
# chunk manifest: any drift means the staging is behind webui/dist.
if [ -d webui/dist/_next ] && [ -d internal/server/webui/dist/_next ]; then
    if ! diff -q \
        <(cd webui/dist && find _next/static/chunks -name '*.js' | sort) \
        <(cd internal/server/webui/dist && find _next/static/chunks -name '*.js' | sort) >/dev/null; then
        echo "internal/server/webui/dist is stale relative to webui/dist" >&2
        echo "re-stage it: rm -rf internal/server/webui/dist && cp -r webui/dist internal/server/webui/dist" >&2
        echo "(or just run scripts/build.sh, which stages before building)" >&2
        fail=1
    else
        echo "    fresh"
    fi
else
    echo "    skipped (webui/dist or staged copy not built yet)"
fi

echo "==> gofmt"
unformatted="$(gofmt -l .)"
if [ -n "$unformatted" ]; then
    echo "gofmt found unformatted files:" >&2
    printf '%s\n' "$unformatted" >&2
    echo "run: gofmt -w <files>  (or: gofmt -l . && gofmt -w .)" >&2
    fail=1
else
    echo "    clean"
fi

echo "==> go vet ./..."
go vet ./...

echo "==> staticcheck (when installed)"
# CI runs staticcheck repo-wide; locally it is opt-in so the gate works on
# machines without the tool installed. `go install honnef.co/go/tools/cmd/staticcheck@latest`
if command -v staticcheck >/dev/null 2>&1; then
    staticcheck ./...
else
    if [ -x "$(go env GOPATH)/bin/staticcheck.exe" ]; then
        "$(go env GOPATH)/bin/staticcheck.exe" ./...
    elif [ -x "$(go env GOPATH)/bin/staticcheck" ]; then
        "$(go env GOPATH)/bin/staticcheck" ./...
    else
        echo "    skipped (staticcheck not installed)"
    fi
fi

echo "==> go build ./..."
go build ./...

echo "==> go test -count=1 ./... (CGO_ENABLED=0)"
CGO_ENABLED=0 go test -count=1 ./...

if [ "$fail" -ne 0 ]; then
    echo "verify.sh: FAILED (see output above)" >&2
    exit 1
fi
echo "verify.sh: OK"
