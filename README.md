<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Service Graph

**Documentation:** [scc-digitalhub.github.io/digitalhub-servicegraph](https://scc-digitalhub.github.io/digitalhub-servicegraph/)

## Description

Service Graph is a Go-based tool for building and executing data flow graphs that process streaming data. It allows users to define graphs consisting of input sources, processing flows with various transformation nodes, and output sinks. The tool supports both synchronous and asynchronous execution modes, enabling real-time data processing pipelines for applications such as API gateways, data integration, and event-driven architectures.

The core architecture revolves around:
- **Sources**: Entry points that ingest data (e.g., HTTP requests, WebSocket messages)
- **Flows**: Processing pipelines composed of nodes that transform, filter, aggregate, or route data
- **Sinks**: Output destinations that handle processed data (e.g., files, webhooks, WebSocket clients)

## Installation

Service Graph is one binary, `servicegraph`, with no dependencies. Install it with one command on Linux or macOS:

```bash
curl -fsSL https://raw.githubusercontent.com/scc-digitalhub/digitalhub-servicegraph/main/scripts/install.sh | sh
```

The [script](scripts/install.sh) downloads the archive of your platform from the [latest release](https://github.com/scc-digitalhub/digitalhub-servicegraph/releases/latest), checks it against the checksums published with the release, and puts the binary in `/usr/local/bin` when you can write there, otherwise in `~/.local/bin`. It does not use `sudo`. Then:

```bash
servicegraph --version
```

```text
servicegraph <version> (jpeg_codec=go h264=false)
```

Binaries are attached to the releases after 0.2.0: until the first of them is out, the command above fails with a 404. For 0.2.0 and earlier, use the container image or build from source.

Settings of the script, as environment variables given to `sh`:

| Variable | Meaning | Default |
|---|---|---|
| `SERVICEGRAPH_VERSION` | The release to install: its tag, as on the [releases page](https://github.com/scc-digitalhub/digitalhub-servicegraph/releases) | The latest |
| `SERVICEGRAPH_INSTALL_DIR` | The folder the binary goes in | `/usr/local/bin` if writable, else `~/.local/bin` |
| `SERVICEGRAPH_BASE_URL` | Where the archives and `checksums.txt` are, in place of the GitHub release: a mirror inside a network without access to GitHub | — |

```bash
curl -fsSL https://raw.githubusercontent.com/scc-digitalhub/digitalhub-servicegraph/main/scripts/install.sh \
  | SERVICEGRAPH_VERSION=<version> SERVICEGRAPH_INSTALL_DIR="$HOME/bin" sh
```

**By hand.** Each release has one archive per platform, holding the binary, and a `checksums.txt` (SHA-256):

| Platform | Archive |
|---|---|
| Linux, x86-64 / ARM64 | `servicegraph_linux_amd64.tar.gz`, `servicegraph_linux_arm64.tar.gz` |
| macOS, Intel / Apple Silicon | `servicegraph_darwin_amd64.tar.gz`, `servicegraph_darwin_arm64.tar.gz` |
| Windows, x86-64 / ARM64 | `servicegraph_windows_amd64.zip`, `servicegraph_windows_arm64.zip` |

The names do not carry the version, so `https://github.com/scc-digitalhub/digitalhub-servicegraph/releases/latest/download/<archive>` is always the latest, and `.../releases/download/<version>/<archive>` a given release. On Windows, download the `.zip`, unpack it, and put `servicegraph.exe` in a folder of your `PATH`. A binary downloaded with a browser on macOS is quarantined: clear the mark with `xattr -d com.apple.quarantine servicegraph` (one fetched by the script, with `curl`, is not).

**As a container image.** `ghcr.io/scc-digitalhub/digitalhub-servicegraph:<version>` (and `latest`) for `linux/amd64` and `linux/arm64`; the binary is the entry point, so the arguments are those of `servicegraph`:

```bash
docker run --rm -p 8080:8080 -v "$PWD/pipeline.yaml:/app/pipeline.yaml:ro" \
  ghcr.io/scc-digitalhub/digitalhub-servicegraph /app/pipeline.yaml
```

**From source**, with Go 1.26 or later: `make build` (or `go build -o servicegraph .`) in a clone of the repository; `make dist` builds the archives of every platform into `dist/`.

These are all the default build. The media variant, for H.264 cameras and faster JPEG handling, needs C libraries and comes as the image tagged `<version>-media`, or built from source: see [Build Variants](#build-variants).

## Build Variants

Service Graph is built in two variants. They run the same graphs; they differ in two things that need C libraries.

| | Default | Media |
|---|---|---|
| Build | `go build .` (pure Go, static binary) | `go build -tags "openh264 libjpegturbo" .` (cgo) |
| Image tag | `<version>`, `latest` | `<version>-media`, `latest-media` |
| H.264 streams in the [RTSP source](#rtsp-source) | No (MJPEG video and audio only) | Yes, decoded with OpenH264 |
| JPEG encoding and decoding | Go standard library | libjpeg-turbo |
| Needs at run time | Nothing | `libopenh264` and `libturbojpeg` (in the image) |

**When the media variant matters.** For H.264 cameras, always: the default variant cannot read them. For JPEG, when a graph encodes or decodes many large frames: on a 1080p frame libjpeg-turbo encodes in about 2.4 ms against 14 ms, and decodes in 1.6 ms against 9 ms (one core, arm64). A graph that sends one 1080p stream at 30 frames per second to a service as JPEG keeps a core busy in the default variant. A graph that sends its frames to a model as tensors does not encode them at all and gains nothing from it (see [Images, audio and tensors](#images-audio-and-tensors)).

The two tags are independent: build with only `openh264` or only `libjpegturbo` to get one of the two. The pictures the two JPEG implementations produce are not byte for byte the same, but differ by about one level out of 255 per pixel value on average. On start-up the application logs its version and what it was built with (`servicegraph --version` prints the same):

```
level=INFO msg="Service Graph starting" version=<version> jpeg_codec=libjpeg-turbo h264=true
```

**Building the media variant.** It needs a C compiler and the two libraries with their headers:

```bash
# Debian, Ubuntu
sudo apt-get install libturbojpeg0-dev libopenh264-dev
# macOS (Homebrew)
brew install jpeg-turbo openh264

make build-media        # or: CGO_ENABLED=1 go build -tags "openh264 libjpegturbo" -o servicegraph .
make test-media         # the tests, with the same tags
make docker-build-media # the image, from Dockerfile.media
```

`Dockerfile.media` builds the image for `linux/amd64` and `linux/arm64`; its builder cross-compiles, so a multi-arch build needs no emulation. The release workflow publishes it next to the default image.

**H.264 licensing.** The media image contains OpenH264 as built by Debian from Cisco's BSD-licensed source. H.264 itself is covered by patents. Cisco pays the licence fees only for the binaries it builds and distributes itself, which the user of an application downloads from Cisco; a build from source, such as the one in this image, is not covered by that arrangement. Check what applies to you before you distribute the media image or deploy it commercially. The default image contains no H.264 code.

## Sources

Service Graph supports the following source types:

### HTTP Source
Receives HTTP requests and converts them into stream events.

**Configuration:**
- `port` (int): Server port (default: 8080)
- `host` (string): Address to listen on. Default: all interfaces; `"127.0.0.1"` accepts local connections only.
- `read_timeout` (int): Read timeout in seconds (default: 10)
- `write_timeout` (int): Time allowed in seconds to handle a request, from reading its headers to the end of the response (default: `process_timeout` + 5). Keep it above `process_timeout`: a request that outlives `write_timeout` has its connection closed without a reply.
- `process_timeout` (int): Time allowed to process a request, in seconds, counted from before its body is read (default: 30). In synchronous mode a request with no result by then is answered with status 504.
- `max_input_size` (int64): Maximum input size in bytes (default: 10MB). A larger request is rejected with status 413.
- `response_headers` ([]string): Additional headers of the pipeline result to copy to the HTTP response in synchronous mode (case-insensitive). By default only `Content-Type`, `Content-Language`, `Content-Disposition` and `Retry-After` are forwarded; `Content-Length` is always computed from the returned body.

Omitting `port` selects the default; `port: 0` asks the operating system for a free port.

Without an `output`/`outputs` section the source works in **synchronous** (request/reply) mode: the caller receives the result of the flow, or the failure as described in [Error handling](#error-handling). The reply is the flow's first result: a flow that produces several results for one request (a switch that sends the event down more than one branch, say) replies with the first, and the others are discarded. A flow that produces no result within `process_timeout` (an ensemble still waiting for a branch, a node that drops the event) is answered with status 504. With an output the source acknowledges each request with `ack` and the result goes to the configured sinks.

**Usage:**
```yaml
input:
  kind: "http"
  spec:
    port: 8080
    read_timeout: 15
```

### WebSocket Source
Receives WebSocket messages and converts them into stream events.

**Configuration:**
- `port` (int): Server port (default: 8080)
- `host` (string): Address to listen on. Default: all interfaces; `"127.0.0.1"` accepts local connections only.
- `capacity` (int): Maximum number of concurrent client connections, at least 1 (default: 10). Further connection attempts are rejected with HTTP 503.
- `max_message_size` (int): Largest message accepted from a client, in bytes (default: 10 MB). A larger message closes the connection with status 1009 (message too big).

Clients connect to the `/ws` path. A text message becomes an event with content type `text/plain`, and a binary message one with `application/octet-stream`. A JPEG or PNG sent as a binary message is therefore bytes in [expressions](#variables); `image(body)` makes a picture of it.

In request/reply mode (no output configured) each result is sent back on the connection its message came from, in the order the messages came. A result whose content is textual (`text/...`, JSON, XML, or no content type) and valid UTF-8 is sent as a text message. Any other result, such as a picture or audio, is sent as a binary message. A failed message is answered with a text message `{"status": <code>, "error": <details>}` (see [Error handling](#error-handling)). See the [`browser-webcam` example](examples/browser-webcam/).

**Usage:**
```yaml
input:
  kind: "websocket"
  spec:
    port: 8080
    capacity: 20
```
### MJPEG Source
Reads multipart MJPEG streams (commonly from IP cameras or video endpoints) and emits individual JPEG frames as events.

**Configuration:**
- `url` (string): MJPEG stream URL (required)
- `frame_interval` (int): Process every Nth frame (default: 1 — all frames)
- `read_timeout` (int): Maximum time in seconds to wait for the connection or for the next frame before the stream is considered stalled and reconnected (default: 10)
- `max_retries` (int): Maximum consecutive reconnect attempts; 0 = unlimited (default: 0). When it is exceeded the application exits with an error. The count starts again only after a connection that delivered data: a server that accepts the connection and then sends nothing counts as a failed attempt.
- `retry_backoff_ms` (int): Initial reconnect back-off in ms; doubles each attempt, capped at 30 s (default: 1000)

The MJPEG source is stream-only: the graph must declare an `output` or `outputs` section.

**Usage:**
```yaml
input:
  kind: "mjpeg"
  spec:
    url: "http://camera:8080/stream"
    frame_interval: 10
    read_timeout: 5
```

The MJPEG source emits events where `GetBody()` returns the JPEG bytes and `GetFrameNumber()` exposes the 1-based frame index.

### RTSP Source
Connects to an RTSP server and emits either video frames (MJPEG, or H.264 in the [media variant](#build-variants)) or LPCM/G.711 audio chunks as events. In the default variant a stream that offers only H.264 video is refused with an error that says so. For audio, LPCM is preferred; G.711 µ-law/A-law is used as a fallback when LPCM is not present in the stream. G.711 samples are expanded to 16-bit linear PCM before being emitted. The codec is auto-detected from the stream; an error is returned if no supported format is found. For video, MJPEG is recognised both with the standard payload type and when the server announces it with a dynamic one (`a=rtpmap:96 JPEG/90000`, as go2rtc does). Supports automatic reconnection with exponential back-off.

**Configuration:**
- `url` (string): RTSP stream address (required).
- `media_type` (string): `"video"` or `"audio"` (required).
- `frame_interval` (int): Emit one out of every N frames; 1 = all frames (video only, default: 1).
- `jpeg_quality` (int): JPEG encoding quality for H.264 decoded frames, 1–100; 0 is taken as the default (video only, default: 80). A frame is encoded when a node or a sink first needs it as a JPEG, not when it is received (see below).
- `audio_max_size` (int): Maximum rolling audio buffer size in bytes (audio only, default: 1 048 576).
- `audio_processing_interval` (int): Interval in ms at which the buffer is checked and a message emitted (audio only, default: 1000).
- `audio_chunk_size` (int): When > 0, emit exactly this many bytes taken from the tail of the buffer per interval; 0 = emit a full buffer snapshot (audio only, default: 0). It must not exceed `audio_max_size`, which would leave the source emitting nothing. Both are rounded down to whole frames (one sample of every channel) when audio is emitted.
- `max_retries` (int): Maximum consecutive reconnect attempts; 0 = unlimited (default: 0). When it is exceeded the application exits with an error. The count starts again only after a connection that delivered data: a server that accepts the connection and then sends nothing counts as a failed attempt.
- `retry_backoff_ms` (int): Initial reconnect back-off in ms; doubles each attempt, capped at 30 s (default: 1000). `retry_backoff`, its older name, is still read; setting both is an error.

The RTSP source is stream-only: the graph must declare an `output` or `outputs` section.

**Usage — video:**
```yaml
input:
  kind: "rtsp"
  spec:
    url: "rtsp://camera.local/live"
    media_type: "video"
    frame_interval: 2
    jpeg_quality: 75
```

**Usage — audio:**
```yaml
input:
  kind: "rtsp"
  spec:
    url: "rtsp://camera.local/live"
    media_type: "audio"
    audio_chunk_size: 8192
    audio_processing_interval: 500
```

Video events carry the JPEG bytes in `GetBody()` with `Content-Type: image/jpeg` and an `X-Frame-Number` header. The frame of an H.264 stream travels through the graph decoded, as a [typed part](#images-audio-and-tensors): it becomes a JPEG only where one is needed (an HTTP service that receives it, a sink), and a frame that goes to a model as a tensor is never encoded. Audio events carry raw linear PCM in **little-endian** byte order in `GetBody()`, whatever the stream's codec: LPCM keeps the stream's sample size (16 bits in practice, 24 or 8 bits are handled too), and G.711 is expanded to 16-bit PCM. They have `Content-Type: audio/pcm`, `X-Audio-Byte-Order: little-endian`, and the headers `X-Audio-Codec` (`lpcm`, `g711-ulaw`, or `g711-alaw`), `X-Audio-Sample-Rate`, `X-Audio-Bit-Depth`, and `X-Audio-Channels` set to the values reported by the stream, and `X-Audio-Sample-Format: int` (the samples are integers). (The content type is not `audio/L16`, which by definition is big-endian; earlier versions used that label, and G.711 audio came out big-endian while LPCM came out little-endian.)

## Sinks

Service Graph supports the following sink types.

### Configuring outputs

There are two ways to specify where processed events should be sent.

**Single output (legacy):** Use the top-level `output` field. Only one sink is active.

```yaml
output:
  kind: "webhook"
  spec:
    url: "https://api.example.com/webhook"
```

**Multiple outputs list:** Use the `outputs` list instead of (or in addition to) `output`. Each entry has a `kind`, an optional `spec`, and an `enabled` flag (defaults to `false`). At least one entry must have `enabled: true`.

```yaml
outputs:
  - kind: "webhook"
    enabled: true
    spec:
      url: "https://api.example.com/primary"
  - kind: "stdout"
    enabled: false
  - kind: "file"
    enabled: true
    spec:
      file_name: "output.txt"
```

When both `output` and `outputs` are present, `outputs` takes precedence for sink construction and `output` is ignored; `output` is kept for backward compatibility. All enabled outputs receive every event (fan-out). Disabled entries are ignored and can be switched on at runtime without editing the YAML file.

#### Enabling / disabling outputs at runtime

Use run arguments with the `outputs.<kind>.<subpath>` syntax to override any field of an outputs entry, including `enabled`:

```bash
# Enable the stdout sink at startup without editing the YAML
servicegraph pipeline.yaml "outputs.stdout.enabled=true"

# Override the webhook URL and enable it
servicegraph pipeline.yaml \
             "outputs.webhook.enabled=true" \
             "outputs.webhook.url=https://staging.example.com/hook"
```

The `<kind>` token matches the `kind` field of the target entry. If the `outputs` section is absent or no entry with the given kind exists, the run will fail with a descriptive error.


### Webhook Sink
Sends processed data via HTTP POST to a specified URL.

**Configuration:**
- `url` (string): Target URL (required)
- `params` (map[string]string): Query parameters appended to the URL
- `headers` (map[string]string): HTTP headers
- `parallelism` (int): Number of concurrent requests (default: 1)
- `forward_headers` ([]string): Which headers of the original request are sent with the call; same rules as for the [HTTP service](#header-forwarding) (omitted: all; empty list: none)

- `timeout` (int): Time allowed for one delivery attempt, in seconds (default: 30)
- `max_retries` (int): Times a failed delivery is repeated (default: 0)
- `retry_on` ([]int): Response status codes that are retried (default: `[500, 502, 503, 504]`); connection failures and timeouts always are
- `retry_backoff_ms` (int): Initial back-off between retries in ms; doubles each attempt, capped at 10 s (default: 100)

A delivery that still fails after its retries is logged.

**Usage:**
```yaml
output:
  kind: "webhook"
  spec:
    url: "https://api.example.com/webhook"
    headers:
      Authorization: "Bearer token"
    parallelism: 5
```

### WebSocket Sink
Sends processed data via WebSocket connection.

**Configuration:**
- `url` (string): WebSocket URL (required)
- `msg_type` (int): Message type (1 for text, 2 for binary; default: 1)
- `params` (map[string]string): Query parameters appended to the URL
- `headers` (map[string]string): HTTP headers for initial connection
- `max_retries` (int): Reconnection attempts after the connection is lost: 0 = do not reconnect (default), -1 = keep trying
- `retry_backoff_ms` (int): Initial back-off between reconnection attempts in ms; doubles each attempt, capped at 30 s (default: 1000)

With reconnection enabled, the sink reconnects as soon as it notices that the peer closed the connection, before writing the next message, and a message whose write fails is sent again on the new connection. A message written in the instant the connection drops, before the sink can know, can still be lost: WebSocket has no delivery acknowledgement. Without reconnection, every message after the connection is lost is logged and discarded. A write that does not complete within 10 seconds (a peer that stops reading) fails like a lost connection. With `max_retries: -1` the sink keeps trying until the application stops: when the stop budget (`SHUTDOWN_TIMEOUT`) is spent, it gives up, even in the middle of a handshake, and the messages it could not deliver are logged and discarded.

**Usage:**
```yaml
output:
  kind: "websocket"
  spec:
    url: "ws://example.com/ws"
    msg_type: 1
    headers:
      Authorization: "Bearer token"
```

### MJPEG Sink
Exposes an HTTP endpoint that serves a live [MJPEG](https://en.wikipedia.org/wiki/Motion_JPEG) stream. Each incoming event is expected to carry a raw JPEG image as its body (`[]byte` or `streams.Event`). Any number of clients can connect to the endpoint simultaneously and receive the stream in real time.

**Configuration:**
- `port` (int): TCP port the HTTP server listens on (default: `8091`; `8090` is the default of the [health endpoint](#health-endpoint))
- `path` (string): HTTP path that serves the MJPEG stream (default: `"/stream"`)
- `host` (string): Address to listen on. Default: all interfaces; `"127.0.0.1"` accepts local connections only.

**Usage:**
```yaml
output:
  kind: "mjpeg"
  spec:
    port: 8091
    path: "/stream"
```

The endpoint is accessible at `http://<host>:<port><path>` and can be opened directly in most browsers or consumed by any MJPEG-capable client (e.g., `ffplay`, VLC, or an `<img>` tag with the stream URL as `src`). Slow clients receive dropped frames rather than stalling the pipeline.

### Stdout Sink
Writes processed data to standard output.

**Configuration:** None required.

**Usage:**
```yaml
output:
  kind: "stdout"
```

### File Sink
Writes processed data to a file.

**Configuration:**
- `file_name` (string): Path to the output file (required)

**Usage:**
```yaml
output:
  kind: "file"
  spec:
    file_name: "output.txt"
```

The `folder` sink writes each incoming event to a separate file in a specified folder using an incremental filename pattern.

**Configuration**

The folder sink requires two configuration parameters:

- `folder_path`: The path to the folder where files will be created
- `filename_pattern`: The pattern for generating filenames with placeholders

**Filename Pattern Placeholders**

The following placeholders are supported in the `filename_pattern`:

- `{counter}` or `{index}`: Incremental counter starting from 1
- `{timestamp}`: Unix timestamp in seconds
- `{timestamp_ms}`: Unix timestamp in milliseconds  
- `{timestamp_ns}`: Unix timestamp in nanoseconds

**Usage:**

```yaml
output:
  kind: "folder"
  spec:
    folder_path: "./output/data"
    filename_pattern: "data_{index}.json"
```


### Ignore Sink
Discards processed data (useful for testing or when no output is needed).

**Configuration:** None required.

**Usage:**
```yaml
output:
  kind: "ignore"
```

### Errorlog Sink
Captures error events produced by the pipeline and writes them to the application log. It is what the top-level `error` field usually names, and what a graph without an `error` section uses.

**Configuration:** None required.

**Usage:**
```yaml
error:
  kind: "errorlog"
```

## Flow Nodes

Flow nodes define the processing logic of the data pipeline. Nodes can be composed hierarchically.

### Sequence Node
Executes child nodes in sequence, passing data from one to the next.

**Configuration:**
- `type`: "sequence"
- `name` (string): Optional node name
- `nodes` ([]Node): Array of child nodes

### Ensemble Node
Executes multiple child nodes in parallel and merges their outputs.

**Configuration:**
- `type`: "ensemble"
- `name` (string): Optional node name
- `nodes` ([]Node): Array of child nodes
- `config`:
  -  `spec` (map[string]interface{}): Configuration options with
     -  `merge_mode` (string): Merge mode ("concat", "concat_template" or "expr")
     -  `template` (string): Go text template in case of `concat_template`. It accepts the slice of maps as input, where each map represents the JSON-structured ouputs of the corresponding branches. The [custom template functions](#custom-template-functions) are available; output is not HTML-escaped.
     -  `expr` (string): [Expression](#expressions) in case of `expr`. It produces the merged body from `results`, the list of the bodies of the branch results in branch order.

     -  `on_error` (string): What to do when a branch fails (produces an event with status ≥ 400) or produces no result: `fail_fast` (default) fails the ensemble with the error of the first failed branch, as soon as that branch reports it, without waiting for the others; `partial` merges the branches that succeeded and fails only if none did.
     -  `join_timeout_ms` (int): How long to wait for all branch results of one event; when it expires the missing branches count as failed (status 504 with `fail_fast`). Default: 0, no time limit.
     -  `max_pending` (int): Maximum number of events waiting for branch results (default: 1024). When exceeded, the oldest waiting event is resolved as if its join timeout had expired.

The spec is validated strictly: unknown keys are rejected at startup.

Branch results are joined **by event**, not by arrival order: each event keeps its ID through every node (see [Events and correlation](#events-and-correlation)), so branches may use several `num_instances` or take different times without the results of different events being merged together. A result that arrives after its event was resolved (by `join_timeout_ms`, `max_pending`, or a `fail_fast` failure) is discarded, however late it is.

Results of a branch that does not carry event IDs through (a WebSocket service node, whose replies are new messages) are matched **by arrival order** instead. This is the intended behaviour of such branches. The ensemble never guesses: each event has a fixed slot, and the branch's results fill the slots in order.

- The branch is expected to produce one result per event, in order: its n-th result goes to the n-th event, and to no other.
- A result that carries the event's ID fills that event's slot only. This is the case for an upstream error the branch passes on (even when it overtakes the replies still owed for earlier events) and for the error event the WebSocket node sends when it cannot send a message. The branch's other results skip that slot.
- Events resolved out of order (a `fail_fast` failure on another branch) keep their slots.
- A result whose event is already resolved (by `join_timeout_ms`, `max_pending` or `fail_fast`) is discarded as late, however late it is. A slow reply therefore costs its own event a 504 (with `join_timeout_ms`), and nothing else.
- **Accepted limitation:** a result the branch never produces (the service did not answer, or the reply was lost with its connection) cannot be told apart from a late one. After it, every later result of the branch is one slot off, and one more for every further lost result, for the rest of the flow. A result whose slot is already resolved is discarded, so its own event fails (504 with `join_timeout_ms`). A result whose slot is still waiting is joined with that earlier event: a wrong join. In steady traffic, when events follow each other faster than `join_timeout_ms` (or without it), that is what happens to every later event: each is joined at once with the reply meant for the next one, and only the last events (one per lost reply) are left waiting, until more events arrive or the flow ends. Only a new flow starts in step again: in HTTP request/reply mode every request has a flow of its own, but stream sources, asynchronous HTTP and WebSocket connections keep one flow.

Every event resolved without the result of such a branch (by `join_timeout_ms`, `max_pending`, `fail_fast` or the end of the flow) is counted in `servicegraph_ensemble_unanswered_total` and summarised in the log. A branch that contains a WebSocket node is counted from the first event, even if it never answers. The counter shows lost and late replies when events time out; it **cannot show wrong joins**: in steady traffic a branch that has fallen out of step leaves almost nothing unanswered, so the counter stays near zero while every event is joined wrongly. At start-up, the application logs a warning for every ensemble branch with a WebSocket node in a long-lived flow (any source other than HTTP request/reply).

Use `join_timeout_ms` with such a branch, and use it only with services that answer every message exactly once, in order. When results must never be joined with the wrong event, call the service through a node that carries the event ID (an HTTP or OpenInference node) instead.

With `on_error: partial`, failed branches are left out of a `concat` merge; in a `concat_template` merge they keep their position as an empty object, and in an `expr` merge as `null`. The merged event carries the header `X-Ensemble-Failed-Branches` listing the names of the branches that did not contribute (add it to the HTTP source's `response_headers` to return it to the caller).

A merge that cannot be performed (for example a branch output that is not JSON in `concat_template` mode) is an error with status 500; an `expr` merge whose expression fails is an error with status 422. See also [Error handling](#error-handling).

```yaml
- type: "ensemble"
  name: "vote"
  config:
    spec:
      merge_mode: "expr"
      expr: |
        {
          "labels": results.map(r, r.label),
          "mean_score": avg(results.map(r, r.score))
        }
  nodes:
    # ... the branches
```

### Switch Node
Routes data to different child nodes based on conditions.

**Configuration:**
- `type`: "switch"
- `name` (string): Optional node name
- `nodes` ([]Node): Array of child nodes (the branches)
  - Each node can have a `condition` (string): a JSONPath expression over the JSON body of the event, for example `$.kind == "cat"`
  - or a `when` (string): an [expression](#expressions) over the whole event that produces a boolean, for example `body.kind == "cat" && headers["x-tenant"] == "acme"`. A branch has a `condition` or a `when`, not both; the branches of one switch may mix them.

An event is sent to the **first branch whose condition matches**. A branch with neither a `condition` nor a `when` is the **default branch**: it receives the events that match no condition (including, for `condition`, events whose body is not JSON). At most one branch may be the default; its position in the list does not matter.

The two kinds of condition treat an event they cannot be evaluated on differently. A `condition` simply does not match. A `when` that fails (it reads a field the body does not have, say) makes the event an error with status 422, and no branch is called: write `has(body.kind) && body.kind == "cat"` when the field may be absent.

If no condition matches and there is no default branch, the event becomes an error with status 422 (see [Error handling](#error-handling)). Error events arriving from earlier nodes go around the switch: no branch is called for them.

```yaml
- type: "switch"
  name: "by-kind"
  nodes:
    - type: "service"
      name: "cats"
      condition: '$.kind == "cat"'
      config: { kind: "http", spec: { url: "http://cats:5000/classify" } }
    - type: "service"
      name: "everything-else"        # no condition: the default branch
      config: { kind: "http", spec: { url: "http://generic:5000/classify" } }
```

Branches run independently, so the switch does not guarantee that events leave it in the order they arrived.

### Foreach Node
Processes every element of a list on its own and gathers the results into one event. Use it to call a service once per element (a classifier that takes one picture, for every crop of an image), or to run any sequence of nodes per element, in parallel.

**Configuration:**
- `type`: "foreach"
- `name` (string): Optional node name
- `nodes` ([]Node): The **body**: the nodes run, in sequence, on every element
- `config`:
  - `spec`:
    - `items` (string): [Expression](#expressions) that gives the list: a list of images (`parts.crops`) or of values (`body.detections`)
    - `on_error` (string): What happens when the processing of an element fails: `fail_fast` (default) or `partial`
    - `max_items` (int): Largest number of elements of one event (default: 1024). An event with more is an error with status 422.

```yaml
- type: "foreach"
  name: "per-crop"
  config:
    spec:
      items: 'parts.crops'
  nodes:
    - type: "service"
      name: "classify"                  # called once per crop, with the crop as the request body
      config:
        kind: "http"
        spec:
          url: "http://classifier:8083/predict-one"
          num_instances: 4              # four crops at a time
```

For every event, the node evaluates `items` and sends each element through the body as an event of its own:

- its **content** is the element: `body` in the expressions of the body, and what a service node sends;
- it carries the **[named parts](#images-audio-and-tensors)** of the original event, so the body can still use them, plus a part named `foreach` that says where the element stands: `parts.foreach.index` (from 0) and `parts.foreach.count`;
- its **ID** is the ID of the original event followed by `#` and the index of the element (`…-1f#2`). It is what services receive in `X-Event-Id`, and what matches every result to its element.

When all the elements have been processed, the node emits **one event** whose content is the list of their results, in the order of the elements, whatever order they finished in. It continues the original event: same ID, origin and named parts. In expressions it is a list: `zip(parts.detections, body).map(p, merge(p[0], {"label": p[1].breed}))` puts the result of each crop back on its detection. A result with an image content type (the reply of a service that returns a picture) is an image in that list, for expressions (`body[0].width`), for media operations, and for a second foreach over it, also when failed elements are `null` in the list (`on_error: partial`). Serialized, the list is a JSON array (results that are images are base64 strings).

Because the node emits exactly one event for every event it receives, it can be used anywhere a service node can, including a graph that replies to its caller: one request, one reply.

- **An empty list** gives an empty list (`[]`); the body is not run.
- **`items` that is not a list**, or that cannot be evaluated, makes the event an error with status 422.
- **An element that fails** (its processing ends in an event with status ≥ 400): with `fail_fast`, the event fails with the error of that element, as soon as it is known and without waiting for the others; the header `X-Foreach-Failed-Item` says which element it was. With `partial`, the failed elements are `null` in the list and the header `X-Foreach-Failed-Items` lists them; the event fails only if every element failed, with the error of the first element, and then carries both headers.
- **Error events** from earlier nodes go around the node.

The body may contain any node, including ensembles, switches and other foreach nodes, with two exceptions, both refused at start-up: a WebSocket service node, whose replies do not say which element they answer, and anything that may drop events (a [node queue](#node-queue) that drops, a media node with `vad`). Named parts set inside the body are not kept; the results are.

The elements of one event are processed concurrently up to the `num_instances` of the nodes in the body, and share those workers with the elements of other events. The results of different events may leave the node in another order than the events arrived. In particular, an event that needs no work from the body (an empty list, `items` that fails, an error event from upstream) leaves at once, ahead of earlier events whose elements are still being processed.

The node has no join timeout: the body cannot drop events, so every element is answered (a service that does not answer in time gives an error event for its element). Should a result be lost all the same, through a defect, its event is reported (502) only when the flow ends. Until then, a caller in HTTP request/reply mode gets 504 when its `process_timeout` expires, and a long-lived flow (a stream source) keeps the event waiting.

### Node queue

Any node can have a bounded **queue** in front of it:

```yaml
- type: "service"
  name: "detector"
  queue:
    size: 2
    overflow: "drop_oldest"
  config: { kind: "http", spec: { url: "http://detector:5000/detect" } }
```

- `size` (int): Maximum number of events waiting for the node (at least 1).
- `overflow` (string): What happens to an event that arrives when the queue is full:
  - `block` (default): the upstream waits. Nothing is lost; the queue only absorbs bursts.
  - `drop_oldest`: the event that has waited longest is discarded. What the node receives is always recent.
  - `drop_newest`: the arriving event is discarded.

Without a queue, each node hands its event directly to the next one, so the slowest node sets the pace of everything before it, including the source. For a live stream that means falling behind: a camera producing 25 frames per second into a model that handles 3 per second is soon working on frames that are many seconds old. A small `drop_oldest` queue in front of the slow node keeps the source reading in real time and the node working on the latest frame; the frames it cannot handle are dropped and counted.

Dropped events are not errors: they are counted in the `servicegraph_queue_dropped_total` metric and summarised in the log at most every 10 seconds per queue. Error events have priority: an arriving error event takes the place of the oldest ordinary event, and ordinary events never displace error events. Only a queue full of error events drops them, according to its policy, so the queue never holds more than its size.

A queue that drops cannot be placed inside an ensemble branch, because the ensemble needs a result from every branch for each event; put it on the ensemble node instead. A queue has an effect only in flows that carry many events (stream sources, asynchronous HTTP, WebSocket connections); in HTTP request/reply mode every request has a flow of its own, so a queue there never drops. A WebSocket source that replies to its clients (no `output`) runs one flow per connection, and a dropped message would leave its client waiting for a reply: a queue that drops is refused there. The application refuses both cases at start-up.

### Service Node
Applies a specific service transformation (e.g., HTTP call, WebSocket message).

**Configuration:**
- `type`: "service"
- `name` (string): Optional node name
- `config`:
  - `kind` (string): Service type ("http", "websocket", "openinference", "openai", "transform", "media")
  - `spec`: Service-specific configuration

#### HTTP Service
Makes HTTP requests.

**Spec Configuration:**
- `url` (string): Target URL
- `method` (string): HTTP method (default: "POST")
- `params` (map[string]string): Query parameters appended to the URL
- `forward_params` ([]string): Query parameters of the original request to append to the URL as well (`"*"` for all). Not specified: none. A configured `params` entry wins over a forwarded parameter of the same name.
- `headers` (map[string]string): HTTP headers sent with every request; they override forwarded headers of the same name
- `forward_headers` ([]string): Which headers of the original request are passed to the service (names are case-insensitive). Omitted: all headers. An explicit empty list (`[]`): none. A list: exactly those names (`"*"` for all). See [Header forwarding](#header-forwarding).
- `num_instances` (int): Number of concurrent instances (default: 1)
- `input_template` (string): Optional Go text template for input data
- `output_template` (string): Optional Go text template for output data; applied to successful responses only
- `input_expr` (string): Optional [expression](#expressions) over the incoming event that produces the request body, as an alternative to `input_template`. The request's `Content-Type` follows the result (JSON or text) unless `headers` sets one. Bytes (`base64.decode(body.image_b64)`) are sent as `image/jpeg` or `image/png` when they are such an image, read from their header, and as `application/octet-stream` otherwise.
- `output_expr` (string): Optional [expression](#expressions) over the service's response (its body, headers and status) that produces the body of the resulting event, as an alternative to `output_template`; applied to successful responses only
- `max_retries` (int): Retries after a connection failure or a retryable status (default: 0)
- `retry_on` ([]int): Response status codes that are retried (default: `[500, 502, 503, 504]`)
- `retry_backoff_ms` (int): Initial back-off between retries in ms; doubles each attempt, capped at 10 s (default: 100). A retried response with a `Retry-After` header (a 429 or a 503, typically) is retried no sooner than it says, within the same cap of 10 s; when that wait would end after the deadline of the event, the response is returned instead of waiting.
- `timeout` (int): Time allowed for one attempt, in seconds: sending the request and reading the whole response (default: 30)
- `circuit_breaker`: Optional; stops calling a service that keeps failing. See [Circuit breaker](#circuit-breaker).

A response with status ≥ 400 (after retries) becomes an error event carrying the upstream status and body; a service that cannot be reached yields status 502, a timeout 504. See [Error handling](#error-handling).

##### Header forwarding

The request sent to a service carries, in increasing order of precedence:

1. The headers of the **original request** selected by `forward_headers`. They are taken from the event's origin (see [Events and correlation](#events-and-correlation)), so every node of a flow can receive the caller's headers, not only the first one. For stream sources these are the metadata headers of the source event, for example `X-Frame-Number` or `X-Audio-Sample-Rate`.
2. `Content-Type` of the event being sent, because it describes the body: the caller's content type at the first node, the previous service's response content type afterwards.
3. `X-Event-Id`, the ID of the event being processed (see [Events and correlation](#events-and-correlation)).
4. The node's configured `headers`.

`forward_headers` has three forms:

| Setting | Headers of the original request that are forwarded |
|---------|------------------------------------------------------|
| not specified | all |
| `forward_headers: []` | none |
| `forward_headers: ["X-Tenant", "Accept"]` | only the named ones (`"*"` stands for all) |

"All" includes the caller's credentials (`Authorization`, `Cookie`, API keys), and they reach **every** node that does not restrict forwarding, not only the first. Give a list, or an empty one, on nodes that call services which should not receive them:

```yaml
spec:
  url: "http://third-party-model:5000/predict"
  forward_headers: []                # nothing from the caller
  headers:
    Authorization: "Bearer ${MODEL_API_KEY}"
```

The response headers of one service are never sent as request headers to the next (apart from `Content-Type` as described above). Connection and framing headers (`Host`, `Content-Length`, `Accept-Encoding`, `Expect`, hop-by-hop headers) are never forwarded.

##### Circuit breaker

A node with a `circuit_breaker` stops calling its service after a run of failures, so that events fail immediately instead of each waiting for a timeout, and the service is left alone to recover:

```yaml
spec:
  url: "http://model:5000/predict"
  timeout: 5
  circuit_breaker:
    failure_threshold: 5     # consecutive failed calls that open the circuit
    reset_timeout: 30        # seconds before one trial call is let through (default: 30)
```

A call fails, for this purpose, when the service cannot be reached, times out, or answers with a status ≥ 500 (after the node's retries); a 4xx answer means the service is working, and so does any answer received in time, even just as the deadline passes. A call cut short by the request's own deadline (the HTTP source's `process_timeout`) counts as a failure only if the call had a fair chance: at least the node's own `timeout`, or half of the request's `process_timeout`, whichever is less. The `process_timeout` is counted from when the request arrived, so the time spent uploading its body counts as used. A call that starts with little time left because earlier steps used it up counts neither way, so a slow step does not open the circuit of the steps after it. A call abandoned because the caller went away counts neither way either. An outcome counts only for the state the circuit was in when the call started: a slow call let through before the circuit opened cannot close it, or let a second trial call through, when it finally ends. While the circuit is open, events get an error with status 503 without the service being called. After `reset_timeout` one trial call is made: success closes the circuit, failure keeps it open for another period. The breaker belongs to the node and is shared by all its flows. Its state and the number of rejected events are available as [metrics](#metrics). The OpenInference node supports the same setting.

#### OpenInference Node
Integrates with Open Inference Protocol v2 servers (for example Triton Inference Server or KServe) to perform model inference.

**Spec Configuration (under `config.spec`):**
- `address` (string): server address (host:port) (required)
- `model_name` (string): model name to call (required)
- `model_version` (string): optional model version
- `num_instances` (int): number of parallel workers (default: 1)
- `timeout` (int): request timeout in seconds (default: 30)
- `protocol` (string): `grpc` (default) or `rest`
- `input_tensor_spec` ([]): list of input tensor specs (name, datatype, shape), at least one (required). A fully specified shape is sent as configured when the data holds exactly that many elements; `-1` dimensions are resolved from the data (all but the last become 1, so `[-1, -1]` yields `[1, N]`). If the data does not fit the configured shape a flat `[1, N]` shape is sent and a warning is logged.
- `output_tensor_spec` ([]): optional, and not used to read the response: every output of the response is returned, whatever it lists. An entry that is given must have a datatype and a shape. (A tensor spec also accepts `data_field`, which is not used.)
- `params` (map): parameters sent to the model with every request. Values may be strings, booleans or numbers. The protocol has string, boolean and integer parameters only: whole numbers are sent as integers, fractional numbers as text (`0.75` becomes `"0.75"`). Other values (lists, maps) are rejected at start-up.
- `input_templates` / `output_template`: optional templates for input/output transformation. A template for a tensor must produce a flat JSON array (or a single value) whose elements match the tensor's data type; anything else is an error.
- `input_exprs` / `output_expr`: optional [expressions](#expressions), as an alternative to the templates. `input_exprs` is a list of `name` (an input tensor) and `expr`: the expression produces the tensor's data from the incoming event, as a tensor (`pixels(body)`, `parts.features`), as bytes (the raw contents of the tensor, for example `base64.decode(body.image_b64)`) or as a flat list of values or a single value. A result that cannot be the data of the tensor (an image, text where numbers are expected) is an error of the expression: status 422. `output_expr` produces the body of the resulting event from the response document. A tensor has a template or an expression, not both.

**Tensors carried by the event.** An input that has neither a template nor an expression is taken from the event when the event carries a [tensor](#images-audio-and-tensors) for it: a named part with the name of the input, or the content of the event when that is a tensor (for the input of the same name, or for the only input of the model). Such a tensor is sent in its raw form, without passing through JSON. Its data type must be the one configured for the input. Its shape is sent as it is when it agrees with the configured shape (`-1` matches any size), with a leading `1` when the configured shape has one more dimension in front, and as the configured shape when that has no `-1` and holds the same number of elements.

The output tensors of the model are attached to the resulting event as named parts, named like the outputs, next to the JSON document in the body. The output of one model is therefore the input of the next when the names match, and `output_expr` can read them (`parts.probabilities.shape`).

A video frame reaches a model as a tensor of its pixels, without being encoded as a JPEG on the way:

```yaml
- type: "service"
  name: "segmenter"
  config:
    kind: "openinference"
    spec:
      address: "triton:8001"
      model_name: "segmenter"
      input_tensor_spec:
        - name: "image"
          datatype: "UINT8"
          shape: [1, -1, -1, 3]
      output_tensor_spec:
        - name: "mask"
          datatype: "UINT8"
          shape: [1, -1, -1]
      input_exprs:
        - name: "image"
          expr: 'pixels(body)'
```
- `max_retries` (int), `retry_backoff_ms` (int): retries on transient failures (default: 0 retries, 100 ms); the back-off doubles each attempt, capped at 5 s
- With `protocol: grpc` the connection is not encrypted (no TLS). With `protocol: rest` the request goes to `/v2/models/<model_name>/infer` and `model_version` is sent in the request document, not in the path
- `circuit_breaker`: optional, see [Circuit breaker](#circuit-breaker)

Failures are reported with a status that tells whose they are: 502 when the server cannot be reached, 504 on a timeout, 429 when it is overloaded, 500 for an internal error, and the corresponding 4xx when the server refused the request (invalid argument, model not found, ...).

**Usage:**
```yaml
- type: "service"
  name: "triton-inference"
  config:
    kind: "openinference"
    spec:
      address: "triton:8001"
      model_name: "resnet50"
      num_instances: 4
      protocol: "grpc"
      input_tensor_spec:
        - name: "input"
          datatype: "FP32"
          shape: [1, 3, 224, 224]
      output_tensor_spec:
        - name: "output"
          datatype: "FP32"
          shape: [1, 1000]
```

#### OpenAI Node
Calls a service that speaks the OpenAI API: chat completion, embeddings, speech recognition and synthesis, and the other operations below, as served by vLLM, KubeAI, Ollama, llama.cpp, LiteLLM or a hosted provider. On DigitalHub, the `vllmserve-text`, `vllmserve-speech`, `vllmserve-pooling`, `kubeai-text` and `kubeai-speech` runtimes serve this API. The node builds the request of its operation from the event, sends pictures and audio in the form the API has for them, and reads the answer as the whole document, as its text, or as the JSON in its text.

```yaml
- type: "service"
  name: "describe"
  config:
    kind: "openai"
    spec:
      base_url: "${OPENAI_BASE_URL:-http://localhost:11434/v1}"
      api_key: "${OPENAI_API_KEY:-}"
      model: "gemma3"
      params:
        max_tokens: 200
        temperature: 0
      messages:
        - role: "system"
          content: "You describe pictures for a search index, in one sentence."
        - role: "user"
          content:
            - text: "What is in this picture?"
            - expr: 'body'                    # the picture the event carries
      output: "text"
```

**Spec Configuration:**
- `base_url` (string): Address of the API up to and including its version, such as `https://api.openai.com/v1` or `http://vllm:8000/v1` (required). Query parameters in it are kept.
- `operation` (string): What is called (default: `chat`). See the table below.
- `path` (string): Path appended to `base_url` in place of that of the operation, for a server that serves it elsewhere.
- `api_key` (string): Sent as `Authorization: Bearer <key>`; empty: not sent (local servers need none). Write it as an [environment variable](#environment-variable-interpolation), `"${OPENAI_API_KEY:-}"`: a placeholder whose variable is not set is refused at start-up rather than sent as the key. The key is not logged, not recorded in traces, and not part of error messages.
- `model` (string): The model to call: the `model` field of every request, whatever an `input_expr` gives.
- `params` (map): Fields of the request, under the names the API gives them (`temperature`, `max_tokens`, `response_format`, `tools`, `dimensions`, ...), sent as they are. The node does not check them: a parameter only one server knows works, and a misspelled one is refused by the server.
- `param_exprs` (map): Fields of the request computed from the event: a field name and an [expression](#expressions), such as `input: 'body.texts'`.
- `messages` ([]): The messages of a chat request, written as text and expressions (see below). `chat` and `responses` (as its `input`).
- `input_expr` (string): Expression giving the whole request as a map, such as the request of a caller (`'body'`). The fields above are then added to it (see below).
- `image_detail` (string): `auto`, `low` or `high`: the `detail` of the image parts the node builds. Omitted: not sent.
- `max_media_items` (int): Largest number of pictures and audio items that the messages of one request carry as content parts (default 16). More makes the event fail (422). A file uploaded as a form field does not count.
- `stream` (bool): Ask for the answer as a stream, and assemble it into the document the service gives without one (`chat` and `completion` only; default false). See "Streamed answers" below.
- `output` (string): What the result is: `response` (default), `text`, `json`, or `tensor` (embeddings only). See below.
- `tensor_name` (string): The name of the tensor of `output: tensor` (default `embeddings`): name it like the input of the model that takes it.
- `output_expr` (string): Expression over the result that produces the content of the resulting event.
- `output_part` (string): Store the result as the [named part](#images-audio-and-tensors) of this name and leave the content of the event as it is (a caption next to the frame it describes).
- `headers` (map[string]string): Headers of every request (`OpenAI-Organization`, the `api-key` of an Azure deployment). They override the others, `Authorization` included. A redirect is followed only to the same scheme and host as `base_url`: a redirect elsewhere is not followed, so that these headers and the request (prompts, pictures, audio) do not go there, and the event fails with 502, naming where the service sent it. On the same host, a 307 or 308 redirect is followed with the same request; a 301, 302 or 303 is followed, as HTTP clients do, by a GET without a body, which an API endpoint usually answers with 404 or 405: that status, not the redirect, is then what the graph sees. A 3xx that is not followed for another reason (300, 304, no `Location`) also fails with 502.
- `query` (map[string]string): Query parameters of every request (`api-version`).
- `forward_headers` ([]string): Headers of the original request passed to the service. **Omitted: none**, unlike the HTTP node: a model provider should not receive the caller's credentials or cookies.
- `num_instances` (int): Calls in parallel (default 1).
- `timeout` (int): Time allowed for one attempt, in seconds: sending the request and reading the whole answer (default 60). With `stream`, the time allowed for the first piece of the answer and then between two pieces. A model that is scaled to zero, or generates long answers on a CPU, needs more; keep the HTTP source's `process_timeout` above it, as it bounds the whole call.
- `max_retries`, `retry_on`, `retry_backoff_ms`: As for the [HTTP Service](#http-service). `retry_on` defaults to `[429, 500, 502, 503, 504]`: a 429 is retried, after the time its `Retry-After` header asks for. A stream that has begun is not retried.
- `circuit_breaker`: See [Circuit breaker](#circuit-breaker). A 429 does not count as a failure: the service is working.
- `max_tokens_per_minute` (int): Refuse events while the service has reported this many tokens (input and output) for the calls of the node in the last minute. See "Token limit" below. Omitted: no limit.

| `operation` | Path | Requires | `output: text` is |
|---|---|---|---|
| `chat` | `/chat/completions` | `model`, `messages` | `choices[0].message.content` |
| `responses` | `/responses` (the Responses API) | `model`, `input` (`messages` gives it) | The `output_text` parts of the `message` items of `output` |
| `completion` | `/completions` | `model`, `prompt` | `choices[0].text` |
| `embeddings` | `/embeddings` | `model`, `input` | — |
| `moderation` | `/moderations` | `input` | — |
| `rerank` | `/rerank` (vLLM, KubeAI; not an operation of OpenAI) | `model`, `query`, `documents` | — |
| `image_generation` | `/images/generations` | `prompt` | — |
| `transcription` | `/audio/transcriptions`, a multipart form | `model`, `file` | `text`, or the answer itself when `response_format` is `text`, `srt` or `vtt` |
| `translation` | `/audio/translations`, a multipart form | `model`, `file` | As for `transcription` |
| `speech` | `/audio/speech` | `model`, `input`, `voice` | — (the answer is audio) |

At start-up the node refuses a field set in two places (`model` and `params.model`, a name in both `params` and `param_exprs`), `stream` and `stream_options` in `params` or `param_exprs` (the `stream` setting of the node asks for a stream), `messages` or `output: text` on an operation without them, `output: json` on an operation whose text is not written by a model (only `chat`, `responses` and `completion` have one), `output: tensor` on another operation than `embeddings`, and an operation whose required fields are set nowhere. With `input_expr`, the required fields are checked when the event arrives: a request without them fails with 422 before the service is called.

**Uploads.** `transcription` and `translation` send their request as a multipart form (`multipart/form-data`), field by field, in the order of their names:

| Value of a field | Sent as |
|---|---|
| An audio buffer | A file `audio.wav`: the audio in a WAV container |
| Bytes | A file named by what they are: `audio.wav`, `audio.mp3`, `audio.flac`, `audio.ogg`, `audio.m4a`, `audio.webm`, `image.jpg`, `image.png`, read from their first bytes, or else from the content type of the event. Servers choose their decoder by the extension. Bytes of no known type fail the event (422) |
| An image | A file `image.jpg` or `image.png` |
| A string, a number, a boolean | A text field |
| A list | The field repeated, as `name[]`: `timestamp_granularities: [word, segment]` |
| A map | A text field holding its JSON |

`file` must be one file: an audio buffer, the bytes of an upload (`param_exprs: {file: 'body'}`), or the WAV file of a [media node](#media-node)'s `wav` operation. Text, or a list, fails the event (422) before the service is called.

```yaml
- type: "service"
  name: "transcribe"
  config:
    kind: "openai"
    spec:
      base_url: "http://speaches:8000/v1"
      operation: "transcription"
      model: "Systran/faster-whisper-small"
      params: {language: "de"}
      param_exprs: {file: 'body'}           # the audio of the event
      output: "text"
```

**Speech.** The answer of `speech` is audio: the result is its bytes, with the content type of the response (`audio/mpeg` for MP3, the default of most servers; `response_format` in `params` chooses another). A graph that replies to its caller returns it as it is; with `output_part` it travels next to the text it says.

**Messages.** An entry of `messages` is a message, or an expression that gives messages:

```yaml
messages:
  - role: "system"
    content: |
      You answer questions about the documents of a public office.
  - expr: 'body.history'                  # earlier turns: a message (a map) or a list of them
  - role: "user"
    content:
      - text: "Answer from this page only."
      - expr: 'parts.page'                # a picture
      - expr: '"Question: " + body.question'
```

A message written in the graph has `role` and `content` and no other key; an entry with `expr` has nothing else. `content` is a string, or a list of entries with `text` (literal text) or `expr` (an expression). **Text is literal**: a prompt may contain braces, quotes and dollar signs, and is never searched for placeholders. What depends on the event is an expression. When every entry of a message gives text, the content is sent as one string, the entries joined by a line break, as some models take only a string; otherwise it is a list of content parts.

**The Responses API.** With `operation: responses` the messages are sent as the `input` of the request, and their content parts have the types of that API: `input_text`, `input_image` (the picture as a data URL in `image_url`) and `input_audio` (the audio as a data URL in `audio_url`; any audio file the node recognises, not only WAV and MP3). The text of an `assistant` message (an earlier turn of a conversation) is `output_text`, as the API takes only that there; a content that is all text is sent as one string, for every role. An `assistant` message takes text only: a picture or audio in one fails the event (422) before the call. A system message can be given as `instructions` in `params`; `previous_response_id` and `store` are passed through as any other field. `input` may also be one string. Answers are not streamed (`stream` is for `chat` and `completion`). The finish reason of an answer is the `reason` of its `incomplete_details`, or else its `status`: Ollama reports an answer cut at `max_output_tokens` as `completed`, where the OpenAI API says `incomplete` with the reason `max_output_tokens`.

**Pictures and audio.** The node sends what an expression gives by its type. This applies to the content of every message, whether it comes from `messages`, `param_exprs` or `input_expr`. For `chat`:

| Value | Sent as |
|---|---|
| A string | A text part |
| An image (a [part](#images-audio-and-tensors), or bytes that are a JPEG or a PNG) | An `image_url` part with a data URL (`data:image/jpeg;base64,...`), and `detail` when `image_detail` is set. A decoded video frame is encoded once, as a JPEG |
| An audio buffer | An `input_audio` part, the audio wrapped in a WAV file |
| Bytes that are a WAV or an MP3 file | An `input_audio` part, as they are |
| A list (the crops of a picture, say) | Its elements, each converted, in order |
| A map | Sent as it is: a content part written by hand, for what the node has no rule for (a picture by its address, the `video_url` part of vLLM) |
| Anything else (a number, a tensor, `null`, other bytes) | An error of the event (422). Write `string(body.count)` for a number |

Elsewhere in a request a picture, an audio buffer or bytes are base64 strings, and a tensor its JSON object, as in the result of any [expression](#results).

**Streamed answers.** With `stream: true` the node sends `"stream": true` and `"stream_options": {"include_usage": true}`, reads the answer as it arrives (server-sent events), and builds the document the service would have given without streaming: the content, reasoning text and tool calls of every choice joined, the finish reason, the usage. Everything after that (`output`, `output_expr`, the headers, the metrics) is as without a stream. What streaming changes:

- `timeout` bounds the silence of the service, not the whole answer: a long answer that keeps coming is not cut, and a model that stops sending is given up on after `timeout` seconds (504).
- The time to the first piece of the answer is measured (`servicegraph_openai_first_token_seconds`), and marked on the span.
- Retries apply until the service answers. A stream that breaks once it has begun is not retried: the event fails with 502, as it does for a stream that ends before its `[DONE]`, or reports an error.
- A service that answers without a stream all the same (some servers ignore the request for one) is read as it is.

The reply of the graph is still one document: streaming is how the node reads the answer, not how the graph returns it.

**Token limit.** With `max_tokens_per_minute`, the node counts the tokens its service reports (`usage`, input and output) for its calls of the last minute, across all its flows. While they reach the limit, an event is refused without calling the service: status 429, with a `Retry-After` header that says when enough tokens will have expired (the HTTP source returns it to its caller). The limit is checked before each call against the calls that ended: calls in flight together can go beyond it by their own tokens. A service that reports no usage cannot be limited; the node logs a warning once. The body of the refusal is in the error format of the API (`{"error": {"message": ..., "type": "rate_limit_exceeded", "code": "rate_limit_exceeded"}}`), so an OpenAI client behind the graph reads it as a rate limit. Refused events are counted in `servicegraph_openai_limited_total` only: they are not processed by the node, and are not in its `servicegraph_node_events_total`. On a stream, refused events are error events: a [queue](#node-queue) that drops, or a larger `frame_interval`, keeps them few.

**The request** is built in layers; a later one replaces a field an earlier one set: `input_expr`; `params`, for the fields the request does not have yet (so they are defaults under a caller's request); `param_exprs`; `messages`; `model`. Without `input_expr` the body of the event is sent only where an expression names it. A request from `input_expr` that asks for a stream (`"stream": true`, or the text `"true"`) fails with 400, also when the node itself streams: the graph answers an event with one document, which a client expecting a stream could not read.

**The result**, by `output`:

| `output` | Result | Content type |
|---|---|---|
| `response` | The answer as the service gave it: the response document, the text of a transcription asked as text, the audio of `speech` | That of the answer |
| `text` | The text of the answer (see the table above) | `text/plain` |
| `json` | The JSON in the answer: the whole text when it is JSON, otherwise the first Markdown code fence in it that holds JSON (models put JSON in a fence, often with an explanation after it). Any JSON value is accepted, not only an object or an array: an answer `42` or `"yes"` is JSON. An answer without JSON is an error with status 502: the service did not give what was asked. Ask for the JSON you want with `response_format` in `params` (a schema), and test its fields after the node | `application/json` |
| `tensor` | The vectors of `embeddings`, in the order of the inputs, as one `FP32` [tensor](#images-audio-and-tensors) of shape `[inputs, dimensions]` named `tensor_name`. The node asks for them as base64 (`encoding_format: base64`, unless `params` sets another), and reads lists of numbers too | `application/json` (the tensor's JSON object, when serialized) |

With `tensor`, the result goes to an [OpenInference node](#openinference-node) as it is, without passing through JSON: a model that takes embeddings as an input named like the tensor receives their raw floats.

With `text` and `json`, an answer without text (the model called tools, or the content was filtered) is an error with status 502 naming its `finish_reason`; use `response` for a model given tools. `output_expr` is then evaluated over the result: `body` is the document, the text (a string, also when it looks like JSON) or the parsed JSON; `headers` and `status` are those of the response; `parts` and `origin` those of the event. Embeddings, one vector per input in order: `output_expr: 'body.data.map(d, d.embedding)'`. A generated picture: `output_expr: 'image(base64.decode(body.data[0].b64_json))'`.

The result carries the headers of the response, and four of its own, when the document has them: `X-OpenAI-Model` (the model that answered), `X-OpenAI-Finish-Reason` (`stop`, `length`, `tool_calls`, ...), `X-OpenAI-Input-Tokens` and `X-OpenAI-Output-Tokens`. An answer cut at `max_tokens` is not an error; a [switch](#switch-node) can test `headers["x-openai-finish-reason"] == "length"`. The tokens are also counted in the `servicegraph_openai_tokens_total` [metric](#metrics), and calls are traced with the `gen_ai.*` attributes of the OpenTelemetry conventions.

Failures: an expression that fails, or a value with no form in a message, 422; a streamed answer that breaks, ends early or reports an error, 502, and a service silent for `timeout` while streaming, 504; a caller's request that asks for a stream, 400; the service unreachable, 502, or no answer in time, 504; an answer with status ≥ 400, that status with the body of the service (the error object of the API, which the HTTP source returns to its caller unchanged); an answer that is not the JSON of the operation, a `speech` answer that is not audio, or an answer that is not what `output` asks for, 502.

**Model output is data.** Where an answer decides a route, ask for a schema (`response_format` with `json_schema`), read it with `output: json`, and test fields with a closed set of values (`body.category == "billing"`), never free text. A small model answers a schema better when the field it reasons in comes before the one that decides. See the [examples](examples/README.md): `vision-chat`, `rag`, `llm-triage`, `llm-gateway`, `voice-assistant`, `audio-chat`, `pipeline-vlm.yaml` of `label_replacement` and `pipeline_openai.yaml` of `asr`.

#### WebSocket Service
Sends WebSocket messages.

**Spec Configuration:**
- `url` (string): WebSocket URL (required)
- `msg_type` (int): Message type, 1 for text or 2 for binary (required)
- `params` (map[string]string): Query parameters appended to the URL
- `headers` (map[string]string): HTTP headers for the opening handshake
- `input_template` (string): Optional Go text template for input data
- `output_template` (string): Optional Go text template for output data
- `input_expr` (string): Optional [expression](#expressions) over the incoming event that produces the message to send, as an alternative to `input_template`
- `output_expr` (string): Optional [expression](#expressions) over a received message that produces the body of the resulting event, as an alternative to `output_template`. A message has no content type: `body` is the decoded JSON when the message is a JSON object or array. A message the expression fails on becomes an error event (status 422) instead of a result. Likewise, a message the `output_template` fails on becomes an error event, with status 500.
- `max_retries` (int): Reconnection attempts after a connection failure; 0 = no reconnect, a negative value = unlimited (default: 0)
- `retry_backoff_ms` (int): Initial back-off between reconnection attempts in ms; doubles each attempt, capped at 30 s (default: 1000)

When the connection fails, the node reconnects once, whichever of its reader and writer notices first. An input it cannot send becomes an error event for that input: status 500 when the input template fails, 422 when the input expression fails, 502 when the write fails even after reconnecting or the session is over (reconnection failed, or the application stopped it). Replies the service owed on a lost connection are lost with it. With `max_retries: -1` the node keeps reconnecting until the application's run ends, when its sessions are closed. The first connection of a session, made when its flow is built, also gives up when the flow is no longer wanted: in HTTP request/reply mode when the request's `process_timeout` expires (the caller gets 504), otherwise when the application is asked to stop.

#### Transform Node
Rewrites the event with [expressions](#expressions), without calling a service. Use it to reshape data between two services, or to set headers.

**Spec Configuration:**
- `expr` (string): Expression that produces the body of the resulting event. Omitted: the body is passed on unchanged.
- `headers` (map[string]string): Expressions, by header name, each producing the value of a header (a string or a number). The other headers of the event are kept.
- `parts` (map[string]string): Expressions, by part name, each producing a [named part](#images-audio-and-tensors) of the resulting event: an image, a tensor, or any other value later nodes should find in `parts`. The other named parts of the event are kept.
- `num_instances` (int): Number of events transformed in parallel (default: 1, which also keeps events in order)

At least one of `expr`, `headers` and `parts` is required. Content that is an image, an audio buffer or a tensor is passed on as it is: a node that only sets headers or parts on a video frame does not encode it. The resulting event keeps the ID, origin, status and query parameters of the incoming one. Error events from earlier nodes pass through untouched.

```yaml
- type: "service"
  name: "confident-detections"
  config:
    kind: "transform"
    spec:
      expr: |
        with(body, "detections", body.detections.filter(d, d.score > 0.5))
      headers:
        X-Detections: 'size(body.detections)'
```

#### Media Node
Works on images and audio without calling a service: crop, resize, blur, conversion to a tensor, resampling and so on. It replaces the services that exist only to prepare data for a model or to cut, blur or convert what a model returned.

A node applies a list of **operations**, in order, to one value: by default the content of the event. The operations are native code. What changes from event to event, such as the boxes to crop, is given as [expressions](#expressions).

**Spec Configuration:**
- `ops` ([]): The operations. An element is the name of an operation without parameters (`decode`) or a map with one key, the name, whose value holds the parameters (`resize: {width: 224, height: 224}`).
- `input` (string): Expression giving the value the operations work on, for example a [named part](#images-audio-and-tensors) (`parts.image`) or an image inside a JSON body (`base64.decode(body.image_b64)`). Omitted: the content of the event.
- `output_part` (string): Store the result as the named part of this name and leave the content of the event as it is. Omitted: the result becomes the content of the event.
- `num_instances` (int): Number of events processed in parallel (default: 1, which also keeps events in order)

The list is checked when the application starts: an unknown operation or parameter, or an operation that cannot follow the one before (a crop after a conversion to a tensor), stops it. An operation that fails for an event (a picture that cannot be decoded or is larger than the [size limit](#images-audio-and-tensors), a box outside the picture) makes that event an error with status 422 that names the node and the operation.

Example: cut the detected objects out of a picture, bring them to one size and make the batch tensor a classifier takes.

```yaml
- type: "service"
  name: "crops-to-tensor"
  config:
    kind: "media"
    spec:
      input: 'parts.image'
      ops:
        - crop:
            boxes: 'body.detections.filter(d, d.score > 0.5).map(d, d.box)'
        - resize: {width: 224, height: 224}
        - to_tensor:
            name: "input__0"
            scale: 0.00392156862745098        # 1/255
            mean: [0.485, 0.456, 0.406]
            std: [0.229, 0.224, 0.225]
      num_instances: 4
```

The result, a tensor named `input__0` of shape `[N, 3, 224, 224]`, is the content of the event, and an [OpenInference node](#openinference-node) after it sends it to the model input of that name as it is.

A picture with no detection gives no crops, and `to_tensor` refuses an empty batch (422), as most inference servers would. Route such events around the node with a [switch](#switch-node):

```yaml
- type: "switch"
  nodes:
    - type: "sequence"
      when: 'size(body.detections.filter(d, d.score > 0.5)) > 0'
      nodes:
        - type: "service"
          name: "crops-to-tensor"       # the node above
          # ...
    - type: "service"                   # default branch: nothing to classify
      name: "no-detections"
      config:
        kind: "transform"
        spec:
          expr: '{"labels": []}'
```

##### Image operations

An image operation takes an image, or a list of images (it then works on each). The exceptions are the parameters given for the event, in the coordinates of one picture: the boxes of `crop`, the `regions` of `blur` and `pixelate`, and the `boxes` and `labels` of `draw_boxes`. They cannot apply to each image of a list, so an operation with one of them after a `crop` with `boxes` (directly or through operations that keep the list, such as `resize`) is refused at start-up, and a list that arrives only with the event makes it fail (422). `blur` and `pixelate` without `regions` work on each image of a list whole. To cut, blur or annotate the crops one by one, process them in a [foreach node](#foreach-node). Bytes that encode an image (JPEG, PNG) are decoded when an operation needs the pixels.

| Operation | Parameters | Result |
|---|---|---|
| `decode` | — | The image, decoded. Rarely needed: it reports bytes that are not an image here instead of at the first operation that needs the pixels. |
| `encode` | `format`: `jpeg` (default; also written `jpg`) or `png`; `quality`: 1–100 for JPEG (default 80) | The image in that format |
| `crop` | `box`, or `boxes`; `format`; `normalized`; `max_boxes` | With `box`, one image; with `boxes`, a list of images, one per box. Takes one image, not a list |
| `resize` | `width`, `height` (with mode `stretch` one may be omitted and then follows from the shape of the image; the other modes need both); `mode`; `interpolation`: `bilinear` (default), `nearest`, `bicubic`; `pad_color`: `[r, g, b]` | The image at the new size |
| `color` | `to`: `gray` or `rgb` | The image in gray, or in colour |
| `blur` | `sigma` (pixels) or `kernel` (odd size, as in OpenCV); `regions`; `format`; `normalized`; `max_boxes` | The image with the regions (default: all of it) blurred |
| `pixelate` | `block`: size of the blocks, at least 2 (default 16); `regions`; `format`; `normalized`; `max_boxes` | The image with the regions (default: all of it) in blocks of one colour |
| `draw_boxes` | `boxes`; `labels`: one text per box; `color`: `[r, g, b]` (default green); `thickness` (default 2); `format`; `normalized`; `max_boxes` | The image with the boxes outlined and labelled |
| `to_tensor` | `name`; `dtype`: `FP32` (default), `FP16`, `UINT8`; `layout`: `NCHW` (default), `NHWC`, `CHW`, `HWC`; `order`: `rgb` (default), `bgr`, `gray` (the three in upper or lower case); `scale`; `mean`; `std` | A tensor |
| `from_tensor` | `layout`; `order`: `rgb` (default) or `bgr`; `scale` | The image a tensor holds (the output of a model that produces a picture) |

- **Boxes** (`box`, `boxes`, `regions`) are given literally or, as a string, as an expression: `boxes: 'body.detections.map(d, d.box)'`. A box is a list of four numbers, `[left, top, right, bottom]` (`format: xyxy`, the default) or `[left, top, width, height]` (`format: xywh`), or a map with the keys `xmin, ymin, xmax, ymax`, `x1, y1, x2, y2` or `x, y, width, height` (or `w`, `h`). With `normalized: true` the numbers are fractions of the size of the image. A box partly outside the image is cut to it; one that covers no pixel of it is an error for `crop` and is ignored by the others. An empty list of boxes gives `crop` an empty list of images. A box whose right or bottom edge comes before its left or top edge (in `xywh`, a negative width or height) is an error for every operation: it is not swapped. One operation takes at most `max_boxes` boxes for one event (default 1024); more makes the event fail (422).
- **`resize` modes** for an image of another shape than `width` × `height`: `stretch` (default) distorts it; `fit` makes it as large as fits inside; `fill` makes it cover the size and cuts what sticks out; `letterbox` fits it and pads to the size with `pad_color` (default black).
- **`to_tensor`** computes `(pixel × scale − mean) / std` per channel, with pixel values from 0 to 255: `scale: 0.00392156862745098` (1/255) gives what torchvision's `ToTensor` gives, and `mean`/`std` what its `Normalize` does. `scale` defaults to 1. A `UINT8` tensor holds the pixel values as they are. With a layout that starts with `N` the tensor is a batch: of one image, or of the images of a list, which must have one size (resize them first).
- **`blur`** blurs each region on its own, so nothing outside a region bleeds into it. With `kernel` and no `sigma` the blur is OpenCV's for that kernel size: `kernel: 51` is `cv2.GaussianBlur(roi, (51, 51), 0)`. For a kernel of 3, 5 or 7 that means OpenCV's fixed kernels (`[1, 2, 1] / 4` for 3), as OpenCV uses them, and not a kernel computed from a sigma.

A list of images is serialized as a JSON array of base64 strings, and in an expression it is a list: `{"images_b64": parts.crops}`. To process its elements one by one, for example to call a service once per crop, put the nodes in a [foreach node](#foreach-node).

The operations give what Pillow, OpenCV and torchvision give for the same input: cropping and the conversion to a tensor exactly, resizing, blurring and gray conversion within one or two levels out of 255 per pixel value. Decoding a JPEG differs slightly more from libjpeg, where colours change sharply (on photographs less than one level on average).

##### Audio operations

Audio operations take the audio buffer of the [RTSP source](#rtsp-source), which knows its sample rate, sample size and channels, or a WAV file (an upload, the answer of a speech service), which they read into one: integer PCM of 8 to 32 bits or 32-bit floats, in the plain or the extensible format.

| Operation | Parameters | Result |
|---|---|---|
| `resample` | `rate`: the sample rate to produce, in Hz | The audio at that rate |
| `pcm` | `format`: `s16` (16-bit integers) or `f32` (32-bit floats from −1 to 1); `channels`: `mono` | The audio in that sample format, or mixed down to one channel |
| `pad_or_trim` | `seconds`, or `samples` | The audio at exactly that length: cut, or padded with silence |
| `vad` | `threshold_db`, at most 0 (default −40); `min_speech_ms` (default 200); `frame_ms` (default 20) | The audio as it is, **or nothing**: audio with less speech than `min_speech_ms`, or with no speech at all, is dropped |
| `wav` | — | The audio as a WAV file (bytes), for a service that expects one. No operation takes a WAV file: `wav` comes last |
| `to_tensor` | `name`; `dtype`: `FP32` (default; samples from −1 to 1) or `INT16` | A tensor of shape `[frames]`, or `[frames, channels]` |

- **`resample`** uses a polyphase filter and gives the result of `scipy.signal.resample_poly`. Every event is resampled on its own, with silence assumed before and after it. The result is 16-bit integer PCM whatever the size of integer samples it was given (8, 24 or 32 bits), and 32-bit floats when it was given floats: follow it with `pcm` for another format.
- **`vad`** measures the level of the audio in frames of `frame_ms` and counts as speech the frames above `threshold_db` (in dB relative to full scale). When they add up to less than `min_speech_ms`, the node emits nothing for the event. Audio without a single speech frame is always dropped: `min_speech_ms: 0` passes any audio with some speech in it. Such a node cannot be used where every event must be answered: the application refuses, at start-up, a graph that replies to its caller (no `output`), and an ensemble branch or a foreach body that contains one.
- The `X-Audio-Sample-Rate`, `X-Audio-Bit-Depth`, `X-Audio-Sample-Format` (`int` or `float`) and `X-Audio-Channels` headers of the event describe the last audio of the operations, also when the result is no longer audio: after `resample` then `wav` or `to_tensor`, they give the new sample rate. They are set when the result becomes the content of the event, not with `output_part`.

```yaml
- type: "service"
  name: "speech"
  config:
    kind: "media"
    spec:
      ops:
        - resample: {rate: 16000}       # telephone audio (8 kHz) to what a speech model takes
        - vad: {threshold_db: -40, min_speech_ms: 300}
```

## Expressions

Expressions compute values from events: the condition of a switch branch (`when`), the request and response mappings of service nodes (`input_expr`, `output_expr`, `input_exprs`), the merge of an ensemble (`merge_mode: expr`), the `transform` node, and the input and the boxes of the `media` node. They are written in [CEL](https://cel.dev) (Common Expression Language), the language Kubernetes uses for validation rules.

Compared with [templates](#template-processing), an expression produces a value, not text, so it cannot produce invalid JSON, and it can filter, compute and choose:

```yaml
input_expr: |
  {
    "image_b64": body.image_b64,
    "boxes": body.detections.filter(d, d.score > 0.5).map(d, d.bbox),
    "top_k": int(origin.fields.top_k)
  }
```

Templates and JSONPath conditions keep working; a node uses a template or an expression for each direction, not both.

### Variables

| Variable | Content |
|---|---|
| `body` | The content of the event (see below) |
| `parts` | Its [named parts](#images-audio-and-tensors), by name: `parts.image` |
| `headers` | Its headers, as a map with **lower-case** names: `headers["content-type"]` |
| `fields` | Its query parameters |
| `status` | Its status (a number) |
| `content_type` | Its content type |
| `id` | Its ID |
| `origin` | The request the event descends from: `origin.headers`, `origin.fields`, `origin.method`, `origin.path`, `origin.url`, `origin.id` (see [Events and correlation](#events-and-correlation)) |
| `results` | In an ensemble merge only, in place of `body`, `parts`, `headers`, `fields`, `status` and `content_type`: the bodies of the branch results, in branch order |

What `body` is depends on the content type of the event:

| Content type | `body` |
|---|---|
| `application/json`, `...+json` | The decoded JSON value. A body that is not valid JSON is an error. |
| `text/...` other than `text/plain` | A string |
| `image/...` | An image (see [Images, audio and tensors](#images-audio-and-tensors)) |
| `audio/...`, `video/...`, `application/octet-stream` | Bytes; the audio of the RTSP source is an audio buffer |
| `text/plain`, anything else, or none | The decoded JSON value if the body is a JSON object or array; else a string if it is valid UTF-8; else bytes |
| (empty body) | `null` |

In `output_expr`, the variables describe the response of the service (`body`, `headers`, `status`), and `origin` is still the original request.

### Results

Where an expression produces a body, the result decides the content type:

| Result | Body | Content type |
|---|---|---|
| Map, list, number, boolean, `null` | Encoded as JSON | `application/json` |
| String | The text | `text/plain` |
| Bytes | The bytes | Unchanged |
| Image, audio buffer | Its bytes (the image as it was received, or as a JPEG) | That of the image or audio |
| Tensor | Its Open Inference JSON object | `application/json` |

Bytes inside a map or list are encoded as base64 strings, and so are images and audio buffers; a tensor inside a map or list is its JSON object.

A result that is a typed part as a whole (an image, a tensor, a list of them) becomes the content of the event as it is, wherever an expression produces the content: the `transform` node, `output_expr` of the HTTP, WebSocket and OpenInference nodes, and `merge_mode: expr`. It is serialized only when something needs its bytes, so an output tensor that goes on to another model is never encoded as JSON.

### Images, audio and tensors

Besides JSON, text and bytes, an event can carry **typed parts**: an image, an audio buffer or a tensor. A part keeps the form it was given and converts on demand, once: a video frame from an H.264 stream is encoded as a JPEG only when something needs its bytes, a JPEG is decoded only when something needs its pixels.

An expression does not look inside a part. It reads its properties, converts it, or puts it in its result:

| Part | Properties | Conversions |
|---|---|---|
| Image | `width`, `height`, `content_type` | `bytes(img)`: the encoded image. `pixels(img)`: its pixels as a tensor. |
| Audio buffer | `sample_rate`, `bit_depth`, `channels`, `codec`, `frames`, `duration` (seconds), `content_type` | `bytes(audio)`: the PCM samples |
| Tensor | `name`, `datatype`, `shape`, `elements`, `content_type` | `bytes(tensor)`: its raw elements, little-endian |

| Function | Result |
|---|---|
| `pixels(image)` | The pixels as a `UINT8` tensor of shape `[height, width, 3]`, in RGB order |
| `pixels(image, order)` | The same in the given order: `"rgb"`, `"bgr"`, or `"gray"` (one channel) |
| `audio(bytes)` | The audio buffer of a WAV file, for its properties (`audio(body).duration`) or to pass it on as audio. An audio buffer is returned as it is; bytes that are not a WAV file are an error (422). |
| `image(bytes)` | The image the bytes encode (JPEG or PNG), for an image that arrives inside JSON: `image(base64.decode(body.image_b64)).width`. Its content type (`image/jpeg` or `image/png`) is read from the bytes, so an event whose content it becomes has that content type. Bytes that are not a JPEG or a PNG are an error (422). |

`pixels` also accepts bytes. A `body` with an image content type is an image whatever its source, so `{"image_b64": body}` wraps a picture in JSON and `body.width > 1000` tests its size without decoding it (only the header is read).

**Size limit.** Decoding an image allocates the memory its header declares, so a few bytes could claim a huge picture. An image whose width times height is above the limit is refused with status 422 before anything is allocated, wherever it is decoded (a media node, `pixels`), and so is an image `from_tensor` would build. Reading its size (`body.width`) is still allowed. The limit is 25,000,000 pixels (25 megapixels, enough for a 6K frame) by default, and is set for the whole graph:

```yaml
media:
  max_image_pixels: 40000000            # 8K frames (7680 x 4320 is 33 megapixels)
```

The limit counts pixels, not bytes. A decoded image takes, per pixel: 1.5 to 3 bytes for a colour JPEG (1 for a gray one), 4 bytes for an 8-bit colour PNG and 8 for a 16-bit one. At the default limit that is up to about 75 MB for a JPEG and 200 MB for a 16-bit PNG. Operations that work on a copy need more: 4 bytes per pixel for `blur`, `pixelate` and `draw_boxes`, 3 for the tensor of `pixels` (100 MB and 75 MB at the default). Every worker of a node (`num_instances`) can hold one image at a time, so size the memory of the container by the largest image times the workers that decode it.

**Named parts.** An event has its content (`body`) and any number of named parts next to it (`parts`). A node replaces the content of the events it processes, but the named parts **travel with the event** from node to node, like its ID and origin. This is how a later node can still use the picture an earlier node sent to a detector, without the detector having to return it:

```yaml
nodes:
  - type: "service"
    name: "keep-image"
    config:
      kind: "transform"
      spec:
        parts:
          image: 'body'                 # remember the picture under the name "image"
  - type: "service"
    name: "detect"                      # receives the picture, answers JSON detections
    config: { kind: "http", spec: { url: "http://detector:8081/detect" } }
  - type: "service"
    name: "crop"
    config:
      kind: "http"
      spec:
        url: "http://cropper:8082/crop"
        input_expr: |
          {"image_b64": parts.image, "boxes": body.detections.map(d, d.bbox)}
```

Parts are set by the [transform node](#transform-node) (`parts`), by the [media node](#media-node) (`output_part`) and by the [OpenInference node](#openinference-node), whose output tensors become parts named like the outputs. Parts added inside the branches of an ensemble do not survive the merge; those the event had when it entered the ensemble do. Sinks and the reply of the HTTP source carry the content only.

A decoded 1080p frame takes about 3 MB while it waits in a [node queue](#node-queue), against a few hundred KB as a JPEG: size the queues of a video graph accordingly.

### Functions

The CEL [standard functions and macros](https://github.com/google/cel-spec/blob/master/doc/langdef.md) are available (`size`, `has`, `in`, `filter`, `map`, `exists`, `all`, `matches`, `int`, `double`, `string`, `bytes`, ...), with these [extensions](https://pkg.go.dev/cel.dev/cel-go/ext): strings (`split`, `join`, `replace`, `lowerAscii`, `format`, ...), encoders (`base64.encode`, `base64.decode`; `json.parse` and `yaml.parse`, which return an optional value, as in `json.parse(body.text).orValue({})`; `json.encode`, `yaml.encode`), math (`math.greatest`, `math.least`, `math.round`, ...), lists (`lists.range`, `sort`, `sortBy`, `distinct`, `flatten`, `slice`, ...), sets, `cel.bind`, two-variable comprehensions (`transformList`, `transformMap`) and optional values (`body.?field.orValue(default)`).

Service Graph adds functions that return a modified copy of their argument, which the standard language cannot express:

| Function | Result |
|---|---|
| `merge(a, b)` | Map `a` with the entries of `b` added; `b` wins |
| `with(obj, path, value)` | `obj` with the value at the dotted `path` replaced, for example `with(body, "detections.0.label", "beagle")`. Missing map keys are created; list indexes must exist. |
| `without(obj, keys)` | Map `obj` without the listed keys |
| `group_by(list, path)` | Map from the value found at `path` in each element to the list of elements having it |
| `sum(list)`, `avg(list)` | Sum and average of a list of numbers. The sum of integers is an exact integer, and an error when it overflows; JSON numbers are doubles, so a sum over a JSON body is a double |
| `zip(a, b)` | List of `[a[i], b[i]]` pairs; the lists must have the same length |
| `data_url(value)` | `"data:<type>;base64,<data>"` of an image, of an audio buffer (as a WAV file) or of bytes whose type is read from their header (JPEG, PNG, WAV, MP3, FLAC, Ogg, MP4, WebM), for a service that takes media inside JSON. `data_url(bytes, "image/webp")` gives the type |
| `wav(audio)` | The bytes of the WAV file of an audio buffer, for a service that takes a WAV file inside JSON (`base64.encode(wav(body))`) |
| `cosine(a, b)` | Cosine similarity of two lists of numbers of the same length (embeddings, say); an error when one is all zeros |

Example: replace the label of each `dog` detection with the breed a classifier found for it, keeping the other fields.

```yaml
output_expr: |
  {
    "detections": lists.range(size(body.detections)).map(i,
      body.detections[i].label == "dog"
        ? merge(body.detections[i], {"label": body.breeds[i]})
        : body.detections[i])
  }
```

### Two things to know

- **JSON numbers are doubles.** Comparisons with integers work (`body.count > 1`), but arithmetic does not mix types: `body.count + 1` is an error. Write `body.count + 1.0`, or `int(body.count) + 1`.
- **Reading a field that does not exist is an error**, not an empty value. Test with `has(body.field)`, or give a default with `body.?field.orValue(0)`.

### Errors and limits

Every expression is checked when the application starts: a syntax error, an unknown function or variable, or arguments of the wrong type stop it. Field names inside `body` cannot be checked then, as the body is only known at run time.

An expression that fails for an event (a missing field, a value of the wrong type) makes that event an error with status **422**; the message names the node and the expression. See [Error handling](#error-handling).

An expression cannot run for ever. It stops when the event's deadline passes (status 504), when its context is cancelled because the caller went away or the application is stopping (status 499: nothing was wrong with the event), and when it exceeds its cost limit (status 422). Cost is CEL's measure of work, about one unit per operation and per element visited or copied; the default limit is 1,000,000 per expression and event. The limit also bounds the size of the result: turning the result into the content of the event costs one unit per value, and one per 100 bytes of text, bytes and images, against the same limit. `lists.range(1000).map(i, body)` is cheap to evaluate, because the thousand elements are the same body, but it fails when the body is large, as its result would hold a thousand copies of it. The limit is set for the whole graph:

```yaml
expressions:
  cost_limit: 5000000
```

### From templates to expressions

| Template | Expression |
|---|---|
| `{{ . \| jp "$.image_b64" \| json }}` | `body.image_b64` |
| `{{ . \| jp "$.items[*].name" \| json }}` | `body.items.map(i, i.name)` (always a list; `jp` returns a single match unwrapped) |
| `{{ . \| base64encode }}` | `base64.encode(body)` for a binary body; an image body is simply `body` inside a JSON result |
| `{{ . \| raw }}` | `body` (bytes and images pass through unchanged) |
| `{{ . \| tensor "UINT8" }}` on a JPEG frame | `pixels(body)` gives the pixels themselves, as a tensor |
| A field that may be missing (`jp` gives an empty list) | `body.?field.orValue([])` |

Two examples exist in both forms: `examples/label_replacement` and `examples/detections_consensus` have a `pipeline.yaml` with templates and a `pipeline-expr.yaml` with expressions.

## Template Processing

Service Graph supports Go text templates with custom functions for data transformation in `input_template` and `output_template` fields. Templates allow you to transform data flowing through the pipeline using standard Go template syntax enhanced with specialized functions.

### Template Syntax

Templates use the standard [Go text/template](https://pkg.go.dev/text/template) syntax:

```
{{.}}              # Access the input data
{{. | jp "$.name"}}  # Use custom functions with pipes
```

### Custom Template Functions

#### jp - JSONPath Evaluation

Evaluates a JSONPath expression on JSON data.

**Signature:** `jp(jsonPath string, jsonData any) any`

**Parameters:**
- `jsonPath` (string): JSONPath expression 
- `jsonData` (any): JSON data (string, []byte, or streams.Event)

**Returns:** The matched value(s) from the JSON data

**Examples:**
```yaml
# Extract a single field
output_template: "Name: {{. | jp \"$.user.name\"}}"

# Extract nested data
output_template: "Age: {{. | jp \"$.user.profile.age\"}}"

# Extract array element
output_template: "First: {{. | jp \"$.items[0]\"}}"

# Complex expression
output_template: "{{. | jp \"$.users[?(@.active==true)].name\"}}"
```

**Input:**
```json
{"user": {"name": "Alice", "profile": {"age": 30}}}
```

**Output:**
```
Name: Alice
Age: 30
```

#### json - JSON Serialization

Converts a Go value to its JSON string representation.

**Signature:** `json(v any) string`

**Parameters:**
- `v` (any): Any Go value

**Returns:** JSON string representation

**Examples:**
```yaml
# Convert extracted data to JSON
output_template: "{{. | jp \"$.user\" | json}}"

# Create JSON structure
output_template: "{\"result\": {{. | json}}}"
```

**Input:**
```json
{"user": {"name": "Bob", "age": 25}}
```

**Output:**
```json
{"name":"Bob","age":25}
```

#### tensor - Binary Data to Numerical Array

Converts byte arrays to numerical arrays based on Inference Protocol v2 data types. Useful for ML model inference and binary data processing.

**Signature:** `tensor(dataType string, data any) string`

**Parameters:**
- `dataType` (string): Data type name (case-insensitive)
- `data` (any): Binary data ([]byte, string, or streams.Event)

**Returns:** JSON array of numerical values

**Supported Data Types:**

| Type | Description | Bytes per Element | Output Type |
|------|-------------|-------------------|-------------|
| BOOL | Boolean values | 1 | []bool |
| UINT8 | Unsigned 8-bit integers | 1 | []int |
| INT8 | Signed 8-bit integers | 1 | []int |
| UINT16 | Unsigned 16-bit integers | 2 | []uint16 |
| INT16 | Signed 16-bit integers | 2 | []int16 |
| UINT32 | Unsigned 32-bit integers | 4 | []uint32 |
| INT32 | Signed 32-bit integers | 4 | []int32 |
| UINT64 | Unsigned 64-bit integers | 8 | []uint64 |
| INT64 | Signed 64-bit integers | 8 | []int64 |
| FP16 | Half-precision floats | 2 | []float32 |
| FP32 | Single-precision floats | 4 | []float32 |
| FP64 | Double-precision floats | 8 | []float64 |
| BYTES | Raw byte array | 1 | []int |

**Examples:**
```yaml
# Convert binary float data to JSON array
output_template: "{{. | tensor \"FP32\"}}"

# Convert with JSONPath extraction
output_template: "{{. | jp \"$.data\" | tensor \"INT32\"}}"

# Use in JSON structure
output_template: "{\"values\": {{. | tensor \"UINT8\"}}}"
```

**Input (binary):** 4 bytes representing float32 values [1.0, 2.0]

**Output:**
```json
[1.0, 2.0]
```

**Notes:**
- All multi-byte types use little-endian byte order
- FP16 values are converted to FP32 for JSON representation
- Data length must be a multiple of the element size
- BYTES and UINT8 produce the same output

#### raw - Raw Bytes Output

Instructs the template engine to emit the value as a raw array of bytes rather than its string representation. This is essential when a pipeline must forward binary payloads (images, audio, serialised tensors, etc.) without converting them to text.

When the input is a JSON array of numbers (e.g. produced by `tensor`), each element is interpreted as an unsigned byte value in the `[0, 255]` range and converted back to the corresponding byte. Byte slices, strings, and `streams.Event` values are passed through directly.

**Signature:** `raw(v any) string`

**Parameters:**
- `v` (any): The value to emit as raw bytes — can be `[]byte`, `string`, `streams.Event`, or a JSON numeric array string

**Returns:** A sentinel-wrapped payload that `ConvertBody` decodes into the original bytes

**Examples:**
```yaml
# Forward an event body as raw bytes (e.g. a JPEG frame)
output_template: "{{. | raw}}"

# Reconstruct binary data from a UINT8 tensor
output_template: "{{. | tensor \"UINT8\" | raw}}"

# Combine with JSONPath to extract and emit raw data
output_template: "{{. | jp \"$.binary_field\" | raw}}"
```

**Notes:**
- Values outside the `[0, 255]` range, non-integer floats, and `NaN`/`Inf` produce a template error
- The output of `raw` can be mixed with text in the same template; only the marked spans are replaced with binary data
- When used without `tensor`, the input is treated as literal bytes (no numeric conversion)

### Combining Functions

Functions can be chained using pipes for complex transformations:

```yaml
# Extract JSON, convert to specific format, serialize back
output_template: |
  {
    "user": {{. | jp "$.user" | json}},
    "tensor_data": {{. | jp "$.binary_data" | tensor "FP32" | json}}
  }

# Multiple stages of processing
input_template: "{{. | jp \"$.input\" | json}}"
output_template: "Result: {{. | jp \"$.output.value\"}}"
```

### Template Usage in Services

Templates can be applied to both input and output data in service nodes:

#### Input Template Example

Transform request data before sending to a service:

```yaml
flow:
  type: "service"
  name: "api-call"
  config:
    kind: "http"
    spec:
      url: "https://api.example.com/process"
      method: "POST"
      input_template: |
        {
          "user_id": {{. | jp "$.user.id"}},
          "data": {{. | jp "$.payload" | json}}
        }
```

#### Output Template Example

Transform response data from a service:

```yaml
flow:
  type: "service"
  name: "api-call"
  config:
    kind: "http"
    spec:
      url: "https://api.example.com/model/predict"
      method: "POST"
      output_template: |
        {
          "predictions": {{. | jp "$.outputs[0].data" | tensor "FP32"}},
          "model_name": "{{. | jp "$.model_name\"}}"
        }
```

#### Complete Example

```yaml
input:
  kind: "http"
  spec:
    port: 8080

flow:
  type: "sequence"
  nodes:
    - type: "service"
      name: "ml-inference"
      config:
        kind: "http"
        spec:
          url: "http://triton-server:8000/v2/models/mymodel/infer"
          method: "POST"
          headers:
            Content-Type: "application/json"
          input_template: |
            {
              "inputs": [{
                "name": "input_tensor",
                "shape": [1, {{. | jp "$.shape[0]"}}, {{. | jp "$.shape[1]"}}],
                "datatype": "FP32",
                "data": {{. | jp "$.image_data" | tensor "FP32"}}
              }]
            }
          output_template: |
            {
              "predictions": {{. | jp "$.outputs[0].data" | tensor "FP32"}},
              "shape": {{. | jp "$.outputs[0].shape" | json}}
            }

output:
  kind: "stdout"
```

### Template Error Handling

If a template function fails (e.g., invalid JSONPath, type mismatch), the pipeline will return an error and the request will fail. Ensure:

- JSONPath expressions are valid
- Data types match expected formats
- Binary data lengths are correct multiples for tensor operations

## Events and correlation

Every message a source accepts becomes an **event** with:

- an **ID**, unique per accepted message;
- an **origin**: a snapshot of the request as the source received it (method, URL, headers, query parameters, timestamp).

Each node answers an event with a new event (the response of its service, or an error) that keeps the ID and the origin of the event it processed. The body, headers and status change from node to node; the ID and origin do not. This is what allows:

- ensembles to join the results that belong to the same event regardless of the order in which branches deliver them;
- any node to forward the caller's original headers (see [Header forwarding](#header-forwarding));
- error events to be traced back: the error log includes the ID of the event that failed.

An event also keeps its [named parts](#images-audio-and-tensors) from node to node: values such as the original picture, which later nodes may need although the services in between do not return them.

The ID is also visible outside Service Graph, as the `X-Event-Id` header: it is sent with every request the HTTP node and the webhook sink make, it is the request `id` of OpenInference calls, and the HTTP source returns it to the caller with every response (in asynchronous mode, with the acknowledgement). A caller reporting a problem can quote it, and service logs can be matched with the Service Graph error log.

A WebSocket service node is the exception to correlation: the messages it receives from the remote service are new events, not continuations of the ones it sent, because nothing in a WebSocket stream says which message answers which. An ensemble branch that contains a WebSocket node is therefore joined by arrival order. This is by design: the node does not pair replies with requests, so it also works with services that answer a message several times or not at all (streaming speech recognition, for example). The consequences for ensembles are described under [Ensemble Node](#ensemble-node).

Events are immutable: a node never modifies the event it receives, which may be shared by several ensemble branches.

## Error handling

An event whose status is ≥ 400 is an **error event**. Service nodes produce one when the service answers with an error status or cannot be reached, and pass error events they receive through untouched, so the rest of a sequence is skipped. Every error event is counted in `servicegraph_events_err_total` and sent to the `error` sink (the application log by default).

What happens next depends on the execution mode:

- **Asynchronous** (an `output`/`outputs` section is present): error events go to the error sink only and never reach the outputs.
- **Synchronous** (request/reply, no output): the caller is told immediately.
  - HTTP source: the response status is the status of the error event — the status returned by the failing service, `502` if it could not be reached, `504` on a timeout, `422` when an [expression](#expressions) could not be evaluated on the event, `499` when its processing was abandoned because the caller went away — and the body is JSON. A JSON object returned by the failing service is passed through unchanged; anything else is wrapped as `{"error": "<text>"}`. Errors raised by Service Graph itself (invalid template, processing timeout, ...) use the same `{"error": "..."}` shape.
  - A node whose [circuit breaker](#circuit-breaker) is open reports status 503 without calling its service.
  - WebSocket source: the client receives a text message `{"status": <code>, "error": <message or the service's JSON error>}`.

The message of an error raised by Service Graph names the node that raised it: by its `name`, or, for a node without one, by the label logs and metrics use (its kind and position, such as `switch-1` or `ensemble-3`).

## Configuration YAML Structure

The configuration is defined in YAML format with the following structure:

```yaml
input:          # Input source configuration
  kind: string  # Source type
  spec:         # Source-specific configuration
    # ... source config

flow:           # Processing flow
  type: string  # Node type ("sequence", "ensemble", "switch", "foreach", "service")
  name: string  # Optional name
  # ... additional node config

expressions:    # Optional settings of the graph's expressions
  cost_limit: int  # Cost one expression may reach for one event (default 1000000)

media:          # Optional settings of the processing of images
  max_image_pixels: int  # Width x height above which an image is refused (default 25000000)

output:         # Optional output sink
  kind: string  # Sink type
  spec:         # Sink-specific configuration
    # ... sink config

error:          # Optional error sink — receives events with status >= 400
  kind: string  # Sink type (e.g. "errorlog")
  spec:         # Sink-specific configuration (if any)
    # ... sink config
```

## Runtime Parameters

Individual `spec` values in the configuration can be overridden at runtime without editing the YAML file. Pass one or more `key=value` arguments after the configuration path when starting the application.

### Parameter Path Syntax

Each parameter key is made up of two parts separated by a dot:

```
<section>.<spec-subpath>
```

| Section | Resolves to |
|---------|-------------|
| `input` | `input.spec` |
| `output` | `output.spec` |
| `outputs.<kind>.enabled` | `outputs.<kind>.enabled` | 
| `outputs.<kind>.<path>` | `outputs.<kind>.spec.<path>` | 
| `error` | `error.spec` |
| `<node-name>` | `config.spec` of the named service node |

The `<spec-subpath>` is a dot-separated path within the target `spec` map. Nested maps are navigated with additional dots.

> **Note:** Node names must be unique across the entire flow graph. The application rejects graphs with duplicate node names.

### Value Type Coercion

String values are automatically coerced to the most specific type in the following order: `int64`, `float64`, `bool`, `string`.

| Example value | Resulting Go type |
|---------------|------------------|
| `"9090"` | `int64` |
| `"0.95"` | `float64` |
| `"true"` | `bool` |
| `"http://…"` | `string` |

Where the configuration expects text, a number or boolean is turned back into text, so the coercion does not get in the way: `my-service.params.threshold=0.8` sends the query parameter `threshold=0.8`. The same holds for numbers and booleans written without quotes in the YAML (`params: {top_k: 3}`). Text given where a number is expected is still an error.

### Usage

```bash
go run main.go <config.yaml> [key=value ...]
# or with the compiled binary:
./servicegraph <config.yaml> [key=value ...]
```

Add `--validate` to check the configuration, with the parameters applied, without running it (see [Validating a Configuration](#validating-a-configuration)). Add `--dry-run` with `--input` to run one input through it without its source, sinks or services (see [Checking a generated graph](#checking-a-generated-graph)).

### Examples

**Override the HTTP source port:**
```bash
./servicegraph config.yaml input.port=9090
```

**Point a service node at a different backend URL:**
```bash
./servicegraph config.yaml my-service.url=http://staging-backend:8000/api
```

**Override a nested spec field (e.g. a request header):**
```bash
./servicegraph config.yaml my-service.headers.Authorization="Bearer abc123"
```

**Override an output sink URL and the error sink URL simultaneously:**
```bash
./servicegraph config.yaml output.url=http://results:9000 error.url=http://errors:9001
```

**Change multiple settings across different nodes:**
```bash
./servicegraph pipeline.yaml \
  input.port=8081 \
  preprocessor.url=http://pre:5000/transform \
  inference.address=triton:8001 \
  inference.model_name=resnetv2 \
  output.url=http://sink:9000/receive
```

Given a YAML graph like:
```yaml
input:
  kind: "http"
  spec:
    port: 8080
flow:
  type: "sequence"
  nodes:
    - type: "service"
      name: "inference"
      config:
        kind: "http"
        spec:
          url: "http://model:5000/predict"
          method: "POST"
output:
  kind: "webhook"
  spec:
    url: "http://sink:9000/receive"
```

Running:
```bash
./servicegraph config.yaml input.port=9090 inference.url=http://model-v2:5000/predict output.url=http://new-sink:9000
```

…is equivalent to editing the YAML to use `port: 9090`, the new inference URL, and the new output URL before starting.

## Environment Variable Interpolation

YAML configurations support shell-style environment variable substitution that is applied **before** parsing, so any value (string, number, port, URL, header, …) can be sourced from the process environment.

| Syntax | Behaviour |
|--------|-----------|
| `${VAR}` | Replaced with the value of `VAR`. If `VAR` is unset or empty, the placeholder is left untouched so YAML parsing remains predictable. |
| `${VAR:-default}` | Replaced with the value of `VAR`, or with `default` when `VAR` is unset or empty. |
| `$${VAR}` | Escape — emits a literal `${VAR}` without expansion. |

Variable names must start with a letter or underscore and may contain letters, digits and underscores.

**Example:**

```yaml
input:
  kind: "http"
  spec:
    port: ${SG_HTTP_PORT:-8080}
flow:
  type: "service"
  name: "inference"
  config:
    kind: "http"
    spec:
      url: "http://${MODEL_HOST}:${MODEL_PORT:-5000}/predict"
      headers:
        Authorization: "Bearer ${MODEL_API_KEY}"
output:
  kind: "webhook"
  spec:
    url: "${WEBHOOK_URL}"
```

Environment interpolation runs first; runtime `key=value` parameters (see [Runtime Parameters](#runtime-parameters)) are applied afterwards and therefore always win.

## Strict Configuration Validation

Each plugin's `spec` block is validated against its typed Go configuration with **unknown fields rejected**. A misspelled or unsupported key fails fast at startup with a clear error rather than being silently ignored:

```text
failed to validate input spec: json: unknown field "frame_intervall"
```

This applies to every source, sink, and service-node configuration. A sink that has no settings (`stdout`, `ignore`, `errorlog`) refuses any key under `spec`.

## Validating a Configuration

With `--validate` the application checks a configuration and exits, without running the graph:

```bash
./servicegraph --validate <config.yaml> [--json] [key=value ...]
```

```text
examples/label_replacement/pipeline-media.yaml: valid
  source: http, results to stdout
  flow:   sequence(transform, http, media, http)
```

The configuration is read exactly as it is when the application starts: [environment variables](#environment-variable-interpolation) are expanded and the [runtime parameters](#runtime-parameters) given on the command line are applied, so what is checked is what would run. The checks are those of start-up:

- the kinds and settings of the source, the nodes and the sinks (unknown kinds and settings, missing or invalid values);
- the structure of the flow (the children each node type needs, unique node names, queues, what an ensemble or a foreach may contain);
- every [expression](#expressions) and template, which are compiled, and the operations of every [media node](#media-node).

Nothing is started: no port is opened, no service or stream is contacted, and no file is written. A valid configuration can therefore still fail where it runs, for example when a port is in use or a service cannot be reached. Field names inside message bodies are not checked either, as they are only known at run time.

| Result | Standard output | Standard error | Exit status |
|---|---|---|---|
| Valid | `<file>: valid`, a short description of the graph, and a line per [warning](#warnings) | — | 0 |
| Invalid, or the file cannot be read | — | `<file>: invalid: <reason>`, once per error | 1 |

**Every error is reported**, not only the first: a graph with a misspelled setting in one node and an expression that does not compile in another says both in one run. The errors are those that do not depend on one another, in the order start-up would meet them; the first is the message the application would stop with. (A file that cannot be read as a graph at all, because it is not YAML or has a key that does not exist at the top or in a node, has that one error.) For a node with a `name`, an error says which node it is about:

```text
pipeline.yaml: invalid: node "relabel": transform node has invalid expr: invalid expression: ERROR: <input>:1:38: Syntax error: missing ')' at '<EOF>'
 | merge(body, {"label": body.breeds[0]}
 | .....................................^
```

### Warnings

A valid graph is also checked for what starts and runs and is likely not what was meant. A warning is a line of the output and does not change the exit status:

- an `http` node, or a `webhook` sink, that does not set `forward_headers`: it sends every header of the caller on, credentials included;
- a credential written in the file (`api_key`, or an `Authorization`, `Proxy-Authorization`, `X-Api-Key` or `Api-Key` header) instead of taken from the [environment](#environment-variable-interpolation);
- nodes without a `name`;
- an `mjpeg` or `rtsp` source in front of a node that calls a service, with no [queue](#node-queue) on the way: a service slower than the stream makes the graph fall behind.

```text
pipeline.yaml: valid
  source: mjpeg, results to stdout
  flow:   sequence(http, openai)
  warning: node "http-2" does not set forward_headers, so it sends every header of the caller on, credentials included: set forward_headers to [] or to the names to forward
  warning: flow.nodes[1].config.spec.api_key is a credential written in the file: take it from the environment ("${NAME:-}")
```

### As JSON

`--json` writes the result as one document, for a program or a coding agent, and nothing else. Each diagnostic has its `severity` (`error` or `warning`), the `node` it is about (its name, or its label when it has none), the `path` of that node or section in the file, and the `message`; the position of a fault inside an expression is part of the message. The exit status is the same as without the flag.

```json
{
  "file": "pipeline.yaml",
  "valid": false,
  "diagnostics": [
    {
      "severity": "error",
      "node": "relabel",
      "path": "flow.nodes[0]",
      "message": "node \"relabel\": transform node has invalid expr: invalid expression: ERROR: <input>:1:6: Syntax error: no viable alternative at input '.'\n | body.\n | .....^"
    },
    {
      "severity": "error",
      "node": "route",
      "path": "flow.nodes[2]",
      "message": "switch node must have at least two child nodes"
    }
  ]
}
```

A valid graph has `"valid": true`, `source` and `flow` (the two lines of the text form), and its warnings as diagnostics.

The flag may be given before or after the file. Warnings the application logs at start-up (a timeout shorter than another, say) are also logged during validation, on standard error. To check a configuration in CI or before a deployment:

```bash
./servicegraph --validate deploy/pipeline.yaml input.port=8080 || exit 1
# with the image:
docker run --rm -v "$PWD/deploy:/config:ro" ghcr.io/scc-digitalhub/digitalhub-servicegraph --validate /config/pipeline.yaml
```

### In an editor

A JSON Schema of the graph file is published with the documentation, at <https://scc-digitalhub.github.io/digitalhub-servicegraph/schema/graph.schema.json> (in the repository: [`docs/site/schema/graph.schema.json`](docs/site/schema/graph.schema.json)). An editor with a YAML language server (VS Code with the YAML extension, JetBrains IDEs, Neovim) then completes kinds and settings, shows what each does, and marks a setting that does not exist, a value outside its closed set or a required setting left out, as you type. Name the schema on the first line of a graph:

```yaml
# yaml-language-server: $schema=https://scc-digitalhub.github.io/digitalhub-servicegraph/schema/graph.schema.json
input:
  kind: "http"
```

or, in VS Code, for every graph of a folder (`.vscode/settings.json`):

```json
{
  "yaml.schemas": {
    "https://scc-digitalhub.github.io/digitalhub-servicegraph/schema/graph.schema.json": ["pipeline*.yaml", "**/graphs/*.yaml"]
  }
}
```

The schema is generated from the same catalog as the designer's lists, and describes the code of the repository at the time it was published. It checks the structure and the settings; expressions, the operations a media node may chain, and the rules between parts of the graph are checked by `--validate`, which has the last word.

## Operations

### Graceful shutdown

The application stops gracefully on `SIGINT` or `SIGTERM`:

1. The source stops accepting input (the HTTP source finishes the requests in progress; the WebSocket source stops reading from its clients; stream sources disconnect) and `/ready` starts answering 503.
2. Events already accepted are processed to the end and delivered: to the caller in request/reply mode, to the output sinks otherwise. WebSocket clients receive the results they are owed and then a "going away" close.
3. The output and error sinks are flushed and closed, the connections to the services are closed, and the process exits with status 0.

The whole stop is bounded by the `SHUTDOWN_TIMEOUT` environment variable (seconds, default 10): its clock starts at the signal, and each step - finishing requests, draining the flow, flushing the output and error sinks, flushing traces - gets only what remains. Events still being processed when it expires are lost and a warning is logged. While the application runs, an error sink that does not keep up slows the flows down. During the stop it still does, as long as it makes progress: a slow error sink loses nothing the budget allows it to deliver. Error events that find no room for it are dropped instead once it has made no progress for a second, or when only a quarter of the budget is left, so that the flows can drain and their other events still reach the outputs. Every error event that did not reach the error sink (dropped, still queued when the error sink ran out of time, or reported after the run) is counted and reported in one log line. When the budget is spent, whatever is still trying to deliver or to connect gives up, whether or not the source has finished: the output and error sinks (a WebSocket sink reconnecting) and the WebSocket nodes' sessions. Set it below your orchestrator's grace period (30 seconds by default on Kubernetes). A second signal terminates the process immediately.

The application also stops on its own when its source ends: a stream that finishes ends it with status 0; a stream source that exhausts `max_retries` ends it with an error (status 1), so a supervisor can restart it instead of it idling without input. A source can only notice that its stream has ended while the flow takes its events: when an output cannot deliver and holds the flow back (a WebSocket sink whose peer is down, with `max_retries: -1`), the application keeps running until it is asked to stop.

### Connections to services

Each service node keeps its own connections for the lifetime of the application: an HTTP connection pool for an HTTP node, one gRPC connection for an OpenInference node. In request/reply mode every request (HTTP source) or connection (WebSocket source) is still processed by a flow of its own, so requests run concurrently, but all those flows share the node's connections instead of opening new ones.

A WebSocket service node is different: it holds a session, and each flow has its own. The session is opened when the flow is created and closed when the flow ends (the request is answered, or the client connection closes). If it cannot be opened, the request is answered with status 502, or - for sources with a single flow - the application fails to start.

### Health endpoint

A lightweight HTTP server is started alongside the flow:

| Path | Description |
|------|-------------|
| `GET /health` | Liveness. Returns `{"status":"ok"}` while the process is up. |
| `GET /ready` | Readiness. Returns 200 `{"status":"ready"}` while the application can take input: it is running and its source is ready (listener bound for the HTTP and WebSocket sources, stream connected for the MJPEG and RTSP sources). Returns 503 with `starting`, `stopping` or `not ready` otherwise. |
| `GET /metrics` | [Prometheus](https://prometheus.io/) metrics, see [Metrics](#metrics). |
| `GET /debug/vars` | Standard Go [`expvar`](https://pkg.go.dev/expvar) handler exposing process and Service Graph counters as JSON. |

The readiness check reflects Service Graph itself, not the services its nodes call: an unreachable service shows up as error events, not as "not ready".

The listening port is controlled by the `HEALTH_PORT` environment variable (default `8090`). Set `HEALTH_PORT=0` (or `disabled`) to skip starting the health server, which is required when running multiple App instances in parallel (e.g. integration tests).

### Metrics

`GET /metrics` on the health port serves the following metrics in the Prometheus text format, together with the standard Go runtime and process metrics. `node` is the node's `name` (or a generated one such as `http-2` for an unnamed node); `kind` is `http`, `openinference` or `openai`.

| Metric | Type | Meaning |
|--------|------|---------|
| `servicegraph_events_in_total` | counter | Events accepted from the source. |
| `servicegraph_events_error_total` | counter | Error events (status ≥ 400) produced by the flows. |
| `servicegraph_node_events_total{node,kind,result}` | counter | Events processed by a service node, by `result` (`ok`, `error`). |
| `servicegraph_node_duration_seconds{node,kind}` | histogram | Time a service node took to process an event, retries included. |
| `servicegraph_node_in_flight{node,kind}` | gauge | Events a service node is processing right now. |
| `servicegraph_queue_depth{node}` | gauge | Events waiting in the [queue](#node-queue) in front of a node. |
| `servicegraph_queue_dropped_total{node}` | counter | Events dropped by that queue because it was full. |
| `servicegraph_ensemble_unanswered_total{ensemble,branch}` | counter | Events an ensemble resolved without the result of a branch matched by arrival order (see [Ensemble Node](#ensemble-node)): the branch was late, or it lost a result and is out of step. |
| `servicegraph_circuit_breaker_state{node,kind}` | gauge | State of the node's [circuit breaker](#circuit-breaker): 0 closed, 1 open, 2 half-open. |
| `servicegraph_circuit_breaker_rejected_total{node,kind}` | counter | Events failed without calling the service because the circuit was open. |
| `servicegraph_openai_tokens_total{node,type}` | counter | Tokens an [OpenAI node](#openai-node)'s service reported for its calls, by `type`: `input` or `output`. |
| `servicegraph_openai_first_token_seconds{node}` | histogram | Time from sending a streamed request of an OpenAI node to the first piece of the answer. |
| `servicegraph_openai_limited_total{node}` | counter | Events an OpenAI node refused because its `max_tokens_per_minute` was reached. They are counted here only, not in `servicegraph_node_events_total`: the node did not process them. |
| `servicegraph_multisink_drops_total` | counter | Events dropped by the multi-output fan-out because a sink's buffer was full. A non-zero value indicates a slow or stuck sink. |

In HTTP request/reply mode every request has its own flow, so `servicegraph_queue_depth` is not meaningful there.

A subset is also available as JSON at `/debug/vars` (`servicegraph_events_in_total`, `servicegraph_events_err_total`, `servicegraph_multisink_drops_total`), along with the standard Go runtime variables.

### Tracing

Tracing uses [OpenTelemetry](https://opentelemetry.io/) and is configured with the standard environment variables; it is enabled when `OTEL_TRACES_EXPORTER` is set to something other than `none` (for `otlp`, `OTEL_EXPORTER_OTLP_ENDPOINT` must be set too). `OTEL_SERVICE_NAME` sets the service name (default `servicegraph`).

- The HTTP source creates a span per request. In asynchronous mode the span continues the caller's trace (`traceparent` header) and ends when the event leaves the flow, delivered or failed.
- HTTP, OpenInference and OpenAI nodes create a span per call; outgoing HTTP requests carry the trace context. The span of an OpenAI node carries the operation, the model asked for and the one that answered, and the token counts (`gen_ai.*` attributes); with `stream`, an event marks the first piece of the answer.
- Request and response bodies are **not** recorded in spans. Set `TRACE_BODIES=true` to record text bodies (truncated to 8 KiB); be aware that they may contain personal or confidential data. For an OpenAI node that means the prompts, the pictures as base64 (as far as the limit goes) and the answers.

### Multi-output back-pressure

When several sinks are enabled (see [Configuring outputs](#configuring-outputs)), each downstream sink is fed through its own bounded buffer (256 events). If a sink falls behind, new events for **that sink only** are dropped and counted; other sinks and the upstream pipeline are not blocked. A summary is logged when the multi-sink shuts down, and the running total is also visible in `servicegraph_multisink_drops_total`.

## Quick Start

1. Create a configuration file (e.g., `config.yaml`):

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

2. Run the application:

```bash
go run main.go <config.yaml>
```

You can override any `spec` value without editing the file by appending `key=value` pairs:

```bash
go run main.go config.yaml input.port=9090 backend-call.url=https://httpbin.org/anything
```

If no configuration file is provided, the application will display usage instructions.

3. Send a test request:

```bash
curl -X POST http://localhost:8080/ -d "Hello, Service Graph!"
```

The request will be processed through the flow and the response will be printed to stdout.

## Visual Service Graph Designer

Service Graph includes a web-based visual designer for creating and configuring service graphs with an intuitive drag-and-drop interface.

### Features

- **Visual Graph Editor**: Design the flow on a canvas: nested sequences, ensembles, switches and foreach nodes, with the outputs and the error sink
- **Component Configuration**: Dialogs for every source, sink and node kind, including expressions, retries, circuit breakers, queues and branch conditions
- **YAML Import/Export**: Load existing configurations and export new ones
- **Validation**: The start-up checks of the application (see [Validating a Configuration](#validating-a-configuration)), shown while you edit; expressions and templates are compiled only by the application. The kinds, their settings, the values a setting accepts and the operations of the `media` and `openai` nodes are taken from the [catalog](skills/build-service-graph/assets/catalog.json) the coding agents read, which tests keep in step with the code
- **Support for All Components**:
  - Sources: HTTP, WebSocket, MJPEG, RTSP
  - Sinks: Stdout, File, Folder, Ignore, Webhook, WebSocket, MJPEG; the `outputs` list with enabled flags
  - Service nodes: HTTP, WebSocket, OpenInference, OpenAI, Transform, Media
  - Flow types: Sequence, Ensemble, Switch, Foreach

### Getting Started

1. Navigate to the web directory:
```bash
cd web
```

2. Install dependencies:
```bash
npm install
```

3. Start the development server:
```bash
npm run dev
```

4. Open your browser to `http://localhost:3000`

### Usage

- **Create New Graph**: Use the left panel to configure the input source, the outputs and the error sink
- **Add Nodes**: Select a container on the canvas and click "Add Node"
- **Configure Components**: Click on any component to open its configuration dialog
- **Check the Graph**: The status in the toolbar lists what the application would refuse
- **Import YAML**: Click the "Import" button to load an existing configuration file
- **Export YAML**: Click "Export" to download your graph as a YAML file
- **Edit YAML**: Toggle the YAML view to see and edit the configuration

See the [Web Designer README](web/README.md) for detailed documentation.

## Generating Graphs with a Coding Agent

A coding agent (Claude Code, Codex, Cursor, GitHub Copilot and others) can write a graph from a description of the data, the tasks and the services to call. Service Graph gives it two **skills**: procedures to follow, with the reference they need, in the form agents load on their own when a task calls for it ([Agent Skills](https://agentskills.io)). They live in the [`skills/`](skills/) folder of the repository:

| Skill | What it does |
|---|---|
| [`build-service-graph`](skills/build-service-graph/) | Writes a graph from a brief and the descriptors of the services it calls |
| [`describe-service`](skills/describe-service/) | Writes the descriptor of a service: of one that runs, from the service itself; of one that does not exist yet, from a model catalog. It also answers "which models can I use for this?" and "what do I need to deploy?" on its own, without any graph |

The first calls on the second whenever a service has no descriptor yet. Install both.

### Installing the skills

With the [`skills`](https://github.com/vercel-labs/skills) tool (it needs Node.js), in the root of your project:

```bash
npx skills add scc-digitalhub/digitalhub-servicegraph
```

It finds the skills in the `skills/` folder of the repository, asks which of them to install and for which agents, and puts them where each agent reads: `.agents/skills/` for Codex, Cursor, GitHub Copilot and others (`dhcli init --agent` puts the DigitalHub skills there too), `.claude/skills/` for Claude Code. `npx skills update` brings them up to date later.

That installs the skills of the `main` branch, which may describe more than the release you run. To get those of a release, name its tag after `#` (not `@`, which the tool reads as the name of a skill):

```bash
npx skills add scc-digitalhub/digitalhub-servicegraph#<version>
```

Without Node.js, copy the two folders of [`skills/`](skills/) in the repository, at the tag you run, into `.agents/skills/` (or `.claude/skills/`) of your project.

### What the agent does

Ask for a graph in your own words ("a graph that takes a picture over HTTP, finds the dogs with our detector and replies with their breeds"). The agent writes a folder:

```
dog-breeds/
  brief.yaml                    what you asked: the data, the tasks, the services, cases
  services/detector.service.yaml   what each service takes and returns
  samples/                      inputs of the cases, recorded answers of the services
  pipeline.yaml                 the graph
```

- The **brief** is your request, written down: what an event carries and where it comes from, the tasks in order, the services the graph may call, and the cases that say when the result is right (an input, the answer each service gives, and an [expression](#expressions) the result must satisfy). The agent shows it to you before it writes the graph.
- A **service descriptor** says how one service is called and what it answers: the address, the form of the request and of the response, what the fields mean (the format of boxes, the size and normalization a model expects), and recorded answers. Most graphs that fail are valid graphs that read a field the service does not return, or prepare a picture the wrong way; the descriptor is where those facts are written, and the agent is told to ask you for what it cannot establish, not to guess. A descriptor belongs to the service: every graph that calls it reuses it.

The formats are described in the skills ([brief.md](skills/build-service-graph/references/brief.md), [descriptor.md](skills/describe-service/references/descriptor.md)) and by JSON Schemas next to them. The brief and the descriptors are documents for the agent and for you: the binary does not read them. The `build-service-graph` skill also carries [`catalog.json`](skills/build-service-graph/assets/catalog.json): every kind of source, sink and node with every setting, the operations of the `media` and `openai` nodes, and the functions of expressions, which the agent reads instead of writing settings from memory. It describes the code of the release the skills were installed from; [AGENTS.md](AGENTS.md) says how it is kept in step with the code.

### When the services do not exist yet

You do not need a running service for every task. Name only the task ("transcribe what is said"), or a model ("use Whisper"), and the agent derives the service from a **model catalog**: a file that maps each task to the models that do it, and each model to the ways of serving it, with the description of the service that results.

- The `describe-service` skill carries a basic catalog, [`model-catalog.yaml`](skills/describe-service/assets/model-catalog.yaml): thirteen tasks (object detection, pose estimation, image and text embeddings, sound classification, text recognition, text generation, image understanding, function calling, content safety, reranking, speech recognition and synthesis), each with a model the [examples](examples/README.md) were run with and how it was served. It is a starting point, not a recommendation; every entry says whether it was run, and where.
- **Your own catalog** comes first: point the agent at a file of the same form (your models, your platform), and it is listed in the brief under `catalogs`.
- **Ask for the catalog**: "which models can I use to read licence plates?" is answered from the catalogs; "give me a catalog to fill in" gets you a copy of the basic one to adapt.

A service derived this way is marked `status: planned` in its descriptor, with what must be deployed (the model, what serves it, the catalog entry it came from). The agent writes the graph against it; the graph cannot run until the service is deployed and agrees with its descriptor, and the agent's report lists what to deploy. It does not deploy anything unless you ask. See [model-catalog.md](skills/describe-service/references/model-catalog.md).

### Checking a generated graph

`--dry-run` runs **one input** through a graph and says whether the flow fails. No source and no sink of the graph is started, and no service is called:

```bash
servicegraph --dry-run dog-breeds/pipeline.yaml --input samples/dogs.jpg \
    --answer detect=samples/detector-four-dogs.json \
    --answer classify=samples/breeds-four-dogs.json \
    --expect 'body.count == 4'
```

The graph is validated first, as [`--validate`](#validating-a-configuration) does. Then:

1. **The input** is delivered as the source of the graph would deliver it, built with the code of that source:

   | Source | `--input` is |
   |---|---|
   | `http` | The body of a request. Its content type is what the file shows it to be, or `--content-type`; `--header <name>=<value>` adds a header and `--field <name>=<value>` a query field |
   | `websocket` | One message, text when the file is text |
   | `mjpeg`, `rtsp` with `media_type: video` | A picture, which stands for a frame of the camera, delivered `--frames <n>` times (once by default). Or a video, delivered as its first frames (10, or `--frames`), one out of `frame_interval` as the source keeps them |
   | `rtsp` with `media_type: audio` | An audio file, in chunks of the source's `audio_chunk_size`, or whole when it sets none |

   Reading a video, or audio that is not a WAV file of integer PCM, needs [`ffmpeg`](https://ffmpeg.org) on the `PATH`. Without it, give a picture or a WAV file.

2. **Every node that calls a service** (`http`, `openai`, `openinference`, `websocket`) is pointed at a **stand-in**: a server on a local port that answers every call of that node with the file named for it, `--answer <node>=<file>`, where `<node>` is the node's `name`. The node itself is not changed: it builds, sends and reads as in production. The file is the answer as the service sends it: the body of an HTTP response, the document an OpenAI operation returns, and for a model over the Open Inference Protocol the JSON document of its answer (`{"outputs": [{"name", "datatype", "shape", "data"}]}`), served over gRPC or REST as the node asks. A node with no answer fails when the input reaches it; a node the input does not reach needs none.

3. **The result** is checked with `--expect`, an [expression](#expressions) every result must satisfy. Without it the run passes when the graph does not fail. An input that is meant to fail is expected by testing the status (`--expect 'status == 422'`); any other expectation is about a result and does not pass on an error.

The report is the trace of the input: what entered and left every node, what each stand-in received and answered, and the result. Of a request it shows the method, the path with its query, the form of the body (for JSON its structure, without the values), for a model the tensors and the transport, and the names of the headers sent besides the usual ones (not their values), which is how `forward_headers` is checked. This is a copy of the `label_replacement` example with one field misspelled (`d.bbox` for `d.box`):

```text
pipeline.yaml: valid
  source: http, results to stdout
  flow:   sequence(transform, http, media, http)
  node "object-detection" calls http://localhost:8081/detect (http): answered with detector-four-objects.json
  node "dog-breed-classifier" calls http://localhost:8083/predict (http): answered with breeds-four-breeds.json
input: dogs.jpg, image/jpeg 1280x853, as the body of an HTTP request
dry run: FAILED at node "crop"
  object-detection-workflow  image/jpeg 1280x853  ->  error 422
  keep-image                 image/jpeg 1280x853  ->  image/jpeg 1280x853, parts: image
  object-detection           image/jpeg 1280x853, parts: image  ->  json {count, detections: [4] of {box, label, score}, image_b64, status}, parts: image
                             stand-in: received POST /detect, image/jpeg 1280x853; answered with detector-four-objects.json
  crop                       json {count, detections: [4] of {box, label, score}, image_b64, status}, parts: image  ->  error 422
                             error: node "crop": ops[0] (crop): boxes: expression failed: no such key: bbox (expression: body.detections.map(d, d.bbox))
  dog-breed-classifier       error 422  ->  same
  failure: the graph failed (status 422): node "crop": ops[0] (crop): boxes: expression failed: no such key: bbox (expression: body.detections.map(d, d.bbox))
```

That graph is valid: `--validate` accepts it. The dry run finds what validation cannot see, because it runs the graph on what the service answers. A run that passes prints the same trace, and the body of the result when it is text.

`--json` prints the report as one JSON document, in which each node that calls a service also has `sent`: the bodies of its first requests when they are text, where the value of a field or the text of a prompt is read. `key=value` arguments override settings as when the graph runs.

| Result | Standard output | Standard error | Exit status |
|---|---|---|---|
| The run passed | The graph as valid, what its nodes call, the trace and the result | — | 0 |
| The graph is not valid | — | `<graph>: invalid: <reason>` | 1 |
| The run cannot be made: no input, a file that cannot be read, an answer named for a node the graph does not have, an expectation that is not an expression | The graph as valid | The reason | 1 |
| The graph failed on the input, or the result is not the one expected | The report | `the dry run did not pass` | 1 |

**What a dry run does not check.** A stand-in accepts whatever it is sent: a request the real service would refuse (JSON where it takes a picture, a field it requires left out, a tensor in the wrong layout) passes. The trace shows every request, so that it can be compared with what the service takes; the `build-service-graph` skill has the agent do that against the service descriptors. One run is one input on one set of answers: each case of a brief is a run of its own, and what depends on several inputs or on time is not exercised. Neither the brief nor the descriptors are read. And nothing proves that a recorded answer is what the service gives today; for that the graph is run against the services.

The repository's own test data ([`pkg/dryrun/testdata`](pkg/dryrun/testdata/)) dry-runs three of the example graphs on answers recorded from their services.

## Examples

The [`examples/`](examples/) directory contains complete scenarios: services started with Docker Compose and a pipeline that Service Graph runs against them. [examples/README.md](examples/README.md) lists them, with the prerequisites and the notes they share; each example's README explains how to run it and what the output should look like.

| Example | Input | What it shows |
|---------|-------|---------------|
| [video-anonymization](examples/video-anonymization/) | MJPEG stream | Face blurring on a live stream, served back as MJPEG |
| [vqa-blip](examples/vqa-blip/) | MJPEG stream | Image captioning over HTTP or the Open Inference Protocol |
| [pipeline](examples/pipeline/) | MJPEG stream | Two Open Inference Protocol models chained over gRPC |
| [asr](examples/asr/) | RTSP audio | Speech recognition on an audio stream |
| [object_detection_workflow](examples/object_detection_workflow/) | HTTP request | Detect, crop and classify, with templates between steps |
| [label_replacement](examples/label_replacement/) | HTTP request | The same, with predictions mapped back onto the boxes |
| [detections_consensus](examples/detections_consensus/) | HTTP request | Two detectors and a consensus vote |
| [vision-chat](examples/vision-chat/) | HTTP request; MJPEG stream | A vision model through the OpenAI API: questions about a picture, a stream watched under a JSON schema |
| [rag](examples/rag/) | HTTP request | Retrieval-augmented generation: embeddings, a vector store and a chat model |
| [llm-triage](examples/llm-triage/) | HTTP request | Routing on a model's answer under a JSON schema; routing by embedding similarity |
| [llm-gateway](examples/llm-gateway/) | OpenAI chat request | A graph between an OpenAI client and a model: a check, the operator's instructions, refusals in the API's format |
| [voice-assistant](examples/voice-assistant/) | HTTP request (a recording) | Speech recognition, a chat model and speech synthesis through the OpenAI API: a spoken question in, a spoken answer out |
| [audio-chat](examples/audio-chat/) | RTSP audio | Audio inside a chat message, for a model that hears it (not run yet) |
| [ppe-compliance](examples/ppe-compliance/) | RTSP video; HTTP request | Hard hats on a work site: two detectors in an ensemble, geometry in CEL, alerts, an annotated MJPEG stream |
| [browser-webcam](examples/browser-webcam/) | WebSocket (a web page) | Object detection on a browser's camera, through the WebSocket source in request/reply mode |
| [shadow-model](examples/shadow-model/) | HTTP request | A candidate model in the shadow of production: partial ensemble, circuit breaker, failover, a monitor |
| [model-cascade](examples/model-cascade/) | HTTP request | KServe InferenceGraph examples written as service graphs |
| [pose-triton](examples/pose-triton/) | RTSP video | A pose model over the Open Inference Protocol, with no code in the path: people lying down raise an alert |
| [sound-alarm](examples/sound-alarm/) | RTSP audio | A sound classifier over the Open Inference Protocol: alarms and sirens raise an alert |
| [frame-to-frame](examples/frame-to-frame/) | MJPEG stream; HTTP request | A model that returns a picture: tensors in and out, a live stream in the style of a mosaic |
| [rag-rerank](examples/rag-rerank/) | HTTP request | Retrieval with two searches and a reranker, a streamed answer, and fallbacks when a step fails |
| [voicemail-triage](examples/voicemail-triage/) | HTTP request (a recording) | Voicemails in any language transcribed, translated, classified and routed by urgency |
| [upload-moderation](examples/upload-moderation/) | HTTP request (a picture) | Caption, picture and face checks at once before publishing; faces pixelated |
| [answer-guard](examples/answer-guard/) | HTTP request | A chat model with Llama Guard on both sides |
| [plate-reader](examples/plate-reader/) | HTTP request (a picture) | Licence plates read by OCR and a vision model at once, checked by shape, against a watch list |
| [document-intake](examples/document-intake/) | HTTP request (a receipt) | Receipts into records, the model's reading checked in CEL (sums, VAT check digit) |
| [zone-occupancy](examples/zone-occupancy/) | MJPEG stream | People per zone, point-in-polygon in CEL, counts to InfluxDB |
| [visual-search](examples/visual-search/) | HTTP request | Picture search by picture or by words, and zero-shot labels, with CLIP on an inference server |
| [voice-actions](examples/voice-actions/) | HTTP request (a recording) | Spoken commands to devices with one round of function calling |
| [hard-examples](examples/hard-examples/) | MJPEG stream | Uncertain detections collected with annotations and crops, for labelling |
| [vehicle-attributes](examples/vehicle-attributes/) | HTTP request (a picture) | Each vehicle's type, colour (CLIP, zero-shot) and maker (a vision model) |
| [shelf-audit](examples/shelf-audit/) | HTTP request (a large picture) | Small objects found by detecting on overlapping tiles and merging the results |
| [city-report](examples/city-report/) | HTTP request (a report) | Citizens' reports classified from photo and text, anonymized, sent as Open311 service requests |

## Security Policy

The current release is the supported version. Security fixes are released together with all other fixes in each new release.

If you discover a security vulnerability in this project, please do not open a public issue.

Instead, report it privately by emailing us at digitalhub@fbk.eu. Include as much detail as possible to help us understand and address the issue quickly and responsibly.

## Contributing

To report a bug or request a feature, please first check the existing issues to avoid duplicates. If none exist, open a new issue with a clear title and a detailed description, including any steps to reproduce if it's a bug.

To contribute code, start by forking the repository. Clone your fork locally and create a new branch for your changes. Make sure your commits follow the [Conventional Commits v1.0](https://www.conventionalcommits.org/en/v1.0.0/) specification to keep history readable and consistent.

Once your changes are ready, push your branch to your fork and open a pull request against the main branch. Be sure to include a summary of what you changed and why. If your pull request addresses an issue, mention it in the description (e.g., “Closes #123”).

Please note that new contributors may be asked to sign a Contributor License Agreement (CLA) before their pull requests can be merged. This helps us ensure compliance with open source licensing standards.

We appreciate contributions and help in improving the project!

## Authors

This project is developed and maintained by **DSLab – Fondazione Bruno Kessler**, with contributions from the open source community. A complete list of contributors is available in the project’s commit history and pull requests.

For questions or inquiries, please contact: [digitalhub@fbk.eu](mailto:digitalhub@fbk.eu)

## Copyright and license

Copyright © 2025 DSLab – Fondazione Bruno Kessler and individual contributors.

This project is licensed under the Apache License, Version 2.0.