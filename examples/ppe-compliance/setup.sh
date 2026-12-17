#!/bin/sh

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

# Downloads what the example needs and does not keep in the repository:
#
# - models/hardhat.pt: a YOLOv8n model that finds heads with and without a hard
#   hat (keremberke/yolov8n-hard-hat-detection on Hugging Face, 6 MB);
# - go2rtc/frames/*.jpg and go2rtc/site.mp4: eight pictures of the test split of
#   the Hard Hats dataset (CC BY 4.0), and a looping video made of them. The
#   archive of the split (114 MB) is downloaded once and deleted afterwards.
#
# Both are pinned to a revision. Needs curl, unzip and docker (the video is
# made with the FFmpeg of the go2rtc image).

set -eu
cd "$(dirname "$0")"

MODEL_URL="https://huggingface.co/keremberke/yolov8n-hard-hat-detection/resolve/287bafa2feb311ee45d21f9e9b33315ff6ff955d/best.pt"
MODEL_SHA256="05ed3a517485292d42d6eb6c9be3987ea51cd162e04807d2741eadcac8a19e6c"
DATASET_URL="https://huggingface.co/datasets/keremberke/hard-hat-detection/resolve/694c61350faf9a6622586d6cf50f45e1631862dc/data/test.zip"
DOCKER="${DOCKER:-docker}"

FRAMES="
001329_jpg.rf.cd268c155f106f4a9b4cee164215aca7.jpg
003572_jpg.rf.ea8641f6a902dfbb5610f20a4dd89412.jpg
003667_jpg.rf.9ede5ad2f5720b056f579e60f64b0e09.jpg
ppe_0130_jpg.rf.40b8c6420da8b98c40c7d0f6bfe120e6.jpg
003673_jpg.rf.dee5ea170e4805125f8345f330b4bccf.jpg
003555_jpg.rf.323f57d3f9870327d3c634f64103dae9.jpg
000331_jpg.rf.b5747b85e1a8088b479910bd32750747.jpg
001848_jpg.rf.a2531d884283b0974be7d4817f35f0a4.jpg
"

mkdir -p models go2rtc/frames

if [ ! -f models/hardhat.pt ]; then
	echo "Downloading the hard-hat model"
	curl -fsSL -o models/hardhat.pt.part "$MODEL_URL"
	actual=$(shasum -a 256 models/hardhat.pt.part 2>/dev/null || sha256sum models/hardhat.pt.part)
	case "$actual" in
	"$MODEL_SHA256"*) mv models/hardhat.pt.part models/hardhat.pt ;;
	*) echo "Checksum mismatch for the model" >&2; rm -f models/hardhat.pt.part; exit 1 ;;
	esac
fi

if [ ! -f go2rtc/frames/08.jpg ]; then
	echo "Downloading the test split of the Hard Hats dataset (114 MB)"
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	curl -fsSL -o "$tmp/test.zip" "$DATASET_URL"
	i=0
	for name in $FRAMES; do
		i=$((i + 1))
		unzip -p "$tmp/test.zip" "$name" > "go2rtc/frames/$(printf %02d $i).jpg"
	done
fi

if [ ! -f go2rtc/site.mp4 ]; then
	echo "Making go2rtc/site.mp4: each picture for 3 seconds, 10 frames a second"
	"$DOCKER" run --rm -v "$PWD/go2rtc:/config" --entrypoint ffmpeg alexxit/go2rtc \
		-loglevel error -y -framerate 1/3 -i /config/frames/%02d.jpg \
		-vf "fps=10,format=yuv420p" -c:v libx264 -g 10 /config/site.mp4
	chmod 644 go2rtc/site.mp4
fi

echo "Ready: models/hardhat.pt, go2rtc/frames/, go2rtc/site.mp4"
