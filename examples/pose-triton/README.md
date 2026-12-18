<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# People lying down, seen by a pose model on an inference server

A camera is watched by a pose model. For each person the model gives a box and 17 keypoints (nose, eyes, shoulders, wrists, hips, knees, ankles). The graph decides whether the person is upright or lying down, posts an alert when someone is lying down, and serves the frames with the people and their keypoints drawn as a live MJPEG stream. A fall, or someone unwell on the floor of a shop or a care home, is the kind of event such a camera watches for.

There is no code of our own between the camera and the model, or between the model and the alert:

```
RTSP ──▶ media: letterbox 640×640, to_tensor ──▶ openinference (pose) ──▶ output_expr: people, keypoints, posture
camera   [1, 3, 640, 640] FP32, 0 to 1            [1, 300, 57]            back in the frame's coordinates
                                                                                    │
                                     MJPEG stream ◀── draw ◀── switch ── lying ──▶ POST alert
```

What it shows:

- **The frame to the model as a tensor**: a media node letterboxes the frame to 640 × 640 and makes the input tensor, the same preprocessing Ultralytics does in Python, so no preprocessing service is needed.
- **A model's output tensor read in an expression**: the output of YOLOv8n-pose, `[1, 300, 57]`, is turned into people with boxes and keypoints in the coordinates of the frame, undoing the letterbox.
- **A model server with no code for the model**: the [ONNX server](../onnx-server/) serves the exported model over the Open Inference Protocol with Triton's server. A Triton or KServe server with the same `.onnx` file works the same way.

Inspired by the MediaPipe pose landmarker samples and by Savant's `keypoint_detection`.

## Set up

From this folder:

```sh
./setup.sh
docker compose up -d
```

`setup.sh` makes what is not kept in the repository:

- `models/pose.onnx`: [Ultralytics YOLOv8n-pose](https://docs.ultralytics.com/tasks/pose/) (AGPL-3.0, like the YOLO models of the other examples), exported to ONNX **with non-maximum suppression inside the model** (`nms=True`). Without it the model's output is 8,400 overlapping candidates, which an expression could sort out only slowly. The export also sets `max_det=300`, the 300 rows the graph declares and reads: Ultralytics 8.4 exports 1,000 rows otherwise. The export runs in the detector image of [detections_consensus](../detections_consensus/), built first if needed (about 1.5 GB).
- `go2rtc/lying-1.jpg` and `go2rtc/lying-2.jpg`: two public-domain photographs from Wikimedia Commons: [a woman in the corpse pose](https://commons.wikimedia.org/wiki/File:Helen_yoga2.jpg) (by Alintoft) and [a yoga session on the deck of the USS Theodore Roosevelt](https://commons.wikimedia.org/wiki/File:USS_Theodore_Roosevelt_operations_150920-N-CH038-050.jpg) (U.S. Navy).
- `go2rtc/scene.mp4`: a 25-second video: the street scene of the [pipeline](../pipeline/) example (15 s, people walking), then the two photographs (5 s each).

`docker compose up -d` starts:

| Service | Port | What it is |
|---|---|---|
| `go2rtc` | 8554 (RTSP), 1985 (web) | Plays `scene.mp4` in a loop as the camera `scene` |
| `onnx-server` | 8001 (gRPC), 8000 (HTTP) | Serves `models/pose.onnx` as the model `pose`; built from [`../onnx-server`](../onnx-server/) the first time (about 0.6 GB) |
| `receiver` | 8095 | The alert receiver of [ppe-compliance](../ppe-compliance/): prints the alerts and lists them at `GET /alerts` |

## Run

From the repository root:

```sh
./servicegraph examples/pose-triton/pipeline.yaml
```

Open http://localhost:7777/stream: green boxes for people upright, red for people lying down, and small white squares for the keypoints the model is sure of. The alerts appear in the receiver (`docker compose logs -f receiver`, or http://localhost:8095/alerts):

```json
{"camera": "scene", "frame": "745",
 "lying": [{"xmin": 382.1, "ymin": 310.2, "xmax": 826.4, "ymax": 436.1},
           {"xmin": 167.5, "ymin": 259.4, "xmax": 463.9, "ymax": 374.9}]}
```

Run on 17 December 2026 on an Apple M4 Pro, with the services in Podman 5.8 (linux/arm64, CPU only). In 33 seconds, 165 frames went through the model, 5 a second as configured, in 72 ms each on average; the queue dropped none. The 50 alerts all came from the frames of the two photographs (frames 451 to 745 of the loop, seconds 15 to 25), and none from the street.

What the model gets wrong, as you will see on the stream:

- **Small people are missed.** In the street scene it finds the people nearest to the camera and few of those further away: they are a few dozen pixels tall once the frame is fitted into 640 × 640.
- **One person, two boxes.** For the woman in the first photograph the model gives a second, shorter box over her upper body; both are lying, and the alert lists both.

## How the graph works

1. `keep-frame` stores the frame as the named part `image`.
2. `to-tensor`, a media node: `resize` with `mode: letterbox` to 640 × 640, padded with grey (114, as Ultralytics does), then `to_tensor` named `images`, `FP32`, `NCHW`, values from 0 to 1 (`scale: 1/255`). A queue of one that drops the oldest frame keeps the graph on the latest frame.
3. `pose`, an OpenInference node. The tensor goes to the model's input of the same name as it is. Its `output_expr` reads `output0`: for each of up to 300 rows, the box (x1, y1, x2, y2), the score, the class, and 17 keypoints of (x, y, confidence), in the coordinates of the 640 × 640 input. It keeps the rows scoring 0.5 or more, and maps the coordinates back to the frame: with `s = min(640 / width, 640 / height)` and the offsets of the padding, `x = (x' − x0) / s`. A person whose box is more than 1.3 times wider than tall is `lying`, the others `upright`.
4. `keep-report` stores the result as the part `report`, with the frame number.
5. A switch posts an alert when someone is lying; otherwise the event passes on (the alert pattern of [ppe-compliance](../ppe-compliance/)).
6. `draw` outlines the people and marks the keypoints (as boxes of 4 × 4 pixels: there is no operation that draws points or lines yet).

## Things to try

- **A better rule**: the keypoints are in the result, so the rule can use them, for example the angle of the line from the shoulders to the hips (CEL has no trigonometry, but a slope does the job). Change the `status` expression.
- **Your camera**: `input.url=rtsp://<camera>/<path>`. An H.264 camera needs the [media build](../../README.md#build-variants).
- **A larger model**: export `yolov8s-pose.pt` in `setup.sh` in place of `yolov8n-pose.pt`; a larger model generally finds more of the small people, and takes longer (not measured here).

## Limitations

- **An alert for every frame** while someone is lying down, and one frame is enough: a fall that lasts, or "lying for more than ten seconds", needs state between events (B3 and B15 in [the scenario proposal](../../docs/design/example-scenarios.md)).
- **No skeleton** is drawn, only the keypoints: lines and points need new media operations (B9).

## Ports

8554 and 1985 (go2rtc), 8000 and 8001 (the model server), 8095 (the receiver), 7777 (the stream), 8090 (health). If 8001 is taken, change the left-hand side of its mapping in `docker-compose.yml` and start the graph with `pose.address=localhost:<port>`. [ppe-compliance](../ppe-compliance/), [frame-to-frame](../frame-to-frame/) and [sound-alarm](../sound-alarm/) use some of the same ports: run one at a time.

## Clean up

```sh
docker compose down
rm -rf models go2rtc/lying-*.jpg go2rtc/scene.mp4
```
