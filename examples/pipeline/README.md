<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Video pipeline with Open Inference Protocol models

This example processes a video stream with two models served over the [Open Inference Protocol](https://github.com/kserve/open-inference-protocol) (KServe v2): the first blurs the faces in each frame, the second describes the anonymized frame in words.

It shows the `openinference` service node over gRPC, two models chained in a `sequence`, an output template that passes binary data on (`raw`), and the MJPEG output sink.

## How it works

```
go2rtc ──MJPEG──▶ Service Graph ──gRPC──▶ anonymization ──gRPC──▶ vqa ──▶ stdout: {"caption": [...]}
video.mp4         mjpeg source            haar_face_cascade        vqa_blip
                  every 10th frame        blurs faces              BLIP caption
```

| Service | Ports on the host | What it does |
|---------|-------------------|--------------|
| `go2rtc` | 1985 (web interface and MJPEG) | Serves [`config/video.mp4`](config/video.mp4) (a 15-second street scene) as the MJPEG stream `example`. |
| `anonymization` | 8082 (REST), 9002 (gRPC) | Model `haar_face_cascade`: detects faces with an OpenCV Haar cascade and blurs or pixelates them ([`anonymization_handler.py`](anonymization_handler.py)). Takes and returns a JPEG as a `UINT8` tensor. |
| `vqa` | 8081 (REST), 9001 (gRPC) | Model `vqa_blip`: captions the image with [BLIP](https://huggingface.co/Salesforce/blip-image-captioning-base) ([`vqa_handler.py`](vqa_handler.py)). Takes a JPEG as a `UINT8` tensor, returns the caption as a `BYTES` tensor. |
| `servicegraph` | — | Runs [`pipeline.yaml`](pipeline.yaml) inside the Compose network, with an image built from this repository (option A). |

Both models run in the DigitalHub serverless Python runtime, which exposes a handler through an Open Inference Protocol trigger ([`anonymization-openinference-processor.yaml`](anonymization-openinference-processor.yaml), [`vqa-openinference-processor.yaml`](vqa-openinference-processor.yaml)).

There are three pipelines:

| File | Runs | Flow | Output |
|------|------|------|--------|
| [`pipeline.yaml`](pipeline.yaml) | Inside Compose (service names) | anonymization, then captioning | Captions on standard output |
| [`pipeline-ext.yaml`](pipeline-ext.yaml) | On the host (`localhost` ports) | the same | Captions on standard output |
| [`pipeline-short.yaml`](pipeline-short.yaml) | On the host | anonymization only | Live MJPEG stream at http://localhost:7777/stream |

## Run it

The models are large: the two images take about 4 GB, and the `vqa` service downloads the BLIP model (about 1 GB) every time its container is created. The first start can take several minutes.

### Option A: everything in Compose

The `servicegraph` service runs the image `localhost/servicegraph:local`, built from this repository. Build it first, from the repository root:

```sh
docker build -t localhost/servicegraph:local .
```

(The explicit `localhost/` prefix makes the name the same for Docker and Podman.) Then:

```sh
cd examples/pipeline
docker compose up --build
```

Compose starts Service Graph once both models report healthy; its output appears in the Compose log, on the lines of the `servicegraph` service. Rebuild the image after changing the code.

### Option B: models in Compose, Service Graph on the host

This runs Service Graph directly, without building an image.

1. Start the stream and the two models, from this folder:

   ```sh
   cd examples/pipeline
   docker compose up --build -d go2rtc vqa anonymization
   ```

   Wait until both models answer (repeat until they do):

   ```sh
   curl http://localhost:8082/v2/health/live
   curl http://localhost:8081/v2/health/live
   ```

2. From the repository root (see [Building Service Graph](../README.md#building-service-graph)):

   ```sh
   ./servicegraph examples/pipeline/pipeline-ext.yaml
   ```

### Option C: anonymized video in the browser

With the services of option B running:

```sh
./servicegraph examples/pipeline/pipeline-short.yaml
```

Then open http://localhost:7777/stream in a browser (or `ffplay http://localhost:7777/stream`).

## What to expect

With `pipeline.yaml` or `pipeline-ext.yaml`, Service Graph connects to the stream and prints a caption for every tenth frame, a few per second:

```
level=INFO msg="Connected to MJPEG stream" source.name=mjpeg content-type="multipart/x-mixed-replace; boundary=frame"
Event Status: 200
Event Body: {
  "caption": ["people walking in the street"]
}
Event Status: 200
Event Body: {
  "caption": ["a street scene with people walking and sitting on benches"]
}
```

The services log every call: the anonymization model `Anonymized N face(s) using blur method`, the captioning model `Generated caption: ...`. In this video the people are small and far from the camera, so the Haar cascade usually finds no faces (`Anonymized 0 face(s)`); use a video with people closer to the camera to see the blurring at work.

With `pipeline-short.yaml` the browser shows the video, a few frames per second, with any detected faces blurred. The `folder` output is disabled; set `enabled: true` on it to also save every frame as a JPEG in `output/anonymized_frames/` (relative to where Service Graph runs).

## Things to try

- **Pixelate instead of blurring, or draw the face boxes.** The anonymization model reads its options from the request parameters, set under `params` in `pipeline-ext.yaml` and `pipeline-short.yaml`: `method: "pixelate"`, `pixel_size: 15`, `draw_boxes: true`. They can also be set without editing the file, for example `anon-service.params.method=pixelate anon-service.params.pixel_size=20`.
- **Ask a question instead of captioning.** The captioning handler also accepts a `question` parameter: add `params: {question: "What color is the car?"}` to the `blip-vqa-service` node.
- **Use REST instead of gRPC.** Add `protocol: "rest"` to a node and point its `address` at the REST port (8082 or 8081).
- **Process more frames.** Lower `frame_interval` in the input. If the models cannot keep up, put a queue with `overflow: drop_oldest` in front of them (see [Node queue](../../README.md#node-queue)) so the captions stay current.

## Stop and clean up

Press Ctrl-C (in Service Graph's terminal for options B and C, in the Compose terminal for option A), then, in this folder:

```sh
docker compose down
docker compose down --rmi local   # also remove the two model images (about 4 GB)
```

## Troubleshooting

- **A model stays unhealthy.** Look at its log (`docker compose logs vqa`): the first start downloads the BLIP model and can take several minutes.
- **Port 8081 is already in use.** Change the REST port mapping of `vqa` in `docker-compose.yml`; the pipelines use the gRPC ports (9001, 9002) and are not affected.
- **`connection refused` on port 1985.** The `go2rtc` service is not running; its web interface at http://localhost:1985 lists the stream `example`.
