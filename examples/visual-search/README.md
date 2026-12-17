<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Searching pictures with words, and labelling them with any words

[CLIP](https://github.com/openai/CLIP) maps pictures and texts into the same space: a picture and a sentence that describes it get embeddings close to each other. With its two halves on an inference server and a vector store, three graphs give:

- [`ingest.yaml`](ingest.yaml): index a picture (its embedding goes to Qdrant).
- [`search.yaml`](search.yaml): find the indexed pictures nearest to a picture, or to a sentence ("a man with an umbrella").
- [`classify.yaml`](classify.yaml): label a picture with words chosen at the time of the request, with no classifier trained (zero-shot classification).

```
search   picture ──▶ switch ── image/* ──▶ media: 224×224, normalize ──▶ CLIP picture half ──┐
         or text           └─ else ────▶ tokenizer ──▶ CLIP text half ────────────────────────┴─▶ Qdrant: the nearest pictures

classify picture ──▶ ensemble ─┬─ CLIP picture half ──────────────────────────────────┐ cosine with each label,
         + labels              └─ foreach label: "a photo of <label>" ─▶ tokenizer ─▶ ┘ highest first
                                                   CLIP text half
```

What it shows:

- **Two models of one family on an inference server**: CLIP's picture half and text half, ONNX files served over the Open Inference Protocol by the [ONNX server](../onnx-server/) (Triton's server).
- **A switch on the content type**: one endpoint takes a picture or a JSON text.
- **CLIP's preprocessing in a media node**: shorter side to 224, the middle cut out, bicubic, normalized with CLIP's mean and standard deviation.
- **An `INT64` tensor from a JSON list**: the token numbers go to the text half through `input_exprs`.
- **A `foreach` inside an `ensemble`**, and `cosine` in the merge: the labels' embeddings are made in parallel with the picture's, then compared.

Inspired by the MediaPipe image embedder and text embedder samples, Roboflow's CLIP Comparison block and Ultralytics' Similarity Search.

## The tokenizer, and why it is a service

CLIP's text half takes token numbers, not text. Tokenizing (byte-pair encoding with CLIP's vocabulary) cannot be written in an expression. Sending the text to a tokenizer model on the inference server would need a text (`BYTES`) input tensor, which the OpenInference node does not send yet; it is an open item of the hardening list. So [`tokenizer_server.py`](tokenizer_server.py) does it: Hugging Face's `tokenizers` library with the model's own `tokenizer.json`, about 40 lines. Every model that takes text over Open Inference needs the same.

## Set up

From this folder:

```sh
./setup.sh
docker compose up -d
curl -X PUT http://localhost:6333/collections/pictures -H 'Content-Type: application/json' \
  -d '{"vectors": {"size": 512, "distance": "Cosine"}}'
```

`setup.sh` downloads what is not kept in the repository:

- `models/clip-image.onnx`, `models/clip-text.onnx`, `models/tokenizer.json`: OpenAI's CLIP ViT-B/32 (MIT), each half quantized to 8 bits, as converted to ONNX for Transformers.js ([Xenova/clip-vit-base-patch32](https://huggingface.co/Xenova/clip-vit-base-patch32); 89 and 65 MB), pinned to a revision and checked.
- `pictures/`: 22 photographs from Unsplash, CC0, as published on [Wikimedia Commons](https://commons.wikimedia.org/wiki/Category:Unsplash): a computer desk, a boy running in a field, a blue truck and a yellow building, a dance club, plants and books, and others.

`docker compose up -d` starts Qdrant (port 6333), the ONNX server with the two halves of CLIP (models `clip-image` and `clip-text`, gRPC on 8001; built from [`../onnx-server`](../onnx-server/) the first time) and the tokenizer (port 8089).

## Index the pictures

From the repository root:

```sh
./servicegraph examples/visual-search/ingest.yaml
i=0; for f in examples/visual-search/pictures/*.jpg; do i=$((i+1))
  curl -s --data-binary @$f -H 'Content-Type: image/jpeg' "http://localhost:8080/?id=$i&name=$(basename $f .jpg)"; echo
done
```

Each reply is `{"stored": "<name>"}`. The 22 pictures took about a second. Stop the graph (Ctrl-C).

## Search

```sh
./servicegraph examples/visual-search/search.yaml
curl -d '{"text": "a man with an umbrella"}' -H 'Content-Type: application/json' http://localhost:8080/
```

```json
{"pictures": [{"name": "businessman-on-a-rainy-day", "score": 0.239},
              {"name": "boy-running-in-field", "score": 0.238},
              {"name": "bleak-city-street", "score": 0.232}]}
```

A picture works the same way: `curl --data-binary @<picture> -H 'Content-Type: image/jpeg' http://localhost:8080/`, and `?limit=5` asks for more. Run on 17 December 2026 on an Apple M4 Pro, with the services in Podman 5.8 (linux/arm64, CPU only); a search took about 15 ms, the first one 0.27 s.

| Query | First | Second | Third |
|---|---|---|---|
| a person running outdoors | boy-running-in-field | bridge-into-a-green-thicket | blue-letters |
| a vehicle parked in the street | blue-truck-and-yellow-building | businessman-on-a-rainy-day | bleak-city-street |
| a cozy room to read in | bookshelf-and-blue-couch | birthday-banner | brown-apartment-building |
| a man with an umbrella | businessman-on-a-rainy-day | boy-running-in-field | bleak-city-street |
| a DJ playing at a party | dance-club | bokeh-effect | beyond-the-cosmos |
| people dancing at night | bokeh-effect | beyond-the-cosmos | businessman-on-a-rainy-day |
| (picture) [`dogs.jpg`](../label_replacement/dogs.jpg) | boy-running-in-field | bokeh-effect | black-and-white-computer-desk |

The scores are close to one another (0.2 to 0.3 for texts): with CLIP, the order is what counts, not the values. "People dancing at night" missed the dance club, which has a DJ, a crowd and smoke jets. "A DJ playing at a party" found it. With a small, quantized model, the words matter; a larger CLIP, or the full-precision files (`vision_model.onnx`, 352 MB), may do better (not tried here).

## Labels chosen at request time

```sh
./servicegraph examples/visual-search/classify.yaml
curl --data-binary @examples/visual-search/pictures/plants-and-books.jpg -H 'Content-Type: image/jpeg' \
  'http://localhost:8080/?labels=truck,bicycle,dog,building,party,books,plants,beach'
```

```json
[{"label": "plants", "score": 0.25}, {"label": "books", "score": 0.238}, {"label": "bicycle", "score": 0.203}, ...]
```

The blue truck was labelled `truck` first, the dance club `party`, and the plants and books `plants` then `books`, each in under 0.1 s with eight labels, once warm. Each label is the sentence "a photo of <label>", the prompt CLIP's authors used.

## How the graphs work

- **Picture to embedding** (all three graphs): a media node (`resize` with `mode: fill`, which cuts the middle out at 224 × 224, bicubic; `to_tensor` named `pixel_values`, values scaled to 0–1 and normalized), then the OpenInference node to `clip-image`, whose `output_expr` keeps the 512 numbers of `image_embeds`.
- **Text to embedding**: `tokenize` (the tokenizer service, `{"text": ...}` in, the token numbers out), then `clip-text` with `input_exprs` turning the list into the `INT64` tensor `input_ids`, of shape `[1, n]`.
- **`search.yaml`**: a switch picks the branch by `content_type`; `nearest` asks Qdrant for the nearest points (cosine) and returns their names.
- **`classify.yaml`**: an ensemble of the picture branch and a `foreach` over the labels (from the query parameter `labels`); the merge zips the labels with their embeddings, computes `cosine` with the picture's, and sorts.

## Ports

6333 (Qdrant), 8000 and 8001 (the model server), 8089 (the tokenizer), 8080 (the graphs), 8090 (health). [frame-to-frame](../frame-to-frame/), [pose-triton](../pose-triton/) and [sound-alarm](../sound-alarm/) use the model server's ports too: run one at a time.

## Clean up

```sh
docker compose down -v   # -v also deletes the index
rm -rf models pictures
```
