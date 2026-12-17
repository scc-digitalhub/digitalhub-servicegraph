#!/bin/sh

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

# Downloads the reranker, which is not kept in the repository:
# models/reranker.gguf, BAAI's bge-reranker-v2-m3 (Apache-2.0, multilingual)
# quantized to 4 bits (Q4_K_M, 438 MB) in GGUF by gpustack, pinned to a
# revision and checked. llama.cpp's server runs it.

set -eu
cd "$(dirname "$0")"

URL="https://huggingface.co/gpustack/bge-reranker-v2-m3-GGUF/resolve/3093af03b1a635e67b084b1d8c03c5f5e020fd05/bge-reranker-v2-m3-Q4_K_M.gguf"
SHA256="e186a244ed455b4ab66ec64339ce7427a6ae13f5c0b5e544de96e50f0f8b3673"

mkdir -p models
if [ ! -f models/reranker.gguf ]; then
	echo "Downloading the reranker (438 MB)"
	curl -fsSL -o models/reranker.gguf.part "$URL"
	actual=$(shasum -a 256 models/reranker.gguf.part 2>/dev/null || sha256sum models/reranker.gguf.part)
	case "$actual" in
	"$SHA256"*) mv models/reranker.gguf.part models/reranker.gguf ;;
	*) echo "Checksum mismatch for the reranker" >&2; rm -f models/reranker.gguf.part; exit 1 ;;
	esac
fi
echo "Ready: models/reranker.gguf"
