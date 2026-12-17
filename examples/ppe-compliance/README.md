<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Hard hats on a work site

A camera watches a work site. For one frame a second, the graph asks two detectors at once, one for people and one for heads with and without a hard hat. It matches each head to the person it belongs to and posts an alert when a head without a hard hat is seen. It also serves the frames, with the boxes drawn, as a live MJPEG stream.

- [`pipeline.yaml`](pipeline.yaml): the camera (an RTSP stream), the alerts, and the annotated stream at http://localhost:7777/stream.
- [`pipeline-image.yaml`](pipeline-image.yaml): the same check on one picture, for a caller that waits for the answer. The reply is a JSON report, or the annotated picture.

```
RTSP camera ──▶ keep frame ──▶ ensemble ─┬─ people detector ─┐  match heads    ──▶ switch ──▶ draw ──▶ MJPEG stream
(go2rtc)                                  └─ hard-hat detector┘  to people (CEL)     │
                                                                                     └─ bare head: POST alert
```

What it shows:

- The **RTSP source** reading video.
- An **ensemble** of two models on the same frame, and a merge **expression** that does geometry. A head belongs to a person when its centre lies in the upper half of the person's box.
- An **alert as a call made on the way**. The switch sends frames with a bare head through an HTTP node that posts the alert, and the others through a node that changes nothing. Both continue to the drawing, so the stream shows every frame. Sinks receive every event, so an alert is not a sink.
- **Named parts**: the frame and the report travel with the event while the detectors and the alert replace its content.
- A **queue** that keeps the graph on the latest frame when the detectors are slower than the camera.

There is no code of the example's own apart from a receiver that stands in for the alerting system. The detectors are the service of [detections_consensus](../detections_consensus/), with two models.

## Set up

From this folder:

```sh
./setup.sh
docker compose up -d
```

`setup.sh` downloads what is not kept in the repository, pinned to a revision:

- `models/hardhat.pt`: [keremberke/yolov8n-hard-hat-detection](https://huggingface.co/keremberke/yolov8n-hard-hat-detection), a YOLOv8n model trained on the Hard Hats dataset, with two classes, `Hardhat` and `NO-Hardhat` (6 MB, checked against its SHA-256). Its model card states no licence: it is used here for a demonstration.
- `go2rtc/frames/`: eight pictures of the test split of the [Hard Hats dataset](https://universe.roboflow.com/roboflow-universe-projects/hard-hats-fhbh5), licensed [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/), as [republished on Hugging Face](https://huggingface.co/datasets/keremberke/hard-hat-detection). The archive of the split (114 MB) is downloaded once and deleted.
- `go2rtc/site.mp4`: a 24-second video of the eight pictures, three seconds each, made with the FFmpeg of the go2rtc image.

`docker compose up -d` starts four services:

| Service | Port | What it is |
|---|---|---|
| `go2rtc` | 8554 (RTSP), 1985 (web) | Plays `site.mp4` in a loop as the `site` camera |
| `people-detector` | 8081 | The detector with the COCO model `yolov8n.pt`, asked for `person` only |
| `hardhat-detector` | 8082 | The detector with `models/hardhat.pt` |
| `receiver` | 8095 | Prints the alerts it receives and lists them at `GET /alerts` |

The two detectors use the same image, built from the Dockerfile of `detections_consensus` the first time (about 1.5 GB). They are ready when `docker compose ps` shows them `healthy`, after up to a minute.

## Check one picture

From the repository root:

```sh
./servicegraph examples/ppe-compliance/pipeline-image.yaml
```

```sh
curl --data-binary @examples/ppe-compliance/go2rtc/frames/01.jpg \
  -H 'Content-Type: image/jpeg' http://localhost:8080/
```

The reply for the first picture (the man in front, without a hard hat, and two workers with one), abridged:

```json
{
  "summary": {"people": 3, "with_helmet": 2, "without_helmet": 1, "head_not_seen": 0, "bare_heads": 1},
  "workers": [
    {"status": "helmet",    "box": {"xmin": 433, "ymin": 127, "xmax": 640, "ymax": 572}},
    {"status": "no_helmet", "box": {"xmin": 0,   "ymin": 80,  "xmax": 479, "ymax": 638}},
    {"status": "helmet",    "box": {"xmin": 224, "ymin": 129, "xmax": 516, "ymax": 472}}
  ],
  "heads": [
    {"label": "NO-Hardhat", "score": 0.86, "box": {"xmin": 30,  "ymin": 96,  "xmax": 261, "ymax": 310}},
    {"label": "Hardhat",    "score": 0.82, "box": {"xmin": 268, "ymin": 127, "xmax": 394, "ymax": 211}},
    {"label": "Hardhat",    "score": 0.77, "box": {"xmin": 448, "ymin": 124, "xmax": 578, "ymax": 196}}
  ]
}
```

With `?annotate=true` the reply is the picture with the boxes drawn: grey for a person, green for a head with a hard hat, red for one without.

```sh
curl --data-binary @examples/ppe-compliance/go2rtc/frames/01.jpg \
  -H 'Content-Type: image/jpeg' 'http://localhost:8080/?annotate=true' -o annotated.jpg
```

## Watch the camera

```sh
./servicegraph examples/ppe-compliance/pipeline.yaml
```

Open http://localhost:7777/stream in a browser to see the annotated stream. The alerts appear in the receiver's log (`docker compose logs -f receiver`) and at http://localhost:8095/alerts:

```json
{
  "received": "2026-12-17T10:17:09+0000",
  "path": "/alerts",
  "event_id": "c2dc19bac500-bf",
  "body": {
    "camera": "site",
    "frame": "321",
    "bare_heads": 1,
    "boxes": [{"xmin": 354, "ymin": 46, "xmax": 474, "ymax": 258}],
    "summary": {"people": 3, "with_helmet": 1, "without_helmet": 2, "head_not_seen": 0, "bare_heads": 1}
  }
}
```

Run on 17 December 2026 on an Apple M4 Pro, with the services in Podman 5.8 (linux/arm64, CPU only). In 30 seconds the graph processed 33 frames, one a second as configured. 27 of them raised an alert. The 6 that did not are the frames of the second picture, where both men wear a hard hat or hold one. The queue dropped nothing: a picture takes about half a second through both detectors (0.54 s for the request of the section above). `http://localhost:8090/metrics` shows the counts (`servicegraph_node_events_total{node="alert"}` and `{node="no-alert"}`).

The model is small and makes mistakes you will see on the stream: in the forklift picture it marks a dark object at the bottom of the frame as a head without a hard hat.

### The H.264 stream

`site` is MJPEG over RTSP, which the default build of Service Graph reads. go2rtc also serves the H.264 of the file as `site-h264`, which only the [media build](../../README.md#build-variants) reads:

```sh
./servicegraph examples/ppe-compliance/pipeline.yaml input.url=rtsp://localhost:8554/site-h264
```

Run with the media image (`Dockerfile.media`, `jpeg_codec=libjpeg-turbo h264=true` at start-up), the frames decoded from H.264 gave the same picture: in 30 seconds, 30 frames, 24 alerts, and no alert for the six frames of the second picture. From a container, the services of this machine are at `host.containers.internal` (Podman) or `host.docker.internal` (Docker).

### Frame quality matters

The `site` stream is encoded with a fixed JPEG quality (`-q:v 3` in [`go2rtc/go2rtc.yaml`](go2rtc/go2rtc.yaml)). go2rtc's plain `#video=mjpeg` uses FFmpeg's default MJPEG bitrate of 200 kbit/s: at 10 frames a second, about 20 KB a frame. With that setting, the frames after the first second were blurry enough for the model to miss every face without a hard hat, while it still found the hard hats. Only the first two frames of each loop raised alerts. With a real camera, check the quality of the frames the graph receives before blaming the model. A [folder sink](../../README.md#file-sink) behind a transform node with `expr: 'body'` saves them.

## How the graph works

1. `keep-frame` stores the frame as the named part `image`.
2. `detect`, an ensemble, sends the frame to both detectors. Their answers, reduced to the list of detections by `output_expr`, are `results[0]` and `results[1]` in the merge expression, which gives `workers`, `heads` and `summary`.
3. `keep-report` stores the report as the part `report`, with the frame number of the RTSP source (`origin.headers["x-frame-number"]`).
4. `alert-if-needed`, a switch: with `summary.bare_heads > 0` the `alert` node posts the alert; otherwise `no-alert` passes the event on.
5. `draw`, a media node, draws three sets of boxes on `parts.image` and encodes the JPEG the MJPEG sink serves.

A bare head counts even when the person detector found no body under it (a close-up, a person half hidden): in the rescue picture the people detector finds nobody, but the heads are found.

## Things to try

- **Real notifications**: point the `alert` node at [ntfy](https://ntfy.sh) (`alert.url=https://ntfy.sh/<topic>`, and an `input_expr` that gives a text) or at a chat webhook.
- **Thresholds**: `heads.params.threshold=0.6` reports fewer bare heads, with fewer false ones.
- **Your camera**: `input.url=rtsp://<camera>/<path>`. An H.264 camera needs the media build.

## Limitations

- **An alert for every frame**, as long as the bare head is in view: 27 alerts in 30 seconds here. Alerting once per person, or once a minute per camera, needs state between events, which the graph does not have yet. See B3 in [the scenario proposal](../../docs/design/example-scenarios.md#b3-debounced-alerts-and-cooldowns).
- **The matching is a rule of thumb.** In a crowd a head can lie in the upper half of two people's boxes; the person in front then gets the status of the head behind.

## Ports

The graphs use 8080 (`pipeline-image.yaml`), 7777 (the stream) and 8090 (health). If 8081 or 8082 is taken on your machine, change the left-hand side of the service's `ports:` mapping in `docker-compose.yml` and give the graph the new address. Use the node name (`people.url=http://localhost:18081/detect`, `heads.url=...`, `alert.url=...`) and `input.port=18080` for the HTTP source; see the [examples README](../README.md#things-every-example-has-in-common).

## Clean up

```sh
docker compose down
rm -rf models go2rtc/frames go2rtc/site.mp4   # what setup.sh downloaded or made
```
