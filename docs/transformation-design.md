<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Data transformation in the service graph: design

- Status: phase 1 is implemented; phases 2 to 5 are not started. Written 15 December 2026.
- Scope: how a graph converts data between services (JSON reshaping, image and audio conversion, tensor preparation) without calling a service for it.
- Tasks: see [Roadmap](#roadmap) and [Tasks](#tasks) at the end.

## Summary

Today the only way to transform data inside a graph is a Go text template with a JSONPath helper, attached to a service call. It cannot filter or compute, it produces JSON as text, and it cannot touch images or audio. Every conversion beyond field extraction therefore lives in a Python service (see `examples/label_replacement/image_crop_server.py`, which only crops images).

The proposal has four parts:

1. **Typed payloads.** An event can carry decoded media (an image frame, an audio buffer, a tensor) next to its JSON, and encodes it only when it leaves the process.
2. **A catalog of native operations**, exposed as a new `media` node: decode, crop, resize, convert to tensor, blur, resample and so on, written in Go.
3. **One expression language, CEL**, for everything a graph computes: switch conditions, input and output mappings, ensemble merges and operation parameters.
4. **Service nodes stay the escape hatch** for arbitrary code. No scripting language is embedded in the first version.

Existing templates and JSONPath conditions keep working unchanged.

## Current state

| Mechanism | Where | Limits |
|---|---|---|
| Go `text/template` with `jp`, `json`, `tensor`, `raw`, `string`, `base64encode`, `base64decode` (`pkg/util/util.go`) | `input_template` and `output_template` of the HTTP and WebSocket nodes, `input_templates` and `output_template` of the OpenInference node, `concat_template` of the ensemble | Produces text, so the author is responsible for valid JSON (quoting, commas). No filtering, arithmetic or conditional logic. |
| JSONPath (`ohler55/ojg`) | `condition` of switch branches | Predicates over the JSON body only. |
| `tensor` template function | OpenInference inputs | Turns bytes into a JSON array of numbers as text, which the node then parses back into bytes. |
| RTSP source, H.264 path (`pkg/sources/rtsp/video.go`) | Video events | Decodes to YUV, encodes to JPEG, and every service downstream decodes the JPEG again. |

Three consequences:

- **Transformations are tied to a service call.** A step between two services needs a service of its own.
- **Images travel as base64 inside JSON** whenever they must be combined with metadata (about 33% larger, plus an encode and a decode at each hop).
- **Every frame is re-encoded** at least once between the camera and the model.

What the example services do with Pillow, OpenCV, torchvision and numpy, apart from running models:

| Operation | Example |
|---|---|
| Decode JPEG/PNG to RGB | almost every service |
| Crop by bounding box | `image_crop_server.py` |
| Resize | `anonymization_handler.py`, `dog_breed_classifier_server.py` |
| Image to tensor: scale, normalize, CHW layout (`ToTensor`, `Normalize`, `blobFromImage`) | classifier, anonymization |
| Encode JPEG with a quality setting | crop, anonymization |
| Grayscale, Gaussian blur, pixelate, draw rectangles | anonymization |
| 16-bit PCM to float32 in [-1, 1] | `whisper_server.py` |

All of these are cheap and deterministic. Model inference (YOLO, Haar and DNN face detection, BLIP, Whisper) is out of scope and stays in services.

## Goals and non-goals

Goals:

- **Expressive enough** to remove conversion-only services: JSON reshaping, image and audio preparation, tensor construction.
- **Cheap at run time.** No per-event interpretation of pixel or sample loops; no re-encoding between nodes.
- **Safe.** A graph definition cannot hang a worker, exhaust memory or reach the file system or network through a transformation.
- **Maintainable.** Standard tools over home-grown ones; as few languages and native dependencies as possible; the default build stays `CGO_ENABLED=0`.
- **Checked at deploy time.** A graph with a broken expression or an operation that cannot accept its input fails at start-up, as configuration errors do today.
- **Backward compatible.** Existing graphs run unchanged.

Non-goals:

- Running models inside the graph.
- GPU preprocessing. That belongs in the model server (Triton DALI, OpenVINO preprocessing) and needs nothing from the graph.
- A general-purpose scripting runtime for user code in the first version (see [Decisions](#decisions-and-rejected-alternatives)).

## How similar systems solve it

| System | Built-in transformations | Expressions | Custom logic | Media handling |
|---|---|---|---|---|
| Roboflow Workflows | Large catalog of typed blocks (dynamic crop, detections filter and transformation, consensus) | UQL, its own JSON-encoded operation language | Python blocks embedded in the workflow, run in isolated containers on its cloud; a flag disables them when self-hosted | Images stay decoded in process, converted lazily |
| KServe InferenceGraph | None; routing only (Sequence, Switch, Ensemble, Splitter) | GJSON conditions | A separate Python transformer container per model | Serialized between steps |
| OpenVINO Model Server DAG | Layout, colour, mean and scale compiled into the model | None | C++ custom nodes (its image node uses libvips) | A demultiplexer fans a batch out; a gather step recombines |
| Triton | DALI backend for GPU decode, resize, normalize | None (ensembles wire tensors) | Python backend | Tensors end to end |
| DeepStream, MediaPipe | Native plugins | Configuration only | Write a plugin | Decoded frames with attached metadata |
| Redpanda Connect (Go) | Processor catalog | Bloblang, its own mapping language | jq, JavaScript and WASM processors | Messages only |
| Kubernetes, Envoy | — | CEL (in Kubernetes also for object mutation) | WASM or Lua filters, webhooks | — |
| Node-RED, AWS Step Functions | — | JSONata | JavaScript function nodes, Lambda | — |

What they have in common, and what this design takes from them:

1. **A typed catalog of native operations is the main mechanism.** No media system runs pixel work in a scripting language.
2. **One small expression language** covers conditions and field mapping. Projects that invented their own (UQL, Bloblang, VRL in Vector) carry its documentation, tooling and bugs permanently.
3. **User code is isolated**, in containers or a sandbox, never in the engine's own process.
4. **Media stays decoded in memory** and is serialized at the edges.
5. **Fan-out and gather are engine features**, not something a script does.

## Design

### 1. Typed payloads

An event keeps its current interface. In addition it may carry **parts**: named, typed, immutable values.

| Part type | Content | Default serialization (what `GetBody()` returns) |
|---|---|---|
| `json` | A decoded JSON value | `application/json` |
| `bytes` | Opaque bytes with a content type | As is |
| `image` | A frame: pixel format (I420, RGB24, GRAY8), width, height, stride, planes | `image/jpeg`, at the quality configured where the frame was produced |
| `audio` | Linear PCM: sample rate, channels, sample format (S16LE, F32LE) | `audio/L16` style raw PCM, with the existing `X-Audio-*` headers |
| `tensor` | Open Inference data type, shape, little-endian data | Open Inference v2 JSON tensor |

Rules:

- **Lazy, cached conversion.** A part holds whichever forms have been asked for. An `image` built from a JPEG decodes on first pixel access; an `image` built from pixels encodes on first `GetBody()`. Each conversion happens at most once per part, guarded for concurrent readers.
- **Immutability.** Parts are never modified, in line with the existing rule that events are immutable and may be shared by ensemble branches. An operation produces a new part.
- **One main part.** An event has a main part, which defines `GetBody()` and `GetContentType()`, and optional named ones (for example `image` plus `detections`). Nodes that know nothing about parts see an ordinary event.
- **Serialization at the edge** is decided by the node that sends:
  - HTTP and WebSocket nodes send the main part's default serialization, or the result of an input mapping (see below). A mapping that returns a map containing image parts serializes them as base64 strings; a `multipart` option sends them as separate parts instead.
  - The OpenInference node sends `tensor` parts whose names match its `input_tensor_spec` directly as raw tensor contents, with no JSON text in between.
  - Sinks use the default serialization.
- **Responses** from services arrive as `bytes` or `json`, as today. A node can declare that a response is an image (`output_part: image`), which makes it lazily decodable downstream.

Implementation notes:

- New package `pkg/streams/payload` for the part types and conversions. Events expose parts through an optional interface (`Parts() map[string]Part`, `MainPart() Part`), following the pattern of the existing optional `envelope` interface. `Inherit` carries parts forward only when the child event asks for it.
- The RTSP H.264 path emits an `image` part holding the decoded I420 frame. JPEG encoding moves from the source to the first consumer that needs bytes, and disappears when the consumer is a `media` node.
- The MJPEG source and the RTSP MJPEG path keep emitting JPEG bytes, now wrapped as an `image` part so that decoding is shared.
- No buffer pooling in the first version. Parts are shared between branches, so ownership is not obvious; pooling is added only if profiles show allocation as a bottleneck.

### 2. Expressions: CEL

[CEL](https://github.com/google/cel-spec) is the single expression language. The Go implementation is the module `cel.dev/cel-go` (the project moved there from `github.com/google/cel-go` with version 0.32).

Why CEL:

- It is a standard with a specification, used by Kubernetes (validation and mutating admission policies), Envoy and Istio. DigitalHub users who write Kubernetes policies already know it.
- It always terminates, and evaluation has a cost limit.
- It returns structured values, so a mapping cannot produce invalid JSON.
- Programs compile once at start-up and are safe to evaluate from many goroutines.
- It is extended with ordinary Go functions.

**Variables available to an expression:**

| Variable | Content |
|---|---|
| `body` | The main part: a JSON value for `json`, `bytes` for raw bodies, an opaque handle for `image`, `audio` and `tensor` (phase 2). Until parts exist, the body is decoded according to its content type; JSON sent as `text/plain` or without a content type is recognised |
| `parts` | Map of named parts (phase 2) |
| `headers`, `fields` | Headers (names in lower case) and query parameters of the current event |
| `status`, `content_type`, `id` | Event attributes |
| `origin` | The source request: `origin.headers`, `origin.fields`, `origin.method`, `origin.path`, `origin.url`, `origin.id` |
| `results` | In an ensemble merge only, where the event variables other than `id` and `origin` do not exist: the list of the bodies of the branch results, in branch order, `null` for a branch that did not contribute |

**Where expressions are used:**

| Place | Key | Result |
|---|---|---|
| Switch branch | `when` (next to the existing JSONPath `condition`; a branch has one or the other) | `bool` |
| HTTP, WebSocket and OpenInference nodes | `input_expr`, `output_expr` (mutually exclusive with the corresponding template) | The new body: a map or list becomes JSON, `bytes` and media handles pass through |
| OpenInference node | `input_exprs` (per tensor, replacing `input_templates`) | A list of numbers, `bytes`, or a `tensor` handle |
| Ensemble | `merge_mode: expr` with `expr` | The merged body |
| New `transform` node (`type: service`, `kind: transform`) | `expr`, optional `headers` map of expressions | A mapping step with no service call |
| `media` node operations | Any parameter marked as dynamic (crop boxes, regions to blur, labels to draw) | The parameter value |

**Environment.** Standard library plus the `cel-go` extensions for strings, encoders (base64), math, lists, sets, bindings and two-variable comprehensions; optional types enabled (`body.?x.orValue(0)`); cross-type numeric comparison enabled, because JSON numbers arrive as `double` and `body.count > 1` must work.

**Custom functions.** CEL has no map merge, deep update, grouping or sum. These are added as Go functions, each with a declared cost:

| Function | Purpose |
|---|---|
| `merge(a, b)` | Shallow merge of two maps; `b` wins |
| `with(obj, path, value)` | Copy of `obj` with the value at a dotted path replaced |
| `without(obj, keys)` | Copy of a map without the listed keys |
| `group_by(list, key)` | Map from the value of field `key` to the list of elements having it |
| `sum(list)`, `avg(list)` | Aggregates over a list of numbers |
| `zip(a, b)` | List of pairs |

Example, replacing the labels of dog detections with the classifier's breed, which `dog_breed_classifier_server.py` does today (field names are illustrative):

```yaml
output_expr: |
  {
    "image": body.original_image_b64,
    "detections": lists.range(size(body.detections)).map(i,
      body.detections[i].label == "dog"
        ? merge(body.detections[i], {"label": body.breeds[i][0].label})
        : body.detections[i])
  }
```

**Limits and errors:**

- Each program runs with a cost limit and with the event's context, so a cancelled request stops evaluation. The limit is a graph-level setting (`expressions.cost_limit`, default 1,000,000). It is held process-wide, because a process runs one graph.
- An evaluation error (missing field, type mismatch, cost exceeded) produces an error event with status 422, as an unmatched switch does today. The message names the node and the expression. An event whose deadline passes during evaluation gets 504. This also holds for a switch `when`: unlike a JSONPath `condition`, which does not match when it cannot be evaluated, a failing `when` fails the event.
- At start-up every expression is parsed and checked. `body` is dynamically typed, so this catches syntax errors, unknown functions and wrong argument types, but not a misspelled field name. That is found at run time.

**What CEL does not cover.** Recursion over structures of unknown depth, and algorithms that need state across iterations. Neither appears in the current pipelines. If they become common, see [Open questions](#risks-and-open-questions).

**Known trap for authors.** Arithmetic between a JSON number and an integer literal is a type error (`body.count + 1`); write `body.count + 1.0` or `int(body.count) + 1`. The documentation must say this prominently.

### 3. The `media` node: image operations

A `media` node (`type: service`, `kind: media`) applies an ordered list of operations to the event's main part. Each operation is a Go function registered in a catalog with its accepted input type, its output type and a parameter schema. The list is validated at start-up: unknown operation, wrong parameter, or an operation that cannot follow the previous one.

| Operation | Input → output | Parameters |
|---|---|---|
| `decode` | bytes → image | `mode`: `rgb`, `gray`. Implicit when an operation needs an image and gets bytes |
| `encode` | image → bytes | `format`: `jpeg`, `png`; `quality` |
| `crop` | image → image or list of images | `box`, or `boxes` (dynamic); `format`: `xyxy`, `xywh`; `normalized` |
| `resize` | image → image | `width`, `height`; `mode`: `stretch`, `fit`, `fill`, `letterbox` (with `pad_color`); `interpolation`: `nearest`, `bilinear`, `bicubic` |
| `color` | image → image | `to`: `rgb`, `bgr`, `gray` |
| `blur`, `pixelate` | image → image | `regions` (dynamic; whole image when omitted); `radius` or `block` |
| `draw_boxes` | image → image | `boxes`, `labels` (dynamic); `color`, `thickness` |
| `to_tensor` | image or list of images → tensor | `name`, `dtype` (`UINT8`, `FP16`, `FP32`), `layout` (`NCHW`, `NHWC`, `CHW`, `HWC`), `scale`, `mean`, `std` |
| `from_tensor` | tensor → image | `layout`, `scale` |

Example: crop the detections, prepare a batch for a classifier served over Open Inference. This replaces `image_crop_server.py` and the preprocessing in the classifier.

```yaml
- type: "service"
  name: "crops-to-tensor"
  config:
    kind: "media"
    spec:
      input: "parts.image"                      # default: the main part
      ops:
        - crop:
            boxes: "body.detections.filter(d, d.score > 0.5).map(d, d.bbox)"
        - resize: { width: 224, height: 224, interpolation: "bilinear" }
        - to_tensor:
            name: "input__0"
            dtype: "FP32"
            layout: "NCHW"
            scale: 0.00392156862745098          # 1/255
            mean: [0.485, 0.456, 0.406]
            std: [0.229, 0.224, 0.225]
      num_instances: 4
```

Decisions:

- **A list of crops stays one event.** `crop` with `boxes` yields a list of images, and `to_tensor` turns it into one batched tensor. This keeps the one-request-one-reply contract of synchronous sources. Fanning out into one event per crop, and gathering the results, interacts with event correlation and is deferred (see [Roadmap](#roadmap), phase 5).
- **Pure Go by default**: the standard `image`, `image/jpeg` and `image/png` packages and `golang.org/x/image/draw` for scaling. Blur, pixelate, drawing and tensor conversion are small loops written in the project.
- **An optional build tag for libjpeg-turbo**, following the existing `openh264` tag, only if the phase 2 benchmark shows JPEG decoding to be the bottleneck. Turbo also decodes at reduced size (1/2, 1/4, 1/8), which makes downscaling a 1080p frame for a model much cheaper.
- **The node is CPU-bound.** It runs on the existing worker pool (`num_instances`) behind the existing node queue, so the overflow policies for live streams apply as they do to service nodes.

### 4. Audio operations

The RTSP source already delivers little-endian linear PCM with its format in headers. Audio operations live in the same `media` node and catalog.

| Operation | Purpose | Notes |
|---|---|---|
| `pcm` | Sample format (`s16`, `f32`) and channel mix-down (`mono`) | Loops |
| `resample` | Change the sample rate (for example 8 kHz G.711 to 16 kHz) | Polyphase windowed-sinc filter in pure Go |
| `pad_or_trim` | Fixed-length input (Whisper's 30 s) | |
| `vad` | Drop chunks without speech | Energy threshold with minimum speech duration. Emits nothing for a silent chunk, so it is allowed only in asynchronous graphs |
| `wav` | Wrap PCM in a WAV container for services that expect a file | 44-byte header |
| `to_tensor` | PCM to tensor | Shared with images |
| `log_mel` | Spectrogram features | Deferred: needed only when audio models are called with raw tensors, and must match the Python reference numerically |

```yaml
kind: "media"
spec:
  ops:
    - pcm: { format: "f32", channels: "mono" }
    - resample: { rate: 16000 }
    - vad: { threshold_db: -40, min_speech_ms: 300 }
    - to_tensor: { name: "audio", dtype: "FP32" }
```

### 5. Custom code

Anything the catalog and CEL cannot express is a service node, as today: a DigitalHub Python function, or any HTTP, WebSocket or Open Inference service. The platform already isolates and scales these. Preprocessing that needs a GPU is deployed with the model.

## Decisions and rejected alternatives

| Decision | Alternatives considered | Reason |
|---|---|---|
| CEL for expressions | **jq** (`gojq`): stronger at deep restructuring, but JSON only, Turing-complete, and a second syntax next to conditions. **JSONata**: very expressive for mapping, but the Go ports trail the specification. **Bloblang**: built for event mapping in Go and better than CEL at merging and deep assignment, but not a standard and tied to another project's library. **Expr**: comparable to CEL, no specification. | Standard, bounded, already known to Kubernetes users. Its gaps are closed by six Go functions. |
| No home-grown language | Extending the template functions (for example with Sprig); a JSON-encoded operation language like UQL | Templates still produce text. A new language is a permanent maintenance cost. |
| No embedded scripting runtime in the first version | **Starlark**: Python-like, deterministic, step limits. **JavaScript** (`goja`), **Lua** (`gopher-lua`): familiar but one runtime per worker and weaker limits. **WASM** (`wazero`): fast and sandboxed, but users need a compiler toolchain and the project needs a data-passing convention. | Python service nodes already are the escape hatch. A second language in the engine is a cost without a known user. Revisit with evidence (see open questions). |
| Declarative operation list for media | Media functions callable from a script | Pixel and sample loops must be native either way; a list validates at start-up and needs no interpreter. |
| Pure Go image stack, optional libjpeg-turbo | **libvips** (`govips`): fastest, but CGO and a native library in every image. **GoCV**: one-to-one with the `cv2` code, but hundreds of MB and manual memory management. | Keeps `CGO_ENABLED=0` as the default. Only the JPEG codec is likely to need native speed. |
| Batch within one event for crops | Fan-out to one event per crop with a gather step | Keeps the synchronous reply contract. Fan-out is deferred, not rejected. |

## Compatibility

- `input_template`, `output_template`, `input_templates`, `concat_template` and JSONPath `condition` keep their behaviour. They get no new features.
- A node that sets both a template and the corresponding expression is rejected at start-up.
- Events without parts behave exactly as today. A source that starts emitting an `image` part still returns JPEG bytes from `GetBody()` with content type `image/jpeg`.
- New dependencies: `cel.dev/cel-go` (pulls in an ANTLR runtime; protobuf is already a dependency) and, from phase 3, `golang.org/x/image`. Both are pure Go. CEL grows the stripped binary from 24 MB to 31 MB.

## Risks and open questions

| Item | Risk or question | How it is settled |
|---|---|---|
| Memory of raw frames | A 1080p I420 frame is about 3 MB, RGB about 6 MB, against roughly 100 to 300 KB as JPEG. A queue of N events holds N frames. | Document it; default queue sizes for nodes fed by a video source; measure in phase 2. Converting to the model's input size early keeps frames small. |
| Pure Go JPEG speed | May limit frame rate on high-resolution streams. | Benchmark in phase 2 on 1080p frames against libjpeg-turbo. The result decides the build tag. |
| Lazy conversion under sharing | Two branches asking for the same conversion at once. | Conversions are guarded per part and tested under the race detector. |
| CEL ergonomics | Strict numeric types and errors on missing fields surprise authors. | Cross-type comparison and optional types are enabled; documentation leads with both traps; error messages name the expression. |
| Is CEL plus the catalog enough? | Unknown until real pipelines are migrated. | Phase 1 and phase 3 each end by rewriting existing examples. Any transformation that still needs a Python service is recorded; a recurring pattern becomes a catalog operation or a custom function, and only a class of them justifies Starlark or WASM. |
| `transform` and `media` as `type: service` | The name "service" no longer fits a node that calls nothing. | Open. Either accept it, or add node types when the hardening list's "expose operators as YAML node types" item is done. |
| Resampler and (later) log-mel correctness | Subtle numeric differences change model accuracy. | Reference vectors generated with the Python libraries are checked in as test data. |

## Roadmap

Each phase is independently releasable and states when it is done. Sizes are rough estimates for one engineer: S up to two days, M up to a week, L more than a week.

| Phase | Content | Size | Depends on |
|---|---|---|---|
| 1 | CEL expressions | L | — |
| 2 | Typed payloads | L | — |
| 3 | Image operations (`media` node) | L | 2 |
| 4 | Audio operations | M | 2, catalog from 3 |
| 5 | By demand: fan-out and gather, libjpeg-turbo, log-mel, scripting review | — | 3, 4 |

Phases 1 and 2 are independent and can run in parallel. Phase 1 delivers the most for the least: it fixes JSON manipulation without touching the event model.

## Tasks

Tick an item when its change and its tests are merged. The checks of the hardening list apply: `go vet ./...` and `HEALTH_PORT=0 go test -race ./...`.

### Phase 1 — CEL expressions

Done when the `label_replacement` and `detections_consensus` examples run with expressions in place of templates and produce the same results, and the README documents expressions.

Implemented on 15 December 2026. The code is in `pkg/expr`, `pkg/nodes/transform` and the existing nodes; the README has an "Expressions" section.

- [x] Package `pkg/expr`: build the CEL environment (variables, extensions, optional types, cross-type numeric comparison), compile, evaluate with cost limit and context. (M)
- [x] Event binding: expose `body`, `headers`, `fields`, `status`, `content_type`, `id`, `origin`; decode a JSON body once per event and reuse it across expressions of the same node (the branches of a switch, the body and header expressions of a transform node). (S)
- [x] Custom functions `merge`, `with`, `without`, `group_by`, `sum`, `avg`, `zip`, each with a cost declaration and table-driven tests. (M)
- [x] Result conversion: map and list to JSON body, `bytes` to raw body, string to text, with the resulting content type. (S)
- [x] Switch: `when` on branches; reject a branch with both `when` and `condition`; default-branch and 422 behaviour unchanged. (S)
- [x] HTTP and WebSocket nodes: `input_expr` and `output_expr`; reject when the matching template is also set. (S)
- [x] OpenInference node: `input_exprs` per tensor and `output_expr`. (S)
- [x] Ensemble: `merge_mode: expr` with `results`. (S)
- [x] `transform` node kind: `expr` and optional `headers`; registered in the node registry and in the `main_test.go` kind check. (S)
- [x] Error contract: evaluation errors and exceeded cost become 422 error events naming node and expression; error events from upstream bypass expressions. (S)
- [x] Graph-level setting for the cost limit, with a default (`expressions.cost_limit`). (S)
- [x] Benchmarks: expression against the equivalent template on the `label_replacement` mappings (`BenchmarkMapping` in `pkg/app`; results below). (S)
- [x] Expression versions of the `label_replacement` and `detections_consensus` pipelines (`pipeline-expr.yaml` next to each `pipeline.yaml`, which is kept). A test checks that both versions are valid graphs and that every mapping produces the same JSON from the same body (`TestExamples_ExpressionsMatchTemplates`). (S)
- [x] README: "Expressions" section (variables, functions, the two numeric and missing-field traps, migration from templates). (S)
- [x] Run the two `pipeline-expr.yaml` examples against their services in containers and compare the results with the template versions. Run on 15 December 2026 (linux/arm64 containers, servicegraph built from the working tree, sample image `dogs.jpg`). `detections_consensus`: the two results are identical. `label_replacement`: identical apart from the timestamped file name of the annotated image.

Benchmark (Apple M4 Pro, Go 1.27, `go test -bench BenchmarkMapping ./pkg/app/`), on a 200 KB response of the image cropper carrying a 100 KB image and five crops:

| Case | Time per event | Memory per event |
|---|---|---|
| `output_template` of the image cropper | 0.64 ms | 2.7 MB |
| `output_expr` replacing it | 0.19 ms | 0.5 MB |
| Switch `condition` (JSONPath) `$.count > 3` | 0.083 ms | 0.22 MB |
| Switch `when` `body.count > 3` | 0.084 ms | 0.22 MB |

Both columns are dominated by decoding the JSON body. A template decodes it once per `jp` call; an expression decodes it once per event.

Found while implementing:

- A template's `jp` returns a single match unwrapped, so `$.classification_inputs[*].image_b64` yielded a string, not a list, when there was exactly one crop, and `null` when there was none. With exactly one detection the template version of `label_replacement` therefore sent the classifier a string where it expects a list, and the classifier answered 500 (`cannot identify image file`). Reproduced against the running services, then fixed: the templates of `label_replacement` and `object_detection_workflow` (which had the same pattern on `saved_images`) now build the list with `range`. The fixed `label_replacement` template was run against the services with four detections and with one; `object_detection_workflow` is covered by the regression test only (`TestExamples_CropsAreAListForAnyNumberOfDetections`). The expression `body.classification_inputs.map(c, c.image_b64)` always yields a list.
- An expression fails on a missing field where a template writes an empty list. The expression versions of the examples assume the services return every field they document.

### Phase 2 — Typed payloads

Done when an RTSP H.264 frame reaches an OpenInference model as a tensor without a JPEG being produced, existing graphs and examples run unchanged, and the benchmark results are recorded in this document.

- [ ] Package `pkg/streams/payload`: part types `json`, `bytes`, `image`, `audio`, `tensor`; immutability; default serialization of each. (M)
- [ ] Lazy cached conversions: JPEG and PNG to image and back, I420 to RGB, tensor to Open Inference JSON; safe for concurrent readers; race tests. (M)
- [ ] Event support: optional parts interface, main part defining `GetBody()` and `GetContentType()`, propagation through `Inherit` and the ensemble join. (M)
- [ ] CEL binding for parts: `parts`, opaque handles for media, base64 serialization when a media part appears in a JSON result. (S)
- [ ] RTSP source: emit the decoded H.264 frame as an `image` part; JPEG encoding on demand at the configured `jpeg_quality`. (S)
- [ ] MJPEG source and RTSP MJPEG path: wrap JPEG bytes as an `image` part. (S)
- [ ] RTSP audio: emit an `audio` part; headers unchanged. (S)
- [ ] OpenInference node: send `tensor` parts matching `input_tensor_spec` as raw contents (gRPC and REST); return output tensors as `tensor` parts. (M)
- [ ] HTTP node: `output_part` to type a response; `multipart` option for requests with several parts. (M)
- [ ] Sinks (MJPEG, file, folder, webhook, WebSocket): verify they receive the default serialization; regression tests. (S)
- [ ] Benchmarks: JPEG decode and encode of 1080p frames in pure Go against libjpeg-turbo; memory per queued frame; end-to-end frame latency before and after on the `pipeline` example. Record the results and the decision on the build tag here. (M)

### Phase 3 — Image operations

Done when the `label_replacement` example runs without `image_crop_server.py`, and the `video-anonymization` example blurs faces in the graph, with its service reduced to returning face boxes. Output images match the Python ones within a stated tolerance.

- [ ] Operation catalog: registration, parameter schema, input and output types, start-up validation of an operation list. (M)
- [ ] `media` node: configuration, worker pool, node queue, metrics and tracing consistent with service nodes; registered in the kind check. (M)
- [ ] Dynamic parameters: CEL expressions for operation parameters, compiled at start-up. (S)
- [ ] `decode`, `encode`, `color`. (S)
- [ ] `crop` with `box` and `boxes`, `xyxy` and `xywh`, normalized coordinates, clamping to the image. (S)
- [ ] `resize` with the four modes and three interpolations. (M)
- [ ] `to_tensor` and `from_tensor`: dtypes, layouts, scale, mean and std, batching a list of images. (M)
- [ ] `blur`, `pixelate`, `draw_boxes`. (M)
- [ ] Parity tests against reference images and tensors produced by Pillow, OpenCV and torchvision, checked in as test data with the script that generates them. (M)
- [ ] Rewrite `label_replacement` and `object_detection_workflow` to use the `media` node, and `video-anonymization` to blur in the graph; update their READMEs and compose files. (M)
- [ ] README: "Media node" section with the operation reference. (S)

### Phase 4 — Audio operations

Done when the `asr` example, with go2rtc reconfigured to serve G.711 at 8 kHz instead of 16 kHz PCM, feeds Whisper with audio resampled in the graph, and silent chunks are not sent.

- [ ] `pcm`: sample format conversion and mono mix-down. (S)
- [ ] `resample`: polyphase windowed-sinc; tests against reference output of a Python resampler, with a stated error bound. (M)
- [ ] `pad_or_trim`, `wav`. (S)
- [ ] `vad`: energy threshold with minimum speech duration; rejected at start-up in synchronous graphs. (S)
- [ ] `to_tensor` for audio. (S)
- [ ] Update the `asr` example and README. (S)

### Phase 5 — By demand

Scheduled when a pipeline needs it.

- [ ] Fan-out and gather: one event per element of a list part, results joined by event ID; defined behaviour for synchronous sources and for errors in a sub-event.
- [ ] `libjpegturbo` build tag and release image variant, if the phase 2 benchmark justifies it (together with the H.264 image variant from the hardening list).
- [ ] `log_mel` with parity tests against the Whisper and librosa implementations.
- [ ] Review of the transformations still done in Python services after phases 1 to 4; decide whether a script node (Starlark) or WASM modules are warranted.
- [ ] Additional image formats (WebP decode) and operations requested by users.

## References

- CEL: [specification](https://github.com/google/cel-spec), [Go implementation](https://github.com/google/cel-go)
- Roboflow Workflows: [dynamic Python blocks](https://docs.roboflow.com/workflows/developer-guide/developer-guide/dynamic-python-blocks), [kinds](https://docs.roboflow.com/workflows/developer-guide/developer-guide/kinds), [compiler](https://docs.roboflow.com/workflows/developer-guide/developer-guide/compiler), [Continue If](https://docs.roboflow.com/workflows/blocks/blocks/logic-and-branching/continue-if), [Detections Transformation](https://docs.roboflow.com/workflows/blocks/blocks/transformations/detections-transformation)
- KServe: [InferenceGraph](https://kserve.github.io/website/docs/model-serving/inferencegraph/overview)
- OpenVINO Model Server: [DAG scheduler](https://docs.openvino.ai/2024/ovms_docs_dag.html), [demultiplexing](https://docs.openvino.ai/2024/ovms_docs_demultiplexing.html)
- Redpanda Connect: [Bloblang](https://docs.redpanda.com/connect/guides/bloblang/about/)
