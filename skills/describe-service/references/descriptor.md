# The service descriptor

Read this when writing a descriptor. A descriptor is a YAML file. No tool reads it: keep to its format, in which a key that is not listed does not exist. Its exact fields are in `assets/service.schema.json`.

## Contents

- [Service descriptors](#service-descriptors)
- [An HTTP service](#an-http-service)
- [An Open Inference model](#an-open-inference-model)
- [A model behind the OpenAI API](#a-model-behind-the-openai-api)
- [Examples and samples](#examples-and-samples)

## Service descriptors

One file per service, `services/<name>.service.yaml`, reused by every graph that calls the service. A descriptor is where the facts about a service are written down, with where they came from. **A fact you could not establish is left out and asked for**, never filled in.

| Key | Content |
|---|---|
| `name`, `description` | The name cases refer to, and what the service is. Name a service by what it is (`detector`, `speech`), not by its role in one graph (`step-2`): other graphs reuse the descriptor |
| `protocol` | `http`, `openinference`, `openai` or `websocket`: the kind of node that calls it |
| `endpoint` | Where it is. Hosts and secrets as `${VAR:-default}`, written exactly as a graph will write them: the node that calls the service copies them |
| `request`, `response` | What it takes and returns (not for `openai`) |
| `operations`, `capabilities` | For `openai`: what the server serves and the model can do |
| `notes` | What the fields cannot say, and what was learned by calling the service |
| `status`, `deployment` | `status: planned` for a service that does not run yet, whose descriptor was derived from a model catalog; `deployment` says what it is made of (`task`, `model`, `runtime`, the `catalog` entry, `notes`). See [model-catalog.md](model-catalog.md) |
| `examples` | Answers of the service, as files |

## An HTTP service

```yaml
name: detector
description: Object detector (YOLOv8n, the classes of COCO).
protocol: http
endpoint:
  url: "http://${DETECTOR_HOST:-detector}:8081/detect"
  method: POST
request:
  content_type: image/jpeg
  body: image                     # image | audio | json | text | bytes | none
  params:
    threshold: "Lowest score of a detection, 0 to 1. Default 0.5."
response:
  content_type: application/json
  body: json
  schema:                         # a JSON Schema, when the service publishes one or you derived it from an answer
    type: object
    required: [detections]
    properties:
      detections:
        type: array
        items:
          type: object
          required: [label, score, box]
  notes: >
    box is a map with xmin, ymin, xmax, ymax in pixels of the picture sent.
    No object: an empty list, status 200.
examples:
  - name: four-dogs
    request: ../samples/dogs.jpg
    response: ../samples/detector-four-dogs.json
    recorded: "2026-12-18"
  - name: nothing
    response: ../samples/detector-nothing.json
```

What `notes` of a response must settle, because every mapping after the call depends on it: the format of boxes (corners or width and height; a list or a map), their units (pixels or fractions; of which picture), the order of lists, what an empty result looks like, how an error is reported.

For a JSON request, describe the body with `schema`, and say in `notes` what each field must hold and what the service refuses (an empty list, a picture above some size). Say also what an optional field or parameter changes: which part of the answer depends on it, and any effect the call has besides its answer (a file written, a message sent). A graph sends only what its tasks need, and can only decide that if the descriptor tells. How long an answer takes, when it is more than a second or two, belongs in `notes` too: the timeouts of the graph follow from it.

## An Open Inference model

```yaml
name: breeds
description: Dog breed classifier. One label per picture of the batch.
protocol: openinference
endpoint:
  address: "${BREEDS_ADDRESS:-triton:8001}"
  transport: grpc                 # grpc | rest
  model_name: dog_breeds
request:
  tensors:
    - name: input__0
      datatype: FP32
      shape: [-1, 3, 224, 224]    # -1: any size
      content: image
      preprocessing:              # the parameters of the media node's resize and to_tensor
        width: 224
        height: 224
        resize: stretch           # stretch | fit | fill | letterbox
        layout: NCHW
        order: rgb
        scale: 0.00392156862745098
        mean: [0.485, 0.456, 0.406]
        std: [0.229, 0.224, 0.225]
response:
  tensors:
    - name: label
      datatype: BYTES
      shape: [-1]
      meaning: "The breed, one per picture, in the order of the batch."
```

The names, data types and shapes come from the model's metadata. `preprocessing` and `meaning` come from the model's documentation, its training code, or the user: **ask** when you do not have them. For audio, `preprocessing` has `sample_rate`, `channels` (`mono`), and `seconds` or `samples`.

## A model behind the OpenAI API

The API fixes the requests and the answers, and the `openai` node builds and reads them, so there is no `request` or `response`. What differs between servers and models is which operations are served and what the model can do; no call of the API reports it.

```yaml
name: vlm
description: Vision-language model served by Ollama.
protocol: openai
endpoint:
  base_url: "${VLM_BASE_URL:-http://localhost:11434/v1}"
  api_key: "${VLM_API_KEY:-}"     # empty by default: a local server needs none
  model: gemma3
operations: [chat, responses]     # chat | responses | completion | embeddings | moderation | rerank | image_generation | transcription | translation | speech
capabilities:
  images: true                    # takes pictures in messages
  json_schema: true               # follows a schema given as response_format
  tools: false                    # no function calling for this model on this server
notes: "Whether it takes audio was not tried."
examples:
  - name: damaged-parcel
    response: ../samples/vlm-damaged-parcel.json
    recorded: "2026-12-18"
```

A capability that was not established is **left out**, not set to `false`: absent means "not known". Do not plan a graph on a capability that is absent or `false` (`tools`, a schema, pictures): ask, or with the user's agreement try one call and record it.

## Examples and samples

An example is an answer of the service kept as a file, exactly as the service sent it. The dry run of a graph replays it (`servicegraph --dry-run ... --answer <node>=<file>`): the node that calls the service is answered with the file. By protocol:

| Protocol | The file is |
|---|---|
| `http` | The body of the response: the JSON document, the picture, the audio. Its content type is `response.content_type`, or `content_type` of the example when it differs (a dry run takes it from the content of the file) |
| `openai` | The response of the API as the server sent it: the chat completion, the embeddings or transcription document, the audio of `speech`. Not the text a node takes out of it |
| `openinference` | The JSON document of the answer, as the REST form of the protocol writes it: `{"outputs": [{"name": ..., "datatype": ..., "shape": [...], "data": [...]}]}`, the data flat |

To record the answer of an Open Inference model, call its REST endpoint (`POST /v2/models/<name>/infer`) with the sample as a tensor, or, simpler, run a graph that ends at the `openinference` node, with no `output_expr`: its result is that document. A model with no example cannot be answered for in a dry run. `recorded` is the date it was recorded from the running service; without it the example was written by hand, from the documentation or the source, and is less to be trusted. `status` marks an answer that is an error (`status: 400`): it documents what the service does; a dry run answers with status 200 whatever the file, so such an answer is tried against the real service. Keep the files under `samples/`, next to the inputs of the cases.

The example answers are what a graph's expressions are written from: they are where the field names are. One recorded answer is worth more than any description of it.

Samples and recorded answers may show people (faces, voices) or hold private text. Ask the user before adding them to a repository.
