<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# OpenAI-compatible service node: design

- Status: phases 1 and 2 are implemented (17 December 2026, not yet merged). Phase 1: the node with the JSON operations, the three functions, `Retry-After` in the retries, the designer, the README and five examples, run against Ollama. Phase 2: speech recognition, translation and synthesis, with multipart uploads; `asr/pipeline_openai.yaml` and `voice-assistant` run against Speaches, `audio-chat` written but not run. Phase 3 is implemented too: streamed answers assembled into one document; of the three servers only Ollama's streams are recorded. Of phase 4, four items are implemented: the Responses API, WAV files in the media node, embeddings as a tensor, and a limit of tokens per minute; the others are not. The findings of the [review](openai-service-review.md) are addressed (see [Review of 17 December 2026](#review-of-17-december-2026)). Still open: recordings from vLLM and the OpenAI API, runs against vLLM and a hosted provider, the `audio-chat` run, and the Compose files of the examples started as a whole. Written 17 December 2026. See [Tasks](#tasks) for what was built, what differs from this design, and what the runs showed.
- Scope: a new service type (`type: service`, `kind: openai`) that calls services speaking the OpenAI API (chat completion, embeddings, speech recognition, speech synthesis and the other operations of that API) with text, images and audio taken from the event. The transformation functions it needs, and the examples to add to the repository.
- Tasks: see [Roadmap](#roadmap) and [Tasks](#tasks) at the end.

## Summary

The OpenAI API is what language, vision and speech models are served with, whoever makes them: vLLM, KubeAI, Ollama, llama.cpp, the KServe Hugging Face runtime and the hosted providers all speak it. On DigitalHub it is the API of the `vllmserve-text`, `vllmserve-speech`, `vllmserve-pooling`, `kubeai-text` and `kubeai-speech` runtimes. A graph can call such a service today only through the HTTP node, with the request written by hand as an expression, and cannot call some of its operations at all.

The proposal has four parts:

1. **A node kind, `openai`**, with an `operation` (`chat`, `embeddings`, `transcription`, `speech`, ...). It knows the path, the encoding of the request and the form of the response of each operation.
2. **Requests built from the event by type.** A message is written as text and expressions. An expression that gives a picture becomes an image part of the message, an audio buffer becomes an audio part or an uploaded WAV file, a list of crops becomes several images. No base64 or data URL is written in the graph.
3. **Responses read for the graph**: the whole document, the text of the answer, or the answer parsed as JSON and refused when it is not JSON; audio and pictures as typed parts; token counts as headers and metrics.
4. **Three expression functions** (`data_url`, `wav`, `cosine`) for the cases the node does not cover, and **eight examples** over text, images and audio.

The node is a client. Serving a graph as an OpenAI-compatible endpoint is not part of this feature, although a graph behind the HTTP source can already answer a chat request in the OpenAI format (see the gateway example).

## Current state

| What a graph can do today | How | Limits |
|---|---|---|
| Chat completion with text | HTTP node, `input_expr` building the request, `output_expr: 'body.choices[0].message.content'` | Works. The URL path, the `Authorization` header and the request structure are repeated in every node. |
| Chat completion with a picture | `input_expr` with `"data:" + body.content_type + ";base64," + base64.encode(bytes(body))` | Works, and is the recipe the agent-generation design lists. Easy to get wrong, and no check sees a mistake in it. |
| Chat completion with audio | — | The model takes a WAV or MP3 file in base64. An expression cannot wrap an audio buffer in a WAV container: only the `media` node can, and its result is then the whole content of the event. |
| Embeddings | HTTP node | Works. |
| Speech recognition (`/v1/audio/transcriptions`) | — | The endpoint takes `multipart/form-data`, which the HTTP node cannot send. Both other designs record it as a gap. The `asr` example uses a Python service written for it. |
| Structured output | `json.parse(body.choices[0].message.content)` | `json.parse` gives an optional value: an answer that is not JSON becomes `null`, silently. |
| A long generation | HTTP node with a long `timeout` | The response is read in one piece: nothing tells a slow model from a stuck one before the timeout. |
| Credentials | `headers: {Authorization: "Bearer ${KEY}"}` | Works. But `forward_headers` defaults to all the caller's headers, so a node that does not set it sends the caller's own credentials and cookies to the model provider. |
| Rate limits | `retry_on` | 429 is not in the default list, and `Retry-After` is not honoured. |
| Cost | — | Token counts are in the response body only. No metric. |

What this costs in practice: the `vqa-blip`, `asr` and `label_replacement` examples each carry a Python service whose only job is to put a model behind an HTTP endpoint of its own shape. With a standard model server and this node, the three need no code.

## Goals and non-goals

Goals:

- **Every operation of the API that is a single request and response**, with chat completion, embeddings and speech recognition first.
- **Multimodal input without manual encoding.** The typed parts of the [transformation design](transformation-design.md) (image, audio, list) go into a request as what the API expects for them.
- **Any compatible server.** Nothing in the node is specific to one provider; parameters the node does not know are sent as they are, and fields it does not know are returned as they are.
- **One event in, one event out**, so the node works in a graph that replies to its caller, in a `foreach` body and in an ensemble branch.
- **Safe defaults**: nothing of the caller's request is forwarded unless asked; the key never appears in a log, a trace or an error.
- **Checked at start-up**, like every node: unknown settings, missing required fields of the operation, every expression.
- **No new dependency.**

Non-goals:

- **An agent.** The node passes `tools` and returns the model's tool calls; it does not run tools or loop. A graph is a tree without cycles, and a loop belongs in a service.
- **Conversation state.** The messages of a request come from the event. Nothing is remembered between events.
- **Serving the OpenAI API**: a source that implements `GET /v1/models`, paths per operation and streamed replies. Noted under [Risks and open questions](#risks-and-open-questions).
- **Stateful or asynchronous APIs**: Realtime (WebSocket sessions), Batch, Files, Assistants, fine-tuning.
- **Prompt management**: templates in a store, versions, evaluation. Prompts are text in the graph file.
- **Running models in the graph.**

## How similar systems solve it

From their documentation; not verified by running them.

| System | What it offers | What this design takes |
|---|---|---|
| Redpanda Connect | One processor per operation (`openai_chat_completion`, `openai_embeddings`, `openai_transcription`, `openai_speech`, ...), each with its own fields and a mapping for the prompt | The operations as a closed list with a known request and response. Not the one-kind-per-operation split (see [Decisions](#decisions-and-rejected-alternatives)). |
| Roboflow Workflows | Blocks per model family (OpenAI, Claude, Gemini, ...) with task presets (captioning, classification, structured answering); images are passed as typed values | Images as typed values the block encodes. Not the task presets: a preset is a prompt, and prompts belong to the graph. |
| LiteLLM and other gateways | Many providers behind one OpenAI-format endpoint | The reason one protocol is enough: a provider with another API is put behind a gateway, not given a node kind. |

## Design

### 1. Overview

```yaml
- type: "service"
  name: "describe"
  config:
    kind: "openai"
    spec:
      base_url: "http://${VLM_HOST:-localhost}:8000/v1"
      api_key: "${VLM_API_KEY:-}"
      model: "Qwen/Qwen2.5-VL-7B-Instruct"
      params:
        max_tokens: 200
        temperature: 0
      messages:
        - role: "system"
          content: "You describe pictures for a search index, in one sentence."
        - role: "user"
          content:
            - text: "What is in this picture?"
            - expr: 'body'                    # the picture the event carries
      output: "text"
```

For every event the node:

1. **builds the request** of its operation from the spec and the event ([section 4](#4-building-the-request));
2. **calls** `base_url` + the path of the operation, with the node's own key, retries and circuit breaker ([section 7](#7-errors-retries-and-limits));
3. **reads the response** and makes the result the content of the event, or a named part of it ([section 5](#5-reading-the-response)).

The resulting event continues the incoming one: same ID, origin and named parts. Error events from earlier nodes pass through without a call. The node never drops an event.

### 2. Spec

| Key | Type | Meaning | Default |
|---|---|---|---|
| `base_url` | string | Address of the API up to and including the version: `https://api.openai.com/v1`, `http://vllm:8000/v1`, `http://kserve-host/openai/v1`. Required. | — |
| `operation` | string | What is called. See [Operations](#3-operations). | `chat` |
| `path` | string | Path appended to `base_url`, for a server that serves the operation elsewhere. | That of the operation |
| `api_key` | string | Sent as `Authorization: Bearer <key>`. Empty: no such header (a local server). Written as `${VAR}`; see [Security](#8-security). | Empty |
| `model` | string | The model to call. Sets the `model` field of every request. | — |
| `params` | map | Fields of the request, as literal values and under the names the API gives them: `temperature`, `max_tokens`, `response_format`, `tools`, `voice`, `dimensions`, ... Sent as they are; the node does not check them. | — |
| `param_exprs` | map of string | Fields of the request computed from the event: a field name and an [expression](../README.md#expressions). `input: 'body.texts'`, `file: 'parts.audio'`. | — |
| `messages` | list | The `messages` of a chat request, written as text and expressions. `chat` only. See [Messages](#messages). | — |
| `input_expr` | string | Expression giving the whole request, as a map: the request of a caller passed on (`'body'`), or one built entirely in the expression. | — |
| `image_detail` | string | `auto`, `low` or `high`: the `detail` of the image parts the node builds. | Not sent |
| `max_media_items` | int | Largest number of images and audio items in one request. More is an error of the event (422). | 16 |
| `stream` | bool | Ask the service to stream its answer, and assemble it. `chat` and `completion` only. See [Streaming](#6-streaming). | `false` |
| `output` | string | What the result is: `response`, `text` or `json`. See [Reading the response](#5-reading-the-response). | `response` |
| `output_expr` | string | Expression over the result that produces the content of the resulting event. | — |
| `output_part` | string | Store the result as the named part of this name and leave the content of the event as it is (as on the `media` node). | Result becomes the content |
| `headers` | map of string | Additional headers of every request (`OpenAI-Organization`, the `api-key` of an Azure deployment). | — |
| `query` | map of string | Query parameters of every request (`api-version`). | — |
| `forward_headers` | list of string | Headers of the original request passed to the service. **Not specified: none**, unlike the HTTP node. | None |
| `num_instances` | int | Concurrent calls. | 1 |
| `timeout` | int | Seconds allowed for one attempt. | 60 |
| `max_retries`, `retry_on`, `retry_backoff_ms` | | As on the HTTP node. `retry_on` defaults to `[429, 500, 502, 503, 504]`. | 0 retries, 100 ms |
| `circuit_breaker` | | As on the HTTP node. | — |

The spec is validated strictly, as every spec is. On top of that the node refuses at start-up:

- a field given in more than one place (`model` and `params.model`; a name in both `params` and `param_exprs`; `messages` and `param_exprs.messages`);
- an operation whose required fields ([section 3](#3-operations)) are given nowhere, unless `input_expr` is set, in which case they are only known with the event;
- `messages`, `stream`, `output: text` or `output: json` on an operation that has none;
- `stream` or `stream_options` in `params` (the node decides how it reads the response);
- an `api_key` that still holds `${...}`: the variable was not set, and the placeholder would be sent as the key.

Every setting can be changed with a [runtime parameter](../README.md#runtime-parameters): `describe.base_url=http://localhost:11434/v1 describe.model=moondream` points the same graph at another server.

### 3. Operations

| `operation` | Path | Request | Required fields | Response | `output: text` is | Phase |
|---|---|---|---|---|---|---|
| `chat` | `/chat/completions` | JSON | `model`, `messages` | JSON | `choices[0].message.content` | 1 |
| `embeddings` | `/embeddings` | JSON | `model`, `input` | JSON | — | 1 |
| `completion` | `/completions` | JSON | `model`, `prompt` | JSON | `choices[0].text` | 1 |
| `moderation` | `/moderations` | JSON | `input` | JSON | — | 1 |
| `rerank` | `/rerank` | JSON | `model`, `query`, `documents` | JSON | — | 1 |
| `image_generation` | `/images/generations` | JSON | `prompt` | JSON | — | 1 |
| `transcription` | `/audio/transcriptions` | Multipart form | `model`, `file` | JSON, or text when `response_format` is `text`, `srt` or `vtt` | `text`, or the text | 2 |
| `translation` | `/audio/translations` | Multipart form | `model`, `file` | As `transcription` | As `transcription` | 2 |
| `speech` | `/audio/speech` | JSON | `model`, `input`, `voice` | Audio | — | 2 |
| `responses` | `/responses` | JSON | `model`, `input` | JSON | The output text | 4 |

- `rerank` is not an operation of OpenAI. vLLM and KubeAI serve it next to the others, in the form of the Jina and Cohere APIs, and the platform deploys rerankers with them.
- The operations of phase 1 differ only in their path and required fields: they share the code of `chat`.
- An endpoint not in this list (`/tokenize`, `/score`, `/pooling` of vLLM) is called with the HTTP node, as today.
- `responses` has other content part types than `chat` (`input_text`, `input_image`). Chat completion is what every compatible server implements, so it comes first.

### 4. Building the request

The request is a map of fields, built in layers. A later layer replaces a field an earlier one set.

| Layer | From | Use |
|---|---|---|
| 1 | `input_expr`, when set | The request of a caller, or one built in an expression |
| 2 | `params`, for the fields the request does not have yet | Fixed fields; defaults under a caller's request |
| 3 | `param_exprs` | Fields computed from the event |
| 4 | `messages` | The messages of a chat request |
| 5 | `model`, when set | The operator, not the caller, decides which model is called |

Without `input_expr` the request starts empty: the body of the event is used only where an expression names it. This differs from the HTTP node, which sends the body as it is, because the body of an event is rarely a request of this API (it is a picture, an audio buffer, the JSON of the previous service).

Then the typed values in the request are converted ([Typed values](#typed-values-in-a-request)), and the request is encoded as JSON or as a multipart form.

#### Messages

`messages` is a list. An entry is a message, or an expression giving messages:

```yaml
messages:
  - role: "system"
    content: |
      You answer questions about the documents of a public office.
      Answer in the language of the question.
  - expr: 'body.history'                      # the earlier turns: a list of messages
  - role: "user"
    content:
      - text: "Answer from this page only."
      - expr: 'parts.page'                    # an image
      - expr: 'body.question'                 # text
```

- `role` and `content`: a message. `content` is a string, which is literal text, or a list of entries.
- A content entry has `text` (literal text) or `expr` (an expression, converted by the type of its result).
- `expr` in place of `role` and `content`: the expression gives one message (a map) or a list of them, added at that place. This is how a conversation, or a message with fields the entry form does not have (`tool_call_id`, `name`), enters the request.

One rule covers the whole spec: **`text` and `content` strings are literal, `expr` is an expression.** A prompt is never parsed for placeholders, so a prompt may contain braces, quotes and dollar signs. Text that depends on the event is an expression: `expr: '"Question: " + body.question'`.

When every entry of a message gives text, the content is sent as one string, the entries joined by a line break: some models and chat templates accept only a string. Otherwise it is sent as a list of content parts.

#### Typed values in a request

Where the API has a form for a kind of value, the node writes it. This applies to the content of chat messages, wherever the messages come from (`messages`, `param_exprs`, `input_expr`):

| Value in a message's content | Sent as |
|---|---|
| A string | `{"type": "text", "text": ...}` |
| An image: an image part, or bytes that are a JPEG or a PNG | `{"type": "image_url", "image_url": {"url": "data:image/jpeg;base64,..."}}`, with `detail` when `image_detail` is set. A decoded video frame is encoded once, as a JPEG, as for any service. |
| An audio buffer (PCM) | Wrapped in a WAV container: `{"type": "input_audio", "input_audio": {"data": "<base64>", "format": "wav"}}` |
| Bytes that are a WAV or an MP3 file | The same, with their format, unchanged |
| A list | Its elements, each converted, in order. The crops of a picture become that many image parts. |
| A map | Sent as it is: a content part written by hand. For what the node has no rule for: a picture by its address (`{"type": "image_url", "image_url": {"url": "https://..."}}`), a part type of one server (`video_url` and `audio_url` on vLLM). |
| Anything else (a number, a tensor, `null`, bytes of another kind) | An error of the event, 422. Write `string(body.count)` for a number. |

In a multipart form (`transcription`, `translation`), by field:

| Value of a field | Sent as |
|---|---|
| An audio buffer | A file part `audio.wav`, wrapped in a WAV container |
| Bytes | A file part named by what they are: `audio.wav`, `audio.mp3`, `audio.flac`, `audio.ogg`, `audio.m4a`, `audio.webm`, recognised from their first bytes, or else from the content type of the event. Servers choose the decoder by the extension. |
| An image | A file part `image.jpg` or `image.png` |
| A string, number or boolean | A text field |
| A list | The field repeated, as `name[]` (`timestamp_granularities[]`) |
| A map | A text field holding its JSON (as implemented; not in the first draft) |

Everywhere else in a request the rule of expressions holds: an image, an audio buffer or bytes inside a JSON value is a base64 string, a tensor its JSON object.

Formats are recognised from the first bytes of the data, as `image(bytes)` does for pictures. Nothing is decoded: the node does not need the samples of an MP3 to send it.

### 5. Reading the response

`output` says what the result of the call is:

| `output` | Result | Content type |
|---|---|---|
| `response` (default) | The response as the service gave it: the JSON document of the operation; for `speech`, the audio; for a transcription asked as `text`, `srt` or `vtt`, the text | That of the response |
| `text` | The text of the answer (the column of [section 3](#3-operations)) | `text/plain` |
| `json` | The JSON in the answer: the whole text when it is JSON, otherwise the first Markdown code fence in it that holds JSON. Models put JSON in a fence, and often add an explanation after it (recorded from `gemma3` asked without `response_format`). An answer without JSON is an error of the event with status 502: the service did not give what was asked. | `application/json` |

`text` and `json` read the first choice. A response without text (the model answered with tool calls only, or the content was filtered) is an error with status 502 naming the `finish_reason`: use `response` for a model that is given tools.

Then, in order:

- **`output_expr`**, when set, is evaluated over the result: `body` is the result (the document, the text, or the parsed JSON), `headers` and `status` are those of the response with the `X-OpenAI-*` headers below, `parts` and `origin` those of the event. Its value is the content of the resulting event.
- **`output_part`**, when set, stores that content as a named part, and the content of the event stays what it was. A caption can be added to a frame that goes on to a sink as a picture.

Typed results:

- The audio of `speech` is bytes with the content type of the response (`audio/mpeg`, `audio/wav`, ...). A graph that replies to its caller returns it as it is.
- A generated picture is base64 in the document; `output_expr: 'image(base64.decode(body.data[0].b64_json))'` makes it the image the event carries, with the functions that exist today.
- Embeddings are lists of numbers in the document: `output_expr: 'body.data.map(d, d.embedding)'` gives one vector per input, in order.

**Headers of the result.** The headers of the response are kept, as on the HTTP node (the provider's request ID and rate-limit headers among them). The node adds, when the response has them:

| Header | Content |
|---|---|
| `X-OpenAI-Model` | `model` of the response: the model that answered |
| `X-OpenAI-Finish-Reason` | `finish_reason` of the first choice: `stop`, `length`, `tool_calls`, `content_filter` |
| `X-OpenAI-Input-Tokens`, `X-OpenAI-Output-Tokens` | `usage.prompt_tokens` (or `input_tokens`) and `usage.completion_tokens` (or `output_tokens`) |

They are what remains of the document when `output` is `text` or `json`. An answer cut at `max_tokens` is not an error: a `switch` after the node can test `headers["x-openai-finish-reason"] == "length"`.

### 6. Streaming

The API streams an answer as server-sent events when the request has `stream: true`. Three uses, of which the first is in scope:

| Use | In this design |
|---|---|
| **Assemble the stream into one result** (`stream: true` on the node) | Phase 3 |
| Emit an event per piece of the answer (live captions to a WebSocket sink) | By demand |
| Pass the stream on to the caller of the graph | Not in this design: needs a source that replies with a stream |

With `stream: true` the node sends `"stream": true` and `"stream_options": {"include_usage": true}`, reads the events, and builds the document a response without streaming would have been (content and tool calls concatenated per choice, `finish_reason`, `usage`). Everything after that, from `output` on, is the same. What it changes:

- `timeout` bounds the wait for the next piece of the answer, not the whole answer: a slow model is told from a stuck one. The whole call is still bounded by the deadline of the event.
- The time to the first piece is measured ([Observability](#9-observability)).
- A stream that breaks after its first piece is not retried: the event fails with 502.
- A caller that goes away ends the request to the service at once (tested: the service sees its request end), so a server that stops generating when its client disconnects does not finish an answer nobody reads. Whether a given server stops is not verified here.

**A caller's request that asks for a stream.** With `input_expr: 'body'` the request is the caller's, and an OpenAI client may have set `stream: true`. The graph answers one event with one document, so the caller would get JSON where it expects a stream. Such an event fails with status 400 and a message that says so. The node never changes it into a request without a stream silently.

### 7. Errors, retries and limits

| Situation | Status of the error event |
|---|---|
| The request cannot be built: an expression fails, `input_expr` does not give a map, a value has no form in the request, more than `max_media_items` | 422 |
| The caller's request asks for a stream | 400 |
| The service cannot be reached; no answer in time | 502; 504 |
| The service answers with a status ≥ 400, after the retries | That status, with the body of the service. The API's error object (`{"error": {"message", "type", "code"}}`) is JSON, so the HTTP source returns it to the caller unchanged, as it does today for any service. |
| The circuit is open | 503 |
| The response cannot be read: not the JSON of the operation, a broken stream, no text for `output: text`, not JSON for `output: json` | 502 |
| `output_expr` fails | 422 |

- **Retries** are those of the HTTP node, with 429 in the default list. A `Retry-After` header on a retried response sets the wait before the next attempt, within the existing cap of 10 seconds and the deadline of the event. This is a change to `resilience.Do`, so the HTTP node and the webhook sink gain it too.
- **The circuit breaker** counts as on the HTTP node: unreachable, timed out, or a status ≥ 500. A 429 does not open the circuit: the service is working.
- **Cold starts.** A model scaled to zero (KubeAI) answers its first request after it has loaded, which can take minutes. The `timeout` of the node and the `process_timeout` of the HTTP source must allow for it; the README says so with the node.
- **Size.** A picture is in memory three times while its request is built (bytes, base64, the request). `max_media_items` bounds how many. Reduce pictures to what the model uses with a `media` node (`resize` with `mode: fit`) in front: it lowers the cost in tokens too.
- **Live streams.** Every event is a call that takes from a tenth of a second to many seconds, and on a hosted provider costs money. `frame_interval` on the source, a `drop_oldest` [queue](../README.md#node-queue) on the node and `vad` for audio are the existing means, and the examples use them.

### 8. Security

- **Nothing of the caller is forwarded by default.** `forward_headers` not specified means none. A model provider is the last place the caller's `Authorization` or cookies should go, and the node has a key of its own.
- **The key.** `api_key` is written as `${VAR}` and comes from the environment. It is not logged, not recorded in a span, not part of an error message or of the description `--validate` prints. A redirect is followed only to the same scheme and host as `base_url`: one elsewhere is not followed, and the event fails with 502. Go's client drops `Authorization` on such a redirect, but it would send the other configured headers (an Azure `api-key`) and the body of the request again (found by the [review](openai-service-review.md), F3).
- **Data leaves the cluster** when `base_url` is a hosted provider: prompts, pictures, audio. The graph is where this is decided, and where it can be reduced before the call (the `blur` of the `media` node on faces, as in `video-anonymization`).
- **Bodies in traces.** `TRACE_BODIES=true` records prompts and answers, truncated. The existing warning applies with more weight here.
- **Model output is data.** A graph does not execute what a model returns. Where the output decides a route, ask for a schema (`response_format` with `json_schema`), read it with `output: json`, and test fields with a closed set of values (`body.category == "billing"`). Text that reaches a prompt from outside (a transcript, the text in a picture, a retrieved document) can carry instructions for the model; the node does not and cannot filter it.

### 9. Observability

- **Node metrics**: the existing ones, with `kind="openai"` (events, duration, in flight, circuit breaker).
- **Tokens**: `servicegraph_openai_tokens_total{node, type}`, a counter, `type` being `input` or `output`, from `usage`. No label for the model: with `input_expr` the caller chooses its name, and a label must not have values a caller chooses.
- **First piece of a stream**: `servicegraph_openai_first_token_seconds{node}`, a histogram, with `stream: true`.
- **Tracing**: one span per call, with attributes of the OpenTelemetry conventions for generative AI: `gen_ai.operation.name`, `gen_ai.request.model`, `gen_ai.response.model`, `gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens`. The request carries the trace context, as HTTP nodes do.
- **Logs**: the node logs retries and circuit changes, like the HTTP node. It does not log prompts or answers.

### 10. Supporting transformation functions

What the node needs from the rest of the project, and what a graph needs around it.

**Expression functions** (in `pkg/expr`, each with a declared cost of one unit per 100 bytes read, as parts are charged):

| Function | Result | Why |
|---|---|---|
| `data_url(value)` | `"data:<content type>;base64,<data>"` for an image, for an audio buffer (as a WAV file) and for bytes (their type recognised as in section 4) | A content part written by hand (`audio_url`, `video_url`), and the HTTP node calling a service that takes data URLs. Replaces the recipe of [Current state](#current-state). |
| `data_url(bytes, content_type)` | The same with the content type given | Bytes the node does not recognise |
| `wav(audio)` | The bytes of the WAV file of an audio buffer | Audio inside a JSON request of any service. Today only the `media` node builds a WAV file, as the whole content of the event. |
| `cosine(a, b)` | The cosine similarity of two lists of numbers of the same length, as a double | Comparing embeddings in the graph: the nearest label, a duplicate, a threshold. An error when the lengths differ or a vector is all zeros. |

`cosine` in use, routing a text to the nearest of three descriptions with one embeddings call:

```yaml
- type: "service"
  name: "nearest-topic"
  config:
    kind: "openai"
    spec:
      base_url: "${OPENAI_BASE_URL:-http://localhost:11434/v1}"
      operation: "embeddings"
      model: "all-minilm"
      param_exprs:
        input: '[body.text, "a problem with a payment or an invoice", "a technical fault", "a request for information"]'
      output_expr: |
        cel.bind(v, body.data.map(d, d.embedding),
          {"scores": lists.range(3).map(i, cosine(v[0], v[i + 1]))})
```

**Shared code**, moved, not added:

- The WAV writer of the `media` node's `wav` operation moves to `pkg/streams/payload`, where the node, the `wav` function and the operation use it.
- The recognition of formats from the first bytes (JPEG and PNG exist; WAV, MP3, FLAC, Ogg, MP4 audio and WebM are added) lives there too.
- The multipart encoder is written so that the HTTP node can use it, for the `multipart` item the transformation design left open. That item is not part of this feature.
- `pkg/expr` gains one evaluation mode: a result as Go values in which typed parts are left as parts, instead of being turned into base64. The node needs to see that an element of a list is an image before deciding how to send it.

**Media operations**: none is required. What exists covers the preparation of input: `resize` (`mode: fit`) and `encode` for pictures, `crop` for regions, `resample`, `pcm`, `pad_or_trim` and `vad` for audio. Two additions are listed by demand, with the case that would need each:

| Addition | Case |
|---|---|
| `decode` for a WAV file, giving an audio buffer | An uploaded WAV, or the answer of `speech` asked as `wav`, that must be resampled, cut or checked with `vad` in the graph. Not needed to send a file as it is. Built in phase 4, without a `decode` (see there). |
| Several frames or audio chunks gathered into one event | A request about a stretch of video (frames as a list of images). It needs the window operator as a node type, an open item of the hardening list. |

### 11. Implementation notes

- **Package** `pkg/nodes/openaiclient`, registered as `openai`, in the pattern of `httpclient`: a `Configuration` parsed strictly, a `Factory` owning one HTTP connection pool per node, a worker pool of `num_instances`, `resilience.Do` and `resilience.Breaker`, `metrics.ForNode`, a span per call. The processing of an event is that of the HTTP node with other request building and response reading.
- **No SDK.** `net/http`, `encoding/json` and `mime/multipart` of the standard library. The reader of server-sent events is a few dozen lines.
- **Operations are a table**: name, path, encoding (JSON or multipart), required fields, how the response is read (JSON, text or bytes), where its text is. An operation that fits the table is one row.
- **Documents pass through.** The node reads `choices`, `usage` and `model` from a response and keeps the rest. A field one server adds (`reasoning_content`) reaches `output_expr` untouched.
- **Designer**: the `openai` kind in the node form and in `SPEC_FIELDS` of `web/src/validate.js`, with the start-up rules of section 2. `api_key` is a field that warns when its value is not a `${...}` placeholder.
- **Tests**: against `httptest` servers that check the request they receive (the JSON for every row of the conversion tables, the parts of a multipart form, the headers) and answer with responses recorded from three servers (vLLM, Ollama, the OpenAI API), kept in `testdata`. Streams are replayed from recorded event sequences, including one cut short. No test calls a network. The new kind joins the kind check of `main_test.go`, and the example graphs the validity test of `pkg/app`.

## Examples

Eight scenarios, covering text, images and audio, request/reply and live streams. All are in the repository. The five of phase 1 were run against Ollama ([below](#the-examples-of-phase-1-as-built-and-run)), and two of the three of phase 2 against Speaches and Ollama ([below](#the-examples-of-phase-2-as-built-and-run)), on 17 December 2026. Their graphs are in the files, not repeated here.

The model servers are standard images with small models that run on a CPU, on amd64 and arm64, as the existing examples do:

| Server | Serves | Used for |
|---|---|---|
| Ollama | Chat completion (text and pictures), embeddings | `gemma3` (4B, takes pictures) for chat and vision, `all-minilm` for embeddings. Used for the five examples of phase 1. |
| Speaches | Transcription, translation, speech | `Systran/faster-whisper-small` and `speaches-ai/Kokoro-82M-v1.0-ONNX`. Used for `asr/pipeline_openai.yaml` and `voice-assistant`. |
| llama.cpp server | Chat completion with audio input | Ultravox 0.5 (Llama 3.2 1B). The server of `audio-chat`; not run (see below). Ollama 0.20.4 does not take audio in chat messages. |

The servers and model names of the audio examples are candidates: each example fixes them when it is built and run, and its README records what it was run against.

Every graph takes `base_url`, key and model from environment variables, so the same file runs against the platform's `vllmserve-*` and `kubeai-*` services (after `dhcli port-forward`) or a hosted provider. Each README says which.

| Example | Input | Operations | What it shows | First set |
|---|---|---|---|---|
| `vision-chat` | An uploaded picture; a camera | `chat` with an image | A picture in a message; a question from a query parameter; on a stream, a queue and structured output | Yes |
| `label_replacement/pipeline-vlm.yaml` | An uploaded picture | `chat` per crop | A vision model in place of the classifier service: `crop`, `foreach`, results put back on the detections | Yes |
| `rag` | JSON documents; a question | `embeddings`, `chat` | Two graphs over one vector store: indexing in a batch, and answering from what was retrieved | Yes |
| `asr/pipeline_openai.yaml` | RTSP audio | `transcription` | The multipart upload of an audio buffer; a standard server in place of `whisper_server.py` | Phase 2 |
| `voice-assistant` | An uploaded recording | `transcription`, `chat`, `speech` | Three operations in a sequence; audio in, audio out | Phase 2 |
| `audio-chat` | RTSP audio | `chat` with audio | An audio buffer in a message: a question about what is heard | Phase 2, not run |
| `llm-triage` | JSON text | `chat`, `embeddings` | A schema, `output: json`, a `switch` on the answer; `cosine` as the cheaper router | Yes |
| `llm-gateway` | An OpenAI chat request | `chat` with `input_expr` | A graph between an OpenAI client and a model: a check before, the model imposed, an answer in the API's format either way | Yes |

### The examples of phase 1, as built and run

Run on 17 December 2026 against Ollama 0.20.4 on an Apple M4 Pro (CPU and GPU of the machine, no discrete GPU), with `gemma3` (4B) for chat and vision and `all-minilm` for embeddings. Each README has the commands and the full output.

| Example | Files | Result |
|---|---|---|
| `vision-chat` | [`pipeline.yaml`](../examples/vision-chat/pipeline.yaml), [`pipeline-camera.yaml`](../examples/vision-chat/pipeline-camera.yaml) | A question about `dogs.jpg` answered in 2 to 5 s ("there are **four** dogs"). On the MJPEG stream of the `pipeline` example: 28 answers in 75 s, each in the JSON of the schema with the number of its frame; the queue in front of the model dropped the frames in between, as designed. |
| `rag` | [`ingest.yaml`](../examples/rag/ingest.yaml), [`ask.yaml`](../examples/rag/ask.yaml) | Eight documents indexed in Qdrant 1.20.4 with one embeddings call; three questions answered from the retrieved documents, and "I do not know." for one the documents do not answer. |
| `llm-triage` | [`pipeline.yaml`](../examples/llm-triage/pipeline.yaml), [`pipeline-embeddings.yaml`](../examples/llm-triage/pipeline-embeddings.yaml) | Four messages routed by both graphs as expected; the embeddings graph sends a greeting to the front desk because no category reaches the threshold. |
| `llm-gateway` | [`pipeline.yaml`](../examples/llm-gateway/pipeline.yaml) | Called with the official OpenAI Python client (3.72.0): an allowed question answered with the operator's system message and model; a refusal written by the graph read by the client like any answer; `stream=True` refused with 400; a missing model's 404 and error object passed through. |
| `label_replacement/pipeline-vlm.yaml` | [`pipeline-vlm.yaml`](../examples/label_replacement/pipeline-vlm.yaml) | The example's detector and one `gemma3` call per crop: four objects relabelled in 7.8 s. |

Where the examples differ from the drafts of this design:

- **Models.** `gemma3` in place of `moondream` and `qwen2.5:1.5b`: it was the vision model at hand, it follows a JSON schema, and one model for every example keeps the downloads small.
- **`vision-chat`** reads the stream of the `pipeline` example from go2rtc on port 1985, and uses `output: json` with a schema as drafted.
- **`label_replacement/pipeline-vlm.yaml`** has no `switch`: a picture without detections gives an empty list of crops, and `foreach` answers an empty list with an empty list. It replies to its caller. The prompt allows "not a dog", but the box of the person in `dogs.jpg` also holds a dog, and the model names its breed; the README says so and shows the filter that asks about dogs only.
- **`llm-gateway`** puts the operator's system message in front of the client's messages (`merge(parts.request, {"messages": [...] + parts.request.messages})`), which the draft did not. Its check needed two corrections to work with a 4B model, recorded under [Risks](#risks-and-open-questions).

### The examples of phase 2, as built and run

Run on 17 December 2026 on the same machine, with Speaches (its `latest-cpu` image of that day) serving `Systran/faster-whisper-small` and `speaches-ai/Kokoro-82M-v1.0-ONNX`, and Ollama 0.20.4 with `gemma3`, all on the CPU.

| Example | Files | Result |
|---|---|---|
| `asr/pipeline_openai.yaml` | [`pipeline_openai.yaml`](../examples/asr/pipeline_openai.yaml) | The `telephone` stream (G.711 at 8 kHz), resampled and filtered by the media node as in `pipeline_media.yaml`, each five-second chunk uploaded as a WAV file: nine chunks transcribed in 50 s, the German text of the recording ("Eins, dritten, sich Nord, Wind und Sonne. Wer von ihnen beiden wohl der stärkere wäre?"). |
| `voice-assistant` | [`pipeline.yaml`](../examples/voice-assistant/pipeline.yaml), [`question.wav`](../examples/voice-assistant/question.wav) | The recorded question answered with an MP3 in 5.2 s; the question and the answer as headers. The answer, transcribed back, says the opening hours of the system message. |
| `audio-chat` | [`pipeline.yaml`](../examples/audio-chat/pipeline.yaml) | Not run. Ollama refuses an `input_audio` part ("image: unknown format"). llama.cpp's server with Ultravox was started in a container, but the download of the model failed: the disk of the Docker machine was full (93 GB used, the space taken by other volumes). The README says it was not run. |

Where they differ from the drafts:

- **`voice-assistant`** sets its `X-Question` and `X-Answer` headers in a `transform` node after `speak`, from named parts. The draft had no headers; a first version set them before `speak`, and they were lost: the result of a service node carries the headers of its service, not those of the event it received. This is how every service node behaves; the README of the example says it.
- **`question.wav`** was made with the `speech` operation of Speaches (Kokoro, Apache-2.0), so the recording in the repository has a known licence.
- **`asr/pipeline_openai.yaml`** has a queue of two that drops the oldest in front of the node, as a slow server must not hold the stream back.

## Decisions and rejected alternatives

| Decision | Alternatives considered | Reason |
|---|---|---|
| A node kind for the protocol | **Recipes for the HTTP node**, plus `multipart` on it. | The recipes exist and are what [Current state](#current-state) lists: repeated in every node, wrong in ways no check sees. Multipart, streams, WAV wrapping, the header default, 429 and token counts would each be an option of a node that is otherwise generic. |
| One kind with an `operation` | **One kind per operation** (`openai-chat`, `openai-embeddings`, ...), as Redpanda Connect has. | The operations share the address, the key, retries, the circuit breaker and most of the code. Kinds name protocols in this project (`http`, `websocket`, `openinference`). The cost is a spec whose valid keys depend on `operation`; start-up validation covers it. |
| Fields of the request under the API's own names, passed through (`params`, `param_exprs`) | **Settings of our own** (`temperature`, `max_tokens`, `json_schema` as keys of the spec). | A parameter a provider adds, or one only vLLM has, works without a release. What is lost: a misspelled parameter is found by the server (400), not at start-up. |
| Literal `text` and `expr` entries | **Placeholders in prompts** (`{{ body.question }}`). **Every string an expression.** | Placeholders are a second language, and prompts contain braces. With every string an expression a prompt must be quoted twice, and a long one is unreadable. A YAML block for the text and an expression for the data keeps each in its own syntax. |
| Values converted by their type | **An entry per kind** (`image:`, `audio:`). | The type is known: `body` of a frame is an image. A list of crops, or bytes that are an MP3, need no other key. The part written as a map remains for what the node has no rule for. |
| The standard library | **The official Go SDK.** | Its types are OpenAI's fields. Compatible servers add fields and lack others, and the node passes documents through without modelling them. No dependency, and no release to follow. |
| A stream assembled into one result | **Events per piece** as the only mode; **no streaming at all.** | One event in, one out keeps replies, `foreach` and ensembles working. Assembling still gives the node what a stream offers a client: a timeout on silence and the time to the first piece. |
| `forward_headers` defaults to none | **The default of the HTTP node** (all). | That default is kept on the HTTP node for compatibility. A new node has no graphs to keep working, and its services are the ones least entitled to the caller's credentials. |
| `output: json` in the node | **A strict `json.parse`** as an expression function. | The failure is the service's (502), not the expression's (422), and removing a code fence is knowledge of how models answer, which belongs with the node. |
| Client only | **A source for the OpenAI API too.** | A different feature: paths per operation, `GET /v1/models`, streamed replies from the HTTP source. The gateway example shows how far the HTTP source goes without it. |
| No tool loop | **Run tools in the node** (HTTP calls, other graph nodes, MCP servers). | A loop of unknown length inside one node hides calls, cost and failures from the graph, whose point is to show them. An agent is a service a graph calls. |

## Compatibility

- Graphs do not change. `openai` is a new kind; no existing key changes meaning.
- Three new expression functions (`data_url`, `wav`, `cosine`). An expression cannot have used these names before: unknown functions are refused at start-up.
- `resilience.Do` honours `Retry-After`. For the HTTP node and the webhook sink, the wait before a retry can be longer than the configured back-off when the service asks for it, up to the existing cap of 10 seconds.
- The `kind` label of the node metrics has a new value. Two new metrics.
- No new dependency; no change to the build variants.
- Documents to update with the implementation: the README (the list of service kinds, a section for the node, the functions, the metrics); the [agent-generation design](agent-generation-design.md), whose rule for "a picture to an OpenAI-style chat request" becomes this node and whose multipart gap closes for these endpoints; the phase 5 list of the [transformation design](transformation-design.md), which keeps `multipart` for the HTTP node.

## Risks and open questions

| Item | Risk or question | How it is settled |
|---|---|---|
| "Compatible" is a range | Servers differ in what they accept: audio as `input_audio` or as `audio_url`, `response_format` with a schema or only `json_object`, the names in `usage`. | The node sends what the spec says and adds nothing a server might refuse. The tests replay responses of three servers; two are recorded from Ollama, the others (vLLM, the OpenAI API) written from their documentation and still to be recorded. Each example states the servers it was run against: Ollama only, so far. The map entry is the way out for one server's part type. |
| Answers vary | A model returns text around the JSON, or cuts it at `max_tokens`. `output: json` then fails the event. | 502 with the `finish_reason` in the message. Text around a fenced JSON block is tolerated: `gemma3` asked for JSON without a schema answers with a fence and an explanation after it (recorded in `testdata`). With a schema (`response_format`), every answer of the runs of the examples was JSON. Open: an option to call again on an answer that does not parse; not proposed, as the runs gave no case for it. |
| Audio in chat messages | Few compatible servers take audio in chat messages, and they disagree on the form (`input_audio`, `audio_url`). | Found: Ollama 0.20.4 takes an `input_audio` part for a picture and fails. The node sends `input_audio`, the form of the OpenAI API; a server that takes another is given a map written by hand with `data_url(body)`. `audio-chat` documents llama.cpp's server as the one to use; it remains to be run. |
| A small model as a judge | A schema that puts the decision first makes a small model commit before it has read the message. | Found with `gemma3` in `llm-gateway`: `{"allowed": boolean, "reason": string}` gave `"allowed": true` and a reason saying the request was out of scope; and a system message that described the assistant made the judge answer as the assistant, refusing a legitimate question. Fixed in the example with a field that names the topic before an `allow`/`refuse` decision, and a system message that says the model only decides; the README explains it, and the README of the node gives the rule. Seven test messages were then decided correctly. A judge of 4B parameters is a help, not a guarantee. |
| Cost on a stream | A graph on a camera calls a paid API for every event, for as long as it runs. | Token metrics, the queue and the frame interval. Open: a limit of tokens per minute on the node. It would be the first node to refuse events for a budget; left until asked for. |
| The key in a graph file | A literal `api_key` committed to a repository. Runtime parameters on the command line are visible in the process list. | The documentation and the examples use `${VAR}` only; the designer warns on a literal. The node cannot tell: variables are expanded before the spec is parsed. |
| Serving the API | Users will want the graph itself to be the OpenAI endpoint, with streaming, for chat front ends. | Out of scope. It needs the HTTP source to reply with a stream, and events per piece from this node. Both are in the by-demand phase, to be designed together. |
| The Responses API | OpenAI presents it as the successor of chat completion, with other part types and server-side state. | `responses` is a row of the table, by demand. Compatible servers implement chat completion first; the platform's runtimes document only that. |
| Images of other formats | A WebP or GIF upload is not an image for Service Graph (JPEG and PNG only), so it is not converted. | A part written as a map, with `data_url(body, "image/webp")`. Decoding more formats is an open item of the transformation design. |
| Large audio | A long recording is in memory as PCM, as WAV and as the request. The hosted API refuses files over 25 MB. | The RTSP source bounds its buffer (`audio_max_size`), the HTTP source its request (`max_input_size`). The service's 413 reaches the caller. |
| The name of the kind | `openai` names a company; the node calls any server. | It names the protocol, as `openinference` does, and is what users search for. `openai-compatible` is the wording of the documentation. |

## Roadmap

Each phase is independently releasable and states when it is done. Sizes as in the other designs: S up to two days, M up to a week, L more than a week.

| Phase | Content | Size | Depends on |
|---|---|---|---|
| 1 | The node with the JSON operations: `chat`, `embeddings`, `completion`, `moderation`, `rerank`, `image_generation`. Messages, typed values, outputs. The three functions. | L | — |
| 2 | Multipart and audio results: `transcription`, `translation`, `speech` | M | 1 |
| 3 | Streams assembled into one result | M | 1 |
| 4 | By demand: `responses`, events per piece, a streamed reply from the HTTP source, WAV decoding, embeddings as tensors, a token limit | — | 1 to 3 |

Phase 1 carries the three first-set examples that need no audio endpoint; phase 2 the audio ones. Phases 2 and 3 are independent.

## Tasks

Tick an item when its change is implemented and its tests pass; the status line says what is merged. The checks of the hardening list apply: `go vet ./...` and `HEALTH_PORT=0 go test -race ./...`.

### Phase 1 — The node and the JSON operations

Done when `vision-chat`, `rag` and `label_replacement/pipeline-vlm.yaml` run against their servers in containers with the results recorded here, and the README documents the node.

Implemented on 17 December 2026, not yet merged. The code is in `pkg/nodes/openaiclient`, with changes to `pkg/expr`, `pkg/streams/payload`, `pkg/resilience`, `pkg/metrics` and the media node; the README has an "OpenAI Node" section. `go vet ./...` and `HEALTH_PORT=0 go test -race ./...` pass, and so do the designer's tests (`npm test`). The examples ran against Ollama on this machine; Qdrant, go2rtc and the detector of `label_replacement` ran in containers. Ollama itself ran natively, not in the container of the examples' Compose files, which were not started as a whole.

- [x] Package `pkg/nodes/openaiclient`: configuration with strict parsing and the start-up rules of section 2; the table of operations; factory, worker pool, registration as `openai`; the kind check of `main_test.go`. (M)
- [x] Request building: the layers of section 4; `params`, `param_exprs`, `input_expr`, `model`. The required fields of the operation are also checked with the event: a request without them fails with 422 before the service is called. (S)
- [x] `pkg/expr`: evaluation that leaves typed parts in the result (`Program.EvalValue`). (S)
- [x] `messages`: entries, literal text, expressions, messages from an expression; one string when all is text. (M)
- [x] Typed values in message content: images, audio buffers, WAV and MP3 bytes, lists, maps; `image_detail`; `max_media_items`. (M)
- [x] Format recognition (`payload.SniffMedia`, `payload.AudioFormat`) and the WAV writer (`payload.WAV`) in `pkg/streams/payload`; the `wav` operation of the `media` node uses it. (S)
- [x] Call: key, `headers`, `query`, `forward_headers` (none by default), retries with 429, circuit breaker, deadline of the event. (S)
- [x] `resilience.Do`: `Retry-After`, with tests; the HTTP node and webhook sink tests pass unchanged. (S)
- [x] Response: `output` (`response`, `text`, `json`), `output_expr`, `output_part`, the `X-OpenAI-*` headers, the statuses of section 7. (M)
- [x] Metrics (`kind="openai"`, `servicegraph_openai_tokens_total`) and the span with its `gen_ai.*` attributes; the key absent from logs and errors, with a test. (S)
- [x] Functions `data_url`, `wav`, `cosine`, with costs and table-driven tests. (S)
- [x] Tests against `httptest` servers, and through a running graph (`pkg/app/openai_test.go`: a vision model per crop in a `foreach`; an error object reaching the caller). (M)
- [ ] Responses recorded from vLLM and the OpenAI API in `testdata`: those of Ollama are recorded, the others written from the documentation. (S)
- [x] Designer: the kind, its form, its validation as at start-up, the warning on a literal key; a Go test keeps its list of settings and operations equal to the node's. (M)
- [x] README: "OpenAI Node" section, the functions, the metric, `Retry-After` on the HTTP node; the example index. (M)
- [x] Examples `vision-chat` (request and camera), `rag`, `label_replacement/pipeline-vlm.yaml`, `llm-triage`, `llm-gateway`, each with a README with the results of its run, a Compose file (but `pipeline-vlm.yaml`, which uses that of its example), and its graphs in the validity test. (L)
- [ ] The examples against a vLLM server and a hosted provider. (S)

Where the implementation differs from the design:

- `stream` is not a setting until phase 3: strict decoding refuses it as unknown, rather than accepting a setting that does nothing.
- `output: json` takes the first fenced JSON block of an answer that has text around it, not only a fence around the whole answer (section 5).
- `output_expr` sees the `X-OpenAI-*` headers, which the design did not say.
- A call abandoned because the caller went away is reported with 499, as expressions report it, where the HTTP node reports 502.
- The span records `gen_ai.response.finish_reasons` as well.

Found while implementing:

- A YAML key `n` (the number of choices of a chat request) is read as the boolean `false` by the YAML 1.1 reader of the graph (`sigs.k8s.io/yaml`), as are `y`, `yes`, `no`, `on` and `off`. `params: {n: 2}` therefore sends `{"false": 2}`. Write it quoted: `params: {"n": 2}`. This affects every map of a graph; it is noted here because `n` is a parameter of this API.

### Phase 2 — Audio

Done when `asr/pipeline_openai.yaml` transcribes the `telephone` stream of the example as `pipeline_media.yaml` does, and `voice-assistant` answers a recorded question with audio.

Implemented on 17 December 2026, not yet merged; both examples of the criterion ran (see [Examples](#the-examples-of-phase-2-as-built-and-run)). `go vet ./...`, the full suite with the race detector and the designer's tests pass; in one run of the suite two timing tests of `pkg/streams/flow` (sliding window, throttler), which this work does not touch, failed while Speaches and go2rtc were loading the machine, and passed in three runs after.

- [x] Multipart encoding (`util.EncodeMultipartForm`): file parts for audio buffers, bytes and images, text fields, repeated fields, maps as JSON text; usable outside the node. (M)
- [x] `transcription` and `translation`: JSON and text responses, `output: text`. (S)
- [x] `speech`: the audio as the result, with its content type; an answer that is not audio is a 502. (S)
- [x] Examples `asr/pipeline_openai.yaml` and `voice-assistant`, run. (M)
- [ ] Example `audio-chat`: written (graph, Compose file with llama.cpp and Ultravox, README), not run; the server for audio in chat is not confirmed. (S)
- [x] Responses of Speaches recorded in `testdata` (a transcription; the content types of its text and speech answers). (S)
- [x] README: the audio operations, uploads, speech results; the note on timeouts was added in phase 1. (S)
- [x] Designer: the three operations; `output: json` only for the operations whose text a model writes. (S)

Where the implementation differs from the design:

- `output: json` is refused at start-up for `transcription` and `translation`, as their text is not written by a model; the design allowed `json` wherever `text` was.
- A map in a form is sent as a text field holding its JSON; the design did not say.
- Speaches names MP3 `audio/mp3`, not `audio/mpeg`: the node keeps the content type of the answer as it is.

### Phase 3 — Streams

Done when a stream recorded from each of the three servers is assembled into the document the same server gives without streaming, and a stream cut short fails its event with 502.

Implemented on 17 December 2026, not yet merged. The criterion is met for Ollama only: its streams are recorded, those of vLLM and the OpenAI API are written from their documentation (`testdata/README.md` says which). `go vet ./...`, the full suite with the race detector and the designer's tests pass.

- [x] Reader of server-sent events (`readEvents`): data lines joined, comments and other fields ignored, `[DONE]` as the end. Assembly (`assembler`) of the content, reasoning text and other text a server streams in the delta, tool calls (id, type and name once, arguments in pieces), `finish_reason`, vLLM's `stop_reason`, logprobs and `usage`. (M)
- [x] `timeout` as the wait for the response and then for the next piece; cancellation; no retry once the stream began (`resilience.DoStream`: the retries of `Do`, returning the response unread). (S)
- [x] `servicegraph_openai_first_token_seconds`, and an event on the span. (S)
- [x] A caller's request that asks for a stream still fails with 400 when the node itself streams. (S)
- [x] Tests: the four streams of `testdata` against their documents; a stream of two seconds under a timeout of one; a silence longer than the timeout (504); a stream without `[DONE]`, a connection closed in an event, a piece that is not JSON, an error in the stream (502, one call only); a retry before the stream; a server that does not stream; a caller that goes away (the service sees the request end). (M)
- [x] Designer: the setting, for `chat` and `completion`. README: "Streamed answers". (S)
- [ ] Streams recorded from vLLM and the OpenAI API, in place of the written ones. (S)

Run against Ollama 0.20.4 (`gemma3`), through the `vision-chat` graph with `describe.stream=true`: an answer of 117 tokens in 3.9 s, the first piece after 2.3 s, the usage reported through `include_usage`. The recorded chat stream (temperature 0, seed 7) assembles into the same text, finish reason and usage as the same request without a stream.

Where the implementation differs from the design:

- **No retry once the stream began**, rather than after its first piece: once the service has answered with a stream, a failure is not retried, even before any piece of the answer has come. Retrying a stream that began could repeat the cost of the prompt for nothing the caller sees.
- **A service that answers without a stream** (a server that ignores the request for one) is read as a document, rather than refused.
- **Ollama repeats a usage of zeros in every chunk of a completion**, and gives the real one in the last; the last usage of a stream is kept.
- The first piece is marked by an event on the span; the design asked for the metric only.

### Phase 4 — By demand

Four items implemented on 17 December 2026, not yet merged. `go vet ./...`, the full suite with the race detector and the designer's tests pass.

- [x] `responses`, with its content part types. The messages are sent as `input`; their parts are `input_text`, `input_image` (the data URL in `image_url`) and `input_audio` (a data URL in `audio_url`, any audio file the node recognises). Its text is that of the `output_text` parts of the `message` items; its finish reason the reason of `incomplete_details`, or else `status`. Not streamed: the events of a streamed Responses answer have another form than those of chat completion.
- [ ] Events per piece of a streamed answer, with the restrictions of the WebSocket node (not in a `foreach`, joined by arrival order in an ensemble).
- [ ] A streamed reply from the HTTP source, and with it a graph served as an OpenAI-compatible endpoint.
- [x] WAV files in the `media` node: the audio operations read a WAV file into an audio buffer (`payload.DecodeWAV`: integer PCM of 8 to 32 bits, 32-bit floats, plain or extensible, other chunks skipped, a data size left unknown by a streaming writer). An `audio(bytes)` expression function does the same for expressions.
- [x] Embeddings as a tensor part: `output: tensor`, an `FP32` tensor `[inputs, dimensions]` named `tensor_name` (default `embeddings`), asked as `encoding_format: base64` unless the request sets another; lists of numbers are read too.
- [x] A limit of tokens per minute on the node: `max_tokens_per_minute`, over the usage the service reported in the last minute; an event refused while it is reached gets 429 and `Retry-After`; `servicegraph_openai_limited_total`.
- [ ] Calling again on an answer that is not the JSON asked for.
- [ ] Image edits (multipart with an image and a mask).

The content part types of the Responses API come from its reference, read on 17 December 2026 (developers.openai.com, "Create a model response"). It says that an `input_audio` part takes "exactly one of `audio_url` (a base64 data URL) or `file_id`"; the node sends `audio_url` and no other field. The part was not sent to a server that takes audio: Ollama, the one at hand, takes `input_text` and `input_image` (run below), and has no audio model.

Run against Ollama 0.20.4 on 17 December 2026:

- **Responses**, through the `vision-chat` graph with `describe.operation=responses`: the picture sent as an `input_image` part, the answer read from its `output_text` ("there are **four** dogs"). Ollama reported an answer cut at `max_output_tokens` as `completed`, without `incomplete_details` (recorded in `testdata`); the OpenAI API documents `incomplete` with the reason `max_output_tokens`, which the node reports (written, not recorded).
- **Token limit**, the same graph with `describe.max_tokens_per_minute=600`: two answers used 640 tokens; the third request was refused with 429 and `Retry-After: 60`, which the HTTP source returned to the caller, and counted in `servicegraph_openai_limited_total`.
- **Embeddings as a tensor**, with `all-minilm`: three texts gave an `FP32` tensor `[3, 384]` named `input__0`. Ollama's base64 vectors decode to the floats of the same request without base64. The tensor was not sent on to an Open Inference model: none was at hand.
- **WAV**: `examples/voice-assistant/question.wav` (24 kHz) posted to a graph with a media node `resample: {rate: 16000}` and no decoding step: 3.93 s of audio at 16 kHz, as `audio(body)` read it before.

Where the implementation differs from the design:

- **No `decode` operation for WAV.** The audio operations take a WAV file as audio, as the image operations take the bytes of a JPEG as an image: a `decode` before them would add nothing. `decode` stays an image operation; an `audio(bytes)` function, not in the design, gives the audio buffer of a WAV file to expressions.
- **`tensor_name`** is a new setting: a tensor has a name, and the model input it goes to decides it.
- **The token limit refuses**, and does not wait for the budget: a wait would hold workers and run into the deadline of the event.

### Review of 17 December 2026

The [review](openai-service-review.md) of the four phases found three defects, a gap in the tests, corrections to the documents and seven minor points. Done on 17 December 2026, not yet merged; `go vet ./...`, the full suite with the race detector and the designer's tests pass.

- [x] **F1.** `DecodeWAV` checks the format before it computes the size of a frame: a WAV file that says 0 (or 12) bits per sample is refused (422 in a media node), not a division by zero recovered as a 500.
- [x] **F2.** In a Responses request, the text of an `assistant` message is `output_text`; the other roles keep `input_text`. Tested with a user, assistant, user conversation.
- [x] **F3.** Both clients of the node follow a redirect only to the same scheme and host; a redirect elsewhere is not followed (the configured headers and the body do not go there) and fails the event with 502. Tested with and without `stream`, and with a redirect on the same host, which is followed.
- [x] **F4.** One table-driven test per conversion table of section 4, every row (`TestMessageContentTable`, for chat and the Responses API; `TestFormFieldTable`), as the JSON or the multipart parts the server receives. `contentParts` is now covered at 94 %, `formValue` at 92 %, `formParts` and `fileOf` fully.
- [x] **F5.** The README's `output` table is one table again; `messages` is for `chat` and `responses`.
- [x] **F6.** The tick rule says "implemented"; the agent-generation design says the multipart gap is closed for the OpenAI endpoints. The link to `agent-generation-design.md` resolves once that document is committed: it is untracked, and was not committed with this work.
- [x] **N1.** Kept: `output: json` accepts any JSON value; the README says so, and that a schema in `response_format` is the way to ask for an object.
- [x] **N2.** Error texts are cut at a character boundary.
- [x] **N3.** A list as `file` fails the event (422) before the call, instead of being sent as `file[]`.
- [x] **N4.** The refusal of the token limit is in the error format of the API (`type` and `code` `rate_limit_exceeded`).
- [x] **N5.** A key shorter than 8 characters is not looked for in error texts.
- [x] **N6.** Kept: refused events are counted only in `servicegraph_openai_limited_total`; the README's metrics table says so.
- [x] **N7.** `llm-gateway` refuses a request for a stream before the check: a first `switch` sends it to an OpenAI node that refuses it without calling its service. Run against Ollama: 400 in 24 ms, no call of the check; allowed and refused requests as before.

The second pass of the review (at `0233819`) made four remarks, R1 to R4, also done on 17 December 2026:

- [x] **R1.** A 3xx that was not followed is said to go to another host only when its `Location` does; a 300, a 304 or a redirect without `Location` is "a redirect that was not followed", with its status. Tested.
- [x] **R2.** The README says that a 301, 302 or 303 on the same host is followed by a GET without a body, whose 404 or 405 is what the graph then sees.
- [x] **R3.** A picture or audio in an `assistant` message of a Responses request fails the event (422) before the call. Tested; a chat request is not affected.
- [x] **R4.** The node reads the text `"true"` (any case) in a caller's `stream` as a request for a stream, and `llm-gateway`'s `refuse-stream` branch matches it too. Run against Ollama: `true`, `"true"` and `" TRUE "` refused at once without a model call; `false` and `null` answered; `"no"` passed to the model server, which refused it.

What remains of the "done when" criteria is listed in the review's [Open criteria](openai-service-review.md#open-criteria): recordings from vLLM and the OpenAI API, runs against vLLM and a hosted provider, the `audio-chat` run, and the examples' Compose files started as a whole.

## References

- OpenAI API reference: [chat completions](https://platform.openai.com/docs/api-reference/chat), [embeddings](https://platform.openai.com/docs/api-reference/embeddings), [audio](https://platform.openai.com/docs/api-reference/audio), [images](https://platform.openai.com/docs/api-reference/images), [responses](https://platform.openai.com/docs/api-reference/responses)
- vLLM: [OpenAI-compatible server](https://docs.vllm.ai/en/latest/serving/openai_compatible_server.html), [multimodal inputs](https://docs.vllm.ai/en/latest/features/multimodal_inputs.html)
- DigitalHub runtimes that serve this API: `vllmserve-text`, `vllmserve-speech`, `vllmserve-pooling`, `kubeai-text`, `kubeai-speech` (knowledge base of DigitalHub 0.16, read 17 December 2026)
- OpenTelemetry: [semantic conventions for generative AI](https://opentelemetry.io/docs/specs/semconv/gen-ai/)
- [Data transformation in the service graph: design](transformation-design.md): typed parts, expressions, the `media` and `foreach` nodes
- [Generating service graphs with a coding agent: design](agent-generation-design.md): the multipart gap and the chat recipe this node replaces
- [README](../README.md): [HTTP Service](../README.md#http-service), [Expressions](../README.md#expressions), [Images, audio and tensors](../README.md#images-audio-and-tensors), [Error handling](../README.md#error-handling)
