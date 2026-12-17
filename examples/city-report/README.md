<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Citizens' reports routed to the right service

A city's app lets people report a pothole, an overflowing bin or graffiti with a short text, a photograph and the position of their phone. Behind the app, the graph:

- classifies the report twice, at once: a vision model from the photograph, a text model from the text, under the same schema;
- when the two agree, writes a service request in the form of [Open311](https://www.open311.org/) (the standard of many cities' 311 systems) and sends it on; when they disagree, sends the report to a person for review;
- before the photograph is stored, blurs the faces and the number plates in it.

The app gets the request's number, where it was sent, and where the photograph is.

```
report ──▶ ensemble ─┬─ photo: vision model ─┐ agree?   ──▶ ensemble ─┬─ faces ──┐ blur ──▶ store ──▶ Open311 request ──▶ switch ── agree ──▶ requests
(text, photo,        └─ text: text model ────┘                         └─ plates ─┘                                          └─ disagree ─▶ review
 position)
```

What it shows:

- **Consensus between two modalities**: two classifications of the same report, compared in an ensemble's merge expression; disagreement is data that routes the report to a person.
- **Privacy before storage**: two detectors at once (faces, plates), their boxes put into one form in the merge (`[x, y, w, h]` to `[x1, y1, x2, y2]`), and one `blur` with all the regions.
- **A JSON upload with a picture inside**: `image(base64.decode(body.image_b64))` makes a picture of it, kept as a named part next to the rest of the report.
- **YAML anchors** for a schema and a policy shared by two nodes (`&schema`, `*policy`).

It combines patterns of [document-intake](../document-intake/) (a model's output checked before it is trusted) and [upload-moderation](../upload-moderation/) (checks on a picture before it is stored), in the domain DigitalHub's users work in.

## Set up

From this folder:

```sh
./setup.sh
docker compose up -d
```

`setup.sh` runs the setup of [plate-reader](../plate-reader/), whose plate detector this example uses, and downloads four photographs from Wikimedia Commons into `pictures/`: [potholes in a road in Bengaluru](https://commons.wikimedia.org/wiki/File:Potholes_in_Bengaluru_road.jpg) (by Mallikarjunasj, CC0), [another pothole](https://commons.wikimedia.org/wiki/File:Otro_bache.jpg) (CC0), [an overflowing bin](https://commons.wikimedia.org/wiki/File:I_was_going_to_pick_up_some_trash,_but_the_goldarn_trash_receptacle_was_already_overflowing,_2014_06_15_(1).jpg) (by booledozer, public domain) and [a wall in Venice](https://commons.wikimedia.org/wiki/File:Venice_graffiti_(Unsplash).jpg) (by Ricardo Gomez Angel, Unsplash, CC0).

`docker compose up -d` starts:

| Service | Port | What it is |
|---|---|---|
| `faces` | 8092 | The face detector of [video-anonymization](../video-anonymization/) (OpenCV's DNN detector when that example's `models/` has its files, run its `setup.sh` once; the Haar cascade otherwise), built the first time (about 1.1 GB) |
| `plate-detector` | 8082 | The plate detector of [plate-reader](../plate-reader/) |
| `store` | 8098 | The store of [upload-moderation](../upload-moderation/), a stand-in for the city's media storage |
| `receiver` | 8095 | The receiver of [ppe-compliance](../ppe-compliance/), a stand-in for the Open311 server and the review queue |

The models (`gemma3` for both classifications) come from [Ollama](https://ollama.com) on this machine; `docker compose --profile ollama up -d` runs it in a container instead.

## Run

From the repository root:

```sh
./servicegraph examples/city-report/pipeline.yaml
examples/city-report/report.sh examples/city-report/pictures/pothole.jpg \
  "There is a deep pothole in via Roma, my scooter nearly fell in it this morning."
```

[`report.sh`](report.sh) sends what the app would: `{"text", "lat", "lon", "image_b64"}`, with a position in Trento by default. The reply:

```json
{"service_request_id": "2e1c0ff6ab91-1", "service_code": "roads", "severity": "high", "needs_review": false,
 "sent_to": "requests", "media_url": "http://localhost:8098/files/2e1c0ff6ab91-1.jpg", "blurred": {"faces": 0, "plates": 0}}
```

The service request, as the Open311 stand-in receives it (http://localhost:8095/alerts):

```json
{"service_code": "roads", "description": "There is a deep pothole in via Roma, my scooter nearly fell in it this morning.",
 "lat": 46.0679, "long": 11.1211, "media_url": "http://localhost:8098/files/2e1c0ff6ab91-1.jpg",
 "attributes": {"severity": "high", "photo_category": "roads", "photo_description": "There is a large pothole in the road.", "needs_review": false}}
```

Run on 17 December 2026 on an Apple M4 Pro: the detectors, the store and the receiver in Podman 5.8, Ollama 0.20.4 with `gemma3` on the machine.

| Photograph | Text | Photo says | Text says | Sent to | Blurred | Time |
|---|---|---|---|---|---|---|
| `pothole.jpg` | a deep pothole in via Roma… | roads | roads, high | requests | | 7.1 s (models loading) |
| `bin.jpg` | the bin in the park… is overflowing | waste | waste, medium | requests | | 3.5 s |
| `graffiti.jpg` | graffiti all over the wall next to the school | graffiti | graffiti, low | requests | 1 face | 3.4 s |
| `pothole-2.jpg` | the street light at the corner… has been off for a week | roads | street_lighting, medium | **review** | | 3.5 s |
| [`t2-paimpol.jpg`](../plate-reader/) of plate-reader | this van has been parked on the pavement… | roads | roads, high | requests | 1 plate | 3.7 s |

The fourth report pairs a photograph of a pothole with a text about a street light: the two classifications disagree, and the report goes to a person instead of the wrong service. The text decides the category of a request (`service_code`); the photograph only confirms it.

What the photographs teach:

- The "face" blurred on the wall in Venice is a portrait on paper pasted there as street art. Blurring it is the right call: the graph cannot know who is in a picture.
- The van's plate is blurred beyond reading. But the two people behind its windscreen were not found by the face detector and stay visible. A face detector for frontal faces in good light misses faces behind glass, in profile or small. For a public service, use a stronger detector, or blur all people (the COCO detector of the other examples finds `person`), before relying on this.
- The vision model's descriptions are loose ("graffiti on public waste bins" for the overflowing bin). Its category was right each time; free text from a model is for people to read, not for routing.

## How the graph works

1. `keep-report` decodes the photograph from the JSON (`image(base64.decode(...))`) and keeps it as the part `image`, the rest of the report as `report`.
2. `classify`, an ensemble with `on_error: partial`: `photo` (resize to at most 768 pixels, then `gemma3` with the photograph) and `read` (`gemma3` with the text), both under the schema `{description, category, severity}` with the same policy text. The merge takes the text's category and severity, and sets `needs_review` when either failed or the categories differ.
3. `find-private`, an ensemble: `faces` and `plates`, both sent the photograph with `input_expr: 'parts.image'`; the merge puts their boxes in one form.
4. `blur` (a media node, Gaussian, sigma 12, on all the regions), `store-photo`, and `request`, which writes the Open311 request.
5. `route`, a switch: `review` when `needs_review`, `open311` otherwise; `reply` answers the app with the request's number, which is the event's ID.

## Ports

8080 (the graph), 8092 (the faces), 8082 (the plates), 8098 (the store), 8095 (the receiver), 11434 (Ollama), 8090 (health).

## Clean up

```sh
docker compose down -v   # -v also deletes the stored photographs
rm -rf pictures
```
