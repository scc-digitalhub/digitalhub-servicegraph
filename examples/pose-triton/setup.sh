#!/bin/sh

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

# Makes what the example needs and does not keep in the repository:
#
# - models/pose.onnx: Ultralytics' YOLOv8n-pose (AGPL-3.0), exported to ONNX
#   with non-maximum suppression inside the model, so that its output is the
#   people found, not 8,400 candidates to sort out. The export runs in the
#   detector image of the detections_consensus example, which has Ultralytics
#   (built if it is not there); Ultralytics downloads the weights (6.5 MB).
# - go2rtc/lying-1.jpg, go2rtc/lying-2.jpg: two public-domain photographs of
#   people lying down, from Wikimedia Commons (see the README).
# - go2rtc/scene.mp4: the street scene of the "pipeline" example (15 s, people
#   upright) followed by the two photographs (5 s each), made with the FFmpeg
#   of the go2rtc image.
#
# Needs curl and docker.

set -eu
cd "$(dirname "$0")"
DOCKER="${DOCKER:-docker}"
IMAGE="servicegraph-examples/detector:latest"
UA="servicegraph-examples/1.0 (https://github.com/scc-digitalhub/digitalhub-servicegraph)"

mkdir -p models go2rtc

if [ ! -f models/pose.onnx ]; then
	if ! "$DOCKER" image inspect "$IMAGE" > /dev/null 2>&1; then
		echo "Building $IMAGE"
		"$DOCKER" build -t "$IMAGE" -f ../detections_consensus/Dockerfile-obj-det ../detections_consensus
	fi
	echo "Exporting YOLOv8n-pose to ONNX"
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	"$DOCKER" run --rm -v "$tmp:/out" -w /out "$IMAGE" python -c "
from ultralytics import YOLO
YOLO('yolov8n-pose.pt').export(format='onnx', imgsz=640, nms=True, max_det=300, simplify=True)
"
	cp "$tmp/yolov8n-pose.onnx" models/pose.onnx
	chmod 644 models/pose.onnx
fi

if [ ! -f go2rtc/lying-2.jpg ]; then
	echo "Downloading two photographs from Wikimedia Commons"
	curl -fsSL -A "$UA" -o go2rtc/lying-1.jpg \
		"https://upload.wikimedia.org/wikipedia/commons/thumb/4/4b/Helen_yoga2.jpg/1280px-Helen_yoga2.jpg"
	curl -fsSL -A "$UA" -o go2rtc/lying-2.jpg \
		"https://upload.wikimedia.org/wikipedia/commons/thumb/f/f0/USS_Theodore_Roosevelt_operations_150920-N-CH038-050.jpg/1280px-USS_Theodore_Roosevelt_operations_150920-N-CH038-050.jpg"
fi

if [ ! -f go2rtc/scene.mp4 ]; then
	echo "Making go2rtc/scene.mp4"
	"$DOCKER" run --rm -v "$PWD/go2rtc:/config" -v "$PWD/../pipeline/config/video.mp4:/media/video.mp4:ro" \
		--entrypoint ffmpeg alexxit/go2rtc -loglevel error -y \
		-i /media/video.mp4 \
		-loop 1 -t 5 -i /config/lying-1.jpg \
		-loop 1 -t 5 -i /config/lying-2.jpg \
		-filter_complex "\
[0:v]fps=30,scale=960:540,setsar=1[a];\
[1:v]fps=30,scale=960:540:force_original_aspect_ratio=decrease,pad=960:540:(ow-iw)/2:(oh-ih)/2,setsar=1[b];\
[2:v]fps=30,scale=960:540:force_original_aspect_ratio=decrease,pad=960:540:(ow-iw)/2:(oh-ih)/2,setsar=1[c];\
[a][b][c]concat=n=3:v=1:a=0,format=yuv420p[v]" \
		-map "[v]" -an -c:v libx264 -g 30 /config/scene.mp4
	chmod 644 go2rtc/scene.mp4
fi

echo "Ready: models/pose.onnx, go2rtc/scene.mp4"
