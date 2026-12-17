#!/bin/sh

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

# Makes what the example needs and does not keep in the repository:
#
# - models/yamnet.onnx: Google's YAMNet sound classifier (Apache-2.0), as
#   converted to ONNX in audiomagic/yamnet-onnx on Hugging Face (16 MB), with
#   its list of the 521 classes, pinned to a revision and checked;
# - go2rtc/siren.ogg: a fire engine's siren, recorded by Konrad Gutkowski for
#   Work With Sounds (CC BY 4.0, Wikimedia Commons);
# - go2rtc/scene.wav: 32 seconds at 16 kHz: speech (the recording of the asr
#   example, 10 s), a smoke alarm (beeps at 3.1 kHz, made here, 8 s),
#   silence (2 s) and the siren (12 s). Made with the FFmpeg of the go2rtc
#   image.
#
# Needs curl and docker.

set -eu
cd "$(dirname "$0")"
DOCKER="${DOCKER:-docker}"
UA="servicegraph-examples/1.0 (https://github.com/scc-digitalhub/digitalhub-servicegraph)"
REPO="https://huggingface.co/audiomagic/yamnet-onnx/resolve/f25b741c2f0bdc6d7e6db24b5fddda23347dbafd"
SHA256="d3835ffbbd4a1bb3e777f0ca217b5007907f5171dd5d17c4236b95b2af8f908e"

mkdir -p models go2rtc

if [ ! -f models/yamnet.onnx ]; then
	echo "Downloading YAMNet"
	curl -fsSL -o models/yamnet.onnx.part "$REPO/yamnet.onnx"
	actual=$(shasum -a 256 models/yamnet.onnx.part 2>/dev/null || sha256sum models/yamnet.onnx.part)
	case "$actual" in
	"$SHA256"*) mv models/yamnet.onnx.part models/yamnet.onnx ;;
	*) echo "Checksum mismatch for the model" >&2; rm -f models/yamnet.onnx.part; exit 1 ;;
	esac
	curl -fsSL -o models/yamnet_class_map.csv "$REPO/yamnet_class_map.csv"
fi

if [ ! -f go2rtc/siren.ogg ]; then
	echo "Downloading the siren from Wikimedia Commons"
	curl -fsSL -A "$UA" -o go2rtc/siren.ogg \
		"https://upload.wikimedia.org/wikipedia/commons/4/47/WWS_Fireenginesiren.ogg"
fi

if [ ! -f go2rtc/scene.wav ]; then
	echo "Making go2rtc/scene.wav"
	"$DOCKER" run --rm -v "$PWD/go2rtc:/config" -v "$PWD/../asr/go2rtc/male_0_kmh.mp3:/media/speech.mp3:ro" \
		--entrypoint ffmpeg alexxit/go2rtc -loglevel error -y \
		-i /media/speech.mp3 \
		-f lavfi -t 8 -i 'aevalsrc=0.6*sin(2*PI*3100*t)*lt(mod(t\,1)\,0.5):s=16000' \
		-f lavfi -t 2 -i 'anullsrc=r=16000:cl=mono' \
		-i /config/siren.ogg \
		-filter_complex "\
[0:a]atrim=0:10,aformat=sample_rates=16000:channel_layouts=mono,asetpts=PTS-STARTPTS[a];\
[1:a]aformat=sample_rates=16000:channel_layouts=mono[b];\
[2:a]aformat=sample_rates=16000:channel_layouts=mono[c];\
[3:a]atrim=0:12,aformat=sample_rates=16000:channel_layouts=mono,asetpts=PTS-STARTPTS[d];\
[a][b][c][d]concat=n=4:v=0:a=1[out]" \
		-map "[out]" -c:a pcm_s16le /config/scene.wav
	chmod 644 go2rtc/scene.wav
fi

echo "Ready: models/yamnet.onnx, go2rtc/scene.wav"
