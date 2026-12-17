<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# A model that returns a picture

Every frame of a video stream is redrawn by a style transfer model in the manner of a mosaic, and served back as a live MJPEG stream. The model takes a picture as a tensor and returns a picture as a tensor. The graph converts between the two itself, with no service written for it, and the frames never pass through JSON.

- [`pipeline.yaml`](pipeline.yaml): the stream, at http://localhost:7777/stream.
- [`pipeline-image.yaml`](pipeline-image.yaml): one picture in, the picture in mosaic style out.

```
MJPEG stream ──▶ media: resize 224×224, to_tensor ──▶ openinference (mosaic) ──▶ media: from_tensor, resize ──▶ MJPEG stream
                 [1, 3, 224, 224] FP32, 0 to 255       output1 as a part         448×448 JPEG
```

What it shows:

- **`from_tensor`**: the output of a model made a picture again (no other example uses it).
- **Tensors that travel as tensors**: the tensor made by the media node is the content of the event, and the OpenInference node sends it to the model's input of the same name as it is. The model's output comes back as the named part `output1`, which the next media node reads. Neither is written as JSON.
- **A model server without code for the model**: the [ONNX server](../onnx-server/) serves the file over the Open Inference Protocol with Triton's server.

Inspired by Savant's `super_resolution` and `animegan` samples and the MediaPipe face stylizer.

## Set up

From this folder:

```sh
./setup.sh
docker compose up -d
```

`setup.sh` downloads `models/mosaic.onnx`: the "mosaic" model of [fast neural style transfer](https://github.com/onnx/models/tree/main/validated/vision/style_transfer/fast_neural_style) from the ONNX model zoo (BSD-3-Clause, 6.7 MB), pinned to a commit and checked against its SHA-256. The model was trained by the PyTorch examples on COCO 2014. It takes and returns `[1, 3, 224, 224]` RGB values from 0 to 255.

`docker compose up -d` starts:

| Service | Port | What it is |
|---|---|---|
| `go2rtc` | 1985 | Plays the street scene of the [pipeline](../pipeline/) example (`../pipeline/config/video.mp4`) in a loop, as the MJPEG stream `street` |
| `onnx-server` | 8001 (gRPC), 8000 (HTTP) | Serves `models/mosaic.onnx` as the model `mosaic`; built from [`../onnx-server`](../onnx-server/) the first time (about 0.6 GB) |

## Run

From the repository root, the stream:

```sh
./servicegraph examples/frame-to-frame/pipeline.yaml
```

Open http://localhost:7777/stream. Or one picture:

```sh
./servicegraph examples/frame-to-frame/pipeline-image.yaml
curl --data-binary @examples/label_replacement/dogs.jpg -H 'Content-Type: image/jpeg' \
  http://localhost:8080/ -o mosaic.jpg
```

Run on 17 December 2026 on an Apple M4 Pro, with the services in Podman 5.8 (linux/arm64, CPU only). The stream ran at the 10 frames a second the graph takes from it (`frame_interval: 3` of 30): in 23 seconds, 228 frames went through the model, in 64 ms each on average, and the queue dropped none. A picture took 0.08 to 0.16 s once the server was warm, 0.33 s the first time.

## How the graph works

1. `to-tensor`, a media node: `resize` to 224 × 224 with `mode: fill`, which keeps the proportions and cuts the sides; `to_tensor` with the model's input name, `input1`, `FP32` in the layout `NCHW`. `scale` is left at 1, as the model takes values from 0 to 255. A queue of one that drops the oldest frame keeps the graph on the latest frame when the model is slower than the stream.
2. `mosaic`, an OpenInference node: the content of the event is a tensor named like the model's input, so it is sent as it is. The output tensor comes back as the named part `output1`.
3. `to-picture`, a media node on `parts.output1`: `from_tensor` (values outside 0 to 255 are clamped), `resize` to 448 × 448 for viewing, `encode` to JPEG for the MJPEG sink.

## Things to try

- **Another style**: the model zoo has `candy`, `pointilism`, `rain-princess` and `udnie` next to `mosaic`. Put the file in `models/` (the model takes the file's name) and change `model_name`.
- **A faster frame rate**: `input.frame_interval=1` sends all 30 frames a second. The queue in front of the model then drops what it cannot take, and `servicegraph_queue_dropped_total{node="to-tensor"}` counts them.

## Ports

1985 (go2rtc), 8000 and 8001 (the model server), 7777 (the stream), 8080 (`pipeline-image.yaml`), 8090 (health). If 8001 is taken, change the left-hand side of its mapping in `docker-compose.yml` and start the graph with `mosaic.address=localhost:<port>`. [ppe-compliance](../ppe-compliance/) uses 1985 too, and [pose-triton](../pose-triton/) and [sound-alarm](../sound-alarm/) the model server's ports: run one at a time.

## Clean up

```sh
docker compose down
rm -rf models
```
