<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# A candidate model in the shadow of production

A new version of a model is ready, and its owners want to know how it does on real traffic before it answers anyone. The graph sends every request to both versions at once. The caller gets the answer of the version in production; the two answers are compared, and the comparison goes to a monitoring service.

The candidate must not be able to hurt production. When it fails, is slow, or has been failing for a while, the caller still gets production's answer, a little later at worst, and the monitor counts the failure.

```
            ┌─ production (YOLOv8n) ──┐                                 ┌─ monitor (POST /compare) ─┐
picture ──▶ ensemble                  ├─▶ compare in CEL ──▶ choose ──▶ ensemble                    ├─▶ production's answer
            └─ candidate  (YOLOv8s) ──┘   (IoU, labels)                 └─ pass ────────────────────┘
               timeout 1 s, circuit breaker                              on_error: partial
```

What it shows:

- An **ensemble with `on_error: partial`**: a branch that fails gives `null` in `results`, and the ensemble fails only when both do. The names of the failed branches are in the header `X-Ensemble-Failed-Branches`.
- **A circuit breaker** on the candidate. After three failures in a row it is no longer called, and requests no longer wait for it, until a trial call 30 seconds later succeeds.
- **Failover**: when production fails and the candidate answers, the candidate's answer is served, and the header `X-Served-By` says so.
- **A side call that cannot fail the request**: the report to the monitor is one branch of an ensemble whose other branch passes the event on, with `on_error: partial`.
- **Comparison in an expression**: detections are matched by label and IoU (intersection over union) in the ensemble's merge expression, with no service written for it.

## Run

From this folder:

```sh
docker compose up -d
```

It starts three services:

| Service | Port | What it is |
|---|---|---|
| `production` | 8081 | The detector of [detections_consensus](../detections_consensus/) with YOLOv8n, the model of the other examples |
| `candidate` | 8082 | The same detector with YOLOv8s, a larger model, which Ultralytics downloads when the service starts (22 MB) |
| `monitor` | 8096 | Keeps totals of the comparisons, at `GET /stats` |

The detectors are ready when `docker compose ps` shows them `healthy`, after up to a minute. Their image (about 1.5 GB) is built the first time.

From the repository root:

```sh
./servicegraph examples/shadow-model/pipeline.yaml
```

```sh
curl -i --data-binary @examples/label_replacement/dogs.jpg \
  -H 'Content-Type: image/jpeg' http://localhost:8080/
```

```
HTTP/1.1 200 OK
Content-Type: application/json
X-Served-By: production
X-Shadow-Failed:

{"detections":[{"box":{"xmax":1120,"xmin":593,"ymax":800,"ymin":2},"label":"person","score":0.89}, ...]}
```

The comparison of that request, as the monitor receives it (`docker compose logs monitor`):

```json
{"event": "a7b713196416-f", "served_by": "production", "failed": [],
 "comparison": {"production_count": 5, "candidate_count": 5, "matched": 4, "agreement": 0.8,
                "only_production": ["sports ball"], "only_candidate": ["frisbee"]}}
```

`agreement` is the number of detections matched in both answers over the number in the larger answer: 1 when the two models found the same objects in the same places. The totals, at http://localhost:8096/stats after a few requests:

```json
{"requests": 4, "compared": 4, "candidate_failed": 0, "production_failed": 0,
 "mean_agreement": 0.811, "disagreements": 4,
 "only_production": {"cow": 2, "sports ball": 1}, "only_candidate": {"frisbee": 2}}
```

The two models disagree on every picture here, mostly on small, uncertain objects: one sees a cow where the other sees nothing, or a frisbee instead of a sports ball.

## When something fails

Run on 17 December 2026 on an Apple M4 Pro, with the services in Podman 5.8 (linux/arm64, CPU only), sending the same picture each time.

**The candidate hangs.** `docker pause shadow-model-candidate-1` freezes it, so its connections stay open with no answer (`docker compose pause` did not take effect under Podman; `docker pause` with the container's name did):

```
1.007 s  200  X-Served-By: production  X-Shadow-Failed: candidate
1.004 s  200  X-Served-By: production  X-Shadow-Failed: candidate
1.003 s  200  X-Served-By: production  X-Shadow-Failed: candidate
0.128 s  200  X-Served-By: production  X-Shadow-Failed: candidate
0.108 s  200  X-Served-By: production  X-Shadow-Failed: candidate
```

The first three requests wait the candidate's `timeout` of one second; then its circuit opens, and the candidate is not even called (`servicegraph_circuit_breaker_rejected_total{node="candidate"}` at http://localhost:8090/metrics). After `docker unpause`, the first request more than 30 seconds later is let through as a trial, and the comparisons start again.

**Production fails.** With `docker stop shadow-model-production-1`, the candidate's answer is served:

```
0.272 s  200  X-Served-By: candidate  X-Shadow-Failed: production
```

**The monitor is down.** The replies do not change; after three failed reports the monitor's own circuit breaker stops the attempts.

**Both models are down.** The caller gets the error of production, as with one model (the run used port 18081 for production; shown here with the default port):

```
HTTP/1.1 502 Bad Gateway

{"error":"Post \"http://localhost:8081/detect?threshold=0.4\": dial tcp [::1]:8081: connect: connection refused"}
```

## What the shadow costs

The ensemble waits for both answers before it replies, so the caller waits for the slower model. Here production alone answered in about 0.11 s (measured with the candidate's circuit open), and with the candidate about 0.27 s: YOLOv8s is the slower model. The candidate's `timeout` bounds the cost: never more than one second, and nothing once its circuit is open.

A shadow that adds no time at all needs the reply to leave before the candidate has answered, which a graph that replies to its caller cannot do: the reply is the result of the whole flow. Asynchronous mode (an `output` section) answers the caller at once with `ack`, but then the caller does not get production's answer either. A branch the reply does not wait for is proposed as B18 in [the scenario proposal](../../docs/design/example-scenarios.md#b18-a-shadow-or-side-call-the-reply-does-not-wait-for).

## Things to try

- **A canary in place of a shadow**: send a share of the traffic to the candidate only. That needs a branch chosen by weight, which the switch does not have yet (B14 in [the scenario proposal](../../docs/design/example-scenarios.md#b14-weighted-traffic-splitting-and-sampling)).
- **Another comparison**: the merge expression has both answers, so it can compare anything (scores per class, counts, a classifier's top label).
- **A real monitor**: point `monitor.url` at a time-series database (InfluxDB's line protocol over HTTP) or at a model monitoring service.

## Ports

8080 (the graph), 8081 and 8082 (the models), 8096 (the monitor), 8090 (health). If 8081 or 8082 is taken, change the left-hand side of the service's `ports:` mapping in `docker-compose.yml` and start the graph with `production.url=http://localhost:<port>/detect` or `candidate.url=...`; if 8080 is taken, with `input.port=18080`.

## Clean up

```sh
docker compose down
```
