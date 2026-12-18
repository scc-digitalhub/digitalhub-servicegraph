<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Generating service graphs with a coding agent: design

- Scope: what this project provides so that a coding agent (Claude Code, Copilot, Cursor, Codex, the DigitalHub platform agent) can turn a description of a data flow into a service graph specification that is valid and does what was asked, including the transformations between the services.
- Decisions in force: the skills are owned by this repository and installed from its `skills/` folder; the binary has two checks for this feature, `--validate` and `--dry-run`; the dry run takes a graph, one input and the answers of its services, and reads neither the brief nor the descriptors, which are documents of the skills; the repository holds no briefs or descriptors of its examples; deploying a generated graph on the platform is out of scope for now.

## Summary

A user describes three things: the **data** (what kind of media, from which source, with which parameters), the **tasks** to perform on it, and the **services** to use: the models, and whatever else the graph calls on the way (a vector store, an alert endpoint). The agent answers with a graph YAML in which the data is converted, between one service and the next, into what each service takes.

A service need not exist yet. The user may give only a task ("transcribe what is said"), or name a model, and leave the service to be deployed. A *model catalog*, which maps a task to models and a model to the ways of serving it, says which service to plan and what it will take and return; the graph is written against that plan.

The language model that writes the graph is the user's coding agent. Service Graph does not embed one. What this project adds is what an agent needs to do the job reliably, and what a person needs to trust the result:

| | What | State |
|---|---|---|
| 1 | **Two input documents.** A *brief* (data, tasks, services, and cases the result must satisfy) and a *service descriptor* per service (what it takes and returns or, for a model behind the OpenAI API, what it can do, with examples) | Formats defined by JSON Schemas |
| 2 | **Two skills**, installed with `npx skills add`: `describe-service` writes service descriptors; `build-service-graph` writes the graph from them | Implemented |
| 3 | **A model catalog** (task, model, service), from which the descriptor of a service that does not exist yet is derived. A basic one comes with `describe-service`; the user can give their own | Implemented |
| 4 | **A dry run** (`servicegraph --dry-run`): one input is run through the graph without its source, its sinks or its services; every node that calls a service is answered with a recorded file, and the trace shows what went through each node | Implemented |
| 5 | **A catalog of the build** (`servicegraph --catalog`): every kind, setting, media operation and expression function of that build, as data | Proposed |
| 6 | **An evaluation set**: briefs with known good outcomes, to measure whether a change to any of the above makes agents better or worse | Proposed |

The output is one graph file. The brief, the descriptors and the cases are kept next to it: they are the record of what was asked. Each case is one dry run of the graph, which runs without the models.

## Starting point

Before this work, an agent asked to write a graph had the README, the examples and `--validate`.

| What it had | Limits for an agent |
|---|---|
| `README.md`, about 2,000 lines, and the documentation site built from it | Complete, and the site splits it into a page per source, sink and node. Long to load whole for every task, and both describe `main`, which may not be the version of the image that will run the graph. |
| `examples/`, 33 scenarios run against real services for release 0.2.0 | Patterns for almost every feature, each with a README of measured results. Each is tied to its own services; none states the contract of a service apart from its source. What running them taught about the services is prose in [`example-scenarios.md`](example-scenarios.md). |
| `servicegraph --validate` | Checks kinds, settings, structure, and compiles every expression and template. Errors name the node. It stops at the first error, its output is text, and it cannot check field names inside bodies: `body.detection` for `body.detections` is valid. |
| Designer (`web/`) | Validates the same rules from lists kept by hand in `web/src/validate.js`, which Go tests keep in step with the code. Useful to review a graph, not to produce one. |
| DigitalHub agent kit (`AGENTS.md`, the `dh-*` skills, the versioned knowledge base) | No entry for Service Graph in the 0.16 knowledge base. |

Where generation goes wrong, in the order of how often it should be expected:

1. **The contract of a service is guessed.** The agent does not know that the detector returns `box` and not `bbox`, pixels and not fractions, or that the classifier wants 224×224 RGB normalized with the ImageNet mean. Nothing in a graph, and nothing a validator can see, says so. The graph is valid and wrong. For a model behind the OpenAI API the request is fixed by the API, and what is guessed is a capability: building the examples of 0.2.0 found that `gemma3` has no function calling in Ollama, and that Ollama serves neither `/moderations` nor `/rerank`.
2. **A transformation is missing or misplaced.** The picture is gone after the detector replaced the body; a batch is sent where the service takes one picture; a `vad` operation is put in a graph that replies to its caller.
3. **Settings are remembered from another version**, or invented. Strict validation catches these, one per run.
4. **The graph cannot do the task** (a step needs code), and the agent approximates instead of saying so.

The first is the main problem, and it is a problem of missing information, not of the agent's skill. The design therefore starts from the information.

## Goals and non-goals

Goals:

- **A graph that works the first time it meets the services**, not merely a valid one. Everything that can be checked before deployment is checked by a tool, not by the agent's reading of its own output.
- **No guessed contracts.** What a service takes and returns is written down, comes from the service, a catalog or the user, and is checked against the graph.
- **Services need not exist first.** A graph can be designed from tasks alone, against services that are planned, so that what to deploy follows from the graph. A planned service is never mistaken for a running one.
- **Version truth from the binary.** What a build supports is asked of that build.
- **Agent-neutral.** Plain files and a command-line tool; no dependency on one agent product.
- **Reviewable.** A person can read what was asked (the brief), what the graph relies on (the descriptors), and what was verified (the cases), and open the result in the designer.
- **Useful without an agent.** The dry run is a way to test any graph, hand-written ones included: it needs an input and the answers of the services, nothing of the skills.

Non-goals:

- A language model inside Service Graph, or a "generate" button in the designer that calls one.
- A deterministic compiler from tasks to graphs. Tasks are open-ended; the mappings between two services are the part that needs judgement.
- Deploying the model services. The design says which service to plan for a task and what to deploy; deploying it is the user's, or, on DigitalHub and when the user asks, that of the platform's skills for serving models.
- Choosing the best model for a task. The model catalog lists models that are known to work and how; the agent does not pick one from memory.
- Deploying the generated graph on the platform. Generation ends with a checked graph and the command to run it (see [Risks and open questions](#risks-and-open-questions)).

## Design

### 1. Overview

| Step | Who | Input | Output | Checked by |
|---|---|---|---|---|
| 1. Draft the brief | Agent (`build-service-graph`), with the user | The request, in conversation or as a file | `brief.yaml` | The user, who is shown it |
| 2. Describe the services | Agent (`describe-service`) | For a service that runs: its metadata, its source, one recorded call. For one that does not: a model catalog | `services/<name>.service.yaml`, marked as planned when derived | The user confirms what could not be established |
| 3. Plan | Agent | Brief, descriptors, references | The chain of nodes, the transformation at each hop, the gaps | The rules of [section 4](#4-from-the-brief-to-a-graph) |
| 4. Write the graph | Agent | The plan | `pipeline.yaml` | `--validate` |
| 5. Dry run | Agent, with the tool | The graph and, per case of the brief, its sample, the example answers it names and its expectation | A trace per case, pass or fail | `--dry-run`; the agent, who compares the requests the trace shows with the descriptors |
| 6. Hand over | Agent | — | The graph and a short report: assumptions, gaps, what to deploy, how to run it | The user; optionally the designer |

Steps 4 and 5 repeat until the cases pass. The agent does not declare a graph finished on its own reading of it. 

A generated graph and its inputs are one folder:

```
dog-breeds/
  brief.yaml                    what was asked
  services/
    detector.service.yaml       what each service takes and returns
    breeds.service.yaml
  samples/                      inputs of the cases, example responses
  pipeline.yaml                 the output: the service graph
```

### 2. The brief

The brief holds the three things the user gives, in the user's terms, and the cases that say when the result is right.

```yaml
name: dog-breeds
data:
  media: image                  # image | video | audio | json | text
  source:                       # as the input section of a graph
    kind: http
    spec: {port: 8080}
  outputs: []                   # sinks, as in a graph; none: the graph replies to its caller
  notes: "Photographs up to 12 megapixels, JPEG or PNG."
tasks:
  - Find the dogs in the picture.
  - Find the breed of every dog.
  - Reply with the dogs, each with its box, score and breed.
services:
  - services/detector.service.yaml
  - services/breeds.service.yaml
cases:
  - name: four-dogs
    sample: {file: samples/dogs.jpg, content_type: image/jpeg}
    responses: {detector: four-dogs, breeds: four-labels}
    expect: 'size(body.detections) == 4 && body.detections.all(d, has(d.breed))'
  - name: no-dogs
    sample: {file: samples/street.jpg, content_type: image/jpeg}
    responses: {detector: nothing}
    expect: 'body.detections == []'
```

- **`data`** is the data flow model. `media` is what an event carries. `source` and `outputs` use the syntax of a graph, so they are copied into the result unchanged, and a brief for a camera states `kind: rtsp`, `media_type`, `frame_interval` as a graph does. `notes` is free text for what has no field: frame rate, resolution, codec. The agent derives decisions from it (an H.264 camera needs the media build variant; 25 frames per second into a slow model needs a queue).
- **`tasks`** are sentences, in order. They are not a taxonomy: a list of task types would have to be maintained and would never be complete. What makes them checkable is the cases.
- **`services`** lists the descriptors of the services the graph may call: the models, and the stores and notification endpoints it writes to on the way. The agent must not call anything else, and says so when a task has no service that can do it.
- **`cases`** are each one dry run of the graph. A case names a sample input, which example response each service gives for it, and an `expect`: a [CEL expression](../../README.md#expressions) over the result, with the variables of any expression (`body`, `headers`, `status`). A case may expect a failure (`expect: 'status == 422'`). The agent proposes cases from the tasks and the user confirms them; at least one case per branch the tasks imply (found something, found nothing).

The brief is a file even when the request was a conversation. The agent writes it and shows it before generating. This costs one confirmation and gives a record, a way to regenerate after a service changes, and the input format of the evaluation set.

A brief also lists, under `catalogs`, the model catalogs of the user that its planned services were derived from (the basic catalog of the `describe-service` skill is not listed).

A brief describes one graph. A scenario with several (`rag` has one graph to ingest documents and one to answer) has a brief for each, sharing the descriptors.

### 3. Service descriptors

A descriptor says how to call one service and what comes back. Most describe a model; a store or an alert endpoint the graph posts to is described the same way. It belongs to the service, not to a graph: every graph that uses the detector reuses its descriptor.

```yaml
# services/detector.service.yaml
name: detector
description: YOLOv8 object detector, COCO classes.
protocol: http                          # http | openinference | websocket
endpoint:
  url: "http://${DETECTOR_HOST:-detector}:8081/detect"
  method: POST
request:
  content_type: image/jpeg              # also accepts image/png
  body: image                           # the picture itself, not JSON
response:
  content_type: application/json
  notes: "box is [left, top, right, bottom] in pixels of the picture sent. Sorted by score."
examples:
  - name: four-dogs
    response: ../samples/detector-four-dogs.json
  - name: nothing
    response: ../samples/detector-nothing.json
```

```yaml
# services/breeds.service.yaml
name: breeds
description: Dog breed classifier. One label per picture of the batch.
protocol: openinference
endpoint:
  address: "${BREEDS_ADDRESS:-triton:8001}"
  transport: grpc
  model_name: dog_breeds
request:
  tensors:
    - name: input__0
      datatype: FP32
      shape: [-1, 3, 224, 224]
      content: image
      preprocessing:                    # the parameters of the media node's to_tensor
        layout: NCHW
        order: rgb
        scale: 0.00392156862745098      # 1/255
        mean: [0.485, 0.456, 0.406]
        std: [0.229, 0.224, 0.225]
response:
  tensors:
    - {name: label, datatype: BYTES, shape: [-1], meaning: "breed, one per picture"}
examples:
  - name: four-labels
    response: ../samples/breeds-four-labels.json
```

A service that speaks the OpenAI API is described differently. Its requests and answers are fixed by the operation, and the [`openai` node](../../README.md#openai-node) builds and reads them. What varies from one server and model to the next is which operations are served and what the model can do, which no call of the API reports:

```yaml
# services/vlm.service.yaml
name: vlm
description: Vision-language model behind an OpenAI-compatible API (Ollama).
protocol: openai
endpoint:
  base_url: "${VLM_BASE_URL:-http://localhost:11434/v1}"
  api_key: "${VLM_API_KEY:-}"           # empty by default: a local server needs none
  model: gemma3
operations: [chat, responses]           # what this server serves for this model
capabilities:
  images: true                          # takes pictures in messages
  audio: false
  json_schema: true                     # honours response_format with a schema
  tools: false                          # no function calling for this model on this server
notes: "Fills a schema better when the field it reasons in comes before the one that decides."
examples:
  - name: four-dogs
    response: ../samples/vlm-four-dogs.json
    recorded: 2026-12-17                # absent: written by hand
```

What a descriptor holds:

| Part | Content | Used for |
|---|---|---|
| `endpoint` | Where and how the service is called. Host names and secrets as `${VAR}`, as in a graph. | The settings of the node |
| `request` | Content type and form of the body: `image`, `audio`, `json` (with an example or a JSON Schema), or the input tensors with name, data type, shape and, for media, the preprocessing the model expects | Choosing the transformation in front of the node; the checks of the stand-in |
| `response` | Content type and form; for JSON an example and notes on what a schema does not say (units, box format, order); for tensors their names, types and meaning | Writing the mapping after the node |
| `operations`, `capabilities` | For `protocol: openai`, in place of `request` and `response`: the operations the server serves for the model, and whether the model takes pictures and audio, follows a JSON schema, calls tools | Choosing the operation and what to ask of the model; the checks of the stand-in |
| `examples` | Named pairs of request and response, as files, each marked as recorded from the service (with the date) or written by hand, as the test data of the `openai` node is | The answers a dry run replays; the agent reads them to write expressions against real field names |

Where the content comes from, from most to least reliable:

| Source | Gives | How |
|---|---|---|
| The service's metadata | Tensor names, data types and shapes of an Open Inference model; the models of an OpenAI-compatible server (`GET /v1/models`); paths and schemas of an HTTP service that publishes an OpenAPI document | The agent reads it: `GET /v2/models/<name>` of an Open Inference server, `GET /v1/models`, the OpenAPI document. |
| The platform | The endpoint of a running service (`dhcli services -p <project> -o json`, `status.service.url`); for an `openinference` function, the `model_name`, `inputs` and `outputs` of its spec; the runtime of a function, which says the protocol (`vllmserve-*` and `kubeai-*` serve the OpenAI API) | The DigitalHub skills the agent already has |
| The source of the service | Field names, preprocessing, box format | The agent reads the handler (a DigitalHub function carries it in `spec.source`) |
| One recorded call | A real response to the sample; whether a model does what `capabilities` claims (a schema followed, a tool called) | The agent sends the sample with `curl` and keeps the answer as a file, with the user's agreement |
| The user | Everything else | The agent asks. It asks for preprocessing, units and capabilities in particular, which no metadata carries. |

One rule holds the design together: **a field the agent could not establish is left empty and asked for, never filled in with a likely value.** A descriptor with `preprocessing` missing stops generation at step 2 with a question; a guessed mean and standard deviation produce a graph that runs and classifies badly, which no tool can detect.

Both documents have a JSON Schema (in the `assets/` folder of the skill that writes them: the brief's with `build-service-graph`, the descriptor's with `describe-service`), so an agent or an editor can check them before use. No tool of this project reads the documents: they are written and read by agents and people, who keep to the schemas, and a test checks against the schemas every brief, descriptor and catalog the skills show.

Besides what the examples above show, the formats have: `graph` in a brief (the file of its graph, `pipeline.yaml` by default); `params` in a request (the query parameters the service understands); `notes` at the top of a descriptor; `status` in an example (an answer that is an error; a dry run answers with status 200, so such a case is tried against the service); and `width`, `height` and `resize` in `preprocessing`, next to the parameters of `to_tensor`.

#### Services that do not exist yet: the model catalog

The descriptors above assume a service to describe. Often there is none yet: the user knows what must be done ("find the people lying down", "write down the voicemails"), perhaps which model should do it, and expects the graph to tell what to deploy. Asking for a complete descriptor first would turn the order of work around, and an agent left without one would choose a model from memory and invent its contract, which is the main failure this design exists to prevent.

A **model catalog** closes the gap. (It is not the catalog of [section 5](#5-the-catalog-of-a-build), which describes what a build of Service Graph supports; this one describes models and services.) It maps **task → model → service**:

```yaml
name: servicegraph-basic
updated: "2026-12-18"
tasks:
  - id: speech-recognition              # what a request asks for
    description: Write down what is said in a recording or on an audio stream; or translate it into English.
    input: audio
    output: The text (and, when asked, the language and the timing).
    models:                             # the one to propose first at the top
      - id: faster-whisper-small
        name: OpenAI Whisper small, as faster-whisper (Systran/faster-whisper-small)
        license: MIT
        notes: Many languages. Slow on a CPU. The translation operation translates into English only.
        serving:
          - id: speaches
            platform: local             # local | digitalhub | any
            runtime: Speaches (image ghcr.io/speaches-ai/speaches:latest-cpu)
            how: Run the image; it downloads the model on first use and serves the OpenAI API on port 8000.
            verified: examples/voicemail-triage, 2026-12-17
            service:                    # a service descriptor, without name and examples
              protocol: openai
              endpoint:
                base_url: "${SPEECH_BASE_URL:-http://localhost:8000/v1}"
                api_key: "${SPEECH_API_KEY:-}"
                model: Systran/faster-whisper-small
              operations: [transcription, translation]
          - id: digitalhub-openai
            platform: digitalhub
            runtime: kubeai-speech or vllmserve-speech
            how: A kubeai-speech or vllmserve-speech function serves a speech model over the OpenAI API (skill dh-serve-ml-and-llm).
            service:
              protocol: openai
              endpoint: {base_url: "${SPEECH_BASE_URL}", api_key: "${SPEECH_API_KEY:-}", model: "${SPEECH_MODEL}"}
              operations: [transcription]
```

| Level | Says | Used for |
|---|---|---|
| Task | What is asked, in the words of a request; what goes in and what comes out | Matching a task of the brief |
| Model | Which model does it, its licence, and in `notes` what it is weak at | The proposal to the user |
| Serving | One way to make a service of the model, on a platform (`local`, `digitalhub`, `any`): what serves it and how to bring it up; and `verified`, where and when this way was run | Choosing by the user's platform; the list of what to deploy |
| Service | The descriptor of the service that results, without a name | Copied into the brief's `services/` |

**From what the user gives to a descriptor.** For each task the user has given one of three things:

| The user gives | The agent |
|---|---|
| A running service | Describes it from the service itself, as before. If its model is in a catalog, the entry says what to look for; the service decides. |
| A model, and no service | Finds the model in the catalogs and takes the way of serving it for the user's platform. A model no catalog has: the entry of its task is the pattern of what must be established; the facts come from the model's documentation and from the user. |
| Only a task | Finds the task in the catalogs and proposes its models, with their notes and licences and how each is served; the user chooses. A task no catalog has: says so and asks. It does not choose a model from memory. |

**A planned service.** The descriptor derived from an entry is the entry's `service`, with a name and two additions:

```yaml
name: transcriber
status: planned                         # it does not run yet
deployment:
  task: speech-recognition
  model: Systran/faster-whisper-small
  runtime: Speaches
  catalog: "servicegraph-basic:speech-recognition/faster-whisper-small/speaches"
protocol: openai
endpoint:
  base_url: "${SPEECH_BASE_URL:-http://localhost:8000/v1}"
  api_key: "${SPEECH_API_KEY:-}"
  model: Systran/faster-whisper-small
operations: [transcription, translation]
```

- The graph is written against it like any other.
- It cannot have a recorded example, and the cases cannot be tried against it. A dry run of the graph stops at the node that calls it, unless an answer is written from the descriptor; the agent reports such an answer as written, not recorded.
- What the entry leaves out stays out of the descriptor. The rule of this section, that nothing is filled in with a likely value, holds for catalogs too: an entry without `verified`, or a capability it does not state, is listed in the agent's report as to be confirmed.
- When the service runs, the descriptor is compared with it (the sources of the table above), an answer is recorded, and the mark is removed. `deployment` stays as the record of where the service came from.

The agent's report lists, for every planned service, the model, what serves it and the `how` of the entry. This is the other output of generation in this situation: besides the graph, the list of what to deploy for it to run.

**Which catalog.** Three sources, in this order:

1. **A catalog the user points to**, a file or an address (saved next to the brief, so that what was used is on record). It describes their models and their platform, and wins over the basic one for the same task. It is listed in the brief under `catalogs`.
2. **The basic catalog** that comes with the `describe-service` skill (`assets/model-catalog.yaml`): thirteen tasks, each with a model the examples of release 0.2.0 were run with and the way it was served there, and four more ways written from documentation: three DigitalHub runtimes and an Open Inference export. Every fact in a verified entry comes from an example's graph, setup script or measured run.
3. **A catalog the user asks for**: "which models can I use for this?" is answered from the two above; "give me a catalog" gets a copy of the basic one to adapt, with the same form and the same rule for its templates.

What the basic catalog holds:

| Task | Model | Served by (run in the examples) | Also described, not run |
|---|---|---|---|
| `object-detection` | YOLOv8n | A small HTTP service around the library | An Open Inference server, with the model exported to ONNX |
| `pose-estimation` | YOLOv8n-pose | An Open Inference server (Triton, KServe, `examples/onnx-server`) | |
| `image-embedding` | CLIP ViT-B/32 | An Open Inference server | |
| `sound-classification` | YAMNet | An Open Inference server | |
| `text-recognition` | PaddleOCR models (RapidOCR) | The OCR service of `examples/ocr-server` | |
| `text-generation` | Gemma 3 | Ollama | DigitalHub `kubeai-text` or `vllmserve-text` |
| `image-understanding` | Gemma 3 | Ollama | |
| `function-calling` | Qwen2.5 3B | Ollama | |
| `content-safety` | Llama Guard 3 1B | Ollama | |
| `text-embedding` | all-MiniLM | Ollama | DigitalHub `vllmserve-pooling` |
| `reranking` | bge-reranker-v2-m3 | The server of llama.cpp | |
| `speech-recognition` | Whisper small (faster-whisper) | Speaches | DigitalHub `kubeai-speech` or `vllmserve-speech` |
| `speech-synthesis` | Kokoro 82M | Speaches | |

It is deliberately small and plain: a list of what is known to work with Service Graph and how, not a model registry. Its value is in the `service` of each entry, which is the part an agent would otherwise invent.

The format has a JSON Schema in the `describe-service` skill; a test checks the shipped catalog against it, every service template against the schema of a descriptor, and that every example the catalog cites exists.

### 4. From the brief to a graph

The agent plans the chain of nodes from the tasks, then looks at every hop: what the event holds when it arrives, and what the next service takes according to its descriptor. The transformation follows from the pair. The skill's reference gives the rules as a table; this is its core.

| The event holds | The service takes, or the task asks | In the graph |
|---|---|---|
| A picture (an upload, a frame) | The picture as the request body | Nothing. `headers: {Content-Type: ...}` only when the service requires one type. |
| A picture | JSON with the picture in base64 | `input_expr: '{"image_b64": body}'` |
| A picture, or a list of crops | A question to a model behind the OpenAI API | `openai` node with `messages` whose content has `expr: 'body'`: the node sends the picture as an image part. |
| A picture or audio | A service that takes media inside JSON as a data URL | `data_url(body)` in `input_expr` |
| A picture | A tensor of its pixels as they are | OpenInference node with `input_exprs`: `pixels(body)` |
| A picture | A preprocessed tensor (size, layout, normalization) | `media` node with `resize` and `to_tensor`, named like the model input, in front of the OpenInference node. Parameters copied from `preprocessing`. |
| A picture that a later node needs | A service in between that replaces the body | `transform` node with `parts: {image: 'body'}` before that service |
| A picture and boxes | The objects as one batch | `media` node: `crop` with `boxes`, `resize`, `to_tensor` |
| A picture and boxes | One call per object | `media` node: `crop` with `output_part`; then a `foreach` over that part |
| A picture and boxes | The picture with regions hidden or marked | `media` node: `blur`, `pixelate` or `draw_boxes` |
| Anything | Several models on the same input, one result | `ensemble` with `merge_mode: expr` |
| Anything | A different treatment by content, or nothing to do (an empty list) | `switch` with `when`, and a default branch |
| JSON | Other JSON | `input_expr` and `output_expr` on the node; a `transform` node when no service is called |
| Audio at the rate of the stream, or an uploaded WAV file | Audio at the model's rate, a WAV file, or a tensor | `media` node: `resample`, `pcm`, `wav`, `to_tensor`. `vad` only in a graph with outputs. |
| Audio (a chunk of a stream, an upload) | Transcription or translation by an OpenAI-compatible server | `openai` node with `operation: transcription` and `param_exprs: {file: 'body'}`: the node sends the multipart form. |
| Text | Embeddings, for a model that takes them or for a comparison | `openai` node with `operation: embeddings`; `output: tensor`, named like the input of the model; or `cosine` in an expression |
| The answer of a language model | A route, or a record | A schema in `response_format`, `output: json`, and a `switch` on a field with a closed set of values; checks on the record in CEL. Never a test on free text. |
| The output tensors of a model | JSON for the next service or the caller | `output_expr` over `body.outputs` and `parts` |
| A live stream faster than a model | — | `frame_interval` on the source; a `queue` with `drop_oldest` on the slow node |
| An event that must also be reported elsewhere (an alert, a row in a database) | The sinks receive every event and cannot choose | A service node that posts as a side effect: inside a `switch` branch for a condition, in the sequence otherwise. Wrapped in a `partial` ensemble with a pass-through branch when its failure must not fail the event. |

Rules that are not about one hop:

- **Generated nodes state what they forward.** On the HTTP node and the webhook sink `forward_headers` defaults to all headers of the caller, credentials included; a generated one sets `forward_headers: []` unless the brief says a header must reach the service. The `openai` node forwards none by default.
- **Endpoints and secrets are variables** (`${DETECTOR_HOST:-detector}`, `api_key: "${VLM_API_KEY:-}"`), taken from the descriptor. A generated graph contains no token.
- **Every node has a name**, unique and meaningful: run arguments, metrics and the dry-run trace use it.
- **Structural limits are respected by construction**: stream sources need outputs; no node that drops events in a graph that replies or in an ensemble branch; no WebSocket node inside a `foreach`; no queue that drops in a WebSocket graph that replies. `--validate` enforces them, but a plan that respects them needs fewer rounds.
- **Expressions over templates.** New graphs use `input_expr`/`output_expr`; templates are for editing graphs that already use them.
- **Model output is data, and prompts are literal.** These are the README's rules for the `openai` node, and a generated graph follows them: what depends on the event enters a prompt as an `expr` entry, and what a model answers is read under a schema and tested, not trusted.
- **A model with tools is called for one round.** The graph acts on the call with a `switch` (the `voice-actions` example). A loop of unknown length is a gap.

**Gaps.** When no row applies (a step needs code the catalog does not have) the agent does not approximate. It stops and reports the gap, with the smallest service that would close it (usually a few lines of a DigitalHub Python function). The known ones, from building the examples of 0.2.0 (the table "What the graph can and cannot do" of [`example-scenarios.md`](example-scenarios.md)):

- **Anything that remembers an earlier event**: counting distinct objects, time spent in a zone, an alert sent once and not on every frame, windows, tracking. This is the largest class, and the one a request about video most often runs into.
- A loop of unknown length, such as an agent that calls tools until it is done: a deliberate non-goal of the OpenAI node.
- A service that takes `multipart/form-data`, other than the OpenAI-compatible transcription and translation endpoints, which the `openai` node calls. The HTTP node cannot send it; it is an open item of the transformation design.
- Decoding the raw output of a model. Non-maximum suppression can be written in CEL but is too expensive at thousands of candidates: the model is exported with it (`pose-triton`). Text cannot be turned into token numbers: `visual-search` has a tokenizer service for that.
- Features computed from audio (`log_mel`, open in the transformation design).
- Choosing which events a sink receives, and a reply streamed to the caller.

The reference carries this list, so that an agent recognises a gap from the tasks, before it writes anything. Each gap an agent reports in real use adds evidence of demand to the lists of the other designs.

### 5. The catalog of a build

`servicegraph --catalog` prints what the build supports, as JSON:

```json
{
  "version": "0.2.0",
  "build": {"jpeg_codec": "go", "h264": false},
  "sources": {"rtsp": {"requires_output": true, "fields": [
    {"name": "url", "type": "string", "required": true, "doc": "RTSP stream address"},
    {"name": "frame_interval", "type": "int", "default": 1, "doc": "Emit one out of every N frames (video only)"}
  ]}},
  "sinks": {"...": {}},
  "nodes": {"http": {"fields": [
    {"name": "input_expr", "type": "string", "role": "expression", "result": "body", "excludes": ["input_template"], "doc": "..."}
  ]}},
  "node_types": {"foreach": {"spec": ["..."], "body_may_not_contain": ["websocket", "dropping nodes"]}},
  "media_ops": {"to_tensor": {"accepts": ["image", "audio"], "produces": "tensor", "drops": false, "params": ["..."]}},
  "openai_operations": {"transcription": {"path": "/audio/transcriptions", "encoding": "multipart", "requires": ["model", "file"]}},
  "expressions": {
    "variables": [{"name": "results", "where": ["ensemble merge"], "doc": "..."}],
    "functions": [{"name": "merge", "signature": "merge(map, map) -> map", "doc": "..."}]
  }
}
```

`--catalog --format markdown` prints the same as a compact reference an agent can read directly.

Why it comes from the binary: the agent targets a version (the image that will run the graph, default or media variant), and the binary of that version is the only source that cannot be out of date. `docker run --rm <image> --catalog` answers "does this version have `foreach`, was this built with H.264" without a web lookup.

Implementation:

- Kinds come from the three registries (`GetKinds`). Each plugin gains an optional capability, in the pattern of `EventDropper` and `OutputRequirer`: `Describe()` returns its fields. The descriptions are a table written next to the plugin's `Configuration` type. A test per plugin compares the table with the JSON tags of the type by reflection, so a setting cannot be added without being described; this is the mechanism of the two tests that guard the designer's lists (`ui_test.go` in `pkg/nodes/media` and `pkg/nodes/openaiclient`), applied on the Go side.
- Media operations already declare what they accept and produce and whether they drop events (`opSpec` in `pkg/nodes/media/ops.go`); their parameter schemas gain a description.
- The operations of the `openai` node are already a table in its code (`operations` in `pkg/nodes/openaiclient/config.go`: path, required fields, JSON or multipart, whether it streams); the catalog prints it.
- Expression functions are listed from the CEL environment of `pkg/expr`, with a description table for those the project adds.
- The designer can then take its lists from the catalog (a JSON file generated at build time) instead of keeping `SPEC_FIELDS`, `MEDIA_OPS` and `OPENAI_OPERATIONS` by hand. The duplication grew with the `openai` node, which needed a second Go test to guard it. Removing it is listed as a follow-up, not a requirement of this feature.

### 6. Checking a graph

The binary has two checks, and an agent building a graph needs no other mode: `--validate` and `--dry-run`. Both exist; what is proposed for `--validate` is below.

**`--validate`, for an agent.** Two changes to what exists:

- `--json` prints the result as data: the description of the graph when valid, and otherwise a list of diagnostics, each with the node (its name, or its label when it has none), the path of the setting (`flow.nodes[2].config.spec.expr`), the message and, for an expression, the position in it.
- All independent errors are reported, not the first. Today every fix costs a run; an agent with five misspelled settings needs five rounds.

It also gains warnings for what is valid but should not be generated: an HTTP node or a webhook sink without `forward_headers`, a literal `Authorization` or `api_key` value, an unnamed node, a stream source feeding a service node with no queue anywhere in front of it. They do not change the exit status.

**`--dry-run`: one input through the graph.** The check that addresses the main failure: a graph that is valid and wrong shows it when it runs on what its services answer.

```bash
servicegraph --dry-run pipeline.yaml --input samples/dogs.jpg \
    --answer detect=samples/detector-four-dogs.json --answer classify=samples/breeds-four-dogs.json \
    [--expect 'body.count == 4'] [--frames 5] [--content-type ...] [--header name=value] [--field name=value] [--json] [key=value ...]
```

It takes a graph, one input, and a file per node that calls a service. It reads neither the brief nor the descriptors.

1. The graph is validated as `--validate` does, with the parameter overrides applied.
2. The **input** is delivered as the source of the graph would deliver it, built with the constructors of that source, so that a frame in a dry run is the typed part it is in production:
   - `http`: the body of a request, with the content type the file shows or the one given, and the headers and query fields given;
   - `websocket`: one message;
   - `mjpeg`, and `rtsp` video: a picture stands for a frame, repeated `--frames` times; a video is delivered as its first frames (10 by default), one out of the source's `frame_interval`;
   - `rtsp` audio: an audio file, in chunks of the source's `audio_chunk_size`, or whole.

   A video, and audio that is not a WAV file of integer PCM, are read with `ffmpeg` when it is on the `PATH`. Without it the run is refused with a message that says to give a picture, or a WAV file. Nothing is linked into the binary.
3. Every node that calls a service (`http`, `openai`, `openinference`, `websocket`) is pointed at a **stand-in**, a server on a loopback port, by changing its address in the graph before the application is built. The node is not changed: it builds, sends and reads as in production. The stand-in accepts whatever it is sent, records it, and answers with the content of the file named for the node (`--answer <node>=<file>`):

   | Node | The file is | Served as |
   |---|---|---|
   | `http` | The body of the response | An HTTP response, with the content type the content shows |
   | `openai` | The response of the operation: the chat completion, the transcription document, the audio | The same; a streamed request is answered whole, which the node accepts |
   | `openinference` | The JSON document of an answer of the protocol (`{"outputs": [...]}`) | Over gRPC or REST, as the node asks |
   | `websocket` | One message | The answer to every message the node sends |

   A node without an answer fails when the input reaches it, with a message that says how to name one. A node the input does not reach (the other branch of a switch) needs none.
4. The source and the sinks are not started: the events enter through a channel and the results, errors included, are collected. An observer in `pkg/app` records what enters and leaves each node.
5. Every result is checked with `--expect` when it is given. Without it the run passes when no result is an error. An input that is meant to fail is expected by testing `status`; any other expectation is about a result, and does not pass on an error event even when the expression happens to hold for its body. A run with no result at all (a node dropped the event) fails.

The report is the graph as valid with what its nodes call, then the trace: for every node, what went in and what came out, summarized (content type; for JSON the structure without the values; for an image its size; for a tensor its name, type and shape; the named parts), what its stand-in received and answered, and the error at the node that made it; then the result, with its body when that is text. A failure is attributed to the service node that made the error, or, when none did (a switch that matches nothing), to the innermost composite node it came out of. A node that saw several events (the frames of the input, the elements of a foreach) is shown with the first and their number. `--json` gives the same as one document. This is the `label_replacement` example with one field misspelled:

```text
dry run: FAILED at node "crop"
  object-detection-workflow  image/jpeg 1280x853  ->  error 422
  keep-image                 image/jpeg 1280x853  ->  image/jpeg 1280x853, parts: image
  object-detection           image/jpeg 1280x853, parts: image  ->  json {count, detections: [4] of {box, label, score}, image_b64, status}, parts: image
                             stand-in: received POST /detect, image/jpeg 1280x853; answered with detector-four-objects.json
  crop                       json {count, detections: [4] of {box, label, score}, image_b64, status}, parts: image  ->  error 422
                             error: node "crop": ops[0] (crop): boxes: expression failed: no such key: bbox (expression: body.detections.map(d, d.bbox))
  dog-breed-classifier       error 422  ->  same
  failure: the graph failed (status 422): node "crop": ops[0] (crop): boxes: expression failed: no such key: bbox (expression: body.detections.map(d, d.bbox))
```

**The cases of a brief** are run one dry run each: the sample is the input, the examples the case names are the answers of the nodes that call those services, its `expect` is the expectation. The translation is the agent's (step 6 of the skill), and its report gives the command lines, so that they can be run again.

The answers of a language model vary from one call to the next. In a dry run the answer is the file, so the mappings and routes after a model are tested on a fixed input, which is what makes them testable at all. Against the real service, an `expect` on what follows a model tests structure and closed sets (`body.urgency in ["high", "normal"]`), not text.

**What the dry run does not do**, and who does it instead. The dry run was first built to read the brief and the descriptors and to check every request against them; it was reduced to the above on the day it was finished (see [Decisions](#decisions-and-rejected-alternatives)). What that leaves out:

1. **Requests are not checked.** A stand-in answers whatever it is sent: JSON where the service takes a picture, a required field left out, a tensor of the wrong shape all pass. So does a tensor in the wrong layout under the right shape, which no service could tell either: an `openinference` node relabels a tensor to its configured shape whenever both hold as many elements. The trace shows every request, and the skill has the agent compare each with the descriptor, and the `to_tensor` settings with the descriptor's `preprocessing`. Of five faults seeded in the example graphs, the dry run finds the two that show on the answer of a service (a misspelled field of a response, the frame not kept for a later node) and not the three that are in a request.
2. **The documents are read by no tool.** A misspelled key of a brief, a descriptor that names a file that does not exist, a case that names an example its descriptor does not have: the agent reads the documents against their schemas.
3. **One run is one path.** Each case is a command, and nothing runs them as a set: a graph changed later is checked again only by whoever reruns the commands.
4. **An answer is always a success.** A stand-in answers with status 200: what a graph does with an error of a service is tried against the service.
5. **Nothing runs against the real services.** Trying the cases for real, recording the answers, and reading a model's metadata are done by the agent, with `curl` and the user's agreement. For an Open Inference model the request is a tensor of a million numbers; the practical way to record its answer is a graph that ends at the model node with no `output_expr`, whose result is the JSON document of the answer.

Implementation notes:

- The code is `pkg/dryrun` (`Run`, `Calls`, the input, a stand-in per transport, the report) and `dryRun` in `main.go`. The run goes through `App.GenerateFlow`, which already took the source and the sink as arguments.
- Two additions to `pkg/app`: an optional observer, called on both sides of every node where `wire` connects them, which the trace is built from; and `Release`, for a caller that builds flows without running the application.
- The graph is read twice, once to validate it and once to run it: the run changes the addresses of the nodes, and an application keeps what it parsed of a graph.
- There is a precedent in the repository: the tests of the `openai` node run it against `httptest` servers that answer with responses recorded from real servers. The stand-ins do the same for a whole graph.
- `ffmpeg` is run as a program, on a file the user named, with the path marked as a file; frames and converted audio go to a temporary folder that is removed.
- The dry run opens loopback ports only, calls nothing outside the process, and writes nothing but its report.

### 7. What the agent is given

| Item | Where | Content |
|---|---|---|
| Skill `build-service-graph` | `skills/build-service-graph/` | Writes the graph. `SKILL.md`: the procedure of [section 1](#1-overview) in eight steps; step 2 hands over to the other skill for every service without a descriptor. References, each read at the step that needs it: `brief.md` (the brief, and how to read a descriptor), `transformations.md` (the table of [section 4](#4-from-the-brief-to-a-graph) with a pattern per row, the list of gaps, an index from the rows to example graphs), `graph.md` (the structure of a graph, what each kind is for, what may not be combined), `expressions.md` (variables, results, the two traps, functions). `assets/brief.schema.json`. |
| Skill `describe-service` | `skills/describe-service/` | Writes service descriptors. `SKILL.md`: what is given (a service that runs, a model, a task, a question), the sources of a descriptor in order, the rule that nothing is filled in with a likely value, the report, what to do when a planned service runs. References: `descriptor.md` (the format, a worked example per protocol), `model-catalog.md` (which catalog, from a task or a model to a planned descriptor, giving the user a catalog). `assets/model-catalog.yaml` (the basic catalog), `service.schema.json`, `model-catalog.schema.json`. |
| Formats | The JSON Schemas of the two skills | The definition of the brief, the descriptor and the model catalog, for agents and editors; a test checks against them every document the skills show |
| Examples | `examples/*/` | The 33 examples are the patterns: all but three rows of the table of section 4 have at least one that was run against real services (a data URL inside JSON, the raw pixels of a picture as a tensor, and embeddings as a tensor have none; the reference gives a checked pattern for each). The examples carry no brief or descriptor. |
| For people | The README sections "Installation" and "Generating Graphs with a Coding Agent", published on the documentation site | How to install the binary and the skills, what the brief and the descriptors are, how a generated graph is checked |

**Two skills, split along the service descriptor.** One skill produces descriptors, the other consumes them.

- **Why two.** The requests are different: "which model can I use for this?", "what do I need to deploy?" and "describe this service" stand on their own, without any graph, and an agent chooses a skill by its description. The material changes at different rates: the model catalog with models and platform runtimes, the graph procedure with the features of Service Graph. And the step after planning a service is deploying it, which belongs next to the platform's skills.
- **Why along the descriptor**, and not along "the service exists or not". Everything that ends in a descriptor is in one place: describing a service that runs, planning one, confirming a planned one once it is deployed. The rule against guessing is written once.
- **The hand-over.** Step 2 of `build-service-graph` says: a descriptor that exists is used as it is; one that is missing is written with `describe-service`; and when that skill is not installed, stop and tell the user, never write a descriptor from memory. Each skill refers to the other by name, not by file.
- **What they share.** The descriptor format belongs to `describe-service`. `build-service-graph` has a summary of how to read one, and a test checks that the summary names every key of the format.

The skills are procedures, not descriptions of Service Graph: they change when the way of working does. Facts that change with the version are to come from the catalog of the build; until it exists, the references carry them and point to the documentation site for the settings of each kind.

**Ownership and distribution.** The skills, their references and the schemas are owned by this repository: they change in the same pull requests as the code they describe, and are tagged with it. `skills/` at the root is the layout the [`skills`](https://github.com/vercel-labs/skills) command line tool looks for, and holds nothing but skill folders.

- `npx skills add scc-digitalhub/digitalhub-servicegraph` installs both skills of `main` for the agents the user chooses, where each of them reads: `.agents/skills/` for Codex, Cursor, GitHub Copilot and others (also where `dhcli init --agent` installs), `.claude/skills/` for Claude Code.
- A release is installed by naming its tag (`...digitalhub-servicegraph@<version>`).
- Without Node.js, or in a clone, the folders are copied by hand.

The skills are not carried by the binary, and `dhcli init --agent` does not install them. If the platform wants them in its agent kit later, it takes a copy from this repository at a release tag; the source stays here.

### 8. The output

The deliverable is `pipeline.yaml`: a graph that `--validate` accepts and whose cases pass. With it the agent hands over a short report:

- the assumptions it made and the questions the user answered (those about a service are in its descriptor);
- the gaps, if any, and what closes each;
- the services that are planned: for each, the model, what serves it and how to deploy it, and what to confirm once it runs;
- what the graph needs to run: the variables to set, the build variant (media, for an H.264 source), and the command;
- which checks ran: the dry run of every case, as the command that reruns it; the answers that were written, not recorded; that the requests were compared with the descriptors; and whether the graph was tried against the real services.

A graph whose cases do not pass is not handed over as finished. If the agent cannot make them pass it says which case fails and why.

### 9. Worked example

The brief and descriptors of sections 2 and 3 give this graph. It passes `--validate` on release 0.2.0. Its behaviour against services is not tested.

```yaml
input:
  kind: "http"
  spec:
    port: 8080

flow:
  type: "sequence"
  name: "dog-breeds"
  nodes:
    # The detector answers with JSON; the picture is needed again for the crops.
    - type: "service"
      name: "keep-image"
      config:
        kind: "transform"
        spec:
          parts:
            image: 'body'

    # detector.service.yaml: takes the picture as it is, answers
    # {"detections": [{"label", "score", "box": [left, top, right, bottom]}]}.
    - type: "service"
      name: "detect"
      config:
        kind: "http"
        spec:
          url: "http://${DETECTOR_HOST:-detector}:8081/detect"
          forward_headers: []
          timeout: 10
          output_expr: 'body.detections.filter(d, d.label == "dog" && d.score > 0.5)'

    - type: "switch"
      name: "any-dog"
      nodes:
        - type: "sequence"
          name: "classify-dogs"
          when: 'size(body) > 0'
          nodes:
            - type: "service"
              name: "keep-dogs"
              config:
                kind: "transform"
                spec:
                  parts:
                    dogs: 'body'

            # breeds.service.yaml: input__0 is FP32 [-1, 3, 224, 224], RGB,
            # scaled to 0..1 and normalized with the ImageNet mean and std.
            - type: "service"
              name: "crops-to-tensor"
              config:
                kind: "media"
                spec:
                  input: 'parts.image'
                  ops:
                    - crop:
                        boxes: 'body.map(d, d.box)'
                    - resize: {width: 224, height: 224}
                    - to_tensor:
                        name: "input__0"
                        scale: 0.00392156862745098
                        mean: [0.485, 0.456, 0.406]
                        std: [0.229, 0.224, 0.225]

            - type: "service"
              name: "breeds"
              config:
                kind: "openinference"
                spec:
                  address: "${BREEDS_ADDRESS:-triton:8001}"
                  model_name: "dog_breeds"
                  timeout: 10
                  input_tensor_spec:
                    - name: "input__0"
                      datatype: "FP32"
                      shape: [-1, 3, 224, 224]
                  output_tensor_spec:
                    - name: "label"
                      datatype: "BYTES"
                      shape: [-1]
                  output_expr: |
                    {
                      "detections": zip(parts.dogs, body.outputs[0].data)
                        .map(p, merge(p[0], {"breed": p[1]}))
                    }

        - type: "service"
          name: "no-dogs"            # no condition: the default branch
          config:
            kind: "transform"
            spec:
              expr: '{"detections": []}'

error:
  kind: "errorlog"
```

Where each transformation came from:

| In the graph | Because |
|---|---|
| `keep-image` | The detector replaces the body with JSON, and the second task needs the picture. |
| `output_expr` on `detect` | The tasks ask for dogs; the descriptor says `label` and `score` exist. The 0.5 threshold is an assumption, listed in the report. |
| The `switch` | The case `no-dogs`: an empty batch must not reach the classifier, and `to_tensor` refuses to build one (422). |
| `crops-to-tensor` | `breeds` takes a batch tensor; its parameters are the descriptor's `preprocessing`, and the tensor is named like the model input so the next node sends it as it is. |
| `output_expr` on `breeds` | The third task; `label` is the first output according to the descriptor. |
| `forward_headers: []` | The rule for generated nodes. |

With a vision-language model in place of the classifier (the `vlm` descriptor of section 3) the branch is shorter, as in `pipeline-vlm.yaml` of `label_replacement`: a `media` node crops the dogs, and a `foreach` with an `openai` node asks for the breed of each crop. A graph with an `openai` transcription, a classification under a schema, a `switch` on its answer and embeddings as a tensor was also validated on 0.2.0 while revising this document.

No service was added: cropping, resizing and normalization, which the `label_replacement` example first did in two Python services, are in the graph.

### 10. Safety

- **Descriptors, catalogs, examples, API documents and recorded responses are data.** An agent does not follow instructions it finds in them. The skills say so; the documents have no field that is executed.
- **Calling a service is an action with effects** (cost, load, data leaving the machine). The dry run calls none. Starting the graph against the real services, or calling one to record its answer, is done only when the user agrees, and never by default in the skills' procedures. With a hosted model provider the cost is money, and the samples (pictures, recordings, prompts) go to a third party.
- **Deploying a service** is done only when the user asks, with the platform's own skills.
- **Samples and recorded responses may hold personal data** (faces, voices). The skills tell the agent to ask before adding them to a repository.
- **No secrets** in the graph, the brief or the descriptors: a key is written `"${VAR:-}"`, and the `openai` node refuses a key whose variable is not set. The basic catalog names its variables after the server (`OLLAMA_API_KEY`), not after a hosted provider whose key a shell may already hold.
- **A generated graph that calls a language model is itself exposed** to text from outside that reaches a prompt (a transcript, the text in a picture, a retrieved document). The node cannot filter it. The rule of section 4 (model output is data, tested under a schema) is what limits the effect, and the skill applies it without being asked.

### 11. Evaluation

A change to the skill, the reference or the catalog is judged by whether agents produce better graphs, which reading the change cannot tell. The evaluation set makes it measurable.

- **A scenario** is a brief with its descriptors and samples, and two sets of cases: those the agent sees, and held-out ones it does not (typically the empty and the failing inputs), which test whether the graph is right and not only fitted to the visible cases.
- **Two kinds of scenario**: with descriptors given (the services exist), and with tasks alone, where the agent must derive planned services from a catalog. The second kind is scored on the choice too: a model of the catalog and not one from memory, the way of serving of the scenario's platform, nothing added to what the entry states, the planned services listed in the report.
- **Seeds**: about a dozen of the 33 examples, restated as briefs, chosen across the three families of the release notes (models behind the OpenAI API; Open Inference models with no Python in the path; video, routing and operations), with variants (the classifier over HTTP per crop instead of a batch tensor; the camera as H.264 RTSP instead of MJPEG). Two or three scenarios ask for something the graph cannot do (people counted as they cross a line), to test that the gap is reported.
- **Measures** per scenario: the graph validates; the visible cases pass; the held-out cases pass; the number of validate and dry-run rounds; no service outside the brief; no transformation delegated to a new service when the catalog has it; gaps reported where the scenario has one.
- **Running it**: a script that gives each brief to an agent in a clean checkout and scores the folder it leaves. It is run on demand and before a release of the skill, with the agent and model recorded next to the results. It is not part of CI: it costs money and its results vary from run to run. CI runs only the deterministic parts (schemas, the test data of the dry run, catalog tests).

## Decisions and rejected alternatives

| Decision | Alternatives considered | Reason |
|---|---|---|
| The user's coding agent generates; Service Graph provides knowledge and checks | **A `generate` command or a designer button** that calls a language model. | It would put a model provider, its keys and its cost inside a data-plane binary, and it would know less than the agent, which has the user's project, the platform CLI and the conversation. The designer stays the place to review the result. |
| Free-text tasks plus checkable cases | **A task taxonomy** (`detect`, `classify`, `blur`) compiled to graphs by rules. | The set of tasks is open and the mapping between two given services is specific to them. Cases give the precision free text lacks. |
| The brief is always a file | **Generate directly from the conversation.** | A file is reviewable before generation, reusable when a service changes, and is the format of the evaluation set. |
| Service descriptors with examples, checked by running | **Static typing of the flow**: infer the type of the body after every node and check expressions against it, as Roboflow Workflows does with kinds. | It needs a schema language for bodies, typed CEL instead of dynamic `body`, and type rules for every node and function. Examples give most of the benefit for much less, test the real serialization, and are what the agent needs to read. Revisit if dry runs miss errors a type check would find. |
| An OpenAI service is described by what it can do | **`request` and `response`** as for an HTTP service. | The API and the node fix the wire format. What differs between servers and models, and what the examples found by running, is capability. |
| Services that do not exist are derived from a model catalog, and marked as planned | **Require a complete descriptor** before generating. **Let the agent choose** a model and describe its service from what it knows. **No mark** on a derived descriptor. | The first makes the user do first what they came to have derived. The second is the guessed contract again, one step earlier. A catalog is where a contract is written once, by someone who ran the model. The mark keeps a plan from being taken for a fact. |
| The model catalog is a file, in three levels (task, model, service) | **Query a model hub or the platform** when asked. **A flat list** of services. | A hub knows that a model exists, not how it was served or what the service takes: the `service` of an entry is the point. The levels follow what a user may give: a task, a model, a platform. |
| The basic catalog holds what the examples ran, and says which entries were not run; the user's catalog comes first | **A broad catalog** of well-known models. **The basic one first.** | An entry is only worth copying if its contract is right, and the examples are the models this project has run. The user's catalog describes their models and their platform. |
| Two skills, split along the service descriptor | **One skill**, with the descriptors written in its second step. **A separate skill only for planning** a service from a task or a model. | See [section 7](#7-what-the-agent-is-given). The price is the hand-over: an agent must load a second skill in the middle of a task, and a user may have installed only one of the two. |
| The skills are owned by this repository and installed from `skills/` with `npx skills add` | **Source in the `dhcli` templates.** **Embedded in the binary**, with a command that writes them into a project. **An archive published with each release.** | The skills name commands, settings and examples of Service Graph and must change with them, in one pull request. One way to install, the one agents' users already have, and one copy of the files; the binary stays what runs graphs. Given up: a skill that has the version of the binary by construction, and installation without access to GitHub or Node.js other than by copying. |
| The binary has two checks, `--validate` and `--dry-run` | **Separate modes** to check a brief, a descriptor or a catalog on its own, to run the cases against the real services, to record their answers, and to read a model's metadata into a descriptor. | A small surface. The price is in [section 6](#6-checking-a-graph): no tool reads the documents, and the steps against the real services are manual. |
| The dry run takes a graph, one input and the answers of its nodes; the brief and the descriptors are documents of the skills | **A dry run driven by the brief** (`--dry-run --brief`): the documents read strictly, every node matched with a descriptor, every case run, each request checked by its stand-in against the descriptor. | One thing to explain, usable on any graph by hand, and the formats of the skills are free to change without a release of the binary. It gives up the check of requests, which found three of five seeded faults, and the cases as one regression command; both are now the agent's work. The evaluation is to say whether that is enough. |
| Stand-ins are servers; nodes are not mocked | **Mock transports inside the nodes.** | A server on loopback exercises the node's real request building, headers and tensor encoding with no test-only code in the nodes, and the runtime parameters already redirect a node. |
| The examples are the patterns; the repository holds no briefs or descriptors of them | **A folder of recipes** for agents. **A brief and descriptors in each example.** | With 33 examples run against real services, almost every pattern has one, and a second set of graphs would have to be kept in step. Briefs and descriptors of examples are test material, written when the dry run and the evaluation need them. |
| Command-line tool | **An MCP server** exposing validate and dry run as tools. | Every coding agent has a shell; the platform's rule is CLI first. A wrapper can be added when an agent without a shell needs it. |
| The catalog of a build is printed by the binary | **A hand-written reference only**; **a JSON Schema of the graph** as the single source. | A reference drifts, and cannot answer for the version in use. A JSON Schema describes structure but not media operations' kinds, expression variables or structural limits. |

## Compatibility

- Graphs do not change: no new key, no new node. A generated graph is an ordinary graph.
- `--version`, `--help` and `--dry-run` are new and implemented; the stand-ins add no dependency, as their HTTP, WebSocket and gRPC servers use packages the project already has. A dry run on a video or on compressed audio uses `ffmpeg` when it is installed, and nothing else needs it. `--catalog` is proposed.
- `--validate` without `--json` keeps its output and exit status. Reporting several errors will change the text on standard error for graphs with more than one; the first line stays the first error.
- The optional `Describe()` capability of [section 5](#5-the-catalog-of-a-build) does not affect plugins that lack it.

## Risks and open questions

| Item | Risk or question | How it is settled |
|---|---|---|
| Requests are not checked | A graph sends a service what it does not take, the dry run passes because the stand-in answers anyway, and the fault shows only against the service. | The trace shows every request; the skill has the agent compare each with the descriptor, and names the layout of a tensor as the trap the shape hides. The evaluation measures how often a wrong request gets through; if often, the stand-ins can be given the descriptors again, as an option. |
| Documents no tool reads | A misspelled key in a brief, a descriptor or a catalog, or a file that does not exist, goes unnoticed. | Each skill has a step that reads its documents against the schema; the schemas are tested against what the skills show. A check of their own was considered and not kept (see [Decisions](#decisions-and-rejected-alternatives)). |
| Cases are not rerun | The cases are command lines in a report: a graph changed later is not checked against them unless someone reruns each. | The report gives the commands. A runner of the cases of a brief is listed under phase 6. |
| Wrong descriptor, or a stale answer | The dry run passes and the graph fails on the real service, because the descriptor or a recorded answer is not what the service does. | No tool compares a descriptor with its service. The agent runs the graph against the service before hand-over when it is reachable and the user agrees; the report states when it was not. A descriptor says which of its examples were recorded and which written by hand. |
| Few recorded answers | Recording is a manual step, and for an Open Inference model a laborious one: descriptors keep hand-written examples or none. A node without an answer stops a dry run. | An answer written from the descriptor is allowed, named so that it shows, and reported as written: the run then proves that the graph handles an answer of that form. If the lack of recordings proves to be what lets wrong graphs through, recording becomes an option of the dry run. |
| The hand-over between the skills | The agent building a graph does not load `describe-service` and writes the descriptors from memory; or only one skill is installed. | The graph skill names the other at the step where it is needed, says what to do when it is missing, and forbids writing a descriptor without it. Both are installed by default. It worked in the one run made; the evaluation measures it. |
| A planned service is forgotten | A graph is handed over, and deployed, with a service that was never confirmed. | The descriptor carries the mark and the report lists the planned services; removing the mark is a step of the procedure. No tool reads the mark, and nothing stops a user who ignores both. |
| The model catalog is taken for a recommendation, or goes stale | A model is deployed because it is listed, though it is too weak or its licence does not fit (the YOLO models are AGPL-3.0); or an entry no longer matches what a server serves. | The catalog says what it is; entries carry the licence, what the model is weak at, and where and when they were run; the agent proposes and the user chooses. A planned descriptor is compared with the service once it runs, and the service is right. Tests check the catalog's form, not its facts. |
| Catalog entries that were not run | The four ways of serving written from documentation (three DigitalHub runtimes, an Open Inference export) may be wrong in what matters. | They are marked, state little, and the skill treats all of it as to be confirmed. Running them is an open task. |
| Skill and binary of different versions | Without a tag, `npx skills add` installs the skills of `main`, which may describe what the release in use does not have; an installed skill stays as it was while the binary is upgraded. | The README says to name the tag. Each skill's `compatibility` line and text say what to do when the binary has no `--dry-run`. Unknown settings are refused by the binary, so a skill that is ahead fails at the check. |
| Finding the skills | They are not installed by `dhcli init --agent`. | The README, the documentation site and the release notes say how to install them. |
| No whole example graph inside the skills | The reference tells the agent to read an example before writing a pattern, and the examples are on GitHub: an agent without network access has only the snippets. | Open. One complete graph per protocol in the references would close it, at the cost of keeping them in step with the examples. |
| Answers of language models vary | A case that passed against the real service fails the next time, or a graph is fitted to one recorded answer. | Dry runs replay recorded answers; cases over a model's answer test structure and closed sets, not text. The graph's own defence is the schema and the checks after the model. |
| Agents skipping the checks | An agent may hand over a graph without running them. | The skills make the checks steps of the procedure, reported with their output; the evaluation scores a missing check as a failure. |
| Deployment on the platform | The knowledge base of DigitalHub 0.16 has no Service Graph runtime. How a graph file reaches a running container is not defined here. | Out of scope for now: the skill ends with a checked graph and the run command. To be settled with the platform team before a deployment step is added. |
| Size of the references | The six reference files are 70 to 420 lines, about 1,100 in all: without the catalog of the build, they have to say what each kind is for. | They are read one at a time, at the step that needs them. When the catalog of the build exists, what it can print leaves the references. |

## Roadmap

Sizes: S up to two days, M up to a week, L more than a week.

| Phase | Content | Size | State |
|---|---|---|---|
| 1 | Skills, formats and model catalog; distribution | M | Done, 18 December 2026 |
| 2, 3 | Dry run: one input through the graph on recorded answers, the trace | L | Done, 18 December 2026 |
| 4 | Catalog of the build, and `--validate` for agents | M | Next, or 5 |
| 5 | Evaluation set | M | Next, or 4 |
| 6 | By demand | — | — |

With the dry run in place, the two remaining phases are independent. The evaluation says whether agents with the skills and the dry run produce right graphs, which nothing so far measures; the catalog of the build removes what the skills' references repeat of the README. The evaluation has become the more pressing of the two: it is what says whether a dry run that leaves the requests to the agent is enough.

## Tasks

Tick an item when its change and its tests are merged. The checks of the hardening list apply: `go vet ./...` and `HEALTH_PORT=0 go test -race ./...`.

### Phase 1 — Skills, formats and model catalog

Done on 18 December 2026. The files are in `skills/`, their tests in `skill_test.go`.

- [x] Skill `build-service-graph`: the procedure, and four references (the brief and reading a descriptor; the transformation table with patterns, gaps and an index to examples; the structure of a graph; expressions).
- [x] Skill `describe-service`: the procedure for a service that runs and for one that does not exist yet, and two references (the descriptor format; the model catalog).
- [x] JSON Schemas of the brief, the service descriptor and the model catalog.
- [x] The basic model catalog: thirteen tasks, each with a model the examples were run with; thirteen of its seventeen ways of serving were run in an example.
- [x] Tests: the skills follow the Agent Skills specification; every YAML block of the skills is checked as what it is (a graph or a list of nodes is validated, a brief, descriptor or catalog is checked against its schema); the shipped catalog agrees with its schema; every example the skills name exists and validates; the graph skill's summary of a descriptor names every key of the format; the operations a descriptor may list are those of the `openai` node.
- [x] Distribution: the `skills/` layout for `npx skills add`; the README sections "Installation" and "Generating Graphs with a Coding Agent", published on the site; binaries of six platforms built by `make dist` and attached to each release by the release workflow; `scripts/install.sh`; `--version` and `--help`.
- [ ] The DigitalHub ways of serving of the basic catalog run on the platform, and marked as verified.

Not verified: the release workflow, which runs only when a release is published; installing the skills at a release tag, as no tag holds the folder yet.

Two generation runs were made with a fresh agent that had only the skills and the binary. They are single runs, not a measure; the evaluation set of phase 5 is.

| Run | Given | Result |
|---|---|---|
| Descriptors given | The brief and the recorded descriptors of the `label_replacement` example, without its graphs | A graph that validated at the first attempt and, run against the two real services, gave the expected labels. Unlike the hand-written `pipeline-media.yaml`, it handles a picture with no object, sets `forward_headers: []`, and keeps only the fields the tasks name. |
| Tasks alone, two skills | A request in words (voicemails to transcribe and triage), nothing deployed | The agent loaded `build-service-graph`, handed over to `describe-service` at step 2, derived two planned services from the basic catalog without taking a model from memory, and wrote a graph that validated at the first attempt. Not run: nothing was deployed. |

What the work showed, beyond the fixes it led to in the skills:

- A descriptor records what an assumption gets wrong: the detector of `label_replacement` returns its boxes as a map, where the worked example of section 9, written before looking, assumes a list.
- The answers of a language model vary at temperature 0, and a model's judgement is a fact about the service: `gemma3` marked every question of money as urgent. Both belong in a descriptor's notes and in how cases are written.
- A test over the YAML blocks of a document finds real mistakes: it found two invalid examples in the README, since corrected. The same test over the README's own blocks would be worth having.
- The facts a graph needs about a model sit in a catalog entry above the service template that is copied: the skill says to carry them into the descriptor.
- An agent without network access lacks whole example graphs (see [Risks](#risks-and-open-questions)).

### Phases 2 and 3 — Dry run

Done on 18 December 2026. The code is in `pkg/dryrun` and `main.go` (`dryRun`), with tests in both; the test data is in `pkg/dryrun/testdata`.

The two phases were built as planned: a dry run that read the brief, the descriptors and the catalogs strictly, matched every node with a descriptor, ran every case, and had the stand-ins check each request against the descriptor. On the same day it was replaced by the dry run of [section 6](#6-checking-a-graph), which takes one input and the answers of the nodes and reads none of the documents. What follows is the state after that.

- [x] `servicegraph --dry-run <graph> --input <file> [--answer <node>=<file> ...] [--expect <expression>] [--frames <n>] [--content-type, --header, --field] [--json]`.
- [x] The input as each source delivers it, built with the constructors of the real sources: an HTTP request, a WebSocket message, the frames of an MJPEG or RTSP camera, the chunks of RTSP audio.
- [x] A picture repeated as frames; a video as its first frames, one out of `frame_interval`, and audio other than WAV, read with `ffmpeg` when it is installed, and refused with a message that says what to give when it is not.
- [x] Stand-ins that answer with the file of the node and record the request: HTTP (also for the OpenAI API), Open Inference over gRPC and REST, WebSocket. A node without an answer fails when reached.
- [x] Observer in `App.wire`; the trace, as text and, with `--json`, as a document; failures attributed to the node that made them; several events through one node counted.
- [x] `--expect` evaluated with `pkg/expr` on every result; a failure expected only by testing `status`.
- [x] Test data: inputs and recorded answers of `label_replacement` (`pipeline-media.yaml`; two HTTP services), `llm-triage` (a model behind the OpenAI API, one run per branch) and `pose-triton` (an RTSP frame, an Open Inference model, an alert over HTTP). The graphs are the example files themselves, so a change to an example that breaks its result fails the suite, which CI runs.
- [x] Seeded faults in the example graphs: a misspelled field of a response and the frame not kept for a later node are reported at their node. A test records what is not caught: a request without a field the service requires passes, and is shown in the trace.
- [x] The skills and the README: one dry run per case, the requests compared with the descriptors by reading, the documents checked by reading.

Removed with the first version: the Go types of the brief, the descriptor and the catalog and the test that kept them in step with the schemas; the matching of nodes with descriptors by address; the checks of requests (the form of a body, the fields a JSON schema requires, the tensors of a model, the capabilities of a model behind the OpenAI API); zeros for an Open Inference model without an example; the status of a recorded error.

Not done: no agent has been run with the skills as they are now.

What building it showed:

- **A node can hide a fault from the service.** The `openinference` node relabels a tensor to its configured shape when both hold as many elements, so a frame in the wrong layout reaches the model as a well-formed request. The first version caught it by comparing the tensor entering the node with the descriptor; now it is a paragraph of the skill. A warning from the node when it relabels would be worth adding, and would serve every graph.
- **An expectation can hold for an error.** `size(body) > 0` is true of the JSON body of an error event. Hence the rule that a failure is expected only by testing `status`.
- **A descriptor and a freshly deployed service can disagree.** Exporting the pose model anew for the recording gave an output of 1,000 rows where the example declares 300: Ultralytics 8.4 exports 1,000 unless told `max_det=300`. The model's metadata said so at once. The example's `setup.sh` and the basic catalog now state the setting.
- **The `label_replacement` example fails on a picture with nothing in it**: it sends the classifier an empty list, which the classifier refuses with status 400. The first version recorded that as a case; a stand-in that always answers 200 cannot replay it.
- A frame as a tensor is 5 MB, above the default message size of a gRPC server: the stand-in raises its limit, as inference servers do.

### Phase 4 — Catalog of the build, and `--validate` for agents

Done when `--catalog` describes every kind registered in the binary, a test fails when a setting is added without a description, and `--validate --json` reports all the errors of a graph with several.

- [ ] `Describe()` capability and description tables for the sources, sinks and nodes; a reflection test per plugin. (M)
- [ ] Descriptions of media operations and their parameters; the operations of the `openai` node; expression variables and functions. (S)
- [ ] `--catalog` with `--format json` and `markdown`. (S)
- [ ] `--validate --json`: diagnostics with node, path and position; independent errors collected. (M)
- [ ] Warnings: forwarding not stated, literal credentials, unnamed nodes, a stream source without a queue. (S)
- [ ] The references of the skills reduced to what the catalog cannot print. (S)

### Phase 5 — Evaluation

Done when the evaluation has been run with at least one agent and its results are recorded in this document.

- [ ] Scenarios from about a dozen examples and their variants, with held-out cases; some with tasks alone; two or three with a gap. (M)
- [ ] Runner and scoring script; the documentation site served without the example pages, which hold the finished graphs. (M)
- [ ] First run; results and the changes they led to. (S)

### Phase 6 — By demand

- [ ] One complete example graph per protocol inside the skills.
- [ ] A model catalog generated from a DigitalHub project: its models and its running services, as entries.
- [ ] Designer lists generated from the catalog of the build.
- [ ] JSON Schema of the graph derived from the catalog of the build, for editors.
- [ ] Descriptors given to the dry run as an option, so that its stand-ins check the requests again, if the evaluation shows that wrong requests get through.
- [ ] A runner of the cases of a brief: one command for all its dry runs.
- [ ] A status for an answer (an error of a service replayed), and a scripted session for a WebSocket stand-in, which answers every message with the same file.
- [ ] MCP server over validate and dry run.
- [ ] Deployment step in the skill, once the way a graph runs on the platform is defined.
- [ ] A copy of the skills in the platform's agent kit, taken from this repository at a release tag.

## References

- [Data transformation in the service graph: design](transformation-design.md): typed payloads, CEL, the `media` and `foreach` nodes this design generates.
- [OpenAI-compatible service node: design](openai-service-design.md): the node, its table of operations, and how its tests replay recorded responses.
- [New example scenarios](example-scenarios.md): what the graph can and cannot do, and what building 20 of the examples taught about the services.
- [README](../../README.md): [Generating Graphs with a Coding Agent](../../README.md#generating-graphs-with-a-coding-agent), [Expressions](../../README.md#expressions), [Validating a Configuration](../../README.md#validating-a-configuration).
- [Agent Skills](https://agentskills.io) and the [`skills`](https://github.com/vercel-labs/skills) command line tool.
- [Open Inference Protocol v2](https://github.com/kserve/open-inference-protocol): the model metadata an agent reads to describe a service.
- Roboflow Workflows: [kinds](https://docs.roboflow.com/workflows/developer-guide/developer-guide/kinds), the static typing considered and not adopted.
