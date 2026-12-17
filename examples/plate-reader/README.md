<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Licence plates read twice

A picture of a street, a gate or a car park goes to a plate detector. Each plate is cut out and read twice at once: by an OCR model, and by a vision model asked for the plate under a JSON schema. A reading is kept when it has the shape of a current Italian or French plate. A plate on a watch list raises an alert. The reply lists every plate with both readings, so a person can check the ones the graph could not settle.

```
picture ──▶ plate detector ──▶ crop plates ──▶ foreach plate: ensemble ─┬─ OCR (RapidOCR) ───┐ keep the reading
                                                                         └─ vision model ─────┘ with the plate's shape
                                                ──▶ switch: on the watch list? ──▶ POST alert
                                                ──▶ {"plates": [{"plate", "read_by", "ocr", "vision", "box", "score"}]}
```

What it shows:

- **A `foreach` over crops with an `ensemble` inside**: every plate is read by two models in parallel, and every reading is matched back to its plate.
- **Two readers that cover for each other**: OCR is exact on clean plates but splits some into pieces; the vision model reads through dirt and odd fonts, but sometimes reads the wrong letter. The merge expression keeps the reading that has the shape of a plate, OCR first.
- **A regular expression in CEL** (`matches`) as the check of a model's output.
- **A watch list from the environment**, tested in a switch, with an alert posted on the way.

Inspired by Roboflow's licence plate tutorials and its OCR and "VLM as classifier" blocks, by Ultralytics' YOLO-OCR solution, and by Savant's `license_plate_recognition` sample.

## Set up

From this folder:

```sh
./setup.sh
docker compose up -d
```

`setup.sh` downloads what is not kept in the repository:

- `models/plate.pt`: [morsetechlab/yolov11-license-plate-detection](https://huggingface.co/morsetechlab/yolov11-license-plate-detection), the nano model (AGPL-3.0, like the other YOLO models of these examples; 5.5 MB), pinned to a revision and checked. It was chosen over an MIT-licensed YOLOv8 model, which found the plates of five of ten candidate pictures, against seven, and with lower scores.
- `pictures/`: five photographs from Wikimedia Commons, all CC0, all but one by the photographer 2538O: [an Iveco Daily in Ostuni](https://commons.wikimedia.org/wiki/File:Iveco_Daily_30-8_in_Ostuni,_Italy_(1).jpg) (Italian plate), [a Hymer camper in Azay-le-Rideau](https://commons.wikimedia.org/wiki/File:Mercedes-Benz_Hymer_S700_in_Azay-le-Rideau,_France_(2).jpg) (French plate of the old format), [an old French tractor plate](https://commons.wikimedia.org/wiki/File:Old_French_tractor_plate_(46521207512).jpg) (by Guillaume Vachey), [a Volkswagen LT28](https://commons.wikimedia.org/wiki/File:Volkswagen_LT28_in_Paimpol,_France.jpg) and [a Volkswagen T2](https://commons.wikimedia.org/wiki/File:Volkswagen_Transporter_T2_in_Paimpol,_France.jpg) in Paimpol (current French plates).

`docker compose up -d` starts:

| Service | Port | What it is |
|---|---|---|
| `plate-detector` | 8082 | The detector of [detections_consensus](../detections_consensus/) with `models/plate.pt` |
| `ocr` | 8088 | [ocr-server](../ocr-server/): PaddleOCR's models run by RapidOCR with ONNX Runtime (Apache-2.0), about 0.4 GB |
| `receiver` | 8095 | The alert receiver of [ppe-compliance](../ppe-compliance/) |

The vision model (`gemma3`) comes from [Ollama](https://ollama.com) on this machine; `docker compose --profile ollama up -d` runs it in a container instead.

## Run

From the repository root:

```sh
./servicegraph examples/plate-reader/pipeline.yaml
curl --data-binary @examples/plate-reader/pictures/t2-paimpol.jpg -H 'Content-Type: image/jpeg' http://localhost:8080/
```

```json
{"plates": [{"plate": "BQ800YJ", "read_by": "vision", "ocr": ["800", "BQ"], "vision": "BQ800YJ",
             "box": {"xmin": 307, "ymin": 761, "xmax": 460, "ymax": 807}, "score": 0.73}]}
```

`BQ800YJ` is on the default watch list, so the receiver gets `{"plates": ["BQ800YJ"]}` (`docker compose logs receiver`, or http://localhost:8095/alerts). Set another list with `WATCHLIST=AL480GC,BT133CC ./servicegraph ...`.

Run on 17 December 2026 on an Apple M4 Pro: the detector and the OCR in Podman 5.8, Ollama 0.20.4 with `gemma3` on the machine.

| Picture | Plate | Read by | OCR | Vision model |
|---|---|---|---|---|
| `iveco-ostuni.jpg` | AL480GC | OCR | AL480GC | AL480**C**C |
| `lt28-paimpol.jpg` | BT133CC | OCR | BT133CC | BT133CC**55** |
| `t2-paimpol.jpg` | BQ800YJ | vision model | 800, BQ (in pieces, YJ missed) | BQ800YJ |
| `hymer-azay.jpg` | none | | 8857VL6, 63 | 8857VL63 |
| `tractor-plate.jpg` | none | | 5953, 58 | 595398 |

Neither reader was right on every plate; together they read the three current plates. The camper's plate (8857 VL 63) and the tractor's are of older French formats, which the pattern does not accept: the reply gives both readings and leaves the plate empty, for a person to look at. A picture took about 2.4 s, most of it the vision model (5.7 s for the first, while the models load).

## How the graph works

1. `keep-image` keeps the picture; `detect` finds the plates (`threshold: 0.4`); `keep-detections` keeps their boxes.
2. `crop`, a media node: one picture per plate, with a margin of 6 pixels (a box is cut to the picture), stored as the part `crops`.
3. `read`, a foreach over the crops, `on_error: partial`. For each crop an ensemble, also `partial`:
   - `ocr`: the lines the OCR read, in upper case without spaces, dashes and dots;
   - `vision`: `gemma3` under a schema `{"plate": string}`, cleaned the same way.
   - The merge: the first OCR line that matches `^[A-Z]{2}[0-9]{3}[A-Z]{2}$`, else the vision model's reading if it matches, else none; `read_by` says which (`both` when they agree).
4. `plates` zips the readings with the boxes; a switch posts an alert for the plates on the watch list; `reply` returns them all.

## Things to try

- **Another country**: change `pattern` in the merge expression of `read-plate` to the shape of that country's plates, written without separators.
- **A camera**: put an MJPEG or RTSP source in front, with a queue that drops the oldest frame, and the output to a webhook: a car park gate.
- **The vision model alone, or OCR alone**: remove a branch of `read-plate`; the table above shows what each misses.

## Ports

8080 (the graph), 8082 (the detector), 8088 (the OCR), 8095 (the receiver), 11434 (Ollama), 8090 (health). If one is taken, change the left-hand side of its mapping in `docker-compose.yml` and start the graph with `detect.url=...`, `ocr.url=...` or `alert.url=...`.

## Clean up

```sh
docker compose down
rm -rf models pictures
```
