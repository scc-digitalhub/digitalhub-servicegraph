<!--
SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Hardening task list

This list tracks the work that came out of the December 2026 implementation review. It is ordered by phase; each phase states when it is done. Tick an item when its change and its regression test are merged.

- Status: Phases 0 to 3 are implemented, apart from the few items marked open below. Phases 4 and 5 are not started.
- Checks: `go vet ./...` and `HEALTH_PORT=0 go test -race ./...` must pass; CI runs both on every pull request.

## Phase 0 — Safety net

Done when the suite is green under the race detector and every defect has a regression test.

### Tooling

- [x] CI workflow running `gofmt`, `go vet` and `go test -race` (`.github/workflows/ci.yml`).
- [x] Test that every documented kind is registered in the binary (`main_test.go`).
- [x] One configuration entry point per plugin (`parseConfiguration`: strict decode, validation, defaults), used by both `Validate` and `Convert`. Done for the HTTP, WebSocket and MJPEG sources, the webhook, WebSocket and MJPEG sinks, and the HTTP, WebSocket and OpenInference nodes.
- [x] The same entry point for the RTSP source and the file and folder sinks.

### Defects

- [x] `webhook` and `websocket` sinks were documented but not linked into the binary.
- [x] Webhook sink crashed the process on a connection error, and started no workers when `parallelism` was omitted. Failed deliveries are now logged.
- [x] HTTP node dropped `max_retries`, `retry_on` and `retry_backoff_ms`; `params` never reached the URL.
- [x] OpenInference node: omitted `num_instances` gave zero workers and omitted `timeout` gave an expired deadline; the configured tensor shape was ignored; FP16 encoding was wrong; an empty `input_tensor_spec` was accepted; upstream error events were sent to the model.
- [x] MJPEG and RTSP sources panicked at start-up when the graph had no output. Validation now rejects such graphs.
- [x] MJPEG source dropped `max_retries` and `retry_backoff_ms`, never applied `read_timeout`, and emitted a non-numeric `X-Frame-Number`.
- [x] HTTP source: data race when starting in asynchronous mode.
- [x] `concat_template` HTML-escaped its output and turned a failed merge into an empty 200 event. It is now a text template, parsed and validated at start-up, with the node template functions available.
- [x] `concat` printed `text/plain` bodies as byte arrays and ignored content-type parameters such as `; charset=utf-8`.
- [x] Error event bodies were invalid JSON when the message contained quotes.
- [x] An omitted `port` bound a random port instead of the documented default (HTTP and WebSocket sources, MJPEG sink). `port: 0` still asks the OS for a free port.
- [x] WebSocket source required `capacity` and the MJPEG source required `frame_interval`, despite documented defaults.
- [x] WebSocket source never closed connections or their flows; the capacity check was unsynchronised and left rejected connections open.
- [x] WebSocket node rejected the documented `msg_type` key (only `msgType` worked) and ignored `headers` and `params`. The WebSocket sink ignored `headers` and `params` and had no `msg_type` default.
- [x] README drift: parameter order on the command line, `output`/`outputs` precedence (the code now matches the README: `outputs` wins), `servicegraph_events_in_total` was never incremented.
- [x] `go vet` failure in `pkg/model` tests.

### Found during implementation

- [x] Ensemble and switch branches that are sequences had all but their last node bypassed, because the builder overwrote a slice the fan-out goroutine reads.
- [x] Ensemble branches wrote to the header map of the event they share (fatal "concurrent map writes" under load). Request building no longer modifies the incoming event. Pulled forward from Phase 2.
- [x] Data race between `App.RunWithContext` and `App.SourcePort`.
- [x] A flow reporting an error after shutdown could panic on the closed error channel.
- [x] `Source.Start` and `Source.StartAsync` errors were discarded by the app (for example a port that cannot be bound).
- [x] MJPEG sink default port changed from 8090 to 8091: 8090 is also the health server default, so the two documented defaults could not both be used.
- [x] HTTP source: the default `write_timeout` (10 s) was shorter than the default `process_timeout` (30 s), so a pipeline slower than 10 s got its connection dropped instead of a reply. An unset `write_timeout` is now `process_timeout` + 5 s; an explicit value that does not exceed `process_timeout` is kept and logged as a warning.

### Example scenarios

Every scenario under `examples/` was run against the current code on 14 December 2026 (linux/arm64 containers, servicegraph built from the working tree). All of them produce the expected results with no error events.

- [x] `video-anonymization`: MJPEG source, HTTP node, MJPEG sink.
- [x] `detections_consensus`: three-node HTTP sequence. The configured `params` (thresholds, vote settings) now reach the services; before the Phase 0 fix they were dropped and the services ran on their defaults.
- [x] `label_replacement` and `object_detection_workflow`: detector, cropper and classifier with templates.
- [x] `asr`: RTSP audio source into the Whisper service.
- [x] `vqa-blip`: `vqa-pipeline.yaml` against the HTTP service, `vqa-pipeline-v2.yaml` against the PyTriton service.
- [x] `pipeline`: `pipeline.yaml` (also fully inside compose with an image built from the working tree), `pipeline-ext.yaml` and `pipeline-short.yaml` against the OpenInference services.

Fixed while running them:

- [x] OpenInference node: `BYTES` output tensors returned in `raw_output_contents` (as Triton does) kept their 4-byte length prefix in the output. They are now decoded into a list of strings.
- [x] Example images pulled the CUDA build of PyTorch (several GB per image, unused). The Dockerfiles of `label_replacement`, `object_detection_workflow`, `asr`, `pipeline` and `vqa-blip` now install CPU-only wheels, as `detections_consensus` already did.
- [x] `detections_consensus/Dockerfile-obj-det` no longer built: the pip bundled with the base image cannot install current wheels from the PyTorch-only index. pip is upgraded first.
- [x] `pipeline` Dockerfiles: unquoted `>=` version specifiers were parsed by the shell as output redirections.
- [x] `video-anonymization/README.md` used a `-config` flag that the binary does not have.

Fixed afterwards, in the examples themselves (they had needed command-line overrides to run):

- [x] `asr/pipeline_http.yaml` used the compose host names although the `servicegraph` service is commented out in its compose file. The host names now come from `GO2RTC_HOST` and `ASR_HOST` and default to `localhost`.
- [x] `vqa-blip/vqa-pipeline-v2.yaml` pointed at `localhost:9000`; it now uses 8001, the gRPC port of the example's PyTriton service. The compose file gained a go2rtc service that serves the sample video as the `camera` stream both pipelines read.
- [x] `pipeline/pipeline-short.yaml` used ports that did not match its compose file and had a stray `output:` key.
- [x] Caption templates in `pipeline` and `vqa-blip` produced invalid JSON.
- [x] `vqa-blip` health checks called `curl` or `requests`, neither of which the image is guaranteed to contain; they use the Python standard library.
- [x] The root `.dockerignore` excludes `examples/`.

The repaired `vqa-blip` compose setup was run end to end without overrides. The `asr` and `pipeline` edits were checked by loading the pipelines and validating the compose files, not by a new container run.

### Test reliability

- [x] Integration tests failed intermittently when the whole suite ran in parallel. Cause: a source listening on all interfaces can have its OS-assigned port bound again on `127.0.0.1` by a test server of another test binary (allowed on macOS), which then receives the requests. The HTTP and WebSocket sources and the MJPEG sink gained a `host` setting (bind address, default all interfaces) and the tests listen on loopback only.
- [ ] `TestSlidingWindow/earlyStreamClosure` in `pkg/streams/flow` is timing-based and fails occasionally under load. It tests an operator inherited with the stream library that is not reachable from YAML; fix or relax it when the windowing operators are exposed (Phase 5).

## Phase 1 — Synchronous error contract

Done when a failing service is reported to a synchronous caller at once, with its status. Decision taken: the caller receives the upstream status code (not a uniform 502).

- [x] Request/reply sinks receive error events in-band (`streams.ErrorReceiver`, `extension.ReplySink`); the error sink still gets a copy of every error event.
- [x] HTTP source replies with the status of the error event and a JSON body. A JSON object from the failing service is passed through; anything else is wrapped as `{"error": "<text>"}`.
- [x] HTTP node keeps the upstream status and body for error responses (also after retries are exhausted) and does not run the output template on them. An unreachable service is 502, a timeout 504.
- [x] Source-level errors (timeout, bad method, unreadable body) use the same JSON shape.
- [x] Reply headers are allow-listed (`Content-Type`, `Content-Language`, `Content-Disposition`, `Retry-After`, plus `response_headers` from the source spec); `Content-Length` is computed from the body written.
- [x] The caller's `Accept-Encoding` and hop-by-hop headers are no longer forwarded to services, so compressed responses are decoded before the next node.
- [x] Ensemble fails fast: a failed branch fails the merge with that branch's error.
- [x] WebSocket source replies to a failed message with `{"status": <code>, "error": <details>}`.
- [x] README section "Error handling".

Regression tests: `pkg/app/contract_test.go`.

## Phase 2 — Event envelope and correlation

Done when the ensemble mixing experiment yields zero mismatches and header forwarding is explicit. Both hold: the experiment that merged 23 of 60 requests wrongly is now a test and reports none.

- [x] Events have an ID and a stable timestamp, and are not modified after creation: constructors copy the header and field maps, accessors return copies, header lookup is case-insensitive. Nodes build their output with `streams.Derive`, which carries the ID, origin and timestamp of the input event; error events do the same (`streams.NewErrorEventFrom`).
- [x] Original request metadata travels with the event: `Event.GetOrigin()` returns a snapshot of the source request (method, URL, headers, query fields, timestamp), taken once when the event enters the flow (`streams.Admit`) and shared by every derived event.
- [x] Ensemble joins branch results by event ID (`flow.Ensemble`). Results with an ID the ensemble does not know (a branch that does not derive its output, such as the WebSocket node) are still matched by arrival order.
- [x] Per-ensemble failure policy: `on_error: fail_fast` (default) or `partial`. A partial result names the missing branches in the `X-Ensemble-Failed-Branches` header.
- [x] An event whose branch results never all arrive no longer waits for ever: `join_timeout_ms` (off by default) and `max_pending` (default 1024) resolve it, and results arriving afterwards are discarded rather than attached to another event.
- [x] Ensemble spec is validated strictly, like the other specs.
- [x] Explicit header forwarding for the HTTP node and the webhook sink (`forward_headers`). Decision taken: when it is not specified all headers of the original request are forwarded, to every node; an explicit empty list forwards none; a list forwards the named ones. Response headers of one service are no longer sent as request headers to the next, except `Content-Type`, which describes the body.
- [x] Error log entries include the event ID.
- [x] Designer: `forward_headers` on the HTTP node; `on_error`, `join_timeout_ms` and `max_pending` on the ensemble.
- [x] Examples re-checked after the header change: `video-anonymization`, `detections_consensus` and `asr` give the same results as before.

Regression tests: `pkg/streams/envelope_test.go`, `pkg/streams/flow/ensemble_test.go`, `pkg/util/headers_test.go`, `pkg/app/correlation_test.go`.

Follow-ups, with the decisions taken:

- [x] `forward_params` on the HTTP node. Decision: nothing is forwarded unless listed (`"*"` for all); configured `params` win.
- [x] Switch node. Decision: a branch without a condition is the default branch (at most one, anywhere in the list); an event that matches no condition, when there is no default branch, becomes an error with status 422. Error events from earlier nodes go around the switch. Previously unmatched events went to the last branch even if its own condition did not match.
- [x] The event ID is visible outside servicegraph as `X-Event-Id`: sent by the HTTP node and the webhook sink, used as the request id of OpenInference calls, and returned by the HTTP source with every reply and acknowledgement.
- [x] WebSocket node correlation. Decision: left as is. Messages received from a WebSocket service are new events, so an ensemble branch containing a WebSocket node is joined by arrival order. This is documented in the README.

Open:

- [ ] Templates only see the event body. Giving them access to the event ID and the origin (headers, query parameters) needs a change to how templates are executed.
- [ ] The switch node does not preserve input order across branches (documented).

## Phase 3 — Runtime lifecycle

Done when 200 keep-alive requests reuse one upstream connection and shutdown delivers every acknowledged event. Both hold and are tests (`pkg/app/lifecycle_test.go`); a real SIGTERM to the binary with three events in flight wrote all three before exiting with status 0.

Design decision: request/reply sources keep one flow per request (HTTP) or per connection (WebSocket). What is built once is what the flows share: each service node has a factory (`nodes.Factory`) owning its parsed configuration and its connections. A single shared flow for all HTTP requests was considered and rejected: it would turn `num_instances` (default 1) into a global concurrency limit, serialising requests, and replies of nodes that do not preserve event IDs (the WebSocket node) could no longer be routed to their caller.

- [x] Node resources are built once at start-up and shared by all flows: one HTTP connection pool per HTTP node, one gRPC connection per OpenInference node. 201 requests through two nodes open at most a handful of connections (previously one per node per request) and leave no goroutines behind.
- [x] Building a flow returns an error instead of panicking (`FlowFactory.GenerateFlow` returns a completion channel and an error). In request/reply mode the request is answered with 502; sources with a single flow build it before they start and fail start-up.
- [x] One context drives the lifecycle: `Source.Start`/`StartAsync` take a context, the sources install no signal handlers, and `sources.Stoppable` is gone. A second signal terminates the process at once.
- [x] Stopping drains: the source stops accepting input, closes its flow's input and waits for the flow to finish, which closes and flushes the sinks; then the error sink is flushed. Bounded by `SHUTDOWN_TIMEOUT` (default 10 s).
- [x] Events of stream sources carry a context that is not cancelled when the source stops, so in-flight events are finished rather than aborted.
- [x] MJPEG and RTSP sources return when their stream ends or when they give up reconnecting; the application then exits (with an error in the second case) instead of idling. The MJPEG source now resets its retry counter after a session that connected, as the RTSP source did.
- [x] RTSP source: each session has its own context and waits for its audio flusher, so a reconnect no longer leaves the previous session's flusher emitting stale audio.
- [x] WebSocket source: on stop it stops reading from clients, delivers the pending results, then closes each connection with a "going away" frame; in asynchronous mode the shared sink is closed and flushed afterwards.
- [x] WebSocket node closes its session when its input closes (close frame, bounded wait), so its flow completes. It also keeps consuming input after the remote side closed instead of blocking the flow.
- [x] Readiness endpoint `/ready` (starting, ready, stopping, source not ready); the health server is shut down with the application and a port it cannot bind is logged.

Found during implementation:

- [x] The WebSocket node panicked on every event when no `input_template` was set (`util.ConvertBody` assumed a byte slice), which silently stopped the node. It never worked in a graph without a template.
- [x] `net/http` treats a connection that was opened but never used as busy for up to 5 s during shutdown; a stop can therefore take that long when clients hold such connections. This is within the default timeout and not changed.

Open:

- [ ] Readiness does not reflect the services the nodes call (no dependency probing).
- [ ] A WebSocket node's session is opened per flow; the WebSocket source's per-connection flows and the HTTP source's per-request flows therefore open one session each. A node-level setting for a shared session would need the correlation rule that was left out in Phase 2.
- [ ] Creating a flow per request still costs a few dozen goroutines per request. It is cheap compared with a service call, but a pooled or shared flow could remove it if profiling shows it matters.
- [ ] OpenTelemetry is still set up inside the HTTP source (Phase 4).

## Phase 4 — Flow control, resilience and observability

Done when a slow node on a video pipeline keeps latency bounded.

- [ ] Per-edge buffer with an overflow policy: `block`, `drop_oldest` or `drop_newest`.
- [ ] Per-node timeout (the HTTP node timeout is fixed at 30 s) and circuit breaker.
- [ ] A panic in a node worker fails the event and keeps the worker; today the worker exits for good (HTTP and OpenInference nodes; the WebSocket node already recovers per element).
- [ ] Typed stream elements, or checked conversions, in place of unchecked type assertions.
- [ ] Webhook sink retries; WebSocket sink reconnection.
- [ ] Per-node Prometheus metrics (events, errors, latency, queue depth).
- [ ] Set up OpenTelemetry once in the app (today only the HTTP source does it); end asynchronous spans; keep request bodies out of span attributes by default.

## Phase 5 — Security and expressiveness

Scheduled by demand.

- [ ] TLS and authentication on sources; TLS, credentials and metadata on the HTTP, WebSocket and gRPC clients.
- [ ] WebSocket source origin check.
- [ ] Reject oversized HTTP requests with 413 instead of truncating them at `max_input_size`.
- [ ] Expose the existing filter, batch, window and throttle operators as YAML node types.
- [ ] Graphs beyond a tree: named edges, multiple inputs.
- [ ] Release image variant with H.264 support for the RTSP source.
- [ ] OpenInference: multi-dimensional template inputs, length-prefixed framing for `BYTES` input tensors (output tensors are done), model version in REST URLs; remove or implement the unused `data_field` and `output_tensor_spec` fields.
