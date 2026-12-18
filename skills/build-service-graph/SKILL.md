---
name: build-service-graph
description: >-
  Generate a Service Graph pipeline (the YAML of digitalhub-servicegraph: a
  source, a flow of service, transform and media nodes, and sinks) from a
  description of the data, the tasks and the model services to call (their
  service descriptors; the describe-service skill writes them, also for
  services that do not exist yet). Use when
  asked to create, extend or fix a service graph or an inference pipeline that
  chains model services over HTTP, the Open Inference Protocol or the OpenAI
  API on pictures, video, audio or JSON, including the conversions between one
  service and the next.
license: Apache-2.0
compatibility: >-
  Needs the servicegraph binary on the PATH, or its container image
  (ghcr.io/scc-digitalhub/digitalhub-servicegraph), of the release after
  0.2.0 or later: --dry-run, --version, and --validate with every error,
  warnings and --json are not in 0.2.0. A video or a compressed audio file
  as the input of a dry run needs ffmpeg.
---

# Build a service graph

A service graph is a YAML file run by the `servicegraph` binary: a **source** takes events in (HTTP requests, WebSocket messages, the frames or audio of a camera), a **flow** of nodes processes each event (calls to model services, and conversions done in the graph itself), and **sinks** take the results. You are asked to write one from three things the user gives: the **data**, the **tasks**, and the **services** to call. Each service is known through its **service descriptor**: a file that says how it is called and what it answers. The services may not exist yet: the user may give only a task, or name a model. The `describe-service` skill writes the descriptors, of services that run and of services still to deploy.

Most graphs that fail are valid and wrong: the YAML is accepted, and a mapping reads a field the service does not return, or a model gets pictures prepared the wrong way. Nothing in the graph shows it. The procedure below exists to prevent that. Follow it in order.

## What you produce

One folder:

```
<name>/
  brief.yaml                   what was asked: data, tasks, services, cases
  services/<name>.service.yaml  what each service takes and returns (written by the describe-service skill)
  samples/                     inputs of the cases, answers of the services (the examples of the descriptors)
  pipeline.yaml                the graph
```

`pipeline.yaml` is the deliverable. The brief and the service descriptors are the record of what you were asked and what the graph relies on; they are written even when the request came as conversation. No tool reads them: they are for you, for the user, and for whoever changes the graph later.

## Reference files

Read each when you reach the step that needs it, not all at once.

| File | Read it when |
|---|---|
| [references/brief.md](references/brief.md) | Writing `brief.yaml` (step 1), and reading the service descriptors (steps 2, 4 and 5) |
| [references/transformations.md](references/transformations.md) | Deciding what goes between two services, and whether the graph can do a task at all (step 4) |
| [references/graph.md](references/graph.md) | Writing the YAML: structure, node kinds, what may not be combined (step 5) |
| [references/expressions.md](references/expressions.md) | Writing any expression: mappings, conditions, merges (step 5) |
| `assets/brief.schema.json` | You need the exact fields of the brief |
| `assets/catalog.json` | You need the settings of a kind, an operation of the `media` or `openai` node, or a function of expressions (steps 4 and 5): one kind at a time |

The settings of each source, sink and node are in `assets/catalog.json`: every kind with every setting (its type, default, the values it accepts, what it cannot be combined with, what it does), the operations of the `media` and `openai` nodes, the node types, the keys of a graph file, and the variables and functions of expressions. The file is long (about 100 KB): read the kinds you use, not all of it (`jq '.nodes.http' assets/catalog.json`, `jq '.sources.rtsp, .node_types.foreach' assets/catalog.json`, `jq '.expressions' assets/catalog.json`; without `jq`, any JSON reader). The settings of a kind, and the operations of the `media` and `openai` nodes, are lists of objects with a `name`: `jq '.nodes.http.fields[] | select(.name == "forward_headers")'`, `jq '.nodes.media.operations[] | select(.name == "crop")'`. The settings the reference files show can be used as shown. For any other setting, **do not write it from memory**: look the kind up. A setting that does not exist stops the graph at start-up. The catalog describes the release the skill was installed from; when the binary that will run the graph is another, `--validate` with that binary has the last word.

## The tool

```bash
servicegraph --version                      # not in 0.2.0
servicegraph --validate pipeline.yaml       # every setting, the structure, every expression
servicegraph --dry-run pipeline.yaml --input samples/dogs.jpg \
    --answer detect=samples/detector-four-dogs.json \
    --answer classify=samples/breeds-four-dogs.json \
    --expect 'body.count == 4'              # one input through the graph, on recorded answers
```

Without the binary, use the image from the folder that holds the files:

```bash
docker run --rm -v "$PWD:/work" -w /work ghcr.io/scc-digitalhub/digitalhub-servicegraph --validate pipeline.yaml
```

Both start no source or sink of the graph and call no service.

**`--validate`** proves that the graph is one the binary accepts: every kind and setting exists, the structure is allowed, every expression compiles. It reports **every** error, not the first, and then **warnings** for what is valid and should not be in a new graph: headers forwarded without saying which, a credential written in the file, nodes without a name, a camera in front of a service with no queue. `--json` gives both as data, each with its node and its path in the file.

**`--dry-run`** runs **one input** through the graph and says whether the flow fails. It validates the graph first. It reads neither the brief nor the descriptors.

- **`--input <file>`** is delivered as the source of the graph would deliver it:

  | Source | The input |
  |---|---|
  | `http` | The body of a request. The content type is what the file shows; `--content-type`, `--header <name>=<value>` and `--field <name>=<value>` (a query field) set the rest. |
  | `websocket` | One message. |
  | `mjpeg`, `rtsp` video | A picture stands for a frame, `--frames <n>` times (once by default). A video is delivered as its first frames (10, or `--frames`), one out of `frame_interval`; this needs `ffmpeg` on the PATH. Without it, give a picture. |
  | `rtsp` audio | A WAV file of integer PCM, in consecutive chunks of the source's `audio_chunk_size`, or whole. Other audio, or the sound of a video, needs `ffmpeg`. The live source cuts otherwise: at every `audio_processing_interval` it emits the latest `audio_chunk_size` bytes of a rolling buffer, so that events overlap or skip with timing (without a chunk size, the buffer up to `audio_max_size`). |

- **`--answer <node>=<file>`**, once per node that calls a service (`http`, `openai`, `openinference`, `websocket`): the node is pointed at a **stand-in** on a local port, which answers every call of that node with the content of the file. The file is the answer as the service sends it, which is what an example of a descriptor is (for a model over the Open Inference Protocol, the JSON document `{"outputs": [...]}`). `<node>` is the `name` of the node. A node with no answer fails when the input reaches it; a node the input does not reach needs none.
- **`--expect '<expression>'`** is a condition every result must satisfy, over `body`, `parts`, `status` and the other variables of an event. Without it the run passes when the graph does not fail. An input that is meant to fail is expected by testing `status` (`--expect 'status == 422'`).
- `--json` prints the report as one JSON document. `key=value` arguments override settings as when the graph runs. The exit status is 0 only when the run passed.

The report is the trace of the input: what entered and left every node, what each stand-in **received** and answered, the node where it went wrong, and the result with its body.

```text
dry run: FAILED at node "crop"
  keep-image  image/jpeg 1280x853  ->  image/jpeg 1280x853, parts: image
  detect      image/jpeg 1280x853, parts: image  ->  json {count, detections: [4] of {box, label, score}}, parts: image
              stand-in: received POST /detect, image/jpeg 1280x853; answered with detector-four-dogs.json
  crop        json {count, detections: [4] of {box, label, score}}, parts: image  ->  error 422
              error: node "crop": ops[0] (crop): boxes: expression failed: no such key: bbox (expression: body.detections.map(d, d.bbox))
  failure: the graph failed (status 422): ...
```

What it does **not** check: **what the graph sends to a service**. A stand-in accepts any request and shows it. Whether the request is one the service takes (the method and the path, the form of the body, the fields it requires, the names, types and shapes of the tensors, what the model can do) is for you to establish, by comparing each `stand-in: received` line with the descriptor (step 6). Nor does it prove that a descriptor is right about its service, or that a model answers well: that takes a run against the real services (step 7).

Release 0.2.0 has no `--dry-run` and no `--version`, and its `--validate` stops at the first error, gives no warnings and has no `--json`. With it, run `--validate` again after each fix, check the warnings above by reading, and follow each case through the graph by reading, on the example answers. Say in the report which release you checked with.

## Procedure

### 1. Write the brief

Draft `brief.yaml` from the request: `data` (what an event carries, the source and its settings, the sinks), `tasks` (sentences, in order), and `cases`. `services`, the `responses` of the cases and the timeouts are completed after step 2, when the descriptors exist. Put in `data.notes` where the services run or will run (a laptop, DigitalHub): the `describe-service` skill needs it to plan a service. Ask the user only for what the request does not say and you cannot find out. The two questions that most often need asking: does the caller wait for the result (no sinks: the graph replies) or does the result go somewhere (sinks), and what should happen when there is nothing to do (no object found, silence).

Propose at least one case per outcome the tasks imply: something found, nothing found, each route of a decision. Show the brief to the user before going on.

A brief the user gives is theirs. Leave its cases as they are; when it lacks a case for an outcome its tasks state, add one after them, with a comment that says it is yours.

### 2. Get a descriptor for every service

The graph may call only services that have a descriptor, listed in the brief: the models, and everything else it calls on the way (a vector store, an alert endpoint).

- **A descriptor exists** (the user gives the file, or an earlier graph used the service): use it as it is. Do not correct it from memory.
- **A descriptor is missing**: it is written with the **`describe-service` skill**. Load that skill and follow it for each missing service, then come back here. It covers both cases: a service that runs is described from the service itself; for a task or a model with no service yet, it derives the descriptor from a model catalog and marks it `status: planned`.
- **The `describe-service` skill is not installed**: stop and tell the user. They can install it (`npx skills add scc-digitalhub/digitalhub-servicegraph`), or give you the descriptors. **Do not write a descriptor without that skill**: a descriptor from memory is a guessed contract, and the graph built on it is valid and wrong.

Several tasks may be the work of one service (a language model that summarizes and classifies): one descriptor, one node or more.

Then complete the brief: list the descriptors under `services`, and name in each case the example every service answers with (`responses`; leave a service out when it has no example). For a graph that replies to its caller, set the source's `process_timeout` above the time the services take when a descriptor says how long that is (a model on a CPU can need a minute); when none does, leave the default and say in the report that it was not established.

A planned service does not run yet. The graph is written against its descriptor like any other; the cases cannot be tried against it, and the report of step 8 says what to deploy.

How to read a descriptor is in [references/brief.md](references/brief.md). What it leaves out is not known: do not plan on it, and do not complete it.

### 3. Check the documents

No tool reads the brief or the descriptors, so read them once more yourself before building on them: every key is one of the format ([references/brief.md](references/brief.md), `assets/brief.schema.json`); every file a document names exists (descriptors, samples, example answers); every case names, for each service it reaches, an example that the descriptor of that service has; every `expect` reads only what the last task says the result holds.

### 4. Plan

Order the tasks into a chain of calls. For every hop, write down (the plan goes into the report of step 8) what the event holds when it arrives and what the next service takes, according to its descriptor; the conversion between the two is a row of the table in [references/transformations.md](references/transformations.md). Watch for three things:

- a service **replaces** the content of the event with its answer: anything needed later (the picture, the question) must be kept as a named part before the call;
- the **empty case**: no detections, no speech, an empty list must not reach a service that refuses it. When the descriptor does not say what "nothing" looks like (a planned service cannot), write the guard on a stated assumption and list it in the report as to confirm;
- a task **the graph cannot do** (the same file lists them: anything that remembers an earlier event, a loop of unknown length, and others). Do not approximate it. Stop, tell the user which task it is and what the smallest service that would do it looks like. When nobody can answer, build the graph for the tasks that can be done, leave out the output of the one that cannot (no field of the result that pretends to it), and open the report with it.

### 5. Write the graph

Follow [references/graph.md](references/graph.md) and [references/expressions.md](references/expressions.md). Rules for every generated graph:

- **Addresses and secrets are environment variables**, written exactly as in the descriptor (`"http://${DETECTOR_HOST:-detector}:8081/detect"`, `api_key: "${LLM_API_KEY:-}"`). No token in the file. When a descriptor gives a plain address (`http://localhost:8081/detect`), put the host in a variable whose default is that address (`"http://${DETECTOR_HOST:-localhost}:8081/detect"`; for an address that is only `host:port`, the whole of it: `"${POSE_ADDRESS:-localhost:8001}"`), so that the graph runs elsewhere without being edited.
- **State what is forwarded.** An HTTP node sends all the caller's headers to its service unless told otherwise, credentials included: set `forward_headers: []`, or the list the brief asks for. (The `openai` node forwards none by default.)
- **Name every node**, briefly and by what it does. Run arguments, logs and metrics use the names.
- **Expressions, not templates**, in new graphs (`input_expr`, `output_expr`, `when`).
- **What a language model answers is data.** Where its answer decides a route or becomes a record, ask for a JSON schema (`response_format`), read it with `output: json`, and test fields with a closed set of values. Never route on free text. What depends on the event enters a prompt as an `expr` entry; prompt text is literal.
- **A live stream needs a queue** (`drop_oldest`, a small size) in front of a node slower than the source, or the graph falls behind.
- **Send a service what the tasks need, and no more.** An optional field of a request, or an optional parameter, is left out unless a task needs what it brings or the brief sets it; if the descriptor does not say what leaving it out changes, ask. One parameter is always worth sending to a language model whose answer decides a route or becomes a record: `temperature: 0`, which asks for the same answer to the same input.
- **The last node leaves what the last task names**, and nothing else: use `output_expr` to keep the fields asked for when a service answers with more.
- **Write the `error` section** (`error: {kind: "errorlog"}`): failed events go to the log of the graph. It is also what happens without the section; writing it makes the file say so.
- Put a comment above each node that converts data, saying which statement of which descriptor it follows.

### 6. Check the graph, and run the cases

```bash
servicegraph --validate pipeline.yaml
```

Fix every error, and every warning: a graph you hand over has none, or the report says why one stays.

Then **one dry run per case** of the brief. The case gives the three things the command takes: its `sample` is the input (pass its `content_type` as `--content-type` when it has one, and its `headers` and `fields` as `--header` and `--field`); its `responses` name, for each service, the example to answer with, and the file of that example goes to every node that calls the service (as does a file named under `answers`). The brief names services, `--answer` names nodes: give `--answer <node>=<file>` once for each node that calls the service, by the `name` of the node; its `expect` is the expectation.

```bash
servicegraph --dry-run pipeline.yaml --input samples/dogs.jpg \
    --answer detect=samples/detector-four-dogs.json --answer classify=samples/breeds-four-dogs.json \
    --expect 'body.count == 4 && body.detections[0].label == "collie"'
```

Fix the graph and run again until **every case passes**. Then read each trace, passed or not:

- **The node a failure names.** An expression that reads a field that is not there: compare it with the output of the node before, which the trace shows, and with the answer file.
- **Every `stand-in: received` line, against the descriptor of that service.** This is the check no tool makes. The line shows the method, the path with its query, the form of the body (for JSON its structure, not its values), the transport of a model, and the names of the headers sent besides the usual ones; `--json` adds the body of each request as it was sent (`sent`), which is where the text of a prompt or the value of a field is read. The method, the path and the query parameters; the form of the body (a picture where the service takes a picture, not JSON around it); every field the service requires, spelled as the descriptor spells it; for a model, the name, the data type and the shape of every tensor. A request the service would refuse passes the dry run, because the stand-in answers anyway.
- **The layout of a tensor, which the shape does not show.** An `openinference` node sends a tensor under the shape it is configured with whenever both hold as many elements: a frame prepared as height, width, channels reaches a model that takes channels first labelled as the latter, its values in the wrong order. Compare the `to_tensor` of the node before (layout, size, scale, channel order) with the `preprocessing` of the descriptor, setting by setting.
- **The result.** The report prints its body: compare it with what the last task asks, beyond what `expect` tests.

A result `expect` does not hold for means that the graph does not do what the case asks, or that the case asks the wrong thing. If the case is wrong, say so to the user before changing it.

**A stand-in always answers with status 200**, whatever the `status` of the example it answers with. A case built on an example that is an error (`status: 400` in the descriptor, and an `expect` on `status`) cannot be met by a dry run: do not run it as one, and do not change the graph to make it pass. List it in the report as to be tried against the service (step 7).

Some cases cannot be run as they are, and that is to report, not to work around:

- **A service with no recorded answer** (a planned service has none). You may write an answer from what the descriptor says the service returns, so that the nodes after it are exercised. Name the file so that it shows (`samples/written-<service>-<case>.json`), name it in the case under `answers` (not `responses`, which names examples of a descriptor), and list it in the report as written, not recorded: the case then proves that the graph handles an answer of that form, not that the service gives it. The same holds for an outcome no recorded answer leads to (the other branch of a switch, the empty result). The file is what the service would send: the body of the response for an `http` service; for an `openai` service the document of the operation (a chat completion with the text in `choices[0].message.content`, `{"text": "..."}` for a transcription; copy a recorded one of the same operation when there is one); for an `openinference` model the JSON document `{"outputs": [{"name", "datatype", "shape", "data"}]}`.
- **An input the graph must drop** (silence before a speech service, an event a filter refuses): the case says `dropped: true` in place of `expect`. Run it without `--expect`: the dry run reports that the graph emitted nothing, as a failure. For such a case that is the expected outcome, provided the trace shows that no service was called: say so in the report.
- **What depends on several inputs at once or on time**: one dry run is one input. A stream is a picture repeated or the first frames of a video, each answered with the same file.

Do not hand over a graph with a case that fails, or that could not be run, for a reason you have not reported.

### 7. Try the cases, if you may

The dry run runs the graph on recorded answers, not against the services, and does not check what the graph sends them. When the services can be reached and the user agrees, start the graph and send each sample:

```bash
servicegraph pipeline.yaml                         # a graph with an HTTP source listens on its port
curl --data-binary @samples/picture.jpg -H 'Content-Type: image/jpeg' http://localhost:8080/
```

Compare what comes back with the `expect` of the case. A failed event is answered with its status and a JSON error that names the node and the expression. When you cannot run the cases, say so in the report: the graph is then checked, not tried.

### 8. Hand over

Give the user the graph and a short report:

- the plan of step 4: for every hop, what the event holds, what the next service takes, and the conversion between them;
- the assumptions you made, and the answers the user gave you (those about a service are in its descriptor: point at them);
- the tasks the graph does not do, if any, and what would do them;
- the services that are planned: for each, the model, what serves it and how to deploy it (its descriptor's `deployment`, and the report of the `describe-service` skill), and what to confirm once it runs;
- what the graph needs to run: the variables to set, the image variant (an H.264 camera needs the `-media` image), the command;
- which checks ran: the dry run of each case, as the command line that reruns it, with the cases that passed and those that could not be run and why; the answers that were written, not recorded; the cases on an error example, to be tried against the service; that you compared the requests with the descriptors, and what you could not establish; and which cases were tried against the real services, or none (none can be, while a service is planned).

## Do not

- Do not call a service that is not in the brief, and do not add a service for a conversion the graph can do itself (crop, resize, tensor, resample, reshape JSON).
- Do not write or complete a service descriptor from memory, and do not deploy a service, unless the user asks.
- Do not invent a setting, an operation or a function. If `assets/catalog.json` does not have it, it does not exist.
- Do not declare the graph finished because it reads well, or because the dry runs pass: a dry run does not see a request the service would refuse. Compare the requests with the descriptors.
- Do not edit a descriptor, a recorded answer or an `expect` to make a case pass. They say what the service is and what was asked.
- Do not run a graph against real services without the user's agreement.
- Do not add samples, recordings or recorded answers to a repository without asking: a picture, a recording or an answer may hold personal data. Keep them in the folder of the graph, and ask before they are committed.
