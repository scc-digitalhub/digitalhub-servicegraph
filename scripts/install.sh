#!/bin/sh
# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

# Installs the servicegraph binary on Linux or macOS from a GitHub release:
#
#   curl -fsSL https://raw.githubusercontent.com/scc-digitalhub/digitalhub-servicegraph/main/scripts/install.sh | sh
#
# It downloads the archive of this machine's platform, checks it against the
# checksums of the release, and puts the binary in a folder of the PATH. It
# does not use sudo: run it as a user who can write to the folder, or choose
# another folder.
#
# Settings (environment variables):
#   SERVICEGRAPH_VERSION      release to install: its tag (default: the latest)
#   SERVICEGRAPH_INSTALL_DIR  folder for the binary (default: /usr/local/bin when
#                             it can be written to, otherwise ~/.local/bin)
#   SERVICEGRAPH_BASE_URL     where the archives and checksums.txt are, in place
#                             of the GitHub release (a mirror, a local folder
#                             served over HTTP)
#
# With a pipe, pass them to sh, not to curl:
#   curl -fsSL .../install.sh | SERVICEGRAPH_VERSION=<tag> sh
#
# This is the default build. The media variant (H.264, libjpeg-turbo) is
# distributed as a container image only: see "Build Variants" in the README.
#
# Everything is in main, called on the last line: a download cut short runs
# nothing.
set -eu

REPOSITORY="scc-digitalhub/digitalhub-servicegraph"

fail() {
    echo "install.sh: $*" >&2
    exit 1
}

main() {
    # ─── Platform ────────────────────────────────────────────────────────────

    case "$(uname -s)" in
        Linux) os="linux" ;;
        Darwin) os="darwin" ;;
        MINGW* | MSYS* | CYGWIN*)
            fail "on Windows, download servicegraph_windows_amd64.zip or servicegraph_windows_arm64.zip from https://github.com/$REPOSITORY/releases" ;;
        *) fail "unsupported operating system: $(uname -s)" ;;
    esac

    case "$(uname -m)" in
        x86_64 | amd64) arch="amd64" ;;
        arm64 | aarch64) arch="arm64" ;;
        *) fail "unsupported architecture: $(uname -m)" ;;
    esac

    archive="servicegraph_${os}_${arch}.tar.gz"

    # ─── Where from, where to ────────────────────────────────────────────────

    version="${SERVICEGRAPH_VERSION:-latest}"
    if [ -n "${SERVICEGRAPH_BASE_URL:-}" ]; then
        base="${SERVICEGRAPH_BASE_URL%/}"
    elif [ "$version" = "latest" ]; then
        base="https://github.com/$REPOSITORY/releases/latest/download"
    else
        base="https://github.com/$REPOSITORY/releases/download/$version"
    fi

    dir="${SERVICEGRAPH_INSTALL_DIR:-}"
    if [ -z "$dir" ]; then
        if [ -d /usr/local/bin ] && [ -w /usr/local/bin ]; then
            dir="/usr/local/bin"
        else
            dir="$HOME/.local/bin"
        fi
    fi

    # ─── Tools ───────────────────────────────────────────────────────────────

    if command -v curl >/dev/null 2>&1; then
        download() { curl -fsSL --retry 3 -o "$2" "$1"; }
    elif command -v wget >/dev/null 2>&1; then
        download() { wget -q -O "$2" "$1"; }
    else
        fail "curl or wget is needed to download the release"
    fi

    if command -v sha256sum >/dev/null 2>&1; then
        sha256() { sha256sum "$1" | cut -d ' ' -f 1; }
    elif command -v shasum >/dev/null 2>&1; then
        sha256() { shasum -a 256 "$1" | cut -d ' ' -f 1; }
    else
        fail "sha256sum or shasum is needed to check the download"
    fi

    command -v tar >/dev/null 2>&1 || fail "tar is needed to unpack the release"

    # ─── Download, check, install ────────────────────────────────────────────

    tmp="$(mktemp -d)"
    trap 'rm -rf "$tmp"' EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM

    echo "Downloading $base/$archive"
    download "$base/$archive" "$tmp/$archive" ||
        fail "could not download $base/$archive (is there a release with binaries for $os/$arch?)"
    download "$base/checksums.txt" "$tmp/checksums.txt" ||
        fail "could not download $base/checksums.txt"

    # A line of checksums.txt: "<sha256>  <file>" ("*<file>" in binary mode).
    expected="$(awk -v file="$archive" '{ name = $2; sub(/^\*/, "", name); if (name == file) print $1 }' "$tmp/checksums.txt")"
    [ -n "$expected" ] || fail "checksums.txt has no entry for $archive"
    actual="$(sha256 "$tmp/$archive")"
    [ "$expected" = "$actual" ] ||
        fail "checksum mismatch for $archive: expected $expected, got $actual"

    tar -xzf "$tmp/$archive" -C "$tmp" servicegraph

    mkdir -p "$dir" 2>/dev/null || fail "cannot create $dir: set SERVICEGRAPH_INSTALL_DIR to a folder you can write to"
    [ -w "$dir" ] || fail "cannot write to $dir: set SERVICEGRAPH_INSTALL_DIR to a folder you can write to"
    # Written next to its place and renamed, so that a running servicegraph is
    # replaced in one step.
    cp "$tmp/servicegraph" "$dir/.servicegraph.new"
    chmod 755 "$dir/.servicegraph.new"
    mv -f "$dir/.servicegraph.new" "$dir/servicegraph"

    installed="$("$dir/servicegraph" --version)" ||
        fail "$dir/servicegraph was installed and does not run: is the archive for this platform?"
    echo "Installed $installed in $dir"
    case ":$PATH:" in
        *":$dir:"*) ;;
        *) echo "$dir is not in your PATH: add it, for instance with  export PATH=\"$dir:\$PATH\"" ;;
    esac
}

main "$@"
