---
hide:
  - navigation
  - toc
---

<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Service Graph

**Data flow graphs for streaming data, written in YAML.** Service Graph takes events from a source, passes them through a flow of nodes that call services and transform data, and delivers the results to sinks. A graph can be a synchronous API that answers each request, or a pipeline that runs continuously on a video or audio stream.

[Quick start](getting-started/quick-start.md){ .md-button .md-button--primary }
[Examples](examples/index.md){ .md-button }
[GitHub](https://github.com/scc-digitalhub/digitalhub-servicegraph){ .md-button }

```mermaid
flowchart LR
    subgraph Sources
        S1[HTTP]
        S2[WebSocket]
        S3[MJPEG / RTSP]
    end
    subgraph Flow
        N1[service] --> N2{switch}
        N2 --> N3[ensemble]
        N2 --> N4[foreach]
    end
    subgraph Sinks
        K1[stdout / file]
        K2[webhook]
        K3[WebSocket / MJPEG]
    end
    Sources --> N1
    N3 --> Sinks
    N4 --> Sinks
```

<div class="grid cards" markdown>

-   :material-import:{ .lg .middle } **Sources**

    ---

    HTTP requests, WebSocket messages, MJPEG and RTSP video and audio streams.

    [:octicons-arrow-right-24: Sources](reference/sources/index.md)

-   :material-sitemap-outline:{ .lg .middle } **Flows**

    ---

    Sequences, ensembles, switches and foreach loops of service nodes, with queues, retries and circuit breakers.

    [:octicons-arrow-right-24: Flow nodes](reference/nodes/index.md)

-   :material-robot-outline:{ .lg .middle } **AI services**

    ---

    HTTP and WebSocket services, Open Inference Protocol models over REST or gRPC, and any server that speaks the OpenAI API.

    [:octicons-arrow-right-24: Service nodes](reference/nodes/service/index.md)

-   :material-image-filter-center-focus:{ .lg .middle } **Media and transformations**

    ---

    Images, audio and tensors converted in the graph, JSON reshaped with expressions and templates, without a service for it.

    [:octicons-arrow-right-24: Expressions](reference/expressions.md)

-   :material-export:{ .lg .middle } **Sinks**

    ---

    Standard output, files, webhooks, WebSocket clients and MJPEG streams, enabled or disabled at start-up.

    [:octicons-arrow-right-24: Sinks](reference/sinks/index.md)

-   :material-gauge:{ .lg .middle } **Operations**

    ---

    Health and readiness endpoints, Prometheus metrics, tracing, graceful shutdown and back-pressure.

    [:octicons-arrow-right-24: Operations](guide/operations.md)

</div>

## A graph in a few lines

```yaml
input:
  kind: "http"
  spec:
    port: 8080
flow:
  type: "sequence"
  nodes:
    - type: "service"
      name: "backend-call"
      config:
        kind: "http"
        spec:
          url: "https://httpbin.org/post"
          method: "POST"
output:
  kind: "stdout"
```

```bash
go run main.go config.yaml
curl -X POST http://localhost:8080/ -d "Hello, Service Graph!"
```

Continue with the [quick start](getting-started/quick-start.md), design a graph in the [visual designer](guide/designer.md), or start from one of the [examples](examples/index.md): video anonymization, retrieval-augmented generation, voice assistants, licence plate reading and more.

Service Graph is part of [DigitalHub](https://scc-digitalhub.github.io/docs/), the open platform for data and AI of [Fondazione Bruno Kessler](https://www.fbk.eu/).
