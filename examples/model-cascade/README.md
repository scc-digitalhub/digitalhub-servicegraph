<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# KServe InferenceGraph examples as service graphs

[KServe](https://kserve.github.io/website/) chains models with an `InferenceGraph`: nodes of type `Sequence`, `Switch`, `Ensemble` and `Splitter`, whose steps call InferenceServices. This folder writes the examples of KServe's documentation as service graphs. It is a way in for users who have such graphs, and a side-by-side comparison of the two.

- [`pipeline.yaml`](pipeline.yaml): KServe's [image pipeline](https://kserve.github.io/website/docs/model-serving/inferencegraph/image-pipeline). A first model says whether the picture shows a cat or a dog; only for a dog is the picture sent to a second model, which names the breed. For anything else the first answer is the reply.
- [`ensemble.yaml`](ensemble.yaml): KServe's `Ensemble` node. Three models are called in parallel on the same picture, and their answers come back in one object keyed by model name.

```
pipeline.yaml   picture ──▶ keep picture ──▶ cat or dog? ──▶ switch ── dog ──▶ breed classifier (the picture again)
                                                               └─ else ─▶ the first answer

ensemble.yaml   picture ──▶ ensemble ─┬─ cat-dog-classifier ─┐
                                      ├─ dog-breed-classifier ├─▶ {"cat-dog-classifier": ..., "dog-breed-classifier": ..., "detector": ...}
                                      └─ detector ───────────┘
```

## From InferenceGraph to Service Graph

KServe's image pipeline, from its documentation (abridged):

```yaml
apiVersion: serving.kserve.io/v1alpha1
kind: InferenceGraph
metadata:
  name: dog-breed-pipeline
spec:
  nodes:
    root:
      routerType: Sequence
      steps:
        - serviceName: cat-dog-classifier
          name: cat_dog_classifier
        - serviceName: dog-breed-classifier
          name: dog_breed_classifier
          data: $request
          condition: "[@this].#(predictions.0==\"dog\")"
```

The same graph in [`pipeline.yaml`](pipeline.yaml), without its comments:

```yaml
flow:
  type: "sequence"
  nodes:
    - type: "service"
      name: "keep-image"
      config: {kind: "transform", spec: {parts: {image: 'body'}}}
    - type: "service"
      name: "cat-dog-classifier"
      config: {kind: "http", spec: {url: "http://localhost:8084/predict"}}
    - type: "switch"
      nodes:
        - type: "service"
          name: "dog-breed-classifier"
          when: 'body.predictions[0] == "dog"'
          config:
            kind: "http"
            spec: {url: "http://localhost:8083/predict", input_expr: 'parts.image'}
        - type: "service"
          name: "not-a-dog"
          config: {kind: "transform", spec: {expr: 'body'}}
```

| InferenceGraph | Service Graph |
|---|---|
| `Sequence` node | `sequence` node |
| A step's `condition` (GJSON), after which the sequence stops and returns the last answer | A `switch` with a `when` branch (CEL) and a default branch that passes the answer on |
| `data: $response` (the previous step's answer) | The default: each node receives the content the previous one produced |
| A step without `data`, which KServe's documentation says receives the original request; the image pipeline writes `data: $request` for it | The request kept as a [named part](../../README.md#images-audio-and-tensors) at the start, and sent with `input_expr: 'parts.image'`. Mind the difference when translating: in a KServe sequence a step without `data` gets the request, in a service graph it gets the previous answer |
| `Switch` node, conditions on the request | `switch` node; `when` sees the content, the headers, the query parameters and the original request (`origin`) |
| `Ensemble` node, answers keyed by step name | `ensemble` node with `merge_mode: expr`, keys written in the expression ([`ensemble.yaml`](ensemble.yaml)) |
| `Splitter` node, traffic split by weight | Not available. See B14 in [the scenario proposal](../../docs/design/example-scenarios.md#b14-weighted-traffic-splitting-and-sampling) |
| A step that is another node (`nodeName`) | A node nested in another: any node can be a step of a sequence or a branch |
| `serviceName` (an InferenceService) or `serviceUrl` | `http` node with the URL, or `openinference` node for the Open Inference Protocol (V2) over REST or gRPC |
| `routerTimeouts` | `process_timeout` of the HTTP source; `timeout`, retries and a circuit breaker per node |
| Conditions only with the REST protocol | Conditions on any node, whatever protocol it uses |

What the Service Graph adds to such a graph, beyond the table: a failed step that does not fail the whole graph (`on_error: partial` in an ensemble, as in [shadow-model](../shadow-model/)), media operations without a service (resizing or cropping the picture before the second model), and the same graph on a camera stream in place of requests.

## Run

From this folder:

```sh
docker compose up -d
```

It starts three services, ready when `docker compose ps` shows them `healthy` (up to a minute):

| Service | Port | What it is |
|---|---|---|
| `cat-dog-classifier` | 8084 | [`cat_dog_classifier_server.py`](cat_dog_classifier_server.py): an ImageNet classifier (Ultralytics YOLOv8n-cls) whose probabilities for the 118 dog breeds and the 5 cats of ImageNet are added up. Answers `dog`, `cat` or `other` in KServe's form, `{"predictions": [...]}` |
| `dog-breed-classifier` | 8083 | The breed classifier of [label_replacement](../label_replacement/) (a ResNet-50 from Hugging Face) |
| `detector` | 8081 | The detector of [detections_consensus](../detections_consensus/), for `ensemble.yaml` only |

The first and the last run in the detector image of `detections_consensus` (about 1.5 GB); the breed classifier has its own (about 0.8 GB). Both are built the first time.

From the repository root:

```sh
./servicegraph examples/model-cascade/pipeline.yaml
curl --data-binary @examples/label_replacement/dogs.jpg -H 'Content-Type: image/jpeg' http://localhost:8080/
```

For a dog, the reply is the breed classifier's:

```json
{"predictions": ["dog"],
 "breeds": [{"breed": "cardigan", "score": 0.579}, {"breed": "border_collie", "score": 0.269}, {"breed": "collie", "score": 0.046}]}
```

For a cat, or a picture with neither, the reply is the first model's, and the second is not called. Try a cat picture of your own:

```json
{"predictions": ["cat"], "scores": {"cat": 0.9524, "dog": 0.0001}, "imagenet": {"class": "Egyptian_cat", "score": 0.4157}}
{"predictions": ["other"], "scores": {"cat": 0.0002, "dog": 0.0028}, "imagenet": {"class": "neck_brace", "score": 0.1895}}
```

The ensemble:

```sh
./servicegraph examples/model-cascade/ensemble.yaml
curl --data-binary @examples/label_replacement/dogs.jpg -H 'Content-Type: image/jpeg' http://localhost:8080/
```

```json
{
  "cat-dog-classifier": {"predictions": ["dog"], "scores": {"cat": 0, "dog": 0.9978}, "imagenet": {"class": "Shetland_sheepdog", "score": 0.4797}},
  "dog-breed-classifier": [{"breed": "cardigan", "class_id": 27, "score": 0.579}, {"breed": "border_collie", "class_id": 16, "score": 0.269}, {"breed": "collie", "class_id": 33, "score": 0.046}],
  "detector": [{"label": "person", "score": 0.89}, {"label": "dog", "score": 0.72}, {"label": "dog", "score": 0.55}, {"label": "cow", "score": 0.53}, {"label": "dog", "score": 0.43}, {"label": "dog", "score": 0.41}]
}
```

Run on 17 December 2026 on an Apple M4 Pro, with the services in Podman 5.8 (linux/arm64, CPU only). The pipeline answered a dog in 0.50 s (two models) and a cat or a picture without animals in about 0.1 s (one model). The ensemble answered in 0.47 s: the three models run at once, so it takes as long as the slowest. The cat came from [Wikimedia Commons](https://commons.wikimedia.org/wiki/File:Cat03.jpg) and is not in the repository; the "other" picture is the first frame of [ppe-compliance](../ppe-compliance/).

## Calling KServe's own InferenceServices

The services here take the picture as the body of the request. An InferenceService of KServe speaks the V1 or the V2 (Open Inference) protocol:

- **V2**: use an [`openinference` node](../../README.md#openinference-node), with `protocol: rest` or `grpc` and the model's name. A picture becomes a tensor with a `media` node (`resize`, `to_tensor`), with no preprocessing service.
- **V1**: `{"instances": [...]}` JSON. Give the `http` node an `input_expr` that builds it, such as `{"instances": [{"data": parts.image}]}`; a picture inside a map is sent as a base64 string. The fields an instance must have depend on the model's handler: check what its server expects.

## Ports

8080 (the graph), 8081, 8083 and 8084 (the models), 8090 (health). If one is taken, change the left-hand side of the service's `ports:` mapping in `docker-compose.yml` and give the graph the new address by node name (`cat-dog-classifier.url=http://localhost:<port>/predict`, `dog-breed-classifier.url=...`, `detector.url=...`); for 8080, `input.port=18080`.

## Clean up

```sh
docker compose down
```
