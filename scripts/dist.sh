#!/bin/sh
# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

# Builds the release archives of the servicegraph binary: one per platform,
# and a file of SHA-256 checksums (see `make dist`, and the release workflow,
# which uploads them to the GitHub release).
#
#   scripts/dist.sh [version] [output folder]
#
# The archives are named without the version (servicegraph_<os>_<arch>.tar.gz,
# .zip for Windows), so that the address of the latest one does not change:
# https://github.com/<repository>/releases/latest/download/<archive>. That is
# what scripts/install.sh downloads.
#
# This is the default build: pure Go, no cgo, so every platform is built from
# any machine. The media variant (H.264, libjpeg-turbo) needs C libraries of
# the target platform and is distributed as a container image only.
set -eu

VERSION="${1:-dev}"
DIST="${2:-dist}"
PLATFORMS="${DIST_PLATFORMS:-linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64}"

cd "$(dirname "$0")/.."
rm -rf "$DIST"
mkdir -p "$DIST"

for platform in $PLATFORMS; do
    os="${platform%/*}"
    arch="${platform#*/}"
    name="servicegraph_${os}_${arch}"
    binary="servicegraph"
    [ "$os" = "windows" ] && binary="servicegraph.exe"

    echo "building $name ($VERSION)"
    stage="$DIST/$name"
    mkdir -p "$stage"
    CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
        go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o "$stage/$binary" .
    cp LICENSE README.md "$stage/"

    if [ "$os" = "windows" ]; then
        (cd "$stage" && zip -q "../$name.zip" "$binary" LICENSE README.md)
    else
        tar -C "$stage" -czf "$DIST/$name.tar.gz" "$binary" LICENSE README.md
    fi
    rm -rf "$stage"
done

# sha256sum on Linux, shasum on macOS: the same output format.
cd "$DIST"
if command -v sha256sum >/dev/null 2>&1; then
    sha256sum servicegraph_* > checksums.txt
else
    shasum -a 256 servicegraph_* > checksums.txt
fi
echo "archives and checksums.txt are in $DIST/"
