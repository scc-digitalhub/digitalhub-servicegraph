# What goes between two services

Read this when planning the graph. For every hop, find the row whose left columns match what the event holds and what the next service takes (from its descriptor). The right column is what to write. Below the table: the pattern for each row, what the graph cannot do, and an example graph for each pattern.

## Contents

- [The table](#the-table)
- [Patterns](#patterns)
- [What the graph cannot do](#what-the-graph-cannot-do)
- [Examples of each pattern](#examples-of-each-pattern)

## The table

| # | The event holds | The service takes, or the task asks | In the graph |
|---|---|---|---|
| 1 | A picture (an upload, a frame) | The picture as the request body | Nothing. Set `headers: {Content-Type: ...}` only if the service requires one type. |
| 2 | A picture | JSON with the picture in base64 | `input_expr: '{"image_b64": body}'` |
| 3 | A picture, or a list of crops | A question to a model behind the OpenAI API | `openai` node, `messages` with an `expr: 'body'` entry |
| 4 | A picture or audio | A service that takes media inside JSON as a data URL | `data_url(body)` in `input_expr` |
| 5 | A picture | A tensor of its pixels as they are (`UINT8`, height × width × 3) | `openinference` node with `input_exprs`: `pixels(body)` |
| 6 | A picture | A prepared tensor (size, layout, normalization) | `media` node: `resize`, `to_tensor` named like the model input, before the `openinference` node |
| 7 | A picture a later node needs | A service in between that replaces the content | `transform` node with `parts: {image: 'body'}` before that service |
| 8 | A picture and boxes | The objects as one batch tensor | `media` node: `crop` with `boxes`, `resize`, `to_tensor` |
| 9 | A picture and boxes | One call per object | `media` node: `crop` with `output_part`; then `foreach` over that part |
| 10 | A picture and boxes | The picture with regions hidden or marked | `media` node: `blur`, `pixelate` or `draw_boxes` |
| 11 | Anything | Several services on the same input, one result | `ensemble` with `merge_mode: expr` |
| 12 | Anything | A different treatment by content, or nothing to do | `switch` with `when` and a default branch |
| 13 | JSON | Other JSON | `input_expr` / `output_expr` on the node; a `transform` node when no service is called |
| 14 | Audio of a stream, or an uploaded WAV file | Audio at the model's rate, a WAV file, or a tensor | `media` node: `resample`, `pcm`, `pad_or_trim`, `wav`, `to_tensor`. The graph reads PCM and WAV only: an MP3 can be passed on as it is (row 15), not resampled or cut |
| 15 | Audio | Transcription or translation by an OpenAI-compatible server | `openai` node, `operation: transcription`, `param_exprs: {file: 'body'}` |
| 16 | Text | Embeddings: for a model that takes them, or to compare | `openai` node, `operation: embeddings`; `output: tensor`, or `cosine` in an expression |
| 17 | The answer of a language model | A route, or a record | A schema in `response_format`, `output: json`, a `switch` on a field with a closed set of values |
| 18 | The output tensors of a model | JSON for the next service or the caller | `output_expr` over `body.outputs` and `parts` |
| 19 | A model's output that is a picture | The picture | `media` node: `from_tensor`, `encode` |
| 20 | A live stream faster than a model | — | `frame_interval` on the source; `queue` with `drop_oldest` on the slow node |
| 21 | An event to report elsewhere as well (an alert, a row in a database) | — | A service node that posts on the way: in a `switch` branch when conditional |

## Patterns

**Keep what a later node needs (7).** A service node replaces the content of the event with the answer of its service. Named parts travel with the event through every node.

```yaml
- type: "service"
  name: "keep-image"
  config:
    kind: "transform"
    spec:
      parts:
        image: 'body'
- type: "service"
  name: "detect"                  # answers JSON; the picture is still in parts.image
  config:
    kind: "http"
    spec:
      url: "http://${DETECTOR_HOST:-detector}:8081/detect"
      forward_headers: []
```

**A picture inside JSON (2, 4).** In the result of an expression a picture becomes a base64 string.

```yaml
- type: "service"
  name: "classify"
  config:
    kind: "http"
    spec:
      url: "http://${CLASSIFIER_HOST:-classifier}:8083/predict"
      forward_headers: []
      input_expr: |
        {
          "image_b64": parts.image,
          "image_url": data_url(parts.image),
          "boxes": body.detections.map(d, d.box)
        }
```

**Objects cut out, sent as a list inside JSON (2, 8).** `crop` with `boxes` gives a list of pictures, one per box and in their order; inside a map it becomes a list of base64 strings. A picture cut or changed in the graph is sent as a JPEG: add an `encode` operation after `crop` to choose the format or the quality (`encode: {format: "png"}`, `encode: {quality: 95}`).

```yaml
- type: "service"
  name: "crop-objects"
  config:
    kind: "media"
    spec:
      input: 'parts.image'
      ops:
        - crop:
            boxes: 'body.detections.map(d, d.box)'
      output_part: "crops"            # the detections stay the content
- type: "service"
  name: "classify-all"
  config:
    kind: "http"
    spec:
      url: "http://${CLASSIFIER_HOST:-classifier}:8083/predict"
      forward_headers: []
      input_expr: |
        {"images_b64": parts.crops, "detections": body.detections}
```

**A question about a picture (3, 17).** The node builds the image part of the request. When the answer is used as data, ask for a schema and read it as JSON.

```yaml
- type: "service"
  name: "inspect"
  config:
    kind: "openai"
    spec:
      base_url: "${VLM_BASE_URL:-http://localhost:11434/v1}"
      api_key: "${VLM_API_KEY:-}"
      model: "gemma3"
      params:
        temperature: 0
        response_format:
          type: "json_schema"
          json_schema:
            name: "inspection"
            schema:
              type: "object"
              properties:
                reason: {type: "string"}
                damaged: {type: "boolean"}
              required: ["reason", "damaged"]
      messages:
        - role: "user"
          content:
            - text: "Is the parcel in this picture damaged? Give the reason first."
            - expr: 'body'
      output: "json"
- type: "switch"
  name: "damaged"
  nodes:
    - type: "service"
      name: "report-damage"
      when: 'body.damaged'
      config:
        kind: "http"
        spec:
          url: "http://${CLAIMS_HOST:-claims}:9000/claims"
          forward_headers: []
    - type: "service"
      name: "pass"
      config: {kind: "transform", spec: {expr: 'body'}}
```

Put the field the model reasons in before the field that decides: a small model fills a schema better that way. Only use `response_format` with a schema, or `tools`, when the descriptor says the model supports it.

**A picture to an Open Inference model (5, 6).** Copy the parameters from `preprocessing` in the descriptor. Name the tensor like the model's input: the next node then sends it as it is.

```yaml
- type: "service"
  name: "to-tensor"
  config:
    kind: "media"
    spec:
      ops:
        - resize: {width: 640, height: 640, mode: "letterbox", pad_color: [114, 114, 114]}
        - to_tensor:
            name: "images"
            dtype: "FP32"
            layout: "NCHW"
            scale: 0.00392156862745098      # 1/255
- type: "service"
  name: "pose"
  config:
    kind: "openinference"
    spec:
      address: "${POSE_ADDRESS:-localhost:8001}"
      model_name: "pose"
      input_tensor_spec:
        - {name: "images", datatype: "FP32", shape: [1, 3, 640, 640]}
      output_tensor_spec:
        - {name: "output0", datatype: "FP32", shape: [1, 300, 57]}
```

`to_tensor` computes `(pixel × scale − mean) / std` per channel, pixels from 0 to 255: `scale: 0.00392156862745098` with `mean` and `std` is torchvision's `ToTensor` and `Normalize`. `resize` modes: `stretch` (default), `fit`, `fill`, `letterbox`. For a model that takes the raw pixels, no media node is needed:

```yaml
- type: "service"
  name: "segment"
  config:
    kind: "openinference"
    spec:
      address: "${SEGMENTER_ADDRESS:-triton:8001}"
      model_name: "segmenter"
      input_tensor_spec:
        - {name: "image", datatype: "UINT8", shape: [1, -1, -1, 3]}
      output_tensor_spec:
        - {name: "mask", datatype: "UINT8", shape: [1, -1, -1]}
      input_exprs:
        - {name: "image", expr: 'pixels(body)'}
```

**Objects cut out of a picture (8, 9, 12).** `crop` with `boxes` gives a list of pictures. A box is `[left, top, right, bottom]` (or `format: xywh`), or a map with `xmin, ymin, xmax, ymax`; `normalized: true` when the numbers are fractions of the picture. Check which the detector returns: it is in its descriptor. `to_tensor` refuses an empty list, and most services refuse an empty batch: put a `switch` in front.

```yaml
- type: "switch"
  name: "any-object"
  nodes:
    - type: "sequence"
      name: "classify-objects"
      when: 'size(body.detections) > 0'
      nodes:
        - type: "service"
          name: "keep-detections"
          config:
            kind: "transform"
            spec:
              parts:
                detections: 'body.detections'
        - type: "service"
          name: "crops-to-tensor"
          config:
            kind: "media"
            spec:
              input: 'parts.image'
              ops:
                - crop:
                    boxes: 'body.detections.map(d, d.box)'
                - resize: {width: 224, height: 224}
                - to_tensor:
                    name: "input__0"
                    scale: 0.00392156862745098
                    mean: [0.485, 0.456, 0.406]
                    std: [0.229, 0.224, 0.225]
        - type: "service"
          name: "classify"
          config:
            kind: "openinference"
            spec:
              address: "${CLASSIFIER_ADDRESS:-triton:8001}"
              model_name: "classifier"
              input_tensor_spec:
                - {name: "input__0", datatype: "FP32", shape: [-1, 3, 224, 224]}
              output_tensor_spec:
                - {name: "label", datatype: "BYTES", shape: [-1]}
              output_expr: |
                {
                  "detections": zip(parts.detections, body.outputs[0].data)
                    .map(p, merge(p[0], {"label": p[1]}))
                }
    - type: "service"
      name: "nothing-found"
      config: {kind: "transform", spec: {expr: '{"detections": []}'}}
```

For a service that takes one picture at a time, store the crops as a part and use a foreach:

```yaml
- type: "service"
  name: "crop"
  config:
    kind: "media"
    spec:
      input: 'parts.image'
      ops:
        - crop:
            boxes: 'body.detections.map(d, d.box)'
      output_part: "crops"
- type: "foreach"
  name: "per-object"
  config:
    spec:
      items: 'parts.crops'
  nodes:
    - type: "service"
      name: "classify-one"
      config:
        kind: "http"
        spec:
          url: "http://${CLASSIFIER_HOST:-classifier}:8083/predict-one"
          forward_headers: []
          headers: {Content-Type: "image/jpeg"}
- type: "service"
  name: "relabel"
  config:
    kind: "transform"
    spec:
      expr: |
        {"detections": zip(parts.detections, body).map(p, merge(p[0], {"label": p[1].label}))}
```

**Regions hidden or marked (10).** The result is the picture, which a sink or the caller receives as a JPEG.

```yaml
- type: "service"
  name: "blur-faces"
  config:
    kind: "media"
    spec:
      input: 'parts.frame'
      ops:
        - blur:
            kernel: 51
            regions: 'body.faces'           # [x, y, width, height] of every face
            format: "xywh"
- type: "service"
  name: "draw"
  config:
    kind: "media"
    spec:
      ops:
        - draw_boxes:
            boxes: 'parts.report.people.map(p, p.box)'
            labels: 'parts.report.people.map(p, p.status)'
            color: [255, 0, 0]
        - encode: {quality: 85}
```

**Audio (14, 15).** The audio of an RTSP source knows its rate and format. `vad` drops chunks without speech and is refused in a graph that replies to its caller.

```yaml
- type: "service"
  name: "speech"
  config:
    kind: "media"
    spec:
      ops:
        - resample: {rate: 16000}
        - pcm: {format: "f32", channels: "mono"}
        - pad_or_trim: {seconds: 5}
- type: "service"
  name: "transcribe"
  config:
    kind: "openai"
    spec:
      base_url: "${STT_BASE_URL:-http://localhost:8000/v1}"
      api_key: "${STT_API_KEY:-}"
      operation: "transcription"
      model: "Systran/faster-whisper-small"
      param_exprs: {file: 'body'}           # the node sends the multipart form
      output: "text"
```

**Embeddings (16).** As a tensor for a model, or compared in the graph.

```yaml
- type: "service"
  name: "embed"
  config:
    kind: "openai"
    spec:
      base_url: "${EMBED_BASE_URL:-http://localhost:11434/v1}"
      api_key: "${EMBED_API_KEY:-}"
      operation: "embeddings"
      model: "all-minilm"
      param_exprs:
        input: '[body.text, "a problem with a payment", "a technical fault"]'
      output_expr: |
        cel.bind(v, body.data.map(d, d.embedding),
          {"scores": lists.range(2).map(i, cosine(v[0], v[i + 1]))})
```

With `output: "tensor"` and `tensor_name` set to the name of a model input, the vectors go to an `openinference` node as an `FP32` tensor.

**A side effect on the way (21).** Sinks receive every event. To post only some events, or to post and still go on, call the endpoint from a node. Its answer replaces the content, so keep what the rest of the flow needs as a part first.

```yaml
- type: "switch"
  name: "alert-if-needed"
  nodes:
    - type: "service"
      name: "alert"
      when: 'body.people.exists(p, p.status == "lying")'
      config:
        kind: "http"
        spec:
          url: "http://${ALERT_HOST:-alerts}:8095/alerts"
          forward_headers: []
          timeout: 5
          input_expr: '{"camera": "hall", "people": body.people.filter(p, p.status == "lying")}'
    - type: "service"
      name: "no-alert"
      config: {kind: "transform", spec: {expr: 'body'}}
```

A failed post fails the event. When it must not, make the post one branch of an ensemble with `on_error: partial` next to a branch that passes the event through.

## What the graph cannot do

When a task needs one of these, do not approximate it. Stop and tell the user: which task, why, and what would do it (usually a small service of their own, which then gets a descriptor).

- **Anything that remembers an earlier event.** Counting distinct people, how long someone stays, an alert sent once and not on every frame, a summary every minute, tracking, motion between frames. Each event is processed on its own. This is the gap a request about video most often runs into. What works: the state of each frame (people in a zone *now*), written to a store that does the rest.
- **A loop of unknown length.** A model with tools is called for one round, and a `switch` acts on the function it chose. "Call tools until done" is not a graph.
- **`multipart/form-data`** to a service, except the transcription and translation of the OpenAI API, which the `openai` node sends.
- **Decoding raw model output that needs an algorithm.** Non-maximum suppression over thousands of candidates is too expensive in an expression: export the model with it. Text cannot be turned into token numbers: that takes a tokenizer service.
- **Features of audio** (a mel spectrogram): use a model that takes the waveform.
- **Choosing which events a sink receives**, and **a reply streamed** to the caller.
- **Several sources** in one graph; a timer; a file or a message queue as a source.
- **Drawing other than boxes and labels** (polygons, masks), and video encoding.

## Examples of each pattern

Graphs of the repository that were run against real services, under <https://github.com/scc-digitalhub/digitalhub-servicegraph/tree/main/>. Read one before writing a pattern for the first time.

| Rows | Example |
|---|---|
| 1, 7, 10 (blur) | `examples/video-anonymization/anonymization-pipeline-media.yaml` |
| 2, 7, 8 (crops as a list in JSON) | `examples/label_replacement/pipeline-media.yaml` |
| 3 | `examples/vision-chat/pipeline.yaml` |
| 3, 9 | `examples/label_replacement/pipeline-vlm.yaml` |
| 6, 18, 20, 21 | `examples/pose-triton/pipeline.yaml` |
| 6, 9, 11 (classifiers per object) | `examples/vehicle-attributes/pipeline.yaml` |
| 10 (pixelate), 11 | `examples/upload-moderation/pipeline.yaml` |
| 10 (draw), 11, 21 | `examples/ppe-compliance/pipeline.yaml` |
| 11 (one branch may fail) | `examples/shadow-model/pipeline.yaml` |
| 12, 13, 17 | `examples/llm-triage/pipeline.yaml` |
| 14 (resample, vad) | `examples/asr/pipeline_media.yaml` |
| 14 (audio to a tensor), 18 | `examples/sound-alarm/pipeline.yaml` |
| 15 | `examples/asr/pipeline_openai.yaml`, `examples/voicemail-triage/pipeline.yaml` |
| 16 (compared with `cosine`) | `examples/llm-triage/pipeline-embeddings.yaml` |
| 16 (stored and searched) | `examples/rag/ingest.yaml`, `examples/rag/ask.yaml` |
| 19 | `examples/frame-to-frame/pipeline.yaml` |
| One round of tools | `examples/voice-actions/pipeline.yaml` |
| A WebSocket source that replies | `examples/browser-webcam/pipeline.yaml` |

Rows 4, 5 and 16 with `output: tensor` have no example graph yet: use the patterns above.
