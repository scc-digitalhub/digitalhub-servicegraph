<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Test data of the dry run

Inputs and recorded answers for three graphs of [`examples/`](../../../examples/). `TestRun_ExampleGraphs` dry-runs the graphs on them: the graphs are the example files themselves, so a change to an example that breaks its result fails the test.

| Folder | Graph | Nodes that call a service | Answers |
|---|---|---|---|
| `label-replacement` | `examples/label_replacement/pipeline-media.yaml` | `object-detection` and `dog-breed-classifier`, over HTTP | Recorded on 18 December 2026 from the services of the example, for `dogs.jpg` and (the detector only) for a picture with nothing in it. The value of `image_b64` in the detector's answers is replaced by a short text. |
| `llm-triage` | `examples/llm-triage/pipeline.yaml` | `classify`: `gemma3` behind the OpenAI API | Chat completions recorded on 18 December 2026 from Ollama 0.40.23, for the request of the node, one per message (`charged-twice.json`, `export-error.json`, `opening-hours.json`). |
| `pose-triton` | `examples/pose-triton/pipeline.yaml` | `pose`: a model over the Open Inference Protocol; `alert`: a receiver over HTTP | The model's answer for `dogs.jpg` (one person), recorded on 18 December 2026 from YOLOv8n-pose exported with Ultralytics 8.4.246 (`nms=True, max_det=300`) and served by `examples/onnx-server`. The receiver's answer is written from its source. |

To make one of the runs by hand, from the repository root:

```sh
./servicegraph --dry-run examples/label_replacement/pipeline-media.yaml \
    --input examples/label_replacement/dogs.jpg \
    --answer object-detection=pkg/dryrun/testdata/label-replacement/detector-four-objects.json \
    --answer dog-breed-classifier=pkg/dryrun/testdata/label-replacement/breeds-four-breeds.json \
    --expect 'body.count == 4'
```

To record an answer again: start the services of the example, send the input, and save what the service returns. For an Open Inference model, run a graph that ends at the model node, with no `output_expr`: its reply is the JSON document of the answer.
