<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Each vehicle in a picture, described

A detector finds the vehicles of a picture. Each one is cut out and described by two models at once:

- [CLIP](../visual-search/) picks its body type and its colour from lists of words, with no classifier trained (zero-shot);
- a vision model names its maker.

The reply describes every vehicle, or, with `?annotate=true`, is the picture with each vehicle labelled ("green camper van (Volkswagen)").

```
picture ──▶ ensemble ─┬─ detector (car, truck, bus, motorcycle) ──────────┐
                      └─ foreach word: tokenizer ─▶ CLIP text half ───────┘ crop ──▶ foreach vehicle: ensemble ─┬─ CLIP picture half: nearest type, colour
                         (the embeddings of the words, once per request)                                       └─ vision model: the maker
```

What it shows:

- **Secondary models per object**: an ensemble inside a foreach, so every vehicle is described by two models in parallel. This is the pattern of DeepStream's `deepstream-test2` (a detector, then make and type classifiers on each vehicle) and Savant's `age_gender_recognition`, with zero-shot CLIP in place of trained classifiers.
- **Work done once per request and used per object**: the words' embeddings are computed while the detector runs, kept as a named part, and read inside the foreach, whose elements carry the parts of the request.
- **Duplicates removed in an expression**: the detector suppresses overlapping boxes only within a class, so a van came back as both a bus and a truck. The detector node's `output_expr` drops a box that a higher-scored box covers with an IoU above 0.7.

## Set up

From this folder:

```sh
./setup.sh
docker compose up -d
```

`setup.sh` runs the setup of [visual-search](../visual-search/), which downloads CLIP into `../visual-search/models` (and that example's pictures), and downloads five CC0 photographs from Wikimedia Commons into `pictures/`: the four vans of [plate-reader](../plate-reader/) and [a blue truck in front of a yellow building](https://commons.wikimedia.org/wiki/File:Blue_truck_and_yellow_building_(Unsplash).jpg) (Unsplash).

`docker compose up -d` starts the detector of [detections_consensus](../detections_consensus/) (port 8081), the [ONNX server](../onnx-server/) with CLIP's two halves (gRPC on 8001), and the CLIP tokenizer of visual-search (port 8089). The vision model (`gemma3`) comes from [Ollama](https://ollama.com) on this machine; `docker compose --profile ollama up -d` runs it in a container instead.

## Run

From the repository root:

```sh
./servicegraph examples/vehicle-attributes/pipeline.yaml
curl --data-binary @examples/vehicle-attributes/pictures/t2-paimpol.jpg -H 'Content-Type: image/jpeg' http://localhost:8080/
```

```json
{"vehicles": [
  {"detected_as": "car",   "score": 0.9,  "colour": "grey",  "type": "car",        "make": "Audi",       "box": {...}},
  {"detected_as": "truck", "score": 0.68, "colour": "green", "type": "camper van", "make": "Volkswagen", "box": {...}}]}
```

```sh
curl --data-binary @examples/vehicle-attributes/pictures/t2-paimpol.jpg -H 'Content-Type: image/jpeg' \
  'http://localhost:8080/?annotate=true' -o labelled.jpg
```

Run on 17 December 2026 on an Apple M4 Pro: the detector, the ONNX server and the tokenizer in Podman 5.8, Ollama 0.20.4 with `gemma3` on the machine, all on the CPU.

| Picture | Vehicle | Described as | Right? |
|---|---|---|---|
| `t2-paimpol.jpg` | The green and white Volkswagen T2 | green camper van, Volkswagen | Yes |
| | A car cut by the edge of the frame | grey car, Audi | Plausibly |
| `hymer-azay.jpg` | The Hymer camper | silver camper van, Mercedes-Benz | Yes: a Hymer S700 is built on a Mercedes chassis |
| | A car cut by the edge of the frame | black car, Tesla | Cannot tell |
| `iveco-ostuni.jpg` | The green Iveco Daily van | green camper van, Iveco | The maker and the colour; it is a van, not a camper |
| `lt28-paimpol.jpg` | The Volkswagen LT28 | beige camper van, Volkswagen | Yes |
| | A white van at the edge | white bus, Nissan | Cannot tell |
| `blue-truck.jpg` | A dark blue Ford pickup | black camper van, Ford | The maker; not the type, and the colour is dark blue |

A picture took 2.3 to 6.6 s, most of it one call to the vision model per vehicle. The vision model read the makers well, from their badges and shapes. CLIP's choices were weaker: "camper van" won for most vans and the pickup, and a dark blue counted as black. That is the 8-bit quantized ViT-B/32, the smallest CLIP, choosing between close words. Fewer, more distinct words ("car", "van", "truck"), a larger CLIP, or asking the vision model for the type as well are the things to try (not tried here); the shape of the graph stays the same.

## How the graph works

1. `vocabulary` keeps the picture, and the words: eight body types and ten colours.
2. `prepare`, an ensemble: `detect` (vehicles, duplicates across classes removed), and `label-embeddings`, a foreach over the sentences "a photo of a <type>" and "a photo of a <colour> vehicle", each through the tokenizer and CLIP's text half.
3. `keep` keeps the vehicles and the 18 embeddings as parts; `crop` cuts out each vehicle (the part `crops`).
4. `describe`, a foreach over the crops, `on_error: partial`; for each, an ensemble, also `partial`:
   - `clip`: CLIP's preprocessing and picture half; its `output_expr` takes the type and the colour whose embeddings are nearest (cosine) to the vehicle's;
   - `maker`: `gemma3` under a schema `{"make": string}`.
5. `result` zips the descriptions with the detections; a switch on `annotate` replies with the JSON or draws the labels on the picture.

## Ports

8080 (the graph), 8081 (the detector), 8000 and 8001 (the model server), 8089 (the tokenizer), 11434 (Ollama), 8090 (health).

## Clean up

```sh
docker compose down
rm -rf pictures
```
