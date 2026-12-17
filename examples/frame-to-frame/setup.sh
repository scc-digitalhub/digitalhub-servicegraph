#!/bin/sh

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

# Downloads the model of the example, which is not kept in the repository:
# models/mosaic.onnx, the "mosaic" fast neural style transfer model of the ONNX
# model zoo (BSD-3-Clause, 6.7 MB), pinned to a commit and checked.

set -eu
cd "$(dirname "$0")"

URL="https://media.githubusercontent.com/media/onnx/models/4c46cd00fbdb7cd30b6c1c17ab54f2e1f4f7b177/validated/vision/style_transfer/fast_neural_style/model/mosaic-9.onnx"
SHA256="fa646dedade881243f8d5a2ceb7de2b93675b21fc24f7482894ac4851a9a0a47"

mkdir -p models
if [ ! -f models/mosaic.onnx ]; then
	echo "Downloading the mosaic style transfer model"
	curl -fsSL -o models/mosaic.onnx.part "$URL"
	actual=$(shasum -a 256 models/mosaic.onnx.part 2>/dev/null || sha256sum models/mosaic.onnx.part)
	case "$actual" in
	"$SHA256"*) mv models/mosaic.onnx.part models/mosaic.onnx ;;
	*) echo "Checksum mismatch for the model" >&2; rm -f models/mosaic.onnx.part; exit 1 ;;
	esac
fi
echo "Ready: models/mosaic.onnx"
