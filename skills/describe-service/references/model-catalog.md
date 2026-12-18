# Services that do not exist yet: the model catalog

Read this when the user gives a **task** ("find the people in the frame") or names a **model** ("use Whisper"), and not a running service; and when the user asks which models or services can be used, or asks for a catalog.

## Contents

- [What a catalog is](#what-a-catalog-is)
- [The basic catalog](#the-basic-catalog)
- [Which catalog to use](#which-catalog-to-use)
- [From a task or a model to a service](#from-a-task-or-a-model-to-a-service)
- [Deriving the descriptor](#deriving-the-descriptor)
- [What a planned service allows](#what-a-planned-service-allows)
- [When the service runs](#when-the-service-runs)
- [Giving the user a catalog](#giving-the-user-a-catalog)

## What a catalog is

A model catalog maps **task → model → service**: for each task, the models that do it; for each model, the ways to serve it; for each way, the description of the service that results. It is a YAML file:

```yaml
name: our-models
updated: "2026-12-18"
tasks:
  - id: object-detection                # what a request asks for
    description: Find the objects in a picture, each with a box, a label and a score.
    input: image                        # image | video | audio | json | text
    output: A list of detections (label, score, box).
    models:                             # the one to propose first at the top
      - id: site-detector
        name: Our detector, trained on the site's 12 classes
        source: "store://site/model/model/site-detector"
        license: Proprietary
        notes: Sees hard hats and vests. Not trained on night pictures.
        serving:
          - id: triton
            platform: digitalhub        # local | digitalhub | any
            runtime: triton
            how: Runs in the project "site" as the container function "detector".
            verified: Run in the project "site", 2026-12-10
            service:                    # a service descriptor, without name and examples
              protocol: openinference
              endpoint:
                address: "${DETECTOR_ADDRESS:-detector:8001}"
                transport: grpc
                model_name: site-detector
              request:
                tensors:
                  - name: images
                    datatype: FP32
                    shape: [1, 3, 640, 640]
                    content: image
                    preprocessing: {width: 640, height: 640, resize: letterbox, layout: NCHW, order: rgb, scale: 0.00392156862745098}
```

`verified` says where and when the entry was run. Without it the entry is written from documentation: treat everything in its `service` as to be confirmed. Exact fields: `assets/model-catalog.schema.json`.

## The basic catalog

`assets/model-catalog.yaml` (named `servicegraph-basic`) holds the models the examples of Service Graph were run with, all small enough for a laptop CPU. It is a starting point, not a recommendation of these models over others.

| Task | Model | Served by | Called as |
|---|---|---|---|
| `object-detection` | YOLOv8n | A small service of your own; or an Open Inference server (not run) | `http`; `openinference` |
| `pose-estimation` | YOLOv8n-pose | An Open Inference server (Triton, KServe, `examples/onnx-server`) | `openinference` |
| `image-embedding` | CLIP ViT-B/32 | An Open Inference server | `openinference` |
| `sound-classification` | YAMNet | An Open Inference server | `openinference` |
| `text-recognition` | PaddleOCR models (RapidOCR) | The OCR service of `examples/ocr-server` | `http` |
| `text-generation` | Gemma 3 | Ollama; on DigitalHub `kubeai-text` or `vllmserve-text` (not run) | `openai` |
| `image-understanding` | Gemma 3 | Ollama | `openai` |
| `function-calling` | Qwen2.5 3B | Ollama | `openai` |
| `content-safety` | Llama Guard 3 1B | Ollama | `openai` |
| `text-embedding` | all-MiniLM | Ollama; on DigitalHub `vllmserve-pooling` (not run) | `openai` |
| `reranking` | bge-reranker-v2-m3 | The server of llama.cpp | `openai` |
| `speech-recognition` | Whisper small (faster-whisper) | Speaches; on DigitalHub `kubeai-speech` or `vllmserve-speech` (not run) | `openai` |
| `speech-synthesis` | Kokoro 82M | Speaches | `openai` |

Read the entry in the file before using it: its `notes` say what the model is weak at, and its `service` is what you copy.

## Which catalog to use

1. **A catalog the user points to**: a file, or an address. Save a catalog given as an address next to the brief first, so that what was used is on record. When a graph is being built from a brief, list it there (`catalogs: [model-catalog.yaml]`), so that the brief says where its planned services come from.
2. **The basic catalog**, for what the user's does not have.

For the same task, the user's catalog wins: it describes their models and their platform. Do not take a model from memory when no catalog has the task: say that none has it, and ask for a model or a service.

## From a task or a model to a service

| The user gives | Do |
|---|---|
| A running service (an address) | Describe it from the service itself (step 2 of the skill). If its model is in a catalog, the entry tells what to look for (the preprocessing, the meaning of an output), to confirm, not to copy. |
| A model, and no service | Find the model in the catalogs and choose the way of serving it for the user's platform. Not in any catalog: find the task it does and use that entry as the pattern of what a descriptor of such a service must establish; take the facts from the model's own documentation, and ask for what it does not say. |
| Only a task | Find the task in the catalogs. Propose its models, the first one first, each with what its `notes` say and its licence, and the ways to serve them on the user's platform. The user chooses. Only when nobody can be asked (you work unattended), take the first model and its first way of serving for the platform: that is the catalog's choice, not one from memory. Say in the report that the choice was made this way, and which other models the user could choose. |

The platform is `digitalhub` when the project is a DigitalHub one (`dhcli` is set up, an `AGENTS.md` of the platform is present, the user says so), `local` when the user runs things on their machine. Entries marked `any` apply to both. Ask when it is not clear: the same model is served differently, and at a different address.

One model may serve several tasks of a brief (a vision-language model that describes and classifies): one service, one descriptor.

## Deriving the descriptor

Copy the `service` of the chosen way of serving into `services/<name>.service.yaml`, and add what a template does not have: a name, a description, the status, the deployment, and the facts of the entry that sit above the template.

```yaml
name: pose
description: People and their keypoints (YOLOv8n-pose), on an Open Inference server.
status: planned                         # it does not run yet
deployment:
  task: pose-estimation
  model: Ultralytics YOLOv8n-pose, exported to ONNX with nms=True
  runtime: An Open Inference server (Triton, KServe, examples/onnx-server)
  catalog: "servicegraph-basic:pose-estimation/yolov8n-pose/onnx-openinference"
  notes: To deploy. Confirm the tensors against the model metadata once it runs.
protocol: openinference
endpoint:
  address: "${POSE_ADDRESS:-localhost:8001}"
  transport: grpc
  model_name: pose
request:
  tensors:
    - name: images
      datatype: FP32
      shape: [1, 3, 640, 640]
      content: image
      preprocessing: {width: 640, height: 640, resize: letterbox, pad_color: [114, 114, 114], layout: NCHW, order: rgb, scale: 0.00392156862745098}
response:
  tensors:
    - name: output0
      datatype: FP32
      shape: [1, 300, 57]
      meaning: "Up to 300 people, 57 numbers each: box, score, class, 17 keypoints of (x, y, confidence), in the 640 x 640 picture."
```

- `deployment.catalog` is the entry it came from: `<catalog>:<task>/<model>/<serving>`.
- **Copy the model's `notes` into the descriptor's `notes`**, marked as coming from the entry: what formats it takes, how long it takes, what it is weak at. Whoever writes a graph reads the descriptor, not the catalog, and may not plan on what the descriptor leaves out.
- Put how to deploy it (the `how` of the entry) in `deployment.notes`.
- Keep the `${VAR:-default}` placeholders of the address: the graph will write the same. Give two services different variables unless they are the same server.
- **What the template leaves out stays out.** A capability it does not state, an output it says was not checked: do not complete them. They go into the report as things to confirm.
- A planned service has no recorded example: there is nothing to record yet. An example written by hand, from the template's notes, is allowed and says so by having no `recorded` date.

## What a planned service allows

A graph can be written against it (the `build-service-graph` skill). A planned service has no recorded answer, so a dry run of the graph stops at the node that calls it, unless an answer is written from the descriptor and reported as such.

A graph that calls it cannot be tried, and is not finished, until the service runs and agrees with its descriptor. The report lists every planned service with what to deploy: the model, the runtime, and the `how` of the catalog entry.

Deploying a service is not part of this skill. On DigitalHub the `how` of an entry names the platform skill that does it (`dh-serve-ml-and-llm`, `dh-deploy-container-service`, `dh-author-and-run-python`): use it only when the user asks you to deploy.

## When the service runs

1. Put its address in the descriptor (as a variable with a default) and in the graph, written the same way.
2. Compare the descriptor with the service: the model metadata of an Open Inference server, `GET /v1/models` of an OpenAI-compatible one. Correct the descriptor where they differ; the service is right.
3. With the user's agreement, send it the sample, and keep the answer as a recorded example.
4. Remove `status: planned`. `deployment` may stay, as the record of where the service came from.
5. Read the descriptor against the format once more. A graph that calls the service can now be dry-run with its recorded answer, and tried.

## Giving the user a catalog

When the user asks what can be used for a task, answer from the catalogs: the models of the task, what each is weak at, its licence, and how it is served on their platform. Say which entries were run (`verified`) and which were not.

When the user asks for a catalog, or has models of their own to describe: copy `assets/model-catalog.yaml` into the project as `model-catalog.yaml`, change its `name`, keep the entries they use, and add theirs in the same form. For a model of their own, a `service` template is written like a descriptor, from the same sources and with the same rule: what is not established is left out. Read it against `assets/model-catalog.schema.json`; list it in the brief of a graph that uses it.
