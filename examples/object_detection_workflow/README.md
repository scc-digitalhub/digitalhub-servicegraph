<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Object detection workflow

This example chains three services into one request: an object detector finds the objects in an image, a cropper cuts each object out, and a dog-breed classifier labels every crop.

It shows a `sequence` of HTTP service nodes, with `input_template` and `output_template` reshaping the JSON between steps, and query parameters set per node.

The [label_replacement](../label_replacement/) example uses the same three services and goes one step further: it maps the predictions back onto the original boxes.

## How it works

```
curl (JPEG) ─▶ Service Graph ─▶ object-detection ─▶ image-cropper ─▶ dog-breed-classifier ─▶ stdout
               http source       YOLOv8n            crops each box     ResNet-50, top 3
                                 boxes + image      saves the crops    predictions per crop
```

| Step | Service | Port | What it does |
|------|---------|------|--------------|
| `object-detection` | [`object_detection_server.py`](object_detection_server.py) | 8081 | Runs YOLOv8n ([`yolov8n.pt`](yolov8n.pt)) on the image and returns the boxes with a score of at least 0.5, plus the image in base64. |
| `image-cropper` | [`image_crop_server.py`](image_crop_server.py) | 8082 | Crops every box, saves the crops in `images/` in this folder, and returns them in base64. |
| `dog-breed-classifier` | [`dog_breed_classifier_server.py`](dog_breed_classifier_server.py) | 8083 | Classifies each crop with a ResNet-50 trained on dog breeds and returns the top 3 breeds (`top_k=3`, set as a query parameter in the pipeline). |

The templates in [`pipeline.yaml`](pipeline.yaml) turn the detector's response into the cropper's request (`image_b64` and `boxes`) and keep only the crops for the classifier.

## Run it

1. Start the three services, from this folder:

   ```sh
   cd examples/object_detection_workflow
   docker compose up --build
   ```

   The first build takes a while (PyTorch and Ultralytics; the detector and classifier images are about 1.5 GB and 0.8 GB). The classifier downloads its model from Hugging Face when it starts. The services are ready when all three answer:

   ```sh
   curl http://localhost:8081/health
   curl http://localhost:8082/health
   curl http://localhost:8083/health
   ```

2. In another terminal, from the repository root, run the pipeline (see [Building Service Graph](../README.md#building-service-graph)):

   ```sh
   ./servicegraph examples/object_detection_workflow/pipeline.yaml
   ```

3. Send the sample image:

   ```sh
   curl -X POST -H "Content-Type: image/jpeg" \
     --data-binary @examples/object_detection_workflow/dogs.jpg http://localhost:8080/
   ```

## What to expect

`curl` prints `ack`: the pipeline has an `output` section, so the request is acknowledged and the result goes to the output, which is the terminal where Service Graph runs. A second or two later it prints the classifier's response (shortened here):

```
Event Status: 200
Event Body: {"count": 4, "status": "success", "top_k": 3, "results": [
  {"index": 0, "status": "success",
   "prediction":  {"breed": "collie", "class_id": 33, "score": 0.28},
   "predictions": [{"breed": "collie", ...}, {"breed": "japanese_spaniel", ...}, {"breed": "border_collie", ...}]},
  {"index": 1, "prediction": {"breed": "shetland_sheepdog", "class_id": 99, "score": 0.98}, ...},
  {"index": 2, "prediction": {"breed": "shetland_sheepdog", "class_id": 99, "score": 0.98}, ...},
  {"index": 3, "prediction": {"breed": "border_collie", "class_id": 16, "score": 0.92}, ...}
]}
```

- `count` is the number of crops classified. In `dogs.jpg` the detector finds four objects: two dogs, a person, and a third dog it labels as a cow.
- `results` holds, for each crop, the best breed (`prediction`) and the three best (`predictions`).
- The classifier only knows dog breeds, so it gives a breed to every crop, the person included; the low score (0.28 against 0.98) is the hint. The [label_replacement](../label_replacement/) example shows the predictions next to the detector's labels.

The crops are saved in `examples/object_detection_workflow/images/`, named after the time of the request, the box number and the detector's label, for example `20261214_173803_724_01_dog.jpg`.

## Things to try

- **Change the detection threshold.** The detector reads `threshold` from the query string (default 0.5). Set it for the `object-detection` node without editing the file:

  ```sh
  ./servicegraph examples/object_detection_workflow/pipeline.yaml object-detection.params.threshold=0.8
  ```

- **Ask for more breeds.** `dog-breed-classifier.params.top_k=5`.
- **Get the result in the reply.** Remove the `output` section from `pipeline.yaml`: Service Graph then answers the `curl` request with the classifier's JSON instead of `ack`.

## Stop and clean up

Press Ctrl-C in Service Graph's terminal and in the Compose terminal, then, in this folder:

```sh
docker compose down
rm -rf images
```

## Troubleshooting

- **Port 8081 is already in use.** Change the mapping of `object-detection` in `docker-compose.yml` (for example `"18081:8081"`) and run the pipeline with `object-detection.url=http://localhost:18081/detect`.
- **An error event instead of a result.** Service Graph logs `Error event discarded` with the status and the service's error message; a `502` means a service could not be reached (check `docker compose ps` and the health URLs above).
