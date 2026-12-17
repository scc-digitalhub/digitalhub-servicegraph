<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Collecting the frames a model is unsure about

A detector in production sees thousands of frames a day. The few worth labelling and adding to the training set are those the model hesitated over: detections scored between 0.3 and 0.6, objects it half-recognized. This graph watches a camera and stores such frames, each with an annotation of everything the model found and a crop of each uncertain object, ready to be checked by a person and used to retrain the model (active learning).

```
MJPEG ──▶ keep frame ──▶ detector ──▶ switch ── an uncertain detection ──▶ store frame ─▶ store annotation ─▶ crop uncertain ─▶ foreach: store crop
camera                   (≥ 0.3)                                                                                                         │
                                         └─ none ──────────────────────────────────────────────────────────────────────────────────────────┴─▶ one line per frame
```

What it shows:

- **A `foreach` whose body writes**: each crop is stored by its own call. The folder sink writes one file per event, and a list of crops is one event: storing each crop is a job for a node, not a sink.
- **Several files for one event**, named by the event's ID (the `X-Event-Id` header every call carries): `<id>.jpg`, `<id>.json`, and `<id>_<n>.jpg` for the crops, whose events are `<id>#<n>` inside the foreach.
- **Model scores used as data**: `uncertain` is added to every detection by the detector node's `output_expr`, and decides both what is stored and what is cropped.

Inspired by DeepStream's `deepstream-transfer-learning-app` (which saves the images of low-confidence detections) and `deepstream-image-meta-test`, Ultralytics' Object Cropping, and Roboflow's active learning.

## Set up

From this folder:

```sh
docker compose up -d
```

| Service | Port | What it is |
|---|---|---|
| `go2rtc` | 1985 | Plays the street scene of the [pipeline](../pipeline/) example in a loop, as the MJPEG stream `street` |
| `detector` | 8081 | The detector of [detections_consensus](../detections_consensus/) with the COCO model `yolov8n.pt` |
| `store` | 8098 | The store of [upload-moderation](../upload-moderation/), a stand-in for an object store, writing to `./collected` on this machine |

## Run

From the repository root:

```sh
./servicegraph examples/hard-examples/pipeline.yaml
```

One line a second on the terminal:

```json
{"frame": "31", "objects": 9, "stored": true,
 "uncertain": ["person 0.57", "person 0.57", "person 0.49", "person 0.49", "bench 0.37", "chair 0.34", "person 0.34", "bench 0.31"]}
```

And in `examples/hard-examples/collected/`, for that frame: `fdf5d8195979-12.jpg`, the frame; `fdf5d8195979-12.json`, its annotation; `fdf5d8195979-12_0.jpg` to `_7.jpg`, the eight uncertain objects with a margin of 10 pixels. The annotation:

```json
{"image": "fdf5d8195979-12.jpg", "frame": "31", "width": 960, "height": 544,
 "objects": [{"label": "person", "score": 0.738, "uncertain": false, "box": {"xmin": 545, "ymin": 228, "xmax": 599, "ymax": 331}},
             {"label": "person", "score": 0.568, "uncertain": true,  "box": {"xmin": 399, "ymin": 228, "xmax": 424, "ymax": 295}},
             ...]}
```

Run on 17 December 2026 on an Apple M4 Pro, with the services in Podman 5.8 (linux/arm64, CPU only): in 30 seconds, 30 frames, all stored, with 200 crops: 3.3 MB. Most uncertain objects are people far from the camera, a few pixels wide, and benches and chairs half hidden: the cases a model of this size gets wrong, and the ones to label.

## A collector needs restraint

In this busy street every frame had an uncertain detection, so every frame was stored, one a second: about 10 GB a day, mostly the same scene again. A real collector stores far less:

- **Fewer frames**: raise `frame_interval`, or lower the upper bound of `uncertain` (0.5 in place of 0.6).
- **A share of them, at random**: needs a random or hashed choice in the switch (B14 in [the scenario proposal](../../docs/design/example-scenarios.md#b14-weighted-traffic-splitting-and-sampling)).
- **Only frames that changed, or at most one a minute**: needs state between events (B3 and B6).

## How the graph works

1. `keep-frame` keeps the frame.
2. `detect`, behind a queue of one that drops the oldest frame: everything scored 0.3 or more; `output_expr` marks each detection `uncertain` when its score is below 0.6. `keep-detections` keeps them.
3. A switch: frames with an uncertain detection go to `store`, a sequence:
   - `store-frame` posts the frame to the store, which names it after the event's ID and answers with its address;
   - `store-annotation` posts the annotation, which names the frame's file from that address;
   - `crop` cuts out the uncertain objects (a media node with `boxes`, as the part `crops`);
   - `store-crops`, a foreach, posts each crop (four at a time);
   - `stored` writes the line for the terminal.
   The others go to `not-stored`, which writes theirs.

## Things to try

- **Another detector**: the [ppe-compliance](../ppe-compliance/) hard-hat model, to collect the heads it hesitates over.
- **A real object store**: MinIO or S3 need signed requests, which the HTTP node does not make; put a small upload service in front, or a bucket that accepts uploads from the graph's network.
- **A labelling tool**: the annotation is close to what Label Studio and CVAT import; a transform node can write it in their format (COCO, or YOLO's normalized `class x y w h`).

## Ports

1985 (go2rtc), 8081 (the detector), 8098 (the store), 8090 (health). If 8081 is taken, change the left-hand side of its mapping in `docker-compose.yml` and start the graph with `detect.url=http://localhost:<port>/detect`.

## Clean up

```sh
docker compose down
rm -rf collected
```
