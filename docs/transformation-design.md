<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Data transformation in the service graph: design

- Status: phases 1 to 4 are implemented, apart from one example of phase 3 (see [Tasks](#tasks)). Of phase 5, which is scheduled by demand, fan-out and gather (the `foreach` node) and the media build variant (libjpeg-turbo, H.264) are implemented. Written 15 December 2026.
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

An event keeps its current interface. In addition it may carry **parts**: typed, immutable values (`streams.Part`, implemented in `pkg/streams/payload`).

| Part | Content | Serialized form (what `GetBody()` returns) |
|---|---|---|
| Image | Encoded bytes (JPEG, PNG) or decoded pixels (a standard `image.Image`; a video frame is a YCbCr 4:2:0 image) | The bytes it was built from, or a JPEG at the quality configured where the frame was produced |
| Audio | Linear PCM, little-endian: sample rate, bit depth, channels, source codec | The samples (`audio/pcm`) |
| Tensor | Open Inference data type, shape, raw little-endian elements | The Open Inference v2 JSON tensor object |
| Raw | Bytes of a known content type (a JSON document, text, anything else) | The bytes |
| List | Parts of one kind in a fixed order: the crops of an image, the results a `foreach` gathered. Elements that are bytes of an image content type are images | A JSON array: an image or audio element as a base64 string, a tensor as its JSON object, a nested list as an array, a JSON document as it is, text as a string, an empty element as `null` |

Rules:

- **Lazy, cached conversion.** An image built from a JPEG is decoded when its pixels are first needed; an image built from pixels is encoded when its bytes are first needed. Each conversion happens at most once per part and is safe to ask for from several goroutines.
- **Immutability.** Parts are never modified, in line with the existing rule that events are immutable and may be shared by ensemble branches. An operation produces a new part.
- **Content and named parts.** An event has its content, which is either a body or one main part (then `GetBody()` and `GetContentType()` are those of the part), and any number of named parts next to it. Nodes that know nothing about parts see an ordinary event.
- **Named parts travel with the event.** A node replaces the content of the events it processes; the named parts are inherited by every event derived from an event, like its ID and origin. A later node can therefore use the picture an earlier node sent to a detector without the detector returning it. Parts added inside ensemble branches do not survive the merge; those the event had when it entered do.
- **Images are recognised by content type.** A body with an `image/...` content type is an image wherever it comes from (an upload, a service response, the main part of an event, an element of a list gathered by a foreach), built once per event so that its decoded form is shared. A response therefore needs no declaration to be usable as an image downstream. `image(bytes)` reads the format of the bytes from their header and takes its content type, so the event whose content it becomes is labelled correctly; bytes that are not a supported image are an evaluation error.
- **Serialization at the edge** is decided by the node that sends:
  - HTTP and WebSocket nodes send the serialized content, or the result of an input mapping. Inside a JSON result an image or audio part is a base64 string and a tensor its JSON object.
  - The OpenInference node sends the tensors the event carries for its inputs as raw tensor contents, with no JSON text in between, and attaches its output tensors to the result as named parts. An input with neither a template nor an expression takes the named part with its name; the content of the event, when it is a tensor, is used for the input of the same name, or for the only input of a model with one. The data type must be the one configured; the shape is sent as it is when it agrees with the configured one (`-1` matches any size), with a leading `1` when the configured shape has one more dimension, and as the configured shape when that holds the same number of elements.
  - Sinks, and the reply of the HTTP source, use the serialized content.
- **Derived values are cached on the event** (`streams.Memo`): the decoded JSON body, the image of an image body. An event that passes several expressions, in one node or in several, is decoded once.

Implementation notes:

- The `Part` interface lives in `pkg/streams`, next to `Event`; the part types live in `pkg/streams/payload`. Events expose parts through an optional interface (`MainPart()`, `NamedParts()`), following the pattern of the existing optional `envelope` interface; `Inherit` merges the named parts of the parent into the child.
- The RTSP H.264 path emits the decoded frame as an image part, without copying it: the OpenH264 wrapper already copies the decoder's planes into a new buffer for every frame, and the part takes that buffer over (`payload.WrapI420Image`). `NewI420Image`, which copies, remains for a decoder that reuses its buffer. JPEG encoding moves from the source to the first consumer that reads the body, and does not happen when no consumer does.
- The MJPEG source and the RTSP MJPEG path emit their JPEG bytes as an image part, so that decoding is shared. RTSP audio is an audio part.
- The OpenInference node still builds its JSON response document for the body of the result. The output tensors are attached as parts next to it, as references to the raw data. Building the document only on demand would save the encoding of large tensors, but a tensor holding NaN cannot be encoded as JSON, and today that is reported as an error of the node; a lazy body would turn it into an empty body later. It is left as it is until profiles show the cost.
- No buffer pooling in the first version. Parts are shared between branches, so ownership is not obvious; pooling is added only if profiles show allocation as a bottleneck.

Not built, against the first draft of this document:

- `output_part` on the HTTP node, to declare a response an image. Recognising images by content type makes it unnecessary.
- A `multipart` option for HTTP requests with several parts. No example needs it: a mapping sends an image next to JSON as base64, and phase 3 removes the services that would receive it. Moved to phase 5, by demand.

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
| `body` | The content of the event: an image, an audio buffer or a tensor when the event carries one or its content type is an image type; otherwise the body decoded according to its content type (a JSON object or array sent as `text/plain` or without a content type is recognised; a bare scalar such as `42` is then text) |
| `parts` | Map of named parts: images, audio buffers and tensors as such, other parts decoded like a body |
| `headers`, `fields` | Headers (names in lower case) and query parameters of the current event |
| `status`, `content_type`, `id` | Event attributes |
| `origin` | The source request: `origin.headers`, `origin.fields`, `origin.method`, `origin.path`, `origin.url`, `origin.id` |
| `results` | In an ensemble merge only, where the event variables other than `id` and `origin` do not exist: the list of the bodies of the branch results, in branch order, `null` for a branch that did not contribute |

**Where expressions are used:**

| Place | Key | Result |
|---|---|---|
| Switch branch | `when` (next to the existing JSONPath `condition`; a branch has one or the other) | `bool` |
| HTTP and WebSocket nodes | `input_expr`, `output_expr` (mutually exclusive with the corresponding template) | The new body: a map or list becomes JSON, `bytes` and media handles pass through |
| OpenInference node | `input_exprs` (per tensor, replacing `input_templates`), `output_expr` | Per input tensor: a list of numbers, `bytes`, or a `tensor` handle; the result: as for the HTTP node |
| Ensemble | `merge_mode: expr` with `expr` | The merged body |
| New `transform` node (`type: service`, `kind: transform`) | `expr`, optional `headers` map of expressions | A mapping step with no service call |
| `media` node operations | Any parameter marked as dynamic (crop boxes, regions to blur, labels to draw) | The parameter value |

**Parts in expressions.** An image, an audio buffer or a tensor is an opaque value with properties (`body.width`, `parts.scores.shape`). `bytes(part)` is its serialized form (for a tensor, its raw elements), `pixels(image)` its pixels as a `UINT8` tensor `[height, width, channels]`, `image(bytes)` the image the bytes encode. As the whole result of an expression a part is passed on as it is, without being serialized.

**Environment.** Standard library plus the `cel-go` extensions for strings, encoders (base64, and `json.parse`, `json.encode`, `yaml.parse`, `yaml.encode`, which cel-go declares with an unbounded cost and this project charges one unit per ten bytes of text, so that they work under the cost limit), math, lists, sets, bindings and two-variable comprehensions; optional types enabled (`body.?x.orValue(0)`); cross-type numeric comparison enabled, because JSON numbers arrive as `double` and `body.count > 1` must work.

**Custom functions.** CEL has no map merge, deep update, grouping or sum. These are added as Go functions, each with a declared cost:

| Function | Purpose |
|---|---|
| `merge(a, b)` | Shallow merge of two maps; `b` wins |
| `with(obj, path, value)` | Copy of `obj` with the value at a dotted path replaced |
| `without(obj, keys)` | Copy of a map without the listed keys |
| `group_by(list, key)` | Map from the value of field `key` to the list of elements having it |
| `sum(list)`, `avg(list)` | Aggregates over a list of numbers. The sum of integers is an exact integer (an error when it overflows, as for `+`) |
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
- The functions this design adds charge about one unit per element they copy or visit. `with` copies every container along its path, and is charged for all of them, not only the outermost.
- The limit also bounds the size of the result. CEL shares values by reference while it evaluates, so `lists.range(1000).map(i, body)` costs little to evaluate but expands into a thousand copies of the body when it is converted. Converting the result is therefore charged against what remains of the same limit: one unit per value (scalar, list element, map entry), and one per 100 bytes of a string, of bytes or of a part (an image not yet encoded counts one byte per pixel). A list of parts is charged the same way, since it is serialized element by element.
- Decoding an image allocates what its header declares. Every decode (`pixels`, media operations) first reads the header and refuses, with 422, an image whose width times height is above a graph-level limit (`media.max_image_pixels`, default 25,000,000, which admits a 6K frame). Reading the size only (`body.width`) is not limited. The limit counts pixels, not bytes: a decoded image takes 1 byte per pixel (gray) to 8 (a 16-bit PNG), so up to 200 MB at the default, and operations that copy it need up to 4 bytes per pixel more (`blur`, `pixelate`, `draw_boxes`; 3 for `pixels`), per worker.
- An evaluation error (missing field, type mismatch, cost exceeded) produces an error event with status 422, as an unmatched switch does today. The message names the node (by its name, or by its label, such as `switch-1`, when it has none) and the expression. An event whose deadline passes during evaluation gets 504, and one whose context is cancelled (the caller went away, the application is stopping) 499: nothing was wrong with it. This also holds for a switch `when`: unlike a JSONPath `condition`, which does not match when it cannot be evaluated, a failing `when` fails the event.
- At start-up every expression is parsed and checked. `body` is dynamically typed, so this catches syntax errors, unknown functions and wrong argument types, but not a misspelled field name. That is found at run time.

**What CEL does not cover.** Recursion over structures of unknown depth, and algorithms that need state across iterations. Neither appears in the current pipelines. If they become common, see [Open questions](#risks-and-open-questions).

**Known trap for authors.** Arithmetic between a JSON number and an integer literal is a type error (`body.count + 1`); write `body.count + 1.0` or `int(body.count) + 1`. The documentation must say this prominently.

### 3. The `media` node: image operations

A `media` node (`type: service`, `kind: media`) applies an ordered list of operations to one value. Each operation is a Go function registered in a catalog (`pkg/nodes/media`) with the kinds of value it accepts, the kind it produces, and a strict parameter schema. The list is validated at start-up: unknown operation, unknown parameter, or an operation that cannot follow the previous one.

| Key of the spec | Meaning |
|---|---|
| `ops` | The operations, in order: a name (`decode`) or a map with one key, the name, whose value holds the parameters |
| `input` | Expression giving the value the operations start from (`parts.image`). Default: the content of the event |
| `output_part` | Store the result as this named part and leave the content alone. Default: the result becomes the content |
| `num_instances` | Workers |

| Operation | Input → output | Parameters |
|---|---|---|
| `decode` | bytes → image | — (implicit when an operation needs an image and gets bytes) |
| `encode` | image → image | `format`: `jpeg`, `png`; `quality` |
| `crop` | image → image (`box`) or list of images (`boxes`); not a list | `box`, or `boxes` (dynamic); `format`: `xyxy`, `xywh`; `normalized` |
| `resize` | image → image | `width`, `height`; `mode`: `stretch`, `fit`, `fill`, `letterbox` (with `pad_color`); `interpolation`: `nearest`, `bilinear`, `bicubic` |
| `color` | image → image | `to`: `gray`, `rgb` (the order of the channels of a tensor is a parameter of `to_tensor`) |
| `blur`, `pixelate` | image → image | `regions` (dynamic; whole image when omitted); `sigma` or `kernel`; `block` |
| `draw_boxes` | image → image | `boxes`, `labels` (dynamic); `color`, `thickness` |
| `to_tensor` | image or list of images → tensor | `name`, `dtype` (`UINT8`, `FP16`, `FP32`), `layout` (`NCHW`, `NHWC`, `CHW`, `HWC`), `order` (`rgb`, `bgr`, `gray`), `scale`, `mean`, `std` |
| `from_tensor` | tensor → image | `layout`, `order`, `scale` |

Example: crop the detections, prepare a batch for a classifier served over Open Inference. This replaces `image_crop_server.py` and the preprocessing in the classifier.

```yaml
- type: "service"
  name: "crops-to-tensor"
  config:
    kind: "media"
    spec:
      input: 'parts.image'
      ops:
        - crop:
            boxes: 'body.detections.filter(d, d.score > 0.5).map(d, d.box)'
        - resize: {width: 224, height: 224, interpolation: "bilinear"}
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

- **Dynamic parameters are expressions when they are strings.** `boxes`, `box`, `regions` and `labels` take a literal value or, as a string, a CEL expression over the event, compiled at start-up. All the expressions of a node share the event's variables, so its body is decoded once.
- **A list of crops stays one event.** `crop` with `boxes` yields a list part (`payload.List`); the image operations after it work on each element, and `to_tensor` turns it into one batched tensor. The exceptions are the parameters given per event, in the coordinates of one picture, which cannot apply to each element of a list: the boxes of `crop`, the `regions` of `blur` and `pixelate`, the `boxes` and `labels` of `draw_boxes`. An operation with one of them after a `crop` with `boxes` is refused at start-up (the operation list knows whether a value is one image or a list of images), and fails the event (422) when a list arrives only with the event. `blur` and `pixelate` without `regions` work on each element whole.
- **Boxes are checked.** A box with reversed corners, or a negative width or height, is an error of the event, for every operation: it is a mistake upstream, not a rectangle to be guessed. A coordinate far outside the image is taken as just outside it, so the result does not depend on the processor. One operation takes at most `max_boxes` boxes for one event (default 1024). Processing the elements one by one, with a service call per element, is what the `foreach` node is for (see [Fan-out and gather](#6-fan-out-and-gather-the-foreach-node)).
- **Cropping copies nothing.** A crop is a view of the image it was cut from (a sub-image), and resizing reads the source in whatever form it has. A decoded video frame goes through `crop`, `resize` and `to_tensor` without being converted as a whole or encoded.
- **Pure Go**: the standard `image`, `image/jpeg` and `image/png` packages and `golang.org/x/image/draw` for scaling (its bilinear and bicubic scalers take every source pixel into account when reducing, as Pillow does). Blur, pixelate, drawing and tensor conversion are small loops written in the project.
- **Failures are errors of the event**: an operation that cannot work on what an event holds (bytes that are not an image, a box outside the image, crops of different sizes in one batch) makes the event an error with status 422 naming the node and the operation.
- **No empty batch.** A picture without detections gives an empty list of crops, and `to_tensor` refuses it with 422 instead of producing a batch of size 0, which most inference servers refuse too. In the example above, a `switch` in front of the node (`when: size(body.detections.filter(d, d.score > 0.5)) > 0`) routes such pictures to a branch that answers without calling the classifier; the README shows it.
- **The node is CPU-bound.** It runs on the existing worker pool (`num_instances`) behind the existing node queue, so the overflow policies for live streams apply as they do to service nodes. It has the node metrics and a tracing span of the service nodes.

### 4. Audio operations

The RTSP source delivers little-endian linear PCM as an audio part that knows its format. Audio operations live in the same `media` node and catalog.

| Operation | Purpose | Notes |
|---|---|---|
| `pcm` | Sample format (`s16`, `f32`) and channel mix-down (`mono`) | Loops; 8, 16, 24 and 32-bit integers and 32-bit floats are read |
| `resample` | Change the sample rate (for example 8 kHz G.711 to 16 kHz) | Polyphase Kaiser-windowed sinc in pure Go, with the filter of `scipy.signal.resample_poly`. Each event is resampled on its own |
| `pad_or_trim` | Fixed-length input (Whisper's 30 s) | `seconds` or `samples` |
| `vad` | Drop chunks without speech | Level per frame against a threshold, with a minimum amount of speech. A chunk without a single speech frame is always dropped, so `min_speech_ms: 0` means "some speech". The node emits nothing for a dropped chunk |
| `wav` | Wrap PCM in a WAV container for services that expect a file | 44-byte header. Its result is a kind of its own, which no operation takes: `wav` comes last, and an image operation after it is refused at start-up |
| `to_tensor` | PCM to tensor | `FP32` in [-1, 1] or `INT16`; shape `[frames]` or `[frames, channels]` |
| `log_mel` | Spectrogram features | Deferred: needed only when audio models are called with raw tensors, and must match the Python reference numerically |

```yaml
kind: "media"
spec:
  ops:
    - resample: {rate: 16000}
    - vad: {threshold_db: -40, min_speech_ms: 300}
```

A node that may drop events cannot be used where every event must be answered. A node plugin declares it (`nodes.EventDropper`), and the application refuses, at start-up, such a node in a graph that replies to its caller (no output) and in the branch of an ensemble.

The `X-Audio-*` headers of the result describe the last audio of the operations (sample rate, bit depth, channels, and `X-Audio-Sample-Format`: `int` or `float`, so that 32-bit integers and floats are told apart), also when the result is no longer audio (WAV bytes, a tensor): a service that reads the sample rate from the headers reads the new one.

### 5. Custom code

Anything the catalog and CEL cannot express is a service node, as today: a DigitalHub Python function, or any HTTP, WebSocket or Open Inference service. The platform already isolates and scales these. Preprocessing that needs a GPU is deployed with the model.

### 6. Fan-out and gather: the `foreach` node

A list part keeps the elements of an event together, which is enough for the media operations and for a batch tensor. It is not enough when each element needs a service call of its own (a classifier that takes one picture) or its own pass through several nodes. The `foreach` node (`type: foreach`) does that:

```yaml
- type: "foreach"
  name: "per-crop"
  config:
    spec:
      items: 'parts.crops'      # the list: a list part or a list of values
      on_error: "fail_fast"     # or "partial"
  nodes:                        # the body, run in sequence on every element
    - type: "service"
      name: "classify"
      config: {kind: "http", spec: {url: "http://classifier/predict-one", num_instances: 4}}
```

How it works:

- **Fan-out.** For an event, `items` gives n elements. The node emits n sub-events into its body. A sub-event has the element as its content, the named parts of the event, a part `foreach` with its `index` and the `count`, and the ID of the event followed by `#` and the index.
- **Correlation by ID.** Every node derives its result from its input and so keeps the ID. The results of the body are matched to their event and element by that ID alone, in whatever order they arrive. Because sub-events have IDs of their own, an ensemble inside the body joins the branches of one element and does not mix elements up; a nested `foreach` appends its own index.
- **Gather.** When the n results are in, the node emits one event: a list part of the results, in element order, continuing the original event (ID, origin, named parts).
- **Synchronous sources.** The node is a composite, like the ensemble: one event in, one event out. A graph that replies to its caller therefore needs no special handling. This is why fan-out and gather are one node and not two.
- **Errors in a sub-event.** With `fail_fast` the event fails with the error of the first element known to have failed, at once; the later results of that event are discarded. With `partial` failed elements are `null` in the list, and the event fails only if all did. Headers say which elements failed: `X-Foreach-Failed-Item` on an error (the element whose error it is) and `X-Foreach-Failed-Items` on a `partial` result (every failed element, also when all failed and the event carries the error of the first). An empty list gives an empty list; `items` that is not a list, or more than `max_items` elements (default 1024), is a 422.
- **What the body may not contain**, checked at start-up: a WebSocket service node (its replies carry no ID), and anything that may drop events (a dropping queue, a media node with `vad`). Under these rules every sub-event is answered, so the node needs no join timeout. Should a result be lost all the same, through a defect, the event is reported as an error (502) when the flow ends. This is accepted, with its consequences: a caller in HTTP request/reply mode gets 504 from its `process_timeout` first, and a long-lived flow keeps the event waiting until it ends.
- **Order.** Results leave in the order their events complete, not the order the events arrived. An event that needs no work from the body (an empty list, a failed `items`, an error event from upstream) leaves at once, ahead of earlier events still in the body.

Not built: a merge expression on the node (a `transform` node after it does that), and a bound on how many elements of one event are in the body at once (the `num_instances` of the body's nodes bound the work, not the number of sub-events waiting).

## Decisions and rejected alternatives

| Decision | Alternatives considered | Reason |
|---|---|---|
| CEL for expressions | **jq** (`gojq`): stronger at deep restructuring, but JSON only, Turing-complete, and a second syntax next to conditions. **JSONata**: very expressive for mapping, but the Go ports trail the specification. **Bloblang**: built for event mapping in Go and better than CEL at merging and deep assignment, but not a standard and tied to another project's library. **Expr**: comparable to CEL, no specification. | Standard, bounded, already known to Kubernetes users. Its gaps are closed by six Go functions. |
| No home-grown language | Extending the template functions (for example with Sprig); a JSON-encoded operation language like UQL | Templates still produce text. A new language is a permanent maintenance cost. |
| No embedded scripting runtime in the first version | **Starlark**: Python-like, deterministic, step limits. **JavaScript** (`goja`), **Lua** (`gopher-lua`): familiar but one runtime per worker and weaker limits. **WASM** (`wazero`): fast and sandboxed, but users need a compiler toolchain and the project needs a data-passing convention. | Python service nodes already are the escape hatch. A second language in the engine is a cost without a known user. Revisit with evidence (see open questions). |
| Declarative operation list for media | Media functions callable from a script | Pixel and sample loops must be native either way; a list validates at start-up and needs no interpreter. |
| Pure Go image stack, optional libjpeg-turbo | **libvips** (`govips`): fastest, but CGO and a native library in every image. **GoCV**: one-to-one with the `cv2` code, but hundreds of MB and manual memory management. | Keeps `CGO_ENABLED=0` as the default. Only the JPEG codec is likely to need native speed. |
| Batch within one event for crops, and a `foreach` node for per-element work | Separate fan-out and gather nodes placed anywhere in a sequence | A list is one value the media operations and a batch tensor handle without more events. Where elements must be processed one by one, one composite node does both halves, so an event in is always one event out and the reply contract of synchronous sources holds by construction. Separate nodes can be left unbalanced. |

## Compatibility

- `input_template`, `output_template`, `input_templates`, `concat_template` and JSONPath `condition` keep their behaviour. They get no new features.
  - One exception: on the WebSocket node, a received message that `output_template` fails on used to be logged and dropped. It now becomes an error event with status 500, the status of a failed `input_template`, as a failed `output_expr` becomes one with status 422. A graph whose error output was empty for such messages now receives them there.
- A node that sets both a template and the corresponding expression is rejected at start-up.
- Events without parts behave exactly as today. A source that starts emitting an `image` part still returns JPEG bytes from `GetBody()` with content type `image/jpeg`.
- New dependencies: `cel.dev/cel-go` (pulls in an ANTLR runtime; protobuf is already a dependency) and, from phase 3, `golang.org/x/image`. Both are pure Go. CEL grows the stripped binary from 24 MB to 31 MB.

## Risks and open questions

| Item | Risk or question | How it is settled |
|---|---|---|
| Memory of raw frames | A 1080p I420 frame is about 3 MB, RGB about 6 MB, against roughly 100 to 300 KB as JPEG. A queue of N events holds N frames. | Document it; default queue sizes for nodes fed by a video source; measure in phase 2. Converting to the model's input size early keeps frames small. |
| Pure Go JPEG speed | Limits the frame rate of high-resolution streams wherever a JPEG is really needed (an HTTP service, a sink). | Measured in phase 2: libjpeg-turbo encodes a 1080p frame about 9 times faster and decodes it about 5 times faster. The `libjpegturbo` build tag and the media image variant provide it (phase 5). Frames that go to a model as tensors do not pass through JPEG at all. |
| Lazy conversion under sharing | Two branches asking for the same conversion at once. | Conversions are guarded per part and tested under the race detector. |
| CEL ergonomics | Strict numeric types and errors on missing fields surprise authors. | Cross-type comparison and optional types are enabled; documentation leads with both traps; error messages name the expression. |
| Is CEL plus the catalog enough? | Unknown until real pipelines are migrated. | Phase 1 and phase 3 each end by rewriting existing examples. Any transformation that still needs a Python service is recorded; a recurring pattern becomes a catalog operation or a custom function, and only a class of them justifies Starlark or WASM. |
| `transform` and `media` as `type: service` | The name "service" no longer fits a node that calls nothing. | Open. Either accept it, or add node types when the hardening list's "expose operators as YAML node types" item is done. |
| Resampler and (later) log-mel correctness | Subtle numeric differences change model accuracy. | The resampler was compared once with `scipy.signal.resample_poly` and gave the same samples (see phase 4). The reference data is not kept in the repository: a change to the resampler needs the comparison done again. |

## Roadmap

Each phase is independently releasable and states when it is done. Sizes are rough estimates for one engineer: S up to two days, M up to a week, L more than a week.

| Phase | Content | Size | Depends on |
|---|---|---|---|
| 1 | CEL expressions | L | — |
| 2 | Typed payloads | L | — |
| 3 | Image operations (`media` node) | L | 2 |
| 4 | Audio operations | M | 2, catalog from 3 |
| 5 | By demand: fan-out and gather (done), libjpeg-turbo, log-mel, scripting review | — | 3, 4 |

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

Implemented on 15 December 2026. The code is in `pkg/streams` (`Part`, named parts, `Memo`), `pkg/streams/payload`, `pkg/expr` and the nodes and sources; the README has an "Images, audio and tensors" section. The tests that existed before this work pass unchanged. Two tests written in phase 1 changed, because a body with an image content type is now an image in expressions and no longer bytes (`base64.encode(body)` became `body` inside a JSON result, or `base64.encode(bytes(body))`). The examples were not run again in containers.

- [x] Package `pkg/streams/payload`: image, audio, tensor and raw parts; immutability; serialized form of each. JSON has no part type of its own: it is a raw part, decoded once per event. (M)
- [x] Lazy cached conversions: JPEG and PNG to image and back, tensor to Open Inference JSON; safe for concurrent readers; race tests. The conversion of pixels to RGB, BGR or gray (`pixels`, `to_tensor`) is not cached: it is done where it is asked for, as its result is a tensor of its own, and a node that needs it twice is rare. (M)
- [x] Event support: optional parts interface, main part defining `GetBody()` and `GetContentType()`, named parts inherited by derived events and kept across the ensemble join; per-event cache of derived values. (M)
- [x] CEL binding for parts: `body` and `parts`, opaque values with properties, `bytes`, `pixels`, `image`; base64 when an image or audio part appears in a JSON result, the JSON object for a tensor. (S)
- [x] `transform` node: `parts` to set named parts; typed content passed on without being serialized. (S, added)
- [x] RTSP source: emit the decoded H.264 frame as an image part; JPEG encoding on demand at the configured `jpeg_quality`, byte for byte what the source produced before. (S)
- [x] MJPEG source and RTSP MJPEG path: emit the JPEG as an image part. (S)
- [x] RTSP audio: emit an audio part; headers unchanged. (S)
- [x] OpenInference node: send the tensors the event carries for its inputs as raw contents (gRPC; converted to typed values for REST); accept a tensor from an input expression; return output tensors as parts. (M)
- [x] HTTP node: a request built by an expression no longer reads, and so no longer encodes, content it does not send. `output_part` and `multipart` are not built (see [Typed payloads](#1-typed-payloads)). (S)
- [x] Sinks: they read the body of the event, which is the serialized content; regression test with a decoded frame at the MJPEG sink. (S)
- [x] Benchmarks: JPEG decode and encode of 1080p frames in pure Go against libjpeg-turbo; memory per frame; cost of turning a frame into a model request with and without JPEG. Results below. (M)
- [x] Run a graph on an H.264 stream and compare the frame latency with the previous version. Results under "Run on an H.264 stream" below. (The `pipeline` example was not used: its stream is MJPEG, and its inference services are not needed to measure the graph.)

Benchmarks on a 1080p frame with photographic content, in a Linux arm64 container on an Apple M4 Pro (Go 1.26, libjpeg-turbo from Debian 12):

| Operation | Pure Go | libjpeg-turbo |
|---|---|---|
| Encode a frame as JPEG (quality 80) | 25.1 ms | 2.7 ms |
| Decode a JPEG to YCbCr | 14.2 ms | 2.7 ms |
| Decode a JPEG to RGB | 18.4 ms | 3.1 ms |
| Decode a JPEG to RGB at a quarter of the size (480×270) | — | 2.1 ms |
| Copy a decoded frame (what the source does per frame) | 0.4 ms | — |
| Decoded frame to an RGB tensor | 4.0 ms | — |

| Form of a 1080p frame | Size |
|---|---|
| Decoded, YCbCr 4:2:0 (what an event from an H.264 stream holds) | 3.1 MB |
| RGB tensor | 6.2 MB |
| JPEG, quality 80 | 0.27 MB |

What this means for a graph:

- **A frame that goes to a model as a tensor** costs about 4.4 ms (copy and conversion) instead of 25 ms to encode it in the source, plus the decoding in the model server that is no longer needed. Building the model request from a frame (`BenchmarkFrameToRequest`, same machine, macOS) takes 4.8 ms with `pixels(body)` against 20.4 ms with the JPEG.
- **A frame that is still sent as a JPEG** costs what it did, now in the worker of the node that sends it instead of the source's packet callback, and nothing if no node or sink reads it.
- **Decision on the libjpeg-turbo build tag:** justified where a graph must produce or read JPEGs of high-resolution frames at more than a few frames per second (pure Go caps one core at about 40 encodes per second at 1080p). It is kept in phase 5 and is no longer a guess. Its reduced-size decoding would also make "1080p JPEG to a model-sized tensor" about nine times cheaper than in pure Go.
- **Memory:** a queued decoded frame is about eleven times the size of its JPEG. Queues in front of nodes fed by a video source should be sized with that in mind; the README says so.

Run on an H.264 stream (15 December 2026). The sample video of the examples (H.264, 30 frames per second) was served over RTSP by go2rtc, re-encoded at its own size (960×540) and scaled to 1080p. Service Graph was built with the `openh264` tag from the previous commit (phase 1, where the source encodes every frame as a JPEG) and from the working tree, and run for 900 frames per configuration in a Linux arm64 container (8 CPUs of an Apple M4 Pro).

Two graphs were measured:

- **A, JPEG to a service:** every frame is posted to an HTTP service. The same graph for both versions.
- **B, frame to a model:** every frame goes to an Open Inference (gRPC) model. Before, as a JPEG in a `UINT8` tensor that the model server decodes; now, as a tensor of its pixels (`pixels(body)`).

End-to-end latency per frame, in milliseconds, from the moment the frame was due by the stream's own clock to its delivery (to the service in A, to a collector after the model answered in B):

| Graph | Stream | Workers | Before: mean / p50 / p90 | Now: mean / p50 / p90 |
|---|---|---|---|---|
| A | 540p | 1 | 9.0 / 10.5 / 12.5 | 8.9 / 10.5 / 12.2 |
| A | 1080p | 1 | 38.6 / 31.0 / 66.4 | 34.5 / 30.4 / 54.5 |
| A | 1080p | 4 | 48.1 / 35.0 / 76.0 | 30.7 / 30.0 / 37.4 |
| B | 540p | 1 | 14.1 / 15.6 / 17.3 | 4.4 / 6.6 / 8.9 |
| B | 1080p | 1 | 63.4 / 57.1 / 89.8 | 19.0 / 17.0 / 37.2 |

CPU and memory at 30 frames per second:

| Graph | Stream | Service Graph, CPU cores: before → now | Model server, CPU cores: before → now | Service Graph, peak memory: before → now |
|---|---|---|---|---|
| A | 540p | 0.34 → 0.34 | — | 50 → 58 MB |
| A | 1080p | 0.89 → 0.92 | — | 95 → 120 MB |
| B | 540p | 0.33 → 0.23 | 0.20 → 0.05 | 56 → 68 MB |
| B | 1080p | 0.94 → 0.53 | 0.52 → 0.16 | 104 → 155 MB |

What the run shows:

- **Frames sent as JPEG cost what they did.** Latency and CPU of graph A are unchanged at 540p and within run-to-run variation at 1080p with one worker (three runs of the previous version, whose encoding does not depend on the number of workers, gave means of 38.6, 41.9 and 48.1 ms; two runs of the new one with one worker gave 34.5 and 35.6 ms).
- **`num_instances` now applies to the encoding.** The frame is encoded by the worker of the node that sends it, so several workers encode in parallel. In the previous version the source encoded one frame at a time, whatever the node's setting: with four workers the 90th percentile at 1080p is 37 ms against 76 ms.
- **A frame sent to a model as pixels arrives about three times sooner** at 1080p (17 ms against 57 ms at the median), Service Graph uses a little over half the CPU, and the model server a third.
- **One 1080p stream at 30 frames per second sent as JPEG takes about 0.9 of a core** in either version. This is the pure Go JPEG encoder at its limit, and the case the libjpeg-turbo build tag is for.
- **Memory grows** by 8 to 25 MB for graph A and by about 50 MB for graph B at 1080p (more with more workers, each holding a frame and its tensor), as expected from decoded frames.

How it was measured, and its limits:

- Both versions were patched, in copies outside the repository, to send two headers with every frame: the time the source's packet callback saw the complete frame, and the frame's RTP timestamp. A collector records them on delivery.
- The latency is computed against the RTP timestamp, not the callback time. The previous version encodes inside the packet callback, so a frame that arrives while it is busy waits in the socket buffer before it is timestamped; measured from the callback, that wait is invisible and the previous version looks better than it is (at 1080p, 37 to 44 ms of such waiting at the 90th percentile, against 2 to 3 ms now). The offset between the two clocks is taken per run as the 10th percentile of (callback time − RTP time).
- The stream server delivers frames with jitter of its own (up to about 45 ms at the 99th percentile), which is why the 99th percentiles of all runs lie between 60 and 170 ms and are not in the table.
- The model in graph B is a stand-in that returns one byte. For the previous version it decodes the JPEG with the Go decoder, as a model server must before it can use the frame; a server decoding with libjpeg-turbo would take roughly 14 ms less per 1080p frame, which would put the previous median near 43 ms.
- The source is a file transcoded and paced by go2rtc, not a physical camera. One machine, one run per configuration except where stated.

### Phase 3 — Image operations

Done when the `label_replacement` example runs without `image_crop_server.py`, and the `video-anonymization` example blurs faces in the graph, with its service reduced to returning face boxes. Output images match the Python ones within a stated tolerance.

Implemented on 15 December 2026, apart from the last item. The code is in `pkg/nodes/media`; the README has a "Media Node" section.

- [x] Operation catalog: registration, parameter schema, input and output kinds, start-up validation of an operation list. (M)
- [x] `media` node: configuration (`ops`, `input`, `output_part`, `num_instances`), worker pool, metrics and tracing consistent with service nodes; registered in the kind check. (M)
- [x] Dynamic parameters: CEL expressions for `box`, `boxes`, `regions` and `labels`, compiled at start-up. (S)
- [x] List part (`payload.List`): the crops of an image as one value, a list in expressions, a JSON array of base64 strings when serialized. (S, added)
- [x] `decode`, `encode`, `color`. (S)
- [x] `crop` with `box` and `boxes`, `xyxy` and `xywh`, boxes as lists or maps, normalized coordinates, cutting to the image. (S)
- [x] `resize` with the four modes and three interpolations. (M)
- [x] `to_tensor` and `from_tensor`: dtypes, layouts, channel order, scale, mean and std, batching a list of images. (M)
- [x] `blur`, `pixelate`, `draw_boxes`. (M)
- [x] Comparison with reference images and tensors produced by Pillow, OpenCV and torchvision. Results below. The reference files and the script that generated them were removed from the repository after the comparison (25 image, audio and tensor files and a Python script, about 0.5 MB): the results are recorded here, and the unit tests of the node check its own behaviour, not its agreement with those libraries. (M)
- [x] `label_replacement`: `pipeline-media.yaml`, without the crop service. `video-anonymization`: `anonymization-pipeline-media.yaml`, with the blurring in the graph; the service gained a `/faces` endpoint that returns the face boxes. Both run against their services; results below. The READMEs describe them. The Compose files are unchanged: the other pipelines of the examples still use every service. (M)
- [x] README: "Media Node" section with the operation reference. (S)
- [ ] `object_detection_workflow` with the media node. Not done: its crop service also writes the crops to files, which is the point of that example and which the media node does not do.

Parity with the Python libraries, on a 96×64 test picture with gradients, hard edges and noise (largest and mean difference per pixel value, out of 255), measured on 15 December 2026 with Pillow 12.3.0, OpenCV 5.1.0, torchvision 0.20.1 and SciPy 1.15.3:

| Operation | Reference | Largest | Mean |
|---|---|---|---|
| `crop` | Pillow `crop` | 0 | 0 |
| `resize`, bilinear, down and up | Pillow `resize` | 1 | 0.36 |
| `resize`, bicubic, down / up | Pillow `resize` | 3 / 10 | 0.32 |
| `resize`, nearest, down | Pillow `resize` | 0 | 0 |
| `resize`, nearest, up | Pillow `resize` | 205 | 2.5 |
| `color: gray` | OpenCV `cvtColor` | 1 | 0.15 |
| `blur` (`kernel: 21`; `kernel: 19, sigma: 3`) | OpenCV `GaussianBlur` | 1 | 0.12 |
| `blur` of a region (`kernel: 51`) | OpenCV `GaussianBlur` on the region | 2 | 0.04 |
| `pixelate` (`block: 8`) | OpenCV area resize down, nearest up | 1 | 0.01 |
| `to_tensor` with scale, mean, std | torchvision `ToTensor` + `Normalize` | 5·10⁻⁷ | 1·10⁻⁷ |
| `to_tensor`, `order: bgr`, mean | OpenCV `blobFromImage` | 0 | 0 |
| `resize` + `to_tensor` | torchvision `Resize` + `ToTensor` + `Normalize` | 0.018 (one level) | 0.005 |
| JPEG decoding | Pillow (libjpeg) | 97 | 4.5 |

- Enlarging with the nearest pixel, the two libraries pick a different neighbour for pixels that fall exactly between two: a few pixels differ completely.
- JPEG decoding is the one real difference. libjpeg interpolates the colour planes of a JPEG, which have half the resolution; the Go decoder repeats their samples. The test picture, with hard colour edges and noise, is a hard case. On the crops of a photograph (below) the mean difference is under one level.

The examples, run against their services in containers (linux/arm64):

- **`label_replacement`, `pipeline-media.yaml`** (it calls the detector and the classifier only): the same four detections, boxes and breed labels as `pipeline-expr.yaml`. The classification scores differ in the third decimal (0.9805 against 0.9802, for instance). The crops the media node cuts, compared with those of the crop service for the same boxes, pixel by pixel after decoding: mean difference 0.64 to 0.83 levels, 99th percentile 3 to 5, largest 18. **Stated tolerance: a mean difference under one level out of 255.**
- **`video-anonymization`, `anonymization-pipeline-media.yaml`**: on a frame of the sample video with a detected face, the frame blurred by the graph against the one blurred by the service: mean difference 0.28 over the frame and 0.44 in the face region (largest 3) when both are encoded at JPEG quality 95; 1.35 and 1.00 at the pipeline's default quality of 80. The face region is changed by the blurring by 16.3 levels on average in both. The pipeline with the MJPEG source and sink served 36 frames in 6 seconds without errors.

### Phase 4 — Audio operations

Done when the `asr` example, with go2rtc reconfigured to serve G.711 at 8 kHz instead of 16 kHz PCM, feeds Whisper with audio resampled in the graph, and silent chunks are not sent.

Implemented on 15 December 2026.

- [x] `pcm`: sample format conversion and mono mix-down. (S)
- [x] `resample`: polyphase windowed-sinc; compared with the output of `scipy.signal.resample_poly` (the reference data is not kept in the repository). Largest difference over four conversions (8 kHz and 48 kHz and 44.1 kHz to 16 kHz, 8 kHz to 48 kHz): none at 32-bit float precision. (M)
- [x] `pad_or_trim`, `wav`. (S)
- [x] `vad`: level threshold with a minimum amount of speech; a node with it is refused at start-up in a graph that replies to its caller and in an ensemble branch. (S)
- [x] `to_tensor` for audio. (S)
- [x] `asr` example: `pipeline_media.yaml` and two more streams in the go2rtc configuration (`telephone`: the recording as G.711 A-law at 8 kHz; `silence`). README updated. The existing `pipeline_http.yaml` and its stream are unchanged. (S)

The example, run against its services in containers:

- **`telephone` stream:** the source reports G.711 A-law at 8 kHz; every five-second chunk reaches Whisper as 160 000 bytes (five seconds at 16 kHz, 16-bit) and is transcribed (the recording is the German fable of the north wind and the sun).
- **`silence` stream:** in 22 seconds no event leaves the graph and the service receives no request. With the `vad` operation removed, the same stream produces a request, and an empty transcription, every five seconds.

### Phase 5 — By demand

Scheduled when a pipeline needs it.

- [x] Fan-out and gather: the `foreach` node (15 December 2026). One event per element of a list, results joined by event ID, one gathered event per incoming event; `fail_fast` and `partial` for failed elements; refused at start-up with a WebSocket node or anything that drops events in its body. Code in `pkg/streams/flow/foreach.go`; tests at flow level and through the HTTP source in request/reply and asynchronous mode.
- [x] `libjpegturbo` build tag and release image variant, together with the H.264 image variant from the hardening list (15 December 2026). Details under "The media variant" below.
- [ ] `log_mel` with parity tests against the Whisper and librosa implementations.
- [ ] Review of the transformations still done in Python services after phases 1 to 4; decide whether a script node (Starlark) or WASM modules are warranted.
- [ ] Additional image formats (WebP decode) and operations requested by users.
- [ ] `multipart` requests from the HTTP node, to send an image and its metadata without base64.
- [ ] OpenInference node: build the JSON response document only when the body is read, once a way to report a tensor that JSON cannot express (NaN) is settled.

The media variant (15 December 2026):

- **Build tag `libjpegturbo`** (`pkg/streams/payload/jpeg_turbo.go`, with `jpeg_std.go` as the default): the JPEG codec of image parts is libjpeg-turbo, through its TurboJPEG interface and cgo. Everything that encodes or decodes a JPEG goes through the image part, so the tag changes one place. A decoded video frame is compressed from its planes as they are; other images from their RGB values. Decoding gives the image types the standard library gives, so nothing downstream changes. What libjpeg-turbo is not used for (PNG, JPEGs that are not YCbCr or gray) and whatever it fails on is left to the standard library, so the media build accepts every file the default build accepts. The converse is not exact: libjpeg-turbo decodes some JPEGs the standard library refuses, such as arithmetic-coded ones, which only the media build decodes. Reading only the size of an image (`body.width`) uses the standard library in both builds, so for such a file it fails where decoding succeeds. A transparent image is encoded the same way by both builds (its colour premultiplied by its alpha, as over black). Compressors and decompressors are pooled.
- **Results** on a 1080p frame, one core, Linux arm64 (`BenchmarkFrame_*` in `pkg/streams/payload`): encoding 14.3 ms → 2.4 ms, decoding 9.2 ms → 1.6 ms. Building a model request that carries the frame as a JPEG: 22.9 ms → 4.6 ms. Pictures encoded or decoded by the two implementations differ by 0.4 to 1.9 levels out of 255 per pixel value on average.
- **Image variant** (`Dockerfile.media`): built with the tags `openh264` and `libjpegturbo`, for `linux/amd64` and `linux/arm64`. The builder runs on the build machine's architecture and cross-compiles with the Debian cross toolchain and the libraries of the target architecture, so a multi-arch build needs no emulation. The final image is distroless (`cc`, non-root) with the two shared libraries next to the binary: about 60 to 70 MB. The release workflow publishes it with the tag suffix `-media`; CI runs vet and the full test suite, with the race detector, with both tags.
- **Verified:** the full suite with both tags in a Linux container; the image built natively (arm64) and cross-compiled (amd64 from arm64), each started and sent a picture through a `media` node. The start-up line reports `jpeg_codec=libjpeg-turbo h264=true`. **Not verified:** the workflows themselves, and a build with BuildKit, which was not available where this was done (the legacy builder was used, with the platform arguments BuildKit sets given by hand).
- **Not built:** decoding a JPEG at reduced size (libjpeg-turbo can decode at 1/2, 1/4 or 1/8 scale, which makes "large JPEG to a model-sized tensor" several times cheaper again). It would make `resize` give slightly different pictures in the two builds, so it is left until a graph needs it.
- **H.264 licensing:** the image contains OpenH264 built by Debian from source. Cisco's payment of the H.264 patent fees covers only the binaries Cisco itself distributes. The README says so; whether the image can be distributed is a decision for the project.

## References

- CEL: [specification](https://github.com/google/cel-spec), [Go implementation](https://github.com/google/cel-go)
- Roboflow Workflows: [dynamic Python blocks](https://docs.roboflow.com/workflows/developer-guide/developer-guide/dynamic-python-blocks), [kinds](https://docs.roboflow.com/workflows/developer-guide/developer-guide/kinds), [compiler](https://docs.roboflow.com/workflows/developer-guide/developer-guide/compiler), [Continue If](https://docs.roboflow.com/workflows/blocks/blocks/logic-and-branching/continue-if), [Detections Transformation](https://docs.roboflow.com/workflows/blocks/blocks/transformations/detections-transformation)
- KServe: [InferenceGraph](https://kserve.github.io/website/docs/model-serving/inferencegraph/overview)
- OpenVINO Model Server: [DAG scheduler](https://docs.openvino.ai/2024/ovms_docs_dag.html), [demultiplexing](https://docs.openvino.ai/2024/ovms_docs_demultiplexing.html)
- Redpanda Connect: [Bloblang](https://docs.redpanda.com/connect/guides/bloblang/about/)
