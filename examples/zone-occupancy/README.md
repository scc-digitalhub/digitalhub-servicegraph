<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# People per zone, twice a second

A camera looks at a square. The graph counts how many people stand in each zone of the view (the café terrace, the walkway, the side by the shops) twice a second. It writes the counts to InfluxDB as a time series and serves the frames, with the zones and the people drawn, as a live MJPEG stream. This is the data behind an occupancy dashboard, a queue-length display or a crowding alert.

```
MJPEG ──▶ keep frame, zones ──▶ detector (people) ──▶ count: feet in each polygon ──▶ ensemble ─┬─ InfluxDB (line protocol)
camera                                                (CEL, ray casting)                        └─ pass ──▶ draw ──▶ MJPEG stream
```

What it shows:

- **Geometry in CEL**: a person is in a zone when the point under the feet (the middle of the bottom of the box) is inside the zone's polygon, found by ray casting over the polygon's edges. The zones are any polygons, not only rectangles.
- **A time series written on the way**: the counts go to InfluxDB as its line protocol, with an HTTP node in an ensemble branch with `on_error: partial`, so the stream goes on when InfluxDB is down. All sinks receive the same content, so data for a database and frames for a viewer cannot be two sinks of one graph (B12 in [the scenario proposal](../../docs/design/example-scenarios.md#b12-iot-and-industrial-integration-batch-processing)).
- **Data kept as a named part**: the zones are set once, at the start, and used both to count and to draw.

Inspired by `supervision`'s count_people_in_zone and occupancy analytics, Ultralytics' Object Counting in Regions, Queue Management and Parking Management, and DeepStream's nvdsanalytics (ROI filtering and overcrowding).

## Set up

From this folder:

```sh
docker compose up -d
```

| Service | Port | What it is |
|---|---|---|
| `go2rtc` | 1985 | Plays the street scene of the [pipeline](../pipeline/) example in a loop, as the MJPEG stream `street` |
| `detector` | 8081 | The detector of [detections_consensus](../detections_consensus/) with the COCO model `yolov8n.pt`, asked for people only |
| `influxdb` | 8086 | InfluxDB 2.7, set up on first start with the organization `examples`, the bucket `occupancy` and the token `examples-token`. Web interface at http://localhost:8086, user `examples`, password `examples-password` |

## Run

From the repository root:

```sh
./servicegraph examples/zone-occupancy/pipeline.yaml
```

Open http://localhost:7777/stream: the zones in yellow with their counts, the people in green. The zones are drawn as their bounding rectangles, as the media node draws rectangles only; the counting uses the polygons.

The counts are in InfluxDB. In its web interface, Data Explorer, bucket `occupancy`, measurement `occupancy`, field `people`, grouped by `zone`. Or ask in Flux, for the mean and the peak of the last five minutes:

```sh
curl -X POST 'http://localhost:8086/api/v2/query?org=examples' \
  -H 'Authorization: Token examples-token' -H 'Content-Type: application/vnd.flux' -H 'Accept: application/csv' \
  --data 'from(bucket: "occupancy") |> range(start: -5m) |> group(columns: ["zone"])
          |> reduce(identity: {n: 0, sum: 0, peak: 0}, fn: (r, accumulator) => ({n: accumulator.n + 1,
             sum: accumulator.sum + r._value, peak: if r._value > accumulator.peak then r._value else accumulator.peak}))'
```

Run on 17 December 2026 on an Apple M4 Pro, with the services in Podman 5.8 (linux/arm64, CPU only): 66 frames in 33 seconds, two a second as configured, all counted and written, none dropped by the queue in front of the detector.

| Zone | Mean | Peak |
|---|---|---|
| walkway | 3.6 | 5 |
| shops | 1.4 | 3 |
| terrace | 0.2 | 1 |

The terrace is empty but for people passing its edge; the walkway holds most of the passers-by.

The first run wrote with `precision=s` and no timestamp of its own, so InfluxDB gave each point the current second: of the two frames of a second, the second overwrote the first, and half the counts were lost (33 points for 66 frames). With `precision=ms`, every frame is a point.

## How the graph works

1. `keep-frame` keeps the frame and the zones (a list of names and polygons, in the pixels of the frame) as named parts.
2. `detect`, behind a queue of one that drops the oldest frame: people with a score of 0.35 or more.
3. `count`: for each zone, the people whose feet are inside its polygon. A point is inside when a horizontal ray from it crosses an odd number of edges. The result has the count and the bounding box of each zone, the frame number and the people's boxes.
4. `record`, an ensemble with `on_error: partial`: `influxdb` posts one line per zone (`occupancy,zone=walkway people=4i`) to `/api/v2/write`, with a circuit breaker, and `pass` hands the event on whatever InfluxDB does.
5. `draw` outlines the zones with their counts and the people, and encodes the JPEG for the MJPEG sink.

## Things to try

- **Your own zones**: edit the polygons in `keep-frame`, in the pixels of your camera's frame. A frame grab with a grid helps: `ffmpeg -i <stream> -frames:v 1 frame.jpg`.
- **An alert when a zone is crowded**: a switch after `count`, `when: 'body.zones.exists(z, z.name == "walkway" && z.count > 6)'`, with an HTTP node to a webhook, as in [ppe-compliance](../ppe-compliance/).
- **A dashboard**: Grafana reads InfluxDB 2 with the Flux query language; point it at `http://influxdb:8086` with the token.

## Limitations

- **Counts, not people**: someone standing in a zone for a minute is counted 120 times, and two people swapping places leave the count unchanged. Counting distinct people, or how long each stays, needs tracking across frames (B1 and B2 in [the scenario proposal](../../docs/design/example-scenarios.md)).
- **No polygons on the stream**: the media node draws rectangles only (B9).

## Ports

1985 (go2rtc), 8081 (the detector), 8086 (InfluxDB), 7777 (the stream), 8090 (health). If 8081 is taken, change the left-hand side of its mapping in `docker-compose.yml` and start the graph with `detect.url=http://localhost:<port>/detect`.

## Clean up

```sh
docker compose down
docker compose down -v   # also delete the InfluxDB data
```
