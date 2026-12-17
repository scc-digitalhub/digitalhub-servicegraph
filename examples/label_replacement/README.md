<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Label Replacement Example

This example shows how to combine a generic object detector with a more specific classifier and keep the result attached to the original object locations.

It demonstrates the scenario where the detector finds high-level objects such as `dog`, while the classifier predicts more specific labels such as dog breeds. Instead of returning a detached list of crop classifications, the workflow replaces the original detection labels with the classifier predictions and preserves the original bounding boxes.

The detector loads weights from the local file `yolov8n.pt` placed in this directory.

The detector image is configured for CPU-only PyTorch wheels, so Docker should not download CUDA/cuDNN runtime packages. The dog breed classifier downloads its model from Hugging Face on first startup.

## How it works

1. `object-detection` runs object detection on the input image and returns bounding boxes.
2. `image-cropper` crops each detected object in memory and forwards the crop payloads for classification.
3. `dog-breed-classifier` predicts a breed for each crop.
4. The classifier replaces the original `dog` labels with breed labels, draws the relabeled boxes onto the original image, and saves one annotated result image.

## Run

1. Start the three services, from this folder:

   ```sh
   cd examples/label_replacement
   docker compose up --build
   ```

   The first build takes a while (the detector and classifier images are about 1.5 GB and 0.8 GB). The classifier downloads its model from Hugging Face when it starts. The services are ready when they answer:

   ```sh
   curl http://localhost:8081/health
   curl http://localhost:8082/health
   curl http://localhost:8083/health
   ```

2. In another terminal, from the repository root, run the pipeline (see [Building Service Graph](../README.md#building-service-graph)):

   ```sh
   ./servicegraph examples/label_replacement/pipeline.yaml
   ```

3. Send the sample image:

   ```sh
   curl -X POST -H "Content-Type: image/jpeg" \
     --data-binary @examples/label_replacement/dogs.jpg http://localhost:8080/
   ```

### Expressions instead of templates

`pipeline-expr.yaml` is the same graph with the templates replaced by [expressions](../../README.md#expressions). Run it in place of `pipeline.yaml` in step 2:

```sh
./servicegraph examples/label_replacement/pipeline-expr.yaml
```

The services receive and return the same data with either file.

### Without the crop service

`pipeline-media.yaml` gives the same result without calling the `image-cropper` service. The graph keeps the picture as a [named part](../../README.md#images-audio-and-tensors) while the detector works on it, cuts the detected objects out itself with a [media node](../../README.md#media-node), and sends the crops to the classifier next to the detections:

```sh
./servicegraph examples/label_replacement/pipeline-media.yaml
```

The detections, their boxes and the breed labels are the same as with `pipeline.yaml`. The classification scores differ in the third decimal: the crops are cut from the picture as the Go JPEG decoder reads it, which differs from Pillow's reading by less than one level out of 255 per pixel value on average. The `image-cropper` container may be left out (`docker compose up object-detection dog-breed-classifier`).

### A vision model instead of the classifier

`pipeline-vlm.yaml` keeps the detector and replaces the breed classifier with a vision model, asked about every detected object in turn: the graph cuts the objects out with a [media node](../../README.md#media-node) and calls the model once per crop in a [foreach node](../../README.md#foreach-node), through the [OpenAI node](../../README.md#openai-node). It replies to its caller, and needs only the detector and an OpenAI-compatible server with a vision model (by default Ollama on this machine with `gemma3`; see [vision-chat](../vision-chat/) for the variables):

```sh
docker compose up -d object-detection
./servicegraph examples/label_replacement/pipeline-vlm.yaml
curl --data-binary @examples/label_replacement/dogs.jpg -H 'Content-Type: image/jpeg' http://localhost:8080/
```

Run on 17 December 2026 (Ollama 0.20.4, `gemma3`, Apple M4 Pro), boxes left out; 7.8 seconds for the four objects:

```json
{"detections": [
  {"label": "person", "score": 0.89, "breed": "Border Collie", "box": {...}},
  {"label": "dog",    "score": 0.72, "breed": "Collie",        "box": {...}},
  {"label": "dog",    "score": 0.55, "breed": "Pomeranian",    "box": {...}},
  {"label": "cow",    "score": 0.53, "breed": "Border Collie", "box": {...}}
]}
```

The prompt allows the model to answer "not a dog", but it does not for the person: the box of the person is large and holds one of the dogs, and the model names that dog. Filter on the detector's `label` before cropping (`boxes: 'body.filter(d, d.label == "dog").map(d, d.box)'`, with the same filter in `keep-detections`) to ask about dogs only.

## What to expect

`curl` prints `ack`: the pipeline has an `output` section, so the request is acknowledged and the result goes to the terminal where Service Graph runs. A second or two later it prints the classifier's response (shortened here):

```
Event Status: 200
Event Body: {
  "status": "success",
  "count": 4,
  "replaced_detections": [
    {"index": 0, "original_label": "person", "label": "collie",            "classification_score": 0.28, "score": 0.89, "box": {...}},
    {"index": 1, "original_label": "dog",    "label": "shetland_sheepdog", "classification_score": 0.98, "score": 0.72, "box": {...}},
    {"index": 2, "original_label": "dog",    "label": "shetland_sheepdog", "classification_score": 0.98, "score": 0.55, "box": {...}},
    {"index": 3, "original_label": "cow",    "label": "border_collie",     "classification_score": 0.92, "score": 0.53, "box": {...}}
  ],
  "results": [...],
  "annotated_image": {"filename": "annotated_20261214_173720_781.jpg", "path": "images/annotated_20261214_173720_781.jpg", "width": 1280, "height": 853}
}
```

- `count`: number of classified detections. In `dogs.jpg` the detector finds four objects: two dogs, a person, and a third dog it labels as a cow.
- `replaced_detections`: the detector's boxes, each with its original label (`original_label`), the breed that replaced it (`label`) and both scores.
- `results`: the classifier's raw output for each crop, with the top 3 breeds.
- `annotated_image`: the original image with the relabelled boxes drawn on it, saved in `examples/label_replacement/images/`.

The classifier only knows dog breeds, so every detection gets a breed, the person included; its low `classification_score` (0.28 against 0.98) shows it. Filtering on that score, or on `original_label`, is left to whoever consumes the result.

## Stop and clean up

Press Ctrl-C in Service Graph's terminal and in the Compose terminal, then, in this folder:

```sh
docker compose down
rm -rf images
```

If port 8081 is taken on your machine, change the mapping of `object-detection` in `docker-compose.yml` (for example `"18081:8081"`) and start Service Graph with `object-detection.url=http://localhost:18081/detect`. If port 8080 is taken, add `input.port=18080`.
