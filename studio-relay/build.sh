#!/bin/sh
# Builds studio-relay for Windows, macOS and Linux into dist/ (with LICENSE, NOTICE and THIRD-PARTY-NOTICES).
# The development mock (mockace) goes to dist/dev/ and is not part of what is handed out
# (its name contains "ACE").
# Needs Go 1.27+ (on PATH, or the copy in ../.tools/go).
set -eu
cd "$(dirname "$0")"
VERSION="${VERSION:-0.2.0}"

if ! command -v go >/dev/null 2>&1; then
  for g in ../.tools/go/bin/go ../.tools/go/bin/go.exe; do
    if [ -x "$g" ]; then
      GOROOT_DIR="$(cd "$(dirname "$g")/.." && pwd)"
      PATH="$GOROOT_DIR/bin:$PATH"
      TOOLS="$(cd ../.tools && pwd)"
      export GOPATH="$TOOLS/gopath" GOMODCACHE="$TOOLS/gopath/pkg/mod" GOCACHE="$TOOLS/gocache" GOTELEMETRY=off
      break
    fi
  done
fi
command -v go >/dev/null 2>&1 || { echo "Go was not found. Install Go 1.27 or newer from https://go.dev/dl/" >&2; exit 1; }
export GOTOOLCHAIN=local CGO_ENABLED=0

mkdir -p dist dist/dev
rm -f dist/mockace-*   # older builds put the mock next to the relay
# old builds must not stay among what is handed out (renamed or dropped targets)
rm -f dist/studio-relay-* dist/tabband-relay-* dist/dev/mockace-*
cp THIRD-PARTY-NOTICES LICENSE NOTICE dist/
for target in windows-amd64 windows-arm64 darwin-arm64 darwin-amd64 linux-amd64 linux-arm64; do
  os="${target%-*}"
  arch="${target#*-}"
  ext=""
  [ "$os" = "windows" ] && ext=".exe"
  for prog in studio-relay mockace; do
    out="dist/$prog-$target$ext"
    [ "$prog" = "mockace" ] && out="dist/dev/$prog-$target$ext"
    echo "building $out"
    GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$out" "./cmd/$prog"
  done
done
# The windowed build (no console window; it logs to relay.log in the settings folder).
# Started with no arguments it opens the app page. Same program, different Windows subsystem.
for arch in amd64 arm64; do
  out="dist/tabband-relay-windows-$arch.exe"
  echo "building $out (windowed)"
  GOOS=windows GOARCH="$arch" go build -trimpath -ldflags "-s -w -H windowsgui -X main.version=$VERSION" -o "$out" ./cmd/studio-relay
done
echo "done: dist/"
