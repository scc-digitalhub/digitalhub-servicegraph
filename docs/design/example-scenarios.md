<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# New example scenarios: proposal

- Status: part A is implemented: all twenty scenarios, in the suggested order, built and run on 17 December 2026; see [Implementation status](#implementation-status). Written 17 December 2026, against the `openai` branch (OpenAI node through its streaming phase).
- Scope: which realistic scenarios to add to `examples/`. Part A lists the scenarios the current graph can run. Part B lists relevant scenarios it cannot run, what is missing for each, and how the graph could be extended to cover them. Part C goes through the examples of five similar projects one by one and says where each lands.
- Sources of inspiration: Roboflow Workflows blocks and the `supervision` examples and notebooks, the MediaPipe samples (`google-ai-edge/mediapipe-samples`), the Google AI Edge Gallery app, and DigitalHub's public-administration and smart-city use cases. Part C adds KServe InferenceGraph, Ultralytics Solutions, the NVIDIA DeepStream sample and reference applications, Savant, and Redpanda Connect. See [References](#references).

## Summary

The thirteen current examples cover image and video analysis over HTTP services, Open Inference over gRPC, and the OpenAI API (chat with pictures and audio, embeddings, transcription and speech). Several features have no example: the ensemble node, the WebSocket source and sink, the webhook sink, circuit breakers, `on_error: partial`, `stream: true`, RTSP video, a frame sent to a Triton model as a tensor (`to_tensor`, `letterbox`), and the `moderation`, `rerank`, `translation` and `image_generation` operations.

Part A proposes **twenty** scenarios that run on the current code (eighteen, plus two optional ones). Together they use every one of those features except `image_generation`, and A19 adds `from_tensor`, which no example uses either. Most come from Roboflow and MediaPipe; A16 to A20 come from the projects of part C. All are adapted to models that run on a CPU, as the current examples do.

Part B lists **eighteen** scenarios that are common in the same sources but cannot be built today. Almost all fail for the same reason: **the graph has no memory between events**. Counting objects that cross a line, dwell time, debounced alerts, periodic summaries, motion detection, repetition counting and video clips around an event all need state kept across frames, or time windows. The stream library already contains most of the operators (`Filter`, `Throttler`, `Fold`, `Keyed`, tumbling, sliding and session windows in `pkg/streams/flow`), and the hardening list plans to expose them ("Expose the existing filter, batch, window and throttle operators as YAML node types"). The other gaps are smaller: per-sink routing, a random split, metrics from content, a timer source, more media operations, more connectors, and the multi-input graphs and streamed replies the other designs already plan.

Part C maps **more than 130 examples, samples and processors** of five similar projects. Their picture is the same. Of the 18 Ultralytics solutions, 8 run today, 4 in part, and 6 need tracking, state or windows. The traffic and line-crossing samples of DeepStream and Savant all need a tracker. Redpanda Connect, the project closest to this one in design, has the filter, the timer input and the custom metrics this one lacks.

## What the graph can and cannot do, for example selection

| Can | Cannot (today) |
|---|---|
| Sources: HTTP (request/reply or asynchronous), WebSocket, MJPEG, RTSP video (MJPEG; H.264 in the media build) and audio | Several inputs in one graph; MQTT, Kafka, files or folders as a source; a timer |
| Sequence, parallel ensemble with a CEL merge, switch, foreach over a list, bounded queues that drop | Anything that remembers an earlier event: counters, tracks, cooldowns, windows |
| Service nodes: HTTP, WebSocket, Open Inference (Triton, KServe), OpenAI API (chat, embeddings, moderation, rerank, image generation, transcription, translation, speech) | A loop of unknown length (an agent with tools): a deliberate non-goal of the OpenAI design |
| Native image operations (crop, resize, letterbox, blur, pixelate, boxes, tensors) and audio operations (resample, PCM, VAD, WAV, tensors) | Masks and alpha compositing, polygons, text overlays, perspective warp, video encoding |
| CEL over JSON, parts and headers: filter, map, `sortBy`, `group_by`, `zip`, `cosine`, regex | Dropping an event without an error, except through a dropping queue or `vad` |
| Fan-out to several sinks: webhook, WebSocket, MJPEG, file, folder, stdout | Choosing per sink which events, or which content, it receives: every enabled sink receives every event |

Two consequences shape the scenarios in part A:

- **Conditional notifications** are written as a service node inside a switch branch, which calls the notification endpoint (a webhook, ntfy, Slack, a ticket system) as a side effect. The default branch passes the event through. The sinks receive every event either way.
- **Two kinds of output from one graph** (JSON to a database, annotated frames to an MJPEG viewer) are written the same way: the JSON is posted by a service node in the flow, and the sink receives the frame.

## Part A: scenarios the Service Graph can implement

Each scenario lists its inspiration, its graph in outline, the features it shows, and the services it needs. "CPU" means the services run on a laptop, as the current examples do.

### Overview

| # | Example | Input | Main features shown | Inspiration |
|---|---|---|---|---|
| A1 | `ppe-compliance` | RTSP video | RTSP video, CEL geometry, switch with an alert side effect, MJPEG sink | Roboflow PPE and site-safety workflows |
| A2 | `plate-reader` | HTTP image; MJPEG | crop + foreach, ensemble of OCR and VLM with `partial`, regex | Roboflow licence-plate OCR, OCR and VLM blocks |
| A3 | `document-intake` | HTTP upload | ensemble, JSON schema, CEL arithmetic checks, switch to a ticket system | Roboflow OCR + LMM, AI Edge Gallery "Ask Image" |
| A4 | `zone-occupancy` | MJPEG video | point-in-polygon in CEL, time-series write as a side effect, annotated stream | `supervision` count_people_in_zone, occupancy notebook |
| A5 | `pose-triton` | RTSP video | `letterbox` + `to_tensor` → Triton, model output parsed in CEL, no Python | MediaPipe pose landmarker |
| A6 | `visual-search` | HTTP image or text | CLIP on Triton, Qdrant, switch on content type, zero-shot labels with `cosine` | MediaPipe image embedder, Roboflow CLIP comparison |
| A7 | `sound-alarm` | RTSP audio | audio `to_tensor` → Triton (YAMNet), top-k with `sortBy`, alert | MediaPipe audio classifier |
| A8 | `voicemail-triage` | HTTP recording | `transcription` and `translation` in an ensemble, classification, routing | AI Edge Gallery "Audio Scribe" |
| A9 | `upload-moderation` | HTTP image + text | `moderation`, ensemble `expr` merge, `pixelate` of faces, a rejection reply | Roboflow content moderation, OpenAI moderation |
| A10 | `rag-rerank` | HTTP question | `rerank`, hybrid retrieval with `partial`, `stream: true`, circuit breaker | Extension of `rag` |
| A11 | `browser-webcam` | WebSocket frames from a browser | WebSocket source in request/reply, detection, `draw_boxes`, JPEG reply | MediaPipe web demos, Roboflow webcam inference |
| A12 | `shadow-model` | HTTP image | ensemble with `join_timeout_ms`, circuit breaker, comparison sent to a monitor | Roboflow model monitoring, detections consensus |
| A13 | `voice-actions` | HTTP recording | one round of function calling, switch on the tool, a device API, speech | AI Edge Gallery "Mobile Actions", "Tiny Garden" |
| A14 | `shelf-audit` | HTTP high-resolution photo | tiling with `crop` + foreach (SAHI), box offsets and de-duplication in CEL, `group_by` | Roboflow image slicer and detections stitch, retail shelf notebooks |
| A15 | `city-report` | HTTP JSON (text + photo + position) | vision and text classifiers in an ensemble, consensus, privacy blur, Open311-style ticket | Smart-city reporting; Roboflow road-damage models |
| A16 | `model-cascade` | HTTP image | the KServe InferenceGraph examples (sequence, switch, ensemble) written as a service graph | KServe InferenceGraph image pipeline |
| A17 | `hard-examples` | MJPEG or RTSP video | uncertain detections cropped and uploaded for retraining; foreach with side effects | DeepStream transfer-learning app, Ultralytics Object Cropping |
| A18 | `vehicle-attributes` | RTSP video; HTTP image | an ensemble of secondary classifiers inside a foreach over the detected objects | DeepStream test2, Savant age_gender_recognition |
| A19 | `frame-to-frame` | MJPEG video | a model that returns a picture: `to_tensor` → Triton → `from_tensor` → MJPEG | Savant super_resolution and animegan, MediaPipe face stylizer |
| A20 | `answer-guard` | HTTP question | the answer of one model checked by a safety model (Llama Guard) before it is returned | Redpanda Connect `ollama_moderation` |

A14 and A15 are optional: A14 is the most demanding in CEL, and A15 combines patterns of A3 and A9 in the domain DigitalHub's users work in.

### A1. `ppe-compliance`: safety equipment on a work site

- **Inspiration:** Roboflow's PPE and hard-hat workflows and site-safety posts.
- **Input:** an RTSP camera (go2rtc serving a sample video, as `asr` does).
- **Graph (as built):** RTSP video → `transform` keeps the frame as `parts.image` → `ensemble` behind a queue of 1, `drop_oldest`, of a person detector (COCO) and a head detector (hard hat or not) → merge expression: each head is matched to the person whose box holds its centre in its upper half → `switch`: a bare head → `http` node POSTs `{camera, frame, boxes, summary}` to an alert endpoint; default → passthrough → `media` `draw_boxes` (people grey, helmets green, bare heads red) → MJPEG sink on :7777. The vest check of the first draft was dropped: the public model used has no vest class.
- **Shows:** the RTSP source in video mode (no example uses it), geometry in CEL, the side-effect alert pattern, the media build for an H.264 camera.
- **Services:** the `object_detection_server.py` of the existing examples with a public hard-hat model; a small alert receiver (or ntfy).
- **Caveat:** an alert is sent for every frame while the violation lasts. A cooldown needs state (part B, B3).

### A2. `plate-reader`: licence plate recognition

- **Inspiration:** Roboflow's licence-plate tutorials; the OCR, "Stitch OCR Detections" and "VLM as Classifier" blocks.
- **Input:** an HTTP image, and an MJPEG variant for a gate camera.
- **Graph:** plate detector → `media` `crop` of the plate boxes, `resize` to a fixed height → `foreach` over the crops: `ensemble` with `on_error: partial` of an OCR service (PaddleOCR or EasyOCR behind HTTP) and `openai` chat (gemma3, schema `{"plate": string}`) → merge: take the reading that matches the national format (`matches('^[A-Z]{2}[0-9]{3}[A-Z]{2}$')`), otherwise the OCR one → `transform` checks against a watch list given as a runtime parameter → `switch`: on the list → alert.
- **Shows:** foreach over crops with an ensemble inside it, `partial` (no example uses it), regular expressions in CEL, runtime parameters as data.
- **Services:** a plate detector (YOLO weights from Roboflow Universe or Hugging Face), PaddleOCR, Ollama.

### A3. `document-intake`: forms and receipts to structured records

- **Inspiration:** Roboflow OCR + LMM workflows; "Ask Image" in the AI Edge Gallery; public-office document intake.
- **Input:** an HTTP upload of a scanned receipt or form; request/reply.
- **Graph:** `media` `resize` (`fit`, 1600 px) → `ensemble` of an OCR service (full text) and `openai` chat with a JSON schema (vendor, date, VAT number, lines, total) → merge in CEL, keeping the OCR text as evidence → `transform` checks: the sum of the lines equals the total (`sum(body.lines.map(l, l.amount))`), the date parses, the VAT number matches its pattern → `switch`: valid → `http` POST to the records system; invalid → `http` POST to a review queue → reply `{record, checks}`.
- **Shows:** ensemble merge with `expr`, arithmetic checks on model output ("model output is data"), two-way routing in a request/reply graph.
- **Services:** Ollama (gemma3), PaddleOCR, a stub records endpoint.

### A4. `zone-occupancy`: people per zone on a live stream

- **Inspiration:** `supervision`'s count_people_in_zone and occupancy-analytics notebook; Roboflow Time in Zone (without the time).
- **Input:** MJPEG stream.
- **Graph:** queue → keep frame → detector → `transform`: count per zone the detections whose foot point (bottom centre of the box) falls in the zone's polygon. Ray casting over the edges is written with `lists.range(size(zone)).filter(...)` and the count of crossings modulo 2. → `http` node writes the counts to a time-series store (InfluxDB line protocol over HTTP) → `media` `draw_boxes` → MJPEG sink. Grafana reads InfluxDB.
- **Shows:** non-trivial geometry in CEL, the side-effect write pattern for "JSON to a database, frames to a viewer".
- **Services:** detector, InfluxDB, Grafana (optional).
- **Caveat:** this is the occupancy of each frame. Counting distinct people, or how long each stays, needs tracking (B1, B2). Zones are not drawn on the stream: `draw_boxes` has no polygons (B9).

### A5. `pose-triton`: fall detection with no Python in the path

- **Inspiration:** the MediaPipe pose landmarker and gesture recognizer samples.
- **Input:** RTSP video.
- **Graph (as built):** RTSP → queue → `media`: `letterbox` to 640×640 and `to_tensor` (`FP32`, `NCHW`, scale 1/255) → `openinference` to YOLOv8n-pose exported to ONNX **with NMS in the model** → `output_expr` turns the output tensor into people with 17 keypoints, mapped back from letterbox coordinates, and decides `lying` (box wider than tall) or `upright` → `switch`: lying → alert → `draw_boxes` (people, and keypoints as small boxes) → MJPEG. The "arms raised" rule of the first draft was dropped: no freely licensed test footage of it was found.
- **Shows:** the full native tensor path (frame → tensor → model → parts), which no example uses; `letterbox`; reading a model's output tensor in CEL.
- **Services:** Triton (CPU) with an ONNX model; no Python service.
- **Caveat:** non-maximum suppression in CEL is possible (pairs of candidates and IoU) but expensive at 8,400 candidates, so the model must include it. A fall is decided on one frame; requiring it on several frames needs state (B3).

### A6. `visual-search`: image search and zero-shot labelling

- **Inspiration:** MediaPipe image embedder and text embedder samples; Roboflow CLIP Comparison block.
- **Input:** two graphs, as `rag`: `ingest.yaml` takes images; `search.yaml` takes an image or a text.
- **Graph (search):** `switch` on `content_type`: an image → `media` `resize` 224 + `to_tensor` → CLIP image encoder on Triton; text → CLIP text encoder → `http` search in Qdrant → reply the closest images. A third graph, `classify.yaml`, compares the image embedding with the label embeddings given as parameters (`cosine`), sorts with `sortBy` and replies with the best label and its score.
- **Shows:** switch on the content type, two models of one family on Triton, `cosine` on embeddings, zero-shot classification without a classifier.
- **Services:** Triton with the two halves of a CLIP ONNX export; Qdrant (already used by `rag`).

### A7. `sound-alarm`: events in what a microphone hears

- **Inspiration:** MediaPipe audio classifier (YAMNet).
- **Input:** RTSP audio.
- **Graph:** `media`: `resample` to 16 kHz, `pcm` `f32` mono, `pad_or_trim` 0.975 s, `to_tensor` → `openinference` to Triton serving YAMNet → `output_expr`: the scores of the watched classes (glass breaking, smoke alarm, siren, scream, dog bark) by index, the best of them with `sortBy` → `switch`: a watched class above its threshold → alert with the class and score; default → stdout.
- **Shows:** the audio tensor path, which no example uses; a classifier whose input the media node builds completely.
- **Services:** Triton with YAMNet (ONNX or TF SavedModel).

### A8. `voicemail-triage`: recorded messages to the right desk

- **Inspiration:** AI Edge Gallery "Audio Scribe"; call-centre triage.
- **Input:** an HTTP upload of a recording.
- **Graph:** `ensemble` of `transcription` (original language, with `verbose_json` for the detected language) and `translation` (to English) → `openai` chat over the English text with a schema `{topic, urgency, callback_number, summary}` → `switch` on `urgency`: `high` → `http` POST to the on-call channel; otherwise → `http` POST to the ticket queue → reply with the transcript, translation and classification.
- **Shows:** the `translation` operation (unused so far), two audio operations in parallel, the `llm-triage` pattern on audio.
- **Services:** Speaches (Whisper translates to English), Ollama.

### A9. `upload-moderation`: checks before user content is published

- **Inspiration:** Roboflow content-moderation workflows; the OpenAI moderation endpoint.
- **Input:** an HTTP upload: a picture and its caption (JSON with base64, or a picture with the caption as a query parameter).
- **Graph:** `transform` keeps the picture → `ensemble`, merge with `expr`: `moderation` of the caption (and of the picture, with an omni-moderation model); a face detector → `switch`:
  - flagged → `transform` writes the rejection `{accepted: false, categories}`;
  - faces → `media` `pixelate` of the face regions → `http` PUT to the object store;
  - default → PUT as it is.
- **Shows:** the `moderation` operation, ensemble merge, `pixelate` with regions from a detector, a three-way decision in request/reply.
- **Services:** the hosted moderation API, or a Llama Guard model through `chat` where no `/moderations` server is available (Ollama has none); the face detector of `video-anonymization`; MinIO.

### A10. `rag-rerank`: retrieval with reranking and a streamed model

- **Inspiration:** an extension of the current `rag` example, in the form most production RAG systems take.
- **Input:** an HTTP question.
- **Graph:** `embeddings` → `ensemble`, `on_error: partial`, of a vector search in Qdrant (top 20) and a keyword search (Qdrant full-text filter, or Meilisearch), each with a `circuit_breaker` → merge and de-duplicate by ID (`distinct`) → `rerank` (vLLM or Infinity serving a BGE reranker) → the 4 best with `sortBy` → `openai` chat with `stream: true` → reply `{answer, sources}`.
- **Shows:** `rerank`, `stream: true` (the first-token metric), `partial`, circuit breakers: no example has any of the four.
- **Services:** Qdrant, Ollama, a server with `/rerank` (vLLM on CPU, or Infinity; Ollama has none).

### A11. `browser-webcam`: detection on the webcam of a browser

- **Inspiration:** the MediaPipe web demos; Roboflow's in-browser webcam inference.
- **Input:** a static HTML page captures the webcam into a canvas, sends each frame as a JPEG over a WebSocket, and shows the reply; it sends the next frame when the reply arrives.
- **Graph:** WebSocket source, request/reply → keep frame → detector → `media` `draw_boxes` → reply with the annotated JPEG. A variant returns JSON and the page draws the boxes.
- **Shows:** the WebSocket source, which no example uses; a camera without a camera server.
- **Services:** the detector of the existing examples; the HTML page served by any static server.
- **Caveat:** a dropping queue is refused in this mode, so the page must pace itself.

### A12. `shadow-model`: a new model next to the one in production

- **Inspiration:** Roboflow model monitoring and detections-consensus blocks; shadow deployment in MLOps.
- **Input:** an HTTP image; request/reply.
- **Graph:** `ensemble`, `on_error: partial`, `join_timeout_ms` 2000, of the production detector and the candidate (the candidate with a `circuit_breaker` and a short `timeout`) → merge: the production result, plus agreement measures (boxes matched by IoU, labels that differ, count difference) in CEL → `http` node posts the measures to a monitoring endpoint → `transform` keeps only the production result → reply.
- **Shows:** the ensemble with a timeout, the failure of one branch hidden from the caller, the `X-Ensemble-Failed-Branches` header.
- **Services:** two detectors (two YOLO sizes), a monitoring stub or InfluxDB.

### A13. `voice-actions`: spoken commands to a device API

- **Inspiration:** AI Edge Gallery "Mobile Actions" and "Tiny Garden" (natural language to function calls).
- **Input:** an HTTP recording.
- **Graph:** `transcription` → `openai` chat with `tools` (`turn_on_light(room)`, `set_temperature(room, degrees)`, `get_status(device)`) and `tool_choice: required`, `output: response` → `transform` reads `choices[0].message.tool_calls[0]` → `switch` on the function name → `http` node calls the device API (Home Assistant REST, or a stub) → `openai` chat writes a confirmation from the result → `speech` → reply MP3.
- **Shows:** function calling with **one** fixed round, and why that is a graph and a loop is not (B8).
- **Services:** Speaches, Ollama with a model that supports tools (qwen2.5 or llama3.2), a device stub.

### A14. `shelf-audit`: small objects on a large picture (optional)

- **Inspiration:** Roboflow's Image Slicer and Detections Stitch blocks (SAHI); retail shelf notebooks.
- **Input:** an HTTP shelf photo, 4000 px wide.
- **Graph:** `transform` computes a grid of tiles with 20 % overlap → `media` `crop` with `boxes` from that grid → `foreach`: detector → `transform`: shift each tile's boxes by its offset (`parts.foreach.index`), flatten, remove duplicates in the overlaps (IoU above 0.5, keep the higher score) → `group_by(label)` → compare the counts with the planogram given as a parameter → reply `{missing, counts}`.
- **Shows:** foreach over tiles, `group_by`, heavy CEL; it measures the expression cost limit on a realistic case.
- **Caveat:** de-duplication is quadratic in the number of boxes; a few hundred boxes may need `expressions.cost_limit` raised. A native `tiles` operation would remove the grid expression (B9).

### A15. `city-report`: citizen reports routed to a department (optional)

- **Inspiration:** smart-city reporting apps (potholes, graffiti, broken lights, waste); Roboflow road-damage models; DigitalHub's public-administration users.
- **Input:** HTTP JSON `{text, image_b64, lat, lon}`.
- **Graph:** `ensemble` of a vision chat on the photo (schema: category, severity) and a text chat on the description (same schema) → merge: agree → that category; disagree → `needs_review` → face and plate detector → `media` `blur` of those regions → `switch` on category → `http` POST to the department's endpoint (Open311 `requests.json` form) → reply with the ticket ID.
- **Shows:** consensus between two modalities, privacy redaction before storage, the domain DigitalHub's users work in.

### A16. `model-cascade`: KServe InferenceGraph examples as service graphs

- **Inspiration:** KServe's image pipeline: a cat/dog classifier, then a dog-breed classifier for dogs only, with the first answer returned for cats. Also KServe's other examples of its node types: a sequence with conditional steps, a switch over three ranges of a score, an ensemble of three models whose answers are keyed by step name.
- **Input:** an HTTP image; request/reply.
- **Graph:** `transform` keeps the picture → cat/dog classifier → `switch`: `when: body.predictions[0] == "dog"` → breed classifier, sent `parts.image` (KServe's `data: $request`); default branch → the first answer as it is (KServe's short-circuit). A second file, `ensemble.yaml`, writes the three-model ensemble with `merge_mode: expr` and `{"model_a": results[0], "model_b": results[1], "model_c": results[2]}`, the shape KServe returns.
- **Shows:** a migration path for DigitalHub users who have KServe graphs. The README has a table from InferenceGraph to Service Graph: `Sequence` → `sequence`; `Switch` → `switch` with `when` (CEL in place of GJSON, and on gRPC too, where KServe allows conditions only over REST); `Ensemble` → `ensemble`; `data: $request`/`$response` → named parts and `input_expr`; `routerTimeouts` → `process_timeout` and node timeouts. `Splitter` has no equivalent (B14). Beyond KServe, the graph adds media operations, stream sources and `on_error`.
- **Services:** the two classifiers of the KServe tutorial behind KServe or TorchServe, or the dog-breed classifier of the existing examples.

### A17. `hard-examples`: pictures collected for retraining

- **Inspiration:** DeepStream's `deepstream-transfer-learning-app` (saves the images of low-confidence detections for training) and `deepstream-image-meta-test` (saves crops as JPEG); Ultralytics Object Cropping; Roboflow active learning.
- **Input:** an MJPEG or RTSP stream.
- **Graph:** queue → keep frame → detector → `transform`: the uncertain detections (score between 0.3 and 0.6) → `switch`: any uncertain → `sequence` of an `http` PUT of the frame and of its detections as a YOLO or COCO annotation, to an object store under the event ID, then `media` `crop` of the uncertain boxes and a `foreach` whose body PUTs each crop; default → passthrough. Sink: stdout, one summary line per frame.
- **Shows:** a foreach whose body writes; how to save several files per event (the folder sink writes one file per event, and a list of crops is one event).
- **Caveat:** the HTTP node does not sign S3 requests. The example uses a MinIO bucket that accepts uploads, or a small upload service (B12).

### A18. `vehicle-attributes`: several classifiers per detected object

- **Inspiration:** DeepStream's `deepstream-test2` (TrafficCamNet, a tracker, then VehicleMakeNet and VehicleTypeNet on each vehicle); Savant's `age_gender_recognition`.
- **Input:** RTSP video, and an HTTP variant for single pictures.
- **Graph:** queue → keep frame → detector → `media` `crop` of the vehicles, `resize` 224 → `foreach`: `ensemble` of a make classifier and a type classifier (Triton, `to_tensor`) and a colour question to a vision model with a closed list of colours → merge `{make, type, colour}` → `zip` with the detections → `draw_boxes` with labels such as "red sedan" → MJPEG.
- **Shows:** an ensemble inside a foreach: several secondary models per object, in parallel.
- **Services:** public make and type classifiers (NVIDIA TAO's ONNX models, subject to their licence, or a classifier trained on Stanford Cars), Ollama.
- **Caveat:** DeepStream classifies each vehicle once per track; without a tracker (B1) the graph classifies it on every frame it processes.

### A19. `frame-to-frame`: a model that returns a picture

- **Inspiration:** Savant's `super_resolution` (360p to 1080p) and `animegan`; the MediaPipe face stylizer.
- **Input:** an MJPEG stream.
- **Graph:** queue of 1, `drop_oldest` → `media` `resize` and `to_tensor` (`NCHW`, `FP32`) → `openinference` to Triton serving Real-ESRGAN or AnimeGANv2 as ONNX → `media` `from_tensor` on the output part (`layout: NCHW`, `scale: 255`) and `encode` → MJPEG sink.
- **Shows:** `from_tensor`, which no current example and none of A1 to A15 uses: a model output that is a picture, never written to JSON.
- **Caveat:** on a CPU, a few frames per second at small sizes at best; the queue keeps the stream live. Showing the input and the output side by side needs compositing (B7).

### A20. `answer-guard`: a safety check on the model's answer

- **Inspiration:** Redpanda Connect's `ollama_moderation` processor, whose example classifies the answer of a chat model with Llama Guard 3 (or ShieldGemma). `llm-gateway` checks the question; this checks the answer.
- **Input:** an HTTP question.
- **Graph:** `transform` keeps the question → `openai` chat, the answer stored with `output_part` → `openai` chat to `llama-guard3` with the question as the user message and the answer as the assistant message, `output: text` → `transform`: `safe` when the text starts with `safe`, the category from its second line → `switch`: safe → the answer; unsafe → a refusal naming the category.
- **Shows:** a model that judges another; reading a classifier that answers in fixed text, not in a schema.
- **Services:** Ollama with `gemma3` and `llama-guard3:1b`. It is also the local stand-in for the `moderation` operation in A9.

### Coverage of features by the proposed examples

| Feature without an example today | Covered by |
|---|---|
| Ensemble (`concat`, `expr`, `partial`, `join_timeout_ms`) | A2, A3, A8, A9, A10, A12, A15 |
| WebSocket source | A11 |
| Webhook-style notifications (as service nodes) | A1, A5, A7, A8 |
| Circuit breaker | A10, A12 |
| RTSP video, H.264 with the media build | A1, A5 |
| `to_tensor` / `letterbox` → Open Inference | A5, A6 |
| Audio `to_tensor` → Open Inference | A7 |
| `moderation`, `rerank`, `translation` | A9 (as a validated variant: no local server offers moderation), A10, A8 |
| `stream: true` | A10 |
| `tools` in a chat request | A13 |
| `from_tensor` (a model that returns a picture) | A19 |
| Foreach with an ensemble in its body; foreach with side effects | A18; A17 |

`image_generation` is still not covered. A variant of A3 could make a thumbnail of each record, but no local server generates pictures on a CPU in reasonable time. It is better shown against a hosted API in the README of the node than as an example.

### Suggested order

1. **A1, A11, A12, A16**: they cover RTSP video, the WebSocket source and the ensemble, the largest gaps, and reuse the detector and classifiers of the existing examples. A16 also gives KServe users their way in.
2. **A5, A7, A19**: they prove the "no Python" tensor path for video and audio, in both directions, which the transformation design was written for.
3. **A10, A8, A9, A20**: they finish the OpenAI operations.
4. **A2, A3, A4, A6, A13, A17, A18**, then A14 and A15 if wanted.

### Implementation status

Built and run on 17 December 2026 (Apple M4 Pro, services in Podman 5.8, CPU only). Each README has the commands and the measured output.

A5, A7 and A19 were planned for Triton. Its image (about 10 GB to download for arm64) did not fit on the test machine, so they use [`examples/onnx-server`](../../examples/onnx-server/): Triton's own server through PyTriton, serving ONNX files with ONNX Runtime, in an image of 0.6 GB for amd64 and arm64. The graphs speak the Open Inference Protocol over gRPC and run unchanged against Triton or KServe with the same model files.

| # | Folder | Result | Differences from the plan, and what was learned |
|---|---|---|---|
| A1 | [`ppe-compliance`](../../examples/ppe-compliance/) | Stream: one frame a second, 33 frames in 30 s, 27 alerts, no drops, no errors; the same with the H.264 stream and the media build. Picture: report in 0.54 s | The model (`keremberke/yolov8n-hard-hat-detection`, no licence stated) has no vest class: heads are matched to people instead, with a second detector in an ensemble. The test video is made by `setup.sh` from CC BY 4.0 pictures, downloaded rather than committed because some pictures of the dataset carry press watermarks. go2rtc's plain `#video=mjpeg` encodes at FFmpeg's default 200 kbit/s, which blurred the frames enough to hide every bare head after the first second; the stream now sets the JPEG quality. |
| A11 | [`browser-webcam`](../../examples/browser-webcam/) | Chrome 159 with a fake camera: 6.5 frames a second with the annotated JPEG, 7.2 with JSON, about 140 ms a round trip | Found and fixed a defect: the WebSocket source sent a picture as a text message, which browsers refuse (see the hardening list, 17 December 2026). A JSON variant was added, in which the page draws the boxes. |
| A12 | [`shadow-model`](../../examples/shadow-model/) | Normal, candidate hung, candidate recovered, production down, monitor down, both down: all as designed | Production's answer is served when the candidate fails, and the candidate's when production fails (failover). The report to the monitor is a branch of a `partial` ensemble with a pass-through branch, so it cannot fail the reply. The shadow costs the caller the candidate's time: about 0.27 s a request in place of 0.11 s, bounded by its 1 s timeout and its circuit breaker. A shadow that adds no time needs a branch the reply does not wait for (B18). |
| A16 | [`model-cascade`](../../examples/model-cascade/) | Dog: 0.50 s through both models; cat or other: about 0.1 s through one; ensemble of three: 0.47 s | A cat/dog classifier service was written (an ImageNet classifier whose dog and cat probabilities are added up). Translating KServe's graph showed a difference worth documenting: a step of a KServe sequence without `data` receives the original request, a node of a service graph the previous answer. |
| A19 | [`frame-to-frame`](../../examples/frame-to-frame/) | Stream: 10 frames a second, 228 frames in 23 s, 64 ms each in the model, no drops. Picture: 0.08 to 0.16 s | The model is the "mosaic" fast neural style transfer of the ONNX model zoo (BSD-3-Clause), not Real-ESRGAN or AnimeGAN: small, fast on a CPU, and with a clear licence. |
| A5 | [`pose-triton`](../../examples/pose-triton/) | 165 frames in 33 s, 72 ms each in the model, no drops; 50 alerts, all from the frames of people lying down, none from the street | Test footage: a street scene of the repository, then two public-domain photographs of people lying down (Wikimedia Commons). Turning the street video on its side to fake people lying failed: the model finds no one in it. Small, distant people are missed. |
| A7 | [`sound-alarm`](../../examples/sound-alarm/) | 38 two-second windows in 38 s, 25 ms each in the model; 14 alerts, none from speech | YAMNet as ONNX with its spectrogram inside takes the waveform the media node makes. Test audio: speech of the repository, a smoke alarm made by FFmpeg (heard as one), and a CC BY 4.0 fire-engine siren (heard as "Fire alarm", never as "Siren"). A synthetic siren was heard as a sine wave and dropped. |
| A10 | [`rag-rerank`](../../examples/rag-rerank/) | Five questions answered in 0.7 to 1.4 s (rerank 0.34 s, chat 0.68 s, 0.34 s to the first piece); the right passage first for each; with the reranker stopped or one search unreachable, answers go on | Reranker: bge-reranker-v2-m3 on llama.cpp's server. A first choice, jina-reranker-v1-turbo-en (77 MB), scored every passage almost the same and ordered them badly. The keyword search is Qdrant's full-text index, not Meilisearch. |
| A8 | [`voicemail-triage`](../../examples/voicemail-triage/) | Three recordings (Italian, English, German) routed as expected: on-call, tickets, tickets; 10 to 21 s each, mostly Whisper on the CPU | The voicemails were made with Kokoro (Speaches) and are in the repository. `gemma3` needed topics described in the prompt, and a "full sentence" reason, to fill the form well. |
| A9 | [`upload-moderation`](../../examples/upload-moderation/) | Crew portrait stored with 3 faces pixelated; a threatening caption refused; with the face detector stopped the upload fails (fail closed) | No local server offers `/v1/moderations`: Llama Guard checks the caption and `gemma3` the picture. The `moderation` operation is shown as a variant for the hosted API, validated but not run. The face detector of `video-anonymization` crashed under OpenCV 5; the example's requirements now pin OpenCV below 5. |
| A20 | [`answer-guard`](../../examples/answer-guard/) | Six questions: three answered, three refused before the chat model was called (0.15 s each) | Llama Guard also checks the question, so harmful requests never reach the chat model. A chest-pain question was refused as "specialized advice"; the refusal now depends on the category and points to emergency services. No answer of `gemma3` was judged unsafe in the run. |
| A2 | [`plate-reader`](../../examples/plate-reader/) | Five CC0 photographs: the three current plates read (AL480GC by OCR, BT133CC by OCR, BQ800YJ by the vision model), two older formats left for a person; the watched plate alerted | OCR is RapidOCR (PaddleOCR's models on ONNX Runtime), in the shared [`ocr-server`](../../examples/ocr-server/). Neither reader was right on every plate; together they were. The plate detector is YOLO11n (AGPL-3.0); an MIT YOLOv8 model found fewer plates. Plate datasets on Hugging Face hold scraped, watermarked photographs, so the pictures come from Wikimedia Commons. |
| A3 | [`document-intake`](../../examples/document-intake/) | Two drawn receipts (made by a script in the folder): one to records, one to review because its lines do not add up; about 4.5 s each | The vision model dropped the check digit of both VAT numbers; the check-digit test caught it, and the VAT number is now taken from the OCR text. |
| A4 | [`zone-occupancy`](../../examples/zone-occupancy/) | 66 frames in 33 s, counted per zone and written to InfluxDB, none dropped | Grafana left out: InfluxDB's own interface and a Flux query show the data. Written with `precision=s`, two frames of a second overwrote each other; `precision=ms` fixed it. |
| A6 | [`visual-search`](../../examples/visual-search/) | 22 CC0 pictures indexed in a second; searches in about 15 ms; zero-shot labels right for the three pictures tried | CLIP's text half takes token numbers: a small tokenizer service is needed, because CEL cannot tokenize and the OpenInference node does not send `BYTES` input tensors yet (hardening list, phase 5). The 8-bit CLIP missed "people dancing at night" for the dance club picture. |
| A13 | [`voice-actions`](../../examples/voice-actions/) | Three commands carried out (light, thermostat, garage door status) in 3 to 4 s; a joke went to the default branch; 35 degrees was refused by the device API | `gemma3` has no function calling in Ollama: `qwen2.5:3b` is used. |
| A17 | [`hard-examples`](../../examples/hard-examples/) | 30 frames in 30 s, all with uncertain detections, stored with annotations and 200 crops (3.3 MB) | Every frame of the busy test scene qualified: a real collector needs sampling or de-duplication, which needs B14 or state (B3, B6). |
| A18 | [`vehicle-attributes`](../../examples/vehicle-attributes/) | Five pictures: makers read well by the vision model; CLIP's type and colour weaker ("camper van" for most vans and a pickup) | Trained make and type classifiers replaced by CLIP zero-shot on the A6 setup. The detector returned one van as a bus and a truck; an IoU filter in `output_expr` removes such duplicates. |
| A14 | [`shelf-audit`](../../examples/shelf-audit/) | Bookshelf: 0 books on the whole picture, 48 with 2 × 3 tiles, 163 with 3 × 4; bookstore: 10 against 45 | Books and bottles of COCO's classes in place of a retail planogram; the merge uses intersection over the smaller box, and the graph raises `expressions.cost_limit` for the pairwise comparison. Even tiled, most spines are missed: a shelf audit needs a detector trained on the shelf's products. |
| A15 | [`city-report`](../../examples/city-report/) | Five reports: four agreed and became requests, the fifth (a pothole photo with a text about a street light) went to review; one plate and one pasted portrait blurred | Two people behind a van's windscreen were not found by the face detector and stayed visible: the README says to use a stronger detector, or blur all people, before relying on it. |
