#!/usr/bin/env bash
# Build the relay-enabled filebrowser for every deployment target.
#
#   scripts/build-relay.sh            # version defaults to relay-v1.0.0-<short sha>
#   RELAY_VERSION=v1.0.1 scripts/build-relay.sh
#
# Output: backend/dist/relay/<name>[-<arch>]{,.exe} plus SHA256SUMS.
# Prerequisites: the same toolchain as `make build` (Go from go.mod, Node 26+).
# The frontend is built and embedded first when frontend/dist is missing or
# REBUILD_FRONTEND=1 is set.
set -euo pipefail

cd "$(dirname "$0")/.."

VERSION="${RELAY_VERSION:-relay-v1.0.0-$(git rev-parse --short HEAD 2>/dev/null || echo dev)}"
COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo unknown)"
TARGETS="${RELAY_TARGETS:-linux/amd64 linux/arm64 windows/amd64 windows/arm64 darwin/arm64}"
OUT="backend/dist/relay"

if [ "${REBUILD_FRONTEND:-0}" = "1" ] || [ ! -f frontend/dist/public/index.html ]; then
  echo "==> building frontend"
  make build-frontend
fi
echo "==> embedding frontend"
make embed-frontend

LDFLAGS="-s -w \
  -X github.com/gtsteffaniak/filebrowser/backend/internal/version.Version=${VERSION} \
  -X github.com/gtsteffaniak/filebrowser/backend/internal/version.CommitSHA=${COMMIT}"

mkdir -p "$OUT"

for target in $TARGETS; do
  os="${target%/*}"
  arch="${target#*/}"
  ext=""
  name="filebrowser-${os}-${arch}"
  [ "$os" = "windows" ] && ext=".exe"
  # Match goreleaser's flat naming: no arch suffix for amd64.
  [ "$arch" = "amd64" ] && name="filebrowser-${os}"
  echo "==> building ${target} -> ${OUT}/${name}${ext}"
  rm -f "$OUT/${name}${ext}"   # only this target; other architectures are kept
  (cd backend && CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -tags analytics -ldflags "$LDFLAGS" -o "../${OUT}/${name}${ext}" .)
done

echo "==> checksums"
# sha256sum is the Linux name, shasum -a 256 the macOS one; on Linux shasum only
# ships with perl, so minimal images lack it. Both print "<hash>  <file>",
# which keeps SHA256SUMS verifiable with `sha256sum -c` on any server.
digest256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$@"
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$@"
  else
    echo "==> need sha256sum (Linux) or shasum (macOS)" >&2
    return 1
  fi
}
(cd "$OUT" && digest256 $(ls filebrowser-* | grep -v '\.tar$') > SHA256SUMS && cat SHA256SUMS)
echo "==> done: ${VERSION} (${COMMIT})"
