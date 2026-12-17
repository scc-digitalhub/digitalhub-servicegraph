<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Object detection on the camera of a browser

A web page takes the camera of the computer it runs on and sends each frame to Service Graph over a WebSocket. Service Graph runs the frame through an object detector and sends back the frame with the objects outlined, and the page shows it. No camera server, RTSP or MJPEG is involved: anyone with a browser and a camera can try a model.

- [`pipeline.yaml`](pipeline.yaml): the reply is the annotated frame, a JPEG.
- [`pipeline-json.yaml`](pipeline-json.yaml): the reply is the list of detections as JSON, and the page draws the boxes over its own picture.
- [`page/index.html`](page/index.html): the page, plain HTML and JavaScript. It takes the camera, or a video file for a computer without one.

```
browser ──JPEG (binary message)──▶ WebSocket source ──▶ keep frame ──▶ detector ──▶ draw boxes
   ▲                                                                                   │
   └───────────────────────── annotated JPEG (binary message) ◀──────────────────────────┘
```

What it shows:

- The **WebSocket source** in request/reply mode. The result of each message goes back on the connection it came from, in order, so the page needs no matching of replies to frames. A picture goes back as a binary message, and JSON as a text message.
- **A client that paces itself.** The page sends the next frame only when the reply to the previous one has arrived, so the graph is never asked for more than it can do. A [queue](../../README.md#node-queue) that drops frames would be the server-side way. It is refused in this mode, because a dropped message would leave its client waiting.
- **A binary message as a picture**: the message is bytes, and `image(body)` reads them as the JPEG they are.

## Run

From this folder:

```sh
docker compose up -d
```

It starts the detector (the service of [detections_consensus](../detections_consensus/) with the COCO model `yolov8n.pt`, on port 8081) and a small web server for the page on port 8000. The detector is ready when `docker compose ps` shows it `healthy`, after up to a minute; its image (about 1.5 GB) is built the first time.

From the repository root:

```sh
./servicegraph examples/browser-webcam/pipeline.yaml
```

Open http://localhost:8000, keep the address of the graph (`ws://localhost:8080/ws`), and press **Start**. The browser asks for the camera once. The left picture is what is sent; the right one is the reply. The line above them counts the frames and gives the time of the last round trip.

A browser lets a page use the camera only from a secure origin. `http://localhost` is one, but the page opened from another machine as `http://<host>:8000` is not, and the camera will be refused. For that, serve the page over HTTPS, or choose **Video file…** as the source.

For the JSON reply, stop the graph and start the other one; the page handles both:

```sh
./servicegraph examples/browser-webcam/pipeline-json.yaml
```

## What to expect

Run on 17 December 2026 on an Apple M4 Pro, with the detector in Podman 5.8 (linux/arm64, CPU only). The page ran in Chrome 159 with the 640-pixel width, and a fake camera playing the video of the [ppe-compliance](../ppe-compliance/) example:

| Graph | Frames a second | Round trip | Reply |
|---|---|---|---|
| `pipeline.yaml` | 6.5 | about 145 ms | The annotated frame, about 75 KB for a 640 × 640 frame |
| `pipeline-json.yaml` | 7.2 | about 140 ms | The detections, a few hundred bytes |

Almost all the time is the detector's. The page sends a frame only when the previous reply has arrived, so the frame rate is one over the round trip.

A message that is not a picture gets an error back, as a text message, and the page shows it:

```json
{"status": 422, "error": "node \"keep-frame\": part \"image\": expression failed: image: the bytes are not a supported image (JPEG or PNG): image: unknown format (expression: image(body))"}
```

## Writing another client

Any WebSocket client works: connect to `ws://localhost:8080/ws`, send a JPEG or PNG as a binary message, and read one reply per message. With `pipeline.yaml` the reply is a binary message holding a JPEG; with `pipeline-json.yaml` it is a text message:

```json
{"detections": [{"label": "dog", "score": 0.72, "box": {"xmin": 267, "ymin": 452, "xmax": 450, "ymax": 810}}]}
```

The box is in the pixels of the picture sent.

## Ports

8080 (the graph), 8081 (the detector), 8000 (the page), 8090 (health). If 8080 is taken, start the graph with `input.port=18080` and type `ws://localhost:18080/ws` in the page. If 8081 is taken, change the left-hand side of its `ports:` mapping in `docker-compose.yml` and start the graph with `detect.url=http://localhost:<port>/detect`.

## Clean up

```sh
docker compose down
```
