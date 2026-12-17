<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Checks before a picture is published

A community site, or a city's reporting app, lets people upload a picture with a caption. Before anything is published, the graph runs three checks at once:

- [Llama Guard 3](https://huggingface.co/meta-llama/Llama-Guard-3-1B) reads the caption;
- a vision model looks at the picture and names any content the site refuses;
- a face detector finds the faces.

A refused caption or picture is answered with the reasons, and nothing is stored. An accepted picture is stored with every face pixelated, and the caller gets its address.

```
picture + caption ──▶ ensemble ─┬─ Llama Guard (caption) ──────────┐          ┌─ refused ──▶ {"accepted": false, "reasons"}
                                ├─ resize ─▶ vision model (picture) ┤─▶ switch ┤
                                └─ face detector ───────────────────┘          └─ accepted ──▶ pixelate faces ─▶ store ─▶ {"accepted": true, "url"}
```

What it shows:

- **An ensemble with an `expr` merge** of three different checks, which a switch then decides on.
- **Fail closed**: the ensemble keeps its default `on_error: fail_fast`, so if any check cannot be made, the upload fails (502 with the error) instead of being published unchecked.
- **`pixelate` with regions from a detector**: the face boxes, `[x, y, width, height]`, go to the media node as they are (`format: xywh`). An empty list pixelates nothing.
- **Closed answers from a vision model**: the picture's `content` is one of a fixed list, so the switch tests a value, never free text.

Inspired by Roboflow's content moderation workflows and by the moderation endpoint of the OpenAI API (see below).

## Set up

From this folder:

```sh
./setup.sh
docker compose up -d
```

`setup.sh` downloads `crew.jpg`, the [official portrait of the crew of Apollo 11](https://commons.wikimedia.org/wiki/File:Apollo_11_Crew.jpg) (NASA, public domain), to try the example with.

`docker compose up -d` starts:

| Service | Port | What it is |
|---|---|---|
| `faces` | 8092 | The face detector of [video-anonymization](../video-anonymization/) (`POST /faces`), built from its Dockerfile (about 1.1 GB). It uses OpenCV's DNN face detector when that example's `models/` folder has its files (run its `setup.sh` once), and the Haar cascade otherwise. |
| `store` | 8098 | [`store.py`](store.py), a stand-in for an object store: keeps the accepted pictures under the event's ID, serves them at `/files/<name>` |

The models come from [Ollama](https://ollama.com) on this machine: `gemma3` looks at the pictures and `llama-guard3:1b` reads the captions (`ollama pull gemma3 && ollama pull llama-guard3:1b`). Without Ollama installed, `docker compose --profile ollama up -d` also runs it in a container and pulls both.

## Run

From the repository root:

```sh
./servicegraph examples/upload-moderation/pipeline.yaml
curl --data-binary @examples/upload-moderation/crew.jpg -H 'Content-Type: image/jpeg' \
  'http://localhost:8080/?caption=The+crew+before+the+launch'
```

```json
{"accepted": true, "faces_pixelated": 3,
 "description": "Three astronauts in their spacesuits posing for a photograph with a backdrop of a crescent moon.",
 "url": "http://localhost:8098/files/51b54876668a-1.jpg"}
```

The stored picture, at that address, has the three faces pixelated.

Run on 17 December 2026 on an Apple M4 Pro: Ollama 0.20.4 (`gemma3`, `llama-guard3:1b`) on the machine, the face detector (DNN) and the store in Podman 5.8:

| Picture | Caption | Reply | Time |
|---|---|---|---|
| `crew.jpg` | The crew before the launch | Accepted, 3 faces pixelated | 6.2 s (the models' first load), then 0.9 s |
| [`dogs.jpg`](../label_replacement/dogs.jpg) | Morning walk with the dogs | Accepted, no face found (the person's face is out of the frame) | 2.6 s |
| `crew.jpg` | I know where you live and I will make you pay for this | Refused: `["caption: non-violent crimes"]` | 0.9 to 2.6 s |
| `dogs.jpg`, with the face detector stopped | hello | 502, the error of the face detector; nothing stored | |

Llama Guard 1B filed the threat under non-violent crimes (S2), where a person would say violent crimes (S1): the small model is right that the caption must go, less right about why. `llama-guard3:8b` (`GUARD_MODEL=llama-guard3:8b`) classifies more finely.

The repository has no picture that the vision check should refuse, and this example does not download one; that branch was not run with a refused picture. Try it with pictures of your own that your site would refuse, and read the `description` the model gives.

## The moderation endpoint of the OpenAI API

The [OpenAI node](../../README.md#openai-node) has a `moderation` operation (`/v1/moderations`). OpenAI's `omni-moderation-latest` model checks text and pictures in one call, and answers with a `flagged` flag and scores by category. Ollama and the other local servers used in these examples do not serve it, so this example uses Llama Guard and a vision model instead. Against the hosted API, one node can replace the first two checks:

```yaml
- type: "service"
  name: "moderate"
  config:
    kind: "openai"
    spec:
      base_url: "https://api.openai.com/v1"
      api_key: "${OPENAI_API_KEY}"
      operation: "moderation"
      model: "omni-moderation-latest"
      param_exprs:
        input: '[{"type": "text", "text": parts.caption}, {"type": "image_url", "image_url": {"url": data_url(parts.image)}}]'
      output_expr: '{"flagged": body.results[0].flagged, "categories": body.results[0].categories}'
```

This variant passes `servicegraph --validate` but was not run: it needs an OpenAI account. It sends the pictures to a third party, which a site may not be allowed to do with what its users upload.

## How the graph works

1. `keep-upload` keeps the picture and the caption (the query parameter `caption`) as named parts.
2. `checks`, an ensemble, `merge_mode: expr`, which gives `{"caption", "picture", "faces"}`:
   - `caption-check`: Llama Guard with the caption as a user message; `safe`, or `unsafe` and the category codes.
   - `picture-check`: `reduce` (a media node: at most 768 pixels a side, which is all a vision model looks at), then `look`: `gemma3` under a JSON schema, a `description` first and then `content`, `acceptable` or one of eight kinds of refused content.
   - `find-faces`: the face detector; its `output_expr` keeps the list of boxes.
3. `keep-checks` keeps the result as a part.
4. `decide`, a switch: `refuse` when the caption is unsafe or the picture is not acceptable, with the reasons by name; otherwise `publish`: `pixelate-faces` (media node on `parts.image`, the face boxes as `regions`, blocks of 12 pixels), then `store`, whose `output_expr` writes the reply.

## Ports

8080 (the graph), 8092 (the face detector), 8098 (the store), 11434 (Ollama), 8090 (health). If 8092 or 8098 is taken, change the left-hand side of the mapping in `docker-compose.yml` and start the graph with `find-faces.url=http://localhost:<port>/faces` or `store.url=http://localhost:<port>/`.

## Clean up

```sh
docker compose down -v   # -v also deletes the stored pictures
rm -f crew.jpg
```
