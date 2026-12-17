<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Small objects on a large picture, by tiles

A detector looks at a picture at 640 pixels. On a 4000-pixel photograph of a shelf, a book's spine or a bottle at the back is then a few pixels wide, and the detector misses it. Cutting the picture into overlapping tiles, each seen at the detector's size, finds the small objects; the boxes are then moved back into the picture's coordinates, and an object found in two tiles is kept once. This is SAHI (slicing aided hyper inference), done with the graph's own nodes: a media node cuts, a foreach detects, and expressions do the rest.

```
picture ──▶ grid (CEL) ──▶ media: crop the tiles ──▶ foreach tile: detector ──▶ boxes moved by the tile's offset
                                                                                 ──▶ duplicates in the overlaps removed ──▶ counts by label
```

What it shows:

- **A foreach over tiles**, the tiles cut by one media node from boxes an expression computed.
- **`parts.foreach.index`**: each tile's detections are moved by that tile's offset, read from the grid kept as a named part.
- **Geometry over many objects in CEL**: overlapping boxes merged by intersection over the smaller box, then counted with `group_by`. Comparing every pair of a few hundred objects is over the default cost limit of an expression, so the graph raises it (`expressions.cost_limit`).
- **The same graph without tiles** (`?tiled=false`), to see the difference.

Inspired by Roboflow's Image Slicer and Detections Stitch blocks, retail shelf analytics, and Savant's `meta_merge` sample (two halves of a frame detected apart and merged).

## Set up

From this folder:

```sh
./setup.sh
docker compose up -d
```

`setup.sh` downloads three large CC0 photographs from Wikimedia Commons into `pictures/`: [a bookshelf](https://commons.wikimedia.org/wiki/File:Bookshelf_(Unsplash).jpg) (by kazuend, Unsplash, 3840 × 2560), [the shelves of a bookstore](https://commons.wikimedia.org/wiki/File:Bookstore_shelves.jpg) (1920 × 2560) and [gallons of water on a supermarket shelf](https://commons.wikimedia.org/wiki/File:Rows_of_gallons_of_drinking_water_and_spring_water_on_a_supermarket_shelf_in_Clearwater,_Florida,_US,_on_12_October_2022_(02).jpg) (by Matthew Hoobin, 3840 × 2160).

`docker compose up -d` starts the detector of [detections_consensus](../detections_consensus/) with the COCO model `yolov8n.pt` (port 8081), whose classes include `book` and `bottle`.

## Run

From the repository root:

```sh
./servicegraph examples/shelf-audit/pipeline.yaml
curl --data-binary @examples/shelf-audit/pictures/bookshelf.jpg -H 'Content-Type: image/jpeg' http://localhost:8080/
```

```json
{"mode": "tiled", "tiles": 6, "found": 55, "kept": 48, "counts": {"book": 48}}
```

`found` counts the detections of all tiles, `kept` what is left once the objects found twice in the overlaps are removed. `?tiled=false` detects on the whole picture, `?rows=3&cols=4` changes the grid, and `?annotate=true` returns the picture with the objects outlined.

Run on 17 December 2026 on an Apple M4 Pro, with the detector in Podman 5.8 (linux/arm64, CPU only):

| Picture | Whole picture | Tiles, 2 × 3 | Tiles, 3 × 4 |
|---|---|---|---|
| `bookshelf.jpg` | 0 books (0.5 s) | 48 books, of 55 found (1.0 s) | 163 books, of 186 found (1.6 s) |
| `bookstore.jpg` | 10 books (0.15 s) | 45 books, of 71 found (0.5 s) | |
| `water.jpg` | 22 bottles, 1 refrigerator | 24 bottles, 4 refrigerators, 1 parking meter (0.8 s) | |

On the bookshelf the whole picture gives nothing at all: at 640 pixels the spines are a blur. The tiles find them, and smaller tiles find more. The gallons of water are large enough to be found either way, and the tiles add little but also objects that are not there (a parking meter, and more refrigerators, probably the fittings of the shelves). Tiles help when the objects are small for the detector.

The counts are not an inventory. The annotated picture shows that, even with tiles, most books are missed or grouped: COCO's `book` class was learnt from books lying around in everyday scenes, not from rows of spines. A real shelf audit needs a detector trained on the shelf's products, and the graph does not change.

## How the graph works

1. `plan` keeps the picture, and the grid: `rows × cols` tiles, each `width / (cols − (cols − 1) × 0.2)` wide, overlapping its neighbours by 20 %, as `[left, top, right, bottom]` (the part `tiles`).
2. A switch: `tiled=false` sends the picture to the detector; otherwise `tiled`:
   - `cut`, a media node, crops the tiles (a list of pictures);
   - `detect-tiles`, a foreach (three tiles at a time): the detector, whose `output_expr` adds the tile's offset, `parts.tiles[parts.foreach.index]`, to every box;
   - `merge` flattens the lists and drops a box when another of the same label with a higher score covers more than 60 % of the smaller of the two (intersection over the smaller box, which catches an object cut by the edge of a tile, where intersection over union would not).
3. `count` counts by label (`group_by` and `transformMap`); a switch returns the counts, or the picture with the boxes.

## Ports

8080 (the graph), 8081 (the detector), 8090 (health).

## Clean up

```sh
docker compose down
rm -rf pictures
```
