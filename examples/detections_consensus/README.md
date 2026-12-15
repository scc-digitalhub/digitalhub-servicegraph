<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Detections Consensus Example

This example runs two object detection model steps and combines their predictions through a vote-based consensus stage.

It demonstrates the scenario where both models detect the same high-level objects (for example `dog`) and a detection is accepted only when multiple models agree.

Both detector services load weights from the local file `yolov8n.pt` placed in this directory.

Detector images are configured for CPU-only PyTorch wheels, so Docker should not download CUDA/cuDNN runtime packages.

## How it works

1. `detector-a` performs object detection on the incoming image.
2. `detector-b` performs object detection on the same image.
3. `detections-consensus` clusters overlapping boxes and accepts only clusters with enough model votes.

Consensus is configurable with:

- `iou_threshold`: minimum IoU to consider two boxes part of the same cluster.
- `vote_threshold`: minimum number of distinct model votes required.
- `same_label_only`: if `true`, only boxes with matching labels can vote together.

## Run

1. Start the three services, from this folder:

   ```sh
   cd examples/detections_consensus
   docker compose up --build
   ```

   The first build takes a while (the two detector images are about 1.5 GB each). The services are ready when they answer:

   ```sh
   curl http://localhost:8091/health
   curl http://localhost:8092/health
   curl http://localhost:8093/health
   ```

2. In another terminal, from the repository root, run the pipeline (see [Building Service Graph](../README.md#building-service-graph)):

   ```sh
   ./servicegraph examples/detections_consensus/pipeline.yaml
   ```

3. Send the sample image:

   ```sh
   curl -X POST -H "Content-Type: image/jpeg" \
     --data-binary @examples/detections_consensus/dogs.jpg http://localhost:8080/
   ```

### Expressions instead of templates

`pipeline-expr.yaml` is the same graph with the templates replaced by [expressions](../../README.md#expressions). Run it in place of `pipeline.yaml` in step 2:

```sh
./servicegraph examples/detections_consensus/pipeline-expr.yaml
```

The services receive and return the same data with either file.

## What to expect

`curl` prints `ack`: the pipeline has an `output` section, so the request is acknowledged and the result goes to the terminal where Service Graph runs. A moment later it prints the consensus service's response (formatted here):

```
Event Status: 200
Event Body: {
  "status": "success",
  "consensus": {"iou_threshold": 0.5, "same_label_only": true, "vote_threshold": 2},
  "input_counts": {"model_a": 4, "model_b": 2},
  "fused_count": 2,
  "fused_detections": [
    {"label": "dog", "votes": 2, "score": 0.72, "box": {"xmin": 267, "ymin": 452, "xmax": 450, "ymax": 810},
     "consensus_models": ["/workspace/yolov8n.pt", "/workspace/yolov8n.pt"]},
    {"label": "dog", "votes": 2, "score": 0.55, "box": {"xmin": 899, "ymin": 475, "xmax": 1255, "ymax": 806}, ...}
  ]
}
```

- `consensus`: the fusion settings in use (from the `params` of the `detections-consensus` node).
- `input_counts`: how many detections each detector produced. Detector A runs with `threshold=0.35`, detector B with `threshold=0.45`, both keeping only dogs (`class_filter=dog`), so A reports more boxes than B.
- `fused_count` and `fused_detections`: the boxes accepted, i.e. found by both detectors (`votes: 2`). The two dogs that only detector A saw are left out.

Each service logs the request it received with its query parameters, for example `POST /detect?class_filter=dog&threshold=0.35` and `POST /fuse?iou_threshold=0.50&same_label_only=true&vote_threshold=2`: the `params` of each node in [`pipeline.yaml`](pipeline.yaml) are sent as query parameters.

In this example both detectors load the same weights and differ only in their threshold, which keeps the example small. To make the vote meaningful, give one of them another model through its `OBJECT_DETECTION_MODEL` variable in `docker-compose.yml`.

## Stop and clean up

Press Ctrl-C in Service Graph's terminal and in the Compose terminal, then, in this folder:

```sh
docker compose down
```

If port 8080 is taken on your machine, start Service Graph with `input.port=18080` and send the request to that port.
