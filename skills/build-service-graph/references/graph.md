# The structure of a graph

Read this when writing `pipeline.yaml`. It gives the shape of the file, what each kind of node is for, and what may not be combined. For the settings of a kind, read its entry in `assets/catalog.json` (`jq '.sources.rtsp, .nodes.openai' assets/catalog.json`; the sections are `graph`, `sources`, `sinks`, `nodes`, `node_types` and `expressions`). It has every setting with its type and default, what may not be combined, and the operations of the `media` and `openai` nodes. Settings are checked strictly: an unknown key stops the graph at start-up.

## Contents

- [The file](#the-file)
- [Sources](#sources)
- [Reply or sinks](#reply-or-sinks)
- [Sinks](#sinks)
- [Flow nodes](#flow-nodes)
- [Service nodes](#service-nodes)
- [Queues, timeouts, retries](#queues-timeouts-retries)
- [What may not be combined](#what-may-not-be-combined)
- [Errors](#errors)
- [Variables and run arguments](#variables-and-run-arguments)

## The file

```yaml
input:                      # the source: where events come from
  kind: "http"
  spec:
    port: 8080

flow:                       # one node; usually a sequence of nodes
  type: "sequence"
  name: "describe-picture"
  nodes:
    - type: "service"
      name: "caption"
      config:
        kind: "openai"
        spec:
          base_url: "${VLM_BASE_URL:-http://localhost:11434/v1}"
          api_key: "${VLM_API_KEY:-}"
          model: "gemma3"
          messages:
            - role: "user"
              content:
                - text: "Describe this picture in one sentence."
                - expr: 'body'
          output: "text"

# No "output" or "outputs" section: the graph replies to its caller.

error:                      # where failed events are reported
  kind: "errorlog"
```

Top-level keys: `input`, `flow`, `output` (one sink) or `outputs` (a list), `error`, and two optional settings blocks, `expressions: {cost_limit: ...}` and `media: {max_image_pixels: ...}`.

## Sources

| `kind` | An event is | Result goes |
|---|---|---|
| `http` | One request: its body, content type, headers and query parameters | To the caller (no sinks), or to the sinks (the caller gets `ack`) |
| `websocket` | One message of a client connected at `/ws` | To the client (no sinks), or to the sinks |
| `mjpeg` | One JPEG frame of an MJPEG stream (`url`, `frame_interval`) | To the sinks only |
| `rtsp` | With `media_type: video`, one frame; with `media_type: audio`, a chunk of PCM audio (`audio_chunk_size`, `audio_processing_interval`) | To the sinks only |

An RTSP camera that sends H.264 needs the media variant of the binary (the image tagged `-media`); the default variant reads MJPEG video and audio only. Say so in the hand-over report when the brief names such a camera.

## Reply or sinks

A graph **without** `output`/`outputs` works in request/reply: the caller of an HTTP source receives the result of the flow as the response, with the status of a failure when there is one. Exactly one result per event must come out of the flow.

A graph **with** sinks is asynchronous: every result goes to every enabled sink, and failed events go to the `error` sink only. `mjpeg` and `rtsp` sources require sinks.

## Sinks

`stdout`, `file` (`file_name`), `folder` (`folder_path`, `filename_pattern`), `webhook` (`url`; an HTTP POST per event), `websocket` (`url`), `mjpeg` (serves the events, which must be JPEG pictures, as a live stream on `port` and `path`), `ignore`. The `error` section takes `errorlog`.

```yaml
outputs:
  - kind: "mjpeg"
    enabled: true
    spec: {port: 7777, path: "/stream"}
  - kind: "stdout"
    enabled: false          # switched on at run time: outputs.stdout.enabled=true
```

An entry of `outputs` is off unless it says `enabled: true`, and a list with no enabled entry is refused: when copying the `outputs` of a brief, add `enabled: true` to each. A graph with one sink can write it as `output: {kind: "stdout"}` instead, which has no such flag.

Every enabled sink receives every event. A sink cannot choose: to report only some events somewhere (an alert), call the endpoint from a service node inside a `switch` branch.

## Flow nodes

`type` is `sequence`, `ensemble`, `switch`, `foreach` or `service`.

**Sequence**: its `nodes` run one after the other; each receives the result of the one before.

**Ensemble**: its `nodes` (the branches) all receive the same event, in parallel, and their results are merged into one event.

```yaml
- type: "ensemble"
  name: "two-detectors"
  config:
    spec:
      merge_mode: "expr"          # also: concat, concat_template
      expr: '{"a": results[0].detections, "b": results[1].detections}'
      on_error: "fail_fast"       # or partial: a failed branch is null in results
  nodes:
    - type: "service"
      name: "detector-a"
      config: {kind: "http", spec: {url: "http://detector-a:8081/detect", forward_headers: []}}
    - type: "service"
      name: "detector-b"
      config: {kind: "http", spec: {url: "http://detector-b:8081/detect", forward_headers: []}}
```

In the merge expression `results` is the list of the bodies of the branches, in branch order. Named parts set inside a branch do not survive the merge; those the event had before do.

**Switch**: the event goes to the first branch whose `when` is true. A branch without a condition is the default (at most one). With no match and no default the event fails with status 422, so give a default unless that is what you want.

```yaml
- type: "switch"
  name: "anything-found"
  nodes:
    - type: "service"
      name: "classify"
      when: 'size(body.detections) > 0'
      config: {kind: "http", spec: {url: "http://classifier:8083/predict", forward_headers: []}}
    - type: "service"
      name: "nothing-found"       # no condition: the default branch
      config: {kind: "transform", spec: {expr: '{"detections": []}'}}
```

A branch may be a `sequence`. A `when` that fails (it reads a field that is not there) fails the event: write `has(body.kind) && body.kind == "cat"` when the field may be absent.

**Foreach**: runs its `nodes` once per element of a list, in parallel, and gathers the results into one list, in the order of the elements.

```yaml
- type: "foreach"
  name: "per-crop"
  config:
    spec:
      items: 'parts.crops'        # a list of pictures, or of values
      on_error: "fail_fast"       # or partial: a failed element is null
  nodes:
    - type: "service"
      name: "classify-one"        # body is one element
      config: {kind: "http", spec: {url: "http://classifier:8083/predict-one", forward_headers: [], num_instances: 4}}
```

Inside the body, `body` is the element, the named parts of the event are still there, and `parts.foreach.index` and `parts.foreach.count` say where the element stands. After the node, `body` is the list of results: `zip(parts.detections, body)` pairs each with what it came from. An empty list gives an empty list, and the body is not run.

## Service nodes

A service node is `type: "service"` with `config: {kind, spec}`.

| `kind` | What it does |
|---|---|
| `http` | Calls an HTTP service. `url`, `method` (default POST), `params`, `headers`, `forward_headers`, `input_expr` (the request body), `output_expr` (the result, from the response) |
| `openinference` | Calls a model over the Open Inference Protocol v2 (Triton, KServe). `address`, `model_name`, `protocol` (`grpc`, default, or `rest`), `input_tensor_spec`, `output_tensor_spec`, `input_exprs`, `output_expr` |
| `openai` | Calls a server that speaks the OpenAI API (vLLM, KubeAI, Ollama, hosted). `base_url`, `api_key`, `model`, `operation` (default `chat`), `messages`, `params`, `param_exprs`, `output` |
| `websocket` | Sends a message to a WebSocket service; its replies are new events, not paired with what was sent |
| `transform` | Calls nothing: computes a new body (`expr`), headers (`headers`) or named parts (`parts`) with expressions |
| `media` | Calls nothing: applies image and audio operations (`ops`) to the content, or to `input`; `output_part` stores the result as a named part instead |

**The `openai` node** in more detail, as it is the one with the most to write:

```yaml
- type: "service"
  name: "assess"
  config:
    kind: "openai"
    spec:
      base_url: "${LLM_BASE_URL:-http://localhost:11434/v1}"
      api_key: "${LLM_API_KEY:-}"
      operation: "chat"                 # the default
      model: "gemma3"
      params:                           # fields of the API, sent as they are
        temperature: 0
        response_format:
          type: "json_schema"
          json_schema:
            name: "triage"
            schema:
              type: "object"
              properties:
                summary: {type: "string"}
                urgent: {type: "boolean"}
              required: ["summary", "urgent"]
      messages:
        - role: "system"
          content: "You sort the messages of a help line."   # a string: literal text
        - role: "user"
          content:                      # or a list of text and expr entries
            - text: "The message:"
            - expr: 'body'              # a string becomes text; a picture an image part
      output: "json"                    # response (default) | text | json | tensor (embeddings)
      output_expr: 'merge(body, {"checked": true})'   # over what output gives
      timeout: 60
```

- `messages` entries have a `role` (`system`, `user`, `assistant`) and a `content`: a string, or a list of `text` (literal) and `expr` entries. Prompt text is never searched for placeholders.
- `output`: `response` is the document of the API as it is; `text` its text; `json` the JSON in its text (the event fails with 502 when there is none). `output_expr`, when given, is evaluated over that result: `body` is the document, the text, or the parsed JSON.
- Other operations take their fields from `params` (literal) and `param_exprs` (computed): `operation: "transcription"` with `param_exprs: {file: 'body'}`; `operation: "embeddings"` with `param_exprs: {input: 'body.texts'}`.
- `timeout` is 60 seconds by default; a model on a CPU may need more.

Without `input_expr`, an HTTP node sends the content of the event as it is. Without `output_expr`, the result is the response of the service as it is. `num_instances` (default 1) is how many events a node processes at once.

## Queues, timeouts, retries

```yaml
- type: "service"
  name: "detect"
  queue: {size: 1, overflow: "drop_oldest"}     # also: block (default), drop_newest
  config:
    kind: "http"
    spec:
      url: "http://detector:8081/detect"
      forward_headers: []
      timeout: 5                                # seconds, one attempt
      max_retries: 2
      circuit_breaker: {failure_threshold: 5, reset_timeout: 30}
```

- A node of a graph fed by a camera that is slower than the camera needs `queue` with `drop_oldest` and a small `size`: without it the graph works on older and older frames. Put it on the first slow node.
- The HTTP source waits `process_timeout` seconds (default 30) for the whole flow: `input: {kind: "http", spec: {port: 8080, process_timeout: 130}}`. Set it above the sum of what the nodes may take; a model on a CPU can need a minute.
- `timeout` defaults to 30 seconds on the `http` and `openinference` nodes, 60 on `openai`.

## What may not be combined

`servicegraph --validate` refuses these; plan around them.

- An `mjpeg` or `rtsp` source without sinks.
- A node that may emit nothing for an event (a `media` node with the `vad` operation; a queue with `drop_oldest` or `drop_newest` in a WebSocket graph that replies) in a graph that replies to its caller.
- Such a node, or a queue that drops, inside an ensemble branch or a foreach body. Put the queue on the ensemble or foreach node itself.
- A `websocket` service node inside a foreach.
- Two nodes with the same `name`.
- A switch branch with both `condition` and `when`; two default branches.
- A template and an expression for the same direction of one node (`input_template` with `input_expr`).

## Errors

Write the `error` section: `errorlog` writes failed events to the log of the graph. A graph without the section does the same.

An event whose status is 400 or more is an error event. A service that answers with an error, cannot be reached (502) or times out (504) produces one; so does an expression that fails (422). The nodes after it are skipped. In request/reply the caller receives the status and a JSON body; with sinks, the event goes to the `error` sink and nowhere else. To let one failure pass, use an ensemble or a foreach with `on_error: partial` and handle the `null`.

## Variables and run arguments

`${VAR}` and `${VAR:-default}` anywhere in the file are replaced from the environment before the file is read. Any setting of a `spec` can be overridden when starting, by node name:

```bash
servicegraph pipeline.yaml input.port=9090 detect.url=http://staging:8081/detect
servicegraph --validate pipeline.yaml detect.url=http://staging:8081/detect
```
