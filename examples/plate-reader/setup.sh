#!/bin/sh

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

# Downloads what the example needs and does not keep in the repository:
#
# - models/plate.pt: a YOLO11n model that finds licence plates
#   (morsetechlab/yolov11-license-plate-detection on Hugging Face, AGPL-3.0,
#   5.5 MB), pinned to a revision and checked;
# - pictures/*.jpg: five photographs of vehicles with plates, from Wikimedia
#   Commons, all CC0 (see the README), 1280 pixels wide.

set -eu
cd "$(dirname "$0")"
UA="servicegraph-examples/1.0 (https://github.com/scc-digitalhub/digitalhub-servicegraph)"
MODEL_URL="https://huggingface.co/morsetechlab/yolov11-license-plate-detection/resolve/251a30d7daedca065f56e04b0af04052c907c68f/license-plate-finetune-v1n.pt"
MODEL_SHA256="0aec75976c56eb6f26dfb274c430620ec65137915ff1ae47c3a48c7af8afb7b2"
COMMONS="https://upload.wikimedia.org/wikipedia/commons/thumb"

mkdir -p models pictures

if [ ! -f models/plate.pt ]; then
	echo "Downloading the plate detector"
	curl -fsSL -o models/plate.pt.part "$MODEL_URL"
	actual=$(shasum -a 256 models/plate.pt.part 2>/dev/null || sha256sum models/plate.pt.part)
	case "$actual" in
	"$MODEL_SHA256"*) mv models/plate.pt.part models/plate.pt ;;
	*) echo "Checksum mismatch for the model" >&2; rm -f models/plate.pt.part; exit 1 ;;
	esac
fi

get() {
	[ -f "pictures/$1" ] || { curl -fsSL -A "$UA" -o "pictures/$1" "$COMMONS/$2"; sleep 1; }
}
get iveco-ostuni.jpg "2/22/Iveco_Daily_30-8_in_Ostuni%2C_Italy_%281%29.jpg/1280px-Iveco_Daily_30-8_in_Ostuni%2C_Italy_%281%29.jpg"
get hymer-azay.jpg "7/78/Mercedes-Benz_Hymer_S700_in_Azay-le-Rideau%2C_France_%282%29.jpg/1280px-Mercedes-Benz_Hymer_S700_in_Azay-le-Rideau%2C_France_%282%29.jpg"
get tractor-plate.jpg "d/df/Old_French_tractor_plate_%2846521207512%29.jpg/1280px-Old_French_tractor_plate_%2846521207512%29.jpg"
get lt28-paimpol.jpg "8/88/Volkswagen_LT28_in_Paimpol%2C_France.jpg/1280px-Volkswagen_LT28_in_Paimpol%2C_France.jpg"
get t2-paimpol.jpg "9/9d/Volkswagen_Transporter_T2_in_Paimpol%2C_France.jpg/1280px-Volkswagen_Transporter_T2_in_Paimpol%2C_France.jpg"

echo "Ready: models/plate.pt, pictures/"
