<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Service Graph examples

Each folder is a complete scenario: one or more services started with Docker Compose, and a pipeline YAML that Service Graph runs against them. The README in each folder explains how to run it and what the output should look like.

| Example | Input | What it shows | Output |
|---------|-------|---------------|--------|
| [video-anonymization](video-anonymization/) | MJPEG video stream | One HTTP service applied to every frame of a live stream | Live MJPEG stream with blurred faces, at http://localhost:7777/stream |
| [vqa-blip](vqa-blip/) | MJPEG video stream | Image captioning with BLIP, through a plain HTTP service or an Open Inference Protocol (PyTriton) server | One caption per processed frame, on the terminal |
| [pipeline](pipeline/) | MJPEG video stream | Two Open Inference Protocol models chained over gRPC: face anonymization, then captioning; optional MJPEG output | Captions on the terminal, or a live anonymized stream |
| [asr](asr/) | RTSP audio stream | Speech recognition (Whisper) on an audio stream; a variant calls a standard OpenAI-compatible server | A growing transcription on the terminal |
| [object_detection_workflow](object_detection_workflow/) | HTTP request (an image) | A three-step sequence with templates: detect objects, crop them, classify the crops | Breed predictions for each detected object, on the terminal |
| [label_replacement](label_replacement/) | HTTP request (an image) | The same three steps, with the predictions mapped back onto the original boxes; a variant asks a vision model about each object instead | Relabelled detections on the terminal and an annotated image |
| [detections_consensus](detections_consensus/) | HTTP request (an image) | Two detectors and a consensus step that keeps only the boxes both agree on; query parameters per node | The accepted detections, on the terminal |
| [vision-chat](vision-chat/) | HTTP request (an image); MJPEG video stream | A vision model behind an OpenAI-compatible API: a question about a picture; a stream watched with answers under a JSON schema | The answer as the reply; one JSON answer per processed frame |
| [rag](rag/) | HTTP request (JSON documents; a question) | Retrieval-augmented generation: embeddings, a vector store (Qdrant) and a chat model, in two graphs | `{"answer", "sources"}` as the reply |
| [llm-triage](llm-triage/) | HTTP request (a message) | Classification under a JSON schema and a switch on the answer; the same with embeddings and cosine similarity | The message with its category and queue, as the reply |
| [llm-gateway](llm-gateway/) | An OpenAI chat request | A graph between an OpenAI client and a model: a check by a small model, the operator's instructions and model imposed, a refusal in the API's format | A chat completion, as the reply |
| [voice-assistant](voice-assistant/) | HTTP request (a recording) | Speech recognition, a chat model and speech synthesis in a sequence, through the OpenAI API | The spoken answer (MP3), with the texts as headers |
| [audio-chat](audio-chat/) | RTSP audio stream | Audio inside a chat message, for a model that hears it; not run yet | One answer per chunk of speech, on the terminal |

## Prerequisites

- **Go 1.26** or later, to build Service Graph.
- **Docker** (or Podman) with **Compose**, to run the services. The READMEs use `docker compose`; with the standalone tool, type `docker-compose` instead.
- **Internet access** on the first run: the images download Python packages, and most services download their model when they start.
- **Disk space**: the model images are large (0.2–2.5 GB each; the `pipeline` example needs about 4 GB). Build the examples one at a time if space is short, and remove the images afterwards (see [Cleaning up](#cleaning-up)).
- `curl`, for the examples that take an HTTP request.

The images install CPU-only builds of PyTorch, so no GPU is needed; they build on both amd64 and arm64 (Apple Silicon) machines.

The examples with language, vision and speech models (`vision-chat`, `rag`, `llm-triage`, `llm-gateway`, `voice-assistant`, `audio-chat`) call any server of the OpenAI API. By default they use [Ollama](https://ollama.com) on this machine (`http://localhost:11434/v1`), with `gemma3` (3.3 GB, takes pictures) and, for embeddings, `all-minilm` (46 MB); each has a Compose file that runs Ollama in a container instead. Speech recognition and synthesis are served by [Speaches](https://speaches.ai) (about 1.6 GB, and 0.8 GB of models). They run on a CPU, slowly: a few seconds per answer on an Apple M4 Pro.

## Building Service Graph

All examples run the Service Graph binary built from this repository. From the repository root:

```sh
go build -o servicegraph .
```

The commands in the example READMEs assume you run them from the repository root, so the binary is `./servicegraph` and the pipelines are under `examples/`.

To check a pipeline file without starting it, for instance after editing it, add `--validate`: `./servicegraph --validate examples/label_replacement/pipeline.yaml`.

This is the default build, which is all the examples need. For H.264 cameras, or faster JPEG handling, see [Build Variants](../README.md#build-variants) in the main README.

## Things every example has in common

**Ports.** Besides its own services, each example uses:

| Port | Used by |
|------|---------|
| 8080 | The HTTP source of the examples that take a request |
| 8090 | Service Graph's health server: `/health`, `/ready`, `/metrics` |

If a port is already taken on your machine, change it without editing the YAML by adding `key=value` arguments after the pipeline file, for example:

```sh
./servicegraph examples/object_detection_workflow/pipeline.yaml input.port=18080
HEALTH_PORT=18090 ./servicegraph examples/asr/pipeline_http.yaml
```

A service URL can be overridden the same way, using the node's name: `object-detection.url=http://localhost:18081/detect`. Several examples publish a service on port 8081; if that one is taken, change the left-hand side of its `ports:` mapping in `docker-compose.yml` and override the node URL as shown.

**Synchronous and asynchronous mode.** The image examples have an `output` section, so Service Graph runs in asynchronous mode: `curl` gets the reply `ack` as soon as the request is accepted, and the result appears on Service Graph's terminal (the `stdout` sink prints `Event Status:` and `Event Body:` lines). The reply carries the event ID in the `X-Event-Id` header (`curl -i` shows it), which is also the ID in Service Graph's error log and in the requests it sends to the services.

**Checking that it runs.** While Service Graph is running, http://localhost:8090/ready answers 200, and http://localhost:8090/metrics shows how many events each node processed (`servicegraph_node_events_total`) and how long they took.

**Stopping.** Press Ctrl-C in Service Graph's terminal. It stops accepting input, finishes the events it already accepted, and exits. Stream examples also stop on their own, with an error, if the stream cannot be reached after the configured number of reconnection attempts.

## Cleaning up

In the example's folder:

```sh
docker compose down
docker compose down --rmi local   # also remove the images built for the example
```

Some services write files into the example folder (cropped or annotated images in `images/`); delete them when you no longer need them.
