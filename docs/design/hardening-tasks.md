<!--
SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Hardening task list

This list tracks the work that came out of the December 2026 implementation review. It is ordered by phase; each phase states when it is done. Tick an item when its change and its regression test are merged.

- Status: Phases 0 to 4 are implemented, apart from the few items marked open below. Phase 5 is not started.
- Checks: `go vet ./...` and `HEALTH_PORT=0 go test -race ./...` must pass, and `npm test` in `web/`; CI runs them on every pull request.

## Phase 0 — Safety net

Done when the suite is green under the race detector and every defect has a regression test.

### Tooling

- [x] CI workflow running `gofmt`, `go vet` and `go test -race` (`.github/workflows/ci.yml`), and the tests of the designer's validation (`npm test` in `web/`).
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
- [x] The window tests in `pkg/streams/flow` (`TestSlidingWindow/earlyStreamClosure`, `TestTumblingWindow`, `TestTumblingWindow_Ptr`) were timing-based with margins of 5 to 10 ms (none at all, in the worst case, for the sliding window one) and failed occasionally under load. Their timings are widened to margins of 60 ms and more; under CPU load the old versions failed 4 of 480 runs and the new ones 0 of 480. They still depend on wall-clock time, so a machine suspended mid-run can fail them. The other sliding window tests (`_SystemTime`, `_WithExtractor`, `_WithExtractorPtr`) keep their original timings: they have not been seen failing.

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
- [x] WebSocket node correlation. Decision: left as is (confirmed after the second pull request review, where arrival-order matching was accepted as a feature). Messages received from a WebSocket service are new events, so an ensemble branch containing a WebSocket node is joined by arrival order. This is documented in the README.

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
- [x] OpenTelemetry was still set up inside the HTTP source; moved to the application in Phase 4.

## Phase 4 — Flow control, resilience and observability

Done when a slow node on a video pipeline keeps latency bounded. It does: with a `drop_oldest` queue of two in front of a 50 ms node fed every 5 ms, the oldest event delivered is under half a second old (test `TestFlowControl_QueueKeepsLatencyBounded`). On a live MJPEG stream into a 300 ms service, the source read 333 frames in 12 s with a queue (36 processed, 294 dropped and counted) and only 41 without one, i.e. it had fallen about ten seconds behind.

- [x] Queue in front of any node (`queue: {size, overflow}`) with the policies `block`, `drop_oldest` and `drop_newest`. Dropped events are counted and summarised in the log, not reported as errors; error events are never dropped. A dropping queue is rejected inside an ensemble branch, where it would leave the ensemble waiting.
- [x] Per-node `timeout` on the HTTP node (it was fixed at 30 s) and on the webhook sink.
- [x] Circuit breaker (`circuit_breaker: {failure_threshold, reset_timeout}`) on the HTTP and OpenInference nodes, shared by all the flows of a node. Only failures of the service count (unreachable, timeout, status ≥ 500); a call abandoned by its caller counts neither way.
- [x] A panic while processing an event fails that event with a 500 and leaves the worker running (HTTP and OpenInference nodes).
- [x] Checked conversions on the application's path: tensor elements of the wrong type, nested arrays and unknown data types are errors instead of being skipped silently.
- [x] Webhook sink retries (`max_retries`, `retry_on`, `retry_backoff_ms`); WebSocket sink reconnection (`max_retries`, `retry_backoff_ms`). The retry logic is shared with the HTTP node (`pkg/resilience`).
- [x] Prometheus metrics at `/metrics` on the health port: events in and failed, per-node events, duration and in-flight count, queue depth and drops, circuit breaker state and rejections, plus Go runtime metrics.
- [x] OpenTelemetry is set up once by the application and flushed when it stops. The span of an asynchronous HTTP event continues the caller's trace and ends when the event leaves the flow. Bodies are recorded in spans only with `TRACE_BODIES=true`.
- [x] OpenInference failures carry a status that says whose they are (502 unreachable, 504 timeout, 429 overloaded, 4xx refused) instead of always 500, and calls are cancelled when the event's caller goes away.
- [x] Designer: queue, timeout and circuit breaker fields.

Open:

- [ ] The generic operators inherited with the stream library (`Map`, `Filter`, `FlatMap`, windows) still use unchecked type assertions. They are safe as the application uses them; they need checking before they are exposed as node types (Phase 5).
- [ ] Stream sources (MJPEG, RTSP, WebSocket) create no spans; only the HTTP source and the service nodes do.
- [ ] The WebSocket service node has no metrics, timeout or circuit breaker: it has no request/response pair to measure.
- [ ] Sinks have no metrics of their own (deliveries, failures, retries).
- [ ] The queue depth metric is shared by all flows of a node, so it is not meaningful in HTTP request/reply mode (one flow per request).

## Dependency upgrade (14 December 2026)

All Go dependencies were upgraded to their latest releases and the result verified: build, vet, the race-enabled test suite, static Linux builds for amd64 and arm64, the container image (built and run), and real RTSP audio and video streams.

- [x] OpenTelemetry 1.43 → 1.48 (contrib 0.64 → 0.73), gRPC 1.80 → 1.86, Prometheus client 1.23 → 1.25, ojg 1.27 → 1.28, pion/rtp, testify, protobuf, and the indirect dependencies.
- [x] gortsplib v4 → v5 (5.7.1). The v4 line is discontinued: its latest release, v4.16.3, is an empty module that only says to switch. The API used here is unchanged apart from the import path and how the client is given its scheme and host.
- [x] The required Go version is now 1.26 (set by the upgraded dependencies); the Dockerfile builds with `golang:1.26-alpine`.
- [x] Web designer: Vite 5 → 6, which removes the esbuild development-server advisory; other packages updated within their declared ranges.

Found while verifying:

- [x] Tracing set-up failed with the upgraded SDK ("conflicting Schema URL"), because the code named an attribute schema version of its own. The service name is now added without one, so the SDK's schema applies and later upgrades cannot conflict.
- [x] The function that shuts tracing down did nothing, so the spans of the last seconds before exit were never exported. The tracer and meter providers are now shut down, which flushes them. This corrects the Phase 4 statement that tracing was flushed on stop.
- [x] RTSP video did not recognise MJPEG announced with a dynamic payload type (as go2rtc does) and reported "no supported video format". This was already the case with the old library; such streams are now accepted.

Not upgraded:

- [ ] Web designer major versions: React 19, MUI 9, zustand 5, js-yaml 5, lucide-react 1.x, Vite 7/8. They change the UI framework or need a newer Node.js than the 18 in use, and the designer has no tests to verify them with.
- [ ] ESLint 8 → 9 in the designer. It needs a configuration migration, and the designer has no ESLint configuration at present, so `npm run lint` does not work either way. The five remaining `npm audit` findings (moderate, `glob` via ESLint 8) come from this development-only chain.
- [ ] GitHub Actions versions and the Python packages of the example services were left as they are.
- [ ] No vulnerability scan (`govulncheck`) was run on the Go dependencies.

## Defects found while documenting the examples (15 December 2026)

- [x] A number or boolean given for a text field was rejected (`cannot unmarshal number into ... of type string`). This broke key=value overrides of query parameters (`object-detection.params.threshold=0.8`, typed as a number by the command line) and YAML written without quotes (`params: {top_k: 3}`). Configuration decoding (`util.Convert`) now turns such values into text where the target field is text; text for a number is still an error, and unknown fields are still rejected.
- [x] Numeric parameters of an OpenInference node never reached the model: YAML numbers are decoded as floating-point and only Go `int` was handled, so `blur_factor: 75` in the `pipeline` example was dropped without a word. Whole numbers are now sent as integer parameters, fractional numbers as text (the protocol version used has no floating-point parameter), and other values are rejected at start-up. The REST protocol now carries boolean and integer parameters too; it used to send strings only.

Regression tests: `pkg/app/params_test.go` (an HTTP service and a gRPC inference server receiving the values), `pkg/util/util_test.go`, `pkg/nodes/openinferenceclient/defaults_test.go`.

## Defect found while adding expressions (15 December 2026)

- [x] The `label_replacement` and `object_detection_workflow` pipelines failed for an image with exactly one detection. Their templates collected the crops with a wildcard (`jp "$.classification_inputs[*].image_b64"`), and `jp` returns a single match as a bare value: the classifier received a string where it takes a list and answered 500. With no detection the same template produced `null`. Both templates now build the list with `range`, so it is a list for any number of crops. The `jp` function itself is unchanged.

Regression tests: `pkg/app/examples_expr_test.go`. The fixed `label_replacement` pipeline was also run against its services, with four detections and with one.

## Pull request review fixes (15 December 2026)

Findings of the review of the hardening branch. Each fix has a regression test (or, where noted, a check against real software); for most of them the test was also run against the code before the fix and failed.

High:

- [x] The README lost about 300 lines (Operations, environment-variable interpolation, strict validation, Quick Start, Designer) in the commit that added the examples' READMEs: a search for the heading `## Examples` also matched `### Examples`. Restored; the README now differs from the version before that commit only by the intended additions.
- [x] The circuit breaker never opened for a service that hangs: the HTTP source's request context, not its `process_timeout` deadline, travelled with the event, so the node saw "cancelled" and recorded nothing. The event now carries the deadline; a call cut short by the request's deadline counts as a failure, a cancelled one as abandoned (`resilience.Breaker.RecordOutcome`), in the HTTP and OpenInference nodes. Events whose deadline passed before the node are not sent.
- [x] Ensemble: a late result whose event had dropped out of the memory of resolved events was attached to whichever event was waiting. Results that descend from an admitted event, or come from a branch seen to carry IDs through, are now matched by ID only.
- [x] Ensemble: in a branch matched by arrival order (WebSocket node), one join timeout shifted every later pairing by one. The ensemble now counts the results each such branch still owes to resolved events and discards them when they arrive. (Replaced by sequence numbers in the second review.)
- [x] Ensemble: `fail_fast` waited for the slowest branch (for ever without `join_timeout_ms`). The first failure now resolves the event at once.
- [x] Queues with a drop policy accepted error events without limit. Error events keep priority over ordinary events, but a queue full of them drops them like any other; the size is never exceeded.
- [x] The WebSocket node never finished when its input closed during a reconnection, leaking the session and holding shutdown for its full timeout. Ending the input now stops reconnection. Its replies also no longer carry the session's context, which ends with the session and would make the next node refuse them.
- [x] HTTP source in request/reply mode: a pipeline producing more than two results per request left that request's flow blocked for ever. Results after the first are now discarded.

Medium:

- [x] MJPEG and RTSP `max_retries` never took effect against a server that accepts connections and sends nothing: the retry counter was reset after any attempt longer than the backoff. It is now reset only after a session that delivered data.
- [x] `SHUTDOWN_TIMEOUT` applied to each phase of the stop separately, and flushing the error sink had no limit. It is now one budget for the whole stop, starting at the signal (`sources.DrainDeadline`).
- [x] An App could not be run a second time (every request answered 502). The shared node resources are built per run.
- [x] The WebSocket sink lost the first message after the peer dropped the connection. It now reconnects before writing once its reader has seen the connection end. A message written in the instant of the drop can still be lost (no delivery acknowledgement in WebSocket); documented.
- [x] The OpenInference retry backoff slept through cancellation (23 s measured in the test). It now ends with the event's context.
- [x] The WebSocket source had no message size limit: `max_message_size` (default 10 MB) closes the connection with 1009.
- [x] WebSocket source shutdown race: a connection completing its handshake during shutdown could write to the closed output (send on a closed channel). Connections are now admitted, and counted, under the same lock that marks the source as stopping. Not reproduced, fixed by construction, with a unit test for the admission rule.

Found on main as well:

- [x] RTSP H.264 produced no frames: the decoder was closed when the track was set up, before playback. Verified with OpenH264 and a real H.264 stream from go2rtc: 0 frames before, 25 after, decoding to the right picture.
- [x] G.711 audio came out big-endian while LPCM came out little-endian, both labelled `audio/L16`. All audio is now little-endian, labelled `audio/pcm` with `X-Audio-Byte-Order: little-endian` (`audio/L16` means big-endian). Measured on real streams: go2rtc LPCM, standard L16 and µ-law all come out little-endian.
- [x] `max_input_size` silently truncated the body: now 413.
- [x] MJPEG boundary parsing broke when the Content-Type had other parameters; it is now parsed as a MIME parameter.

Low:

- [x] Prometheus counters are process-wide: the circuit breaker state is reset when a node is created, and the metrics tests compare deltas (they pass with `-count=2`).
- [x] Tests no longer call `require` from goroutines they start; two lifecycle tests wait for events instead of sleeping; the readiness test checks the 503 while draining.
- [x] `/ready` could report "ready" after a stop requested during start-up.
- [x] The ensemble logged a warning for every event resolved by the pending limit; it now logs a summary at most every 10 s.
- [x] Bodies were never recorded in traces when the content type had parameters (`application/json; charset=utf-8`).
- [x] The span of an asynchronous HTTP event was never ended on the 400, 413 and 504 paths.
- [x] Integer tensor values out of range wrapped silently (UINT8 300 became 44); they are now errors, as are fractional values.
- [x] `.gitignore` ignores the binaries built in the repository root (`/digitalhub-servicegraph`, `/servicegraph`).

## Second pull request review (15 December 2026)

Findings of the review of commit `c61a637` ("PR fixes"). Each fix has a regression test; every test listed was also run against `c61a637` and failed there, except where noted.

Blocking:

- [x] Ensemble: the per-branch counter of owed results (previous round) mis-merged results without any error when `fail_fast` resolved events out of order; after one lost reply it discarded every later reply of the branch; it had no upper limit; and a passed-through error arriving after its event was resolved left it one too high. Replaced by sequence numbers: every event gets one as it enters the ensemble, and the n-th result of an arrival-order branch goes to the n-th event. A result that carries a known ID (a passed-through error, or an error event from the WebSocket node) moves the branch past its event. A result for a resolved event is discarded as late, unless the event timed out more than one further `join_timeout_ms` ago: its result is then presumed lost, and the branch's result goes to the next event. Tests: `TestEnsemble_FailFastOutOfOrderKeepsArrivalOrderAligned`, `TestEnsemble_ArrivalOrderBranchRecoversFromLostReplies` (one lost reply, and an outage of 20 events), `TestEnsemble_LatePassedThroughErrorKeepsArrivalOrderAligned`. (Revised in the third review: results carrying an ID fill only their own slot, and nothing is presumed lost.)
- [x] A stuck error sink still hung shutdown: a report waiting for room on the error channel held the lock the channel's closing needs. Reports now also wait on a "closing" channel, released when the stop begins; what could not be handed over is counted and logged. Test: `TestLifecycle_StuckErrorSinkDoesNotHangTheStop` (the application did not stop on `c61a637`). (Revised in the third review: the reports are released when the stop begins, not after the drain.)

Should fix:

- [x] The breaker blamed a service for time that earlier steps had used up: in a sequence `[slow, healthy]` the healthy service's circuit opened. A call cut off by the deadline now counts only if it had a fair chance (at least the node's `timeout`, or half the event's time budget, whichever is less), and a call that got an answer is judged by that answer, even at the deadline. Tests: `TestResilience_SlowEarlierStepDoesNotOpenTheNextCircuit`, `TestBreaker_RecordOutcome`.
- [x] The breaker accepted outcomes of calls made in an earlier state: a late success closed an open circuit without a trial, and a late abandonment let a second trial through. `Allow` now returns a ticket naming the breaker's generation (every state change starts one), and outcomes of earlier generations are ignored. Test: `TestBreaker_IgnoresOutcomesOfEarlierStates` (unit test of the new API; not run against `c61a637`).
- [x] INT64 and UINT64 tensor values at the type's limit passed the range check (the limits are not exact in float64) and converted differently on amd64 and arm64. The upper limits are now exclusive. Test: `TestConvertTensorData_IntegerRanges`.
- [x] The WebSocket node reconnected from its reader and its writer at once, each closing the other's new connection (4 sessions instead of 2 in the test). One goroutine reconnects; the other uses the new connection. Inputs the node cannot send (input template error, failed write) now become error events for them, so they are reported and an ensemble stays aligned. Test: `TestWebSocketClient_ReconnectsOnceWhenBothSidesSeeTheDrop`.
- [x] The WebSocket sink's reconnection ignored shutdown: with `max_retries: -1` and the peer gone it never finished. Once its input ends it stops waiting to reconnect (a dial or backoff in progress is interrupted). Test: `TestWebSocketSink_FinishesWhenInputEndsWhileReconnecting`. (Revised in the third review: the end of the input was the wrong signal; the sink now gives up when the application aborts it.)
- [x] RTSP audio: 24-bit LPCM was byte-swapped in pairs, and the last byte of 8-bit audio was zeroed. Samples are now reversed by their own width (8-bit copied as is), and the rolling buffer and chunks keep whole frames. Tests: `TestToLittleEndian`, `TestAudioBuffer_KeepsWholeFrames` (new functions; not run against `c61a637`).
- [x] RTSP: stopping the source during DESCRIBE/SETUP/PLAY waited for the client's read timeout (9.7 s). The client is now closed when the context ends. Test: `TestStartAsync_StopsWhileConnecting`.
- [x] HTTP source: `max_input_size: 9223372036854775807` made the read limit wrap to a negative value, so every body was empty. Test: `TestNewHTTPEvent_LargestInputLimit`.

Minor:

- [x] RTSP: `audio_chunk_size` larger than `audio_max_size` is rejected.
- [x] WebSocket source: a connection handler waiting for its flow outlived the source by up to 5 s, while the application released the node resources the flow used. Once the stop budget is spent, handlers stop waiting (and stop feeding a flow that takes no input). Test: `TestStop_HandlersFinishWithTheSource`.
- [x] A `GenerateFlow` after the run released its resources read the shared maps without the lock and built resources nothing released. Each run now has an immutable set of shared resources, and a flow requested after release is refused. Test: `TestLifecycle_NoFlowAfterTheRunEnds`.
- [x] `TestLifecycle_NotReadyWhenStoppedDuringStartup` could not fail. It now uses a source that reports ready throughout and a test hook that lets the stop arrive before the run is marked running. It fails 5 of 5 times with the readiness fix removed, and passes with it.
- [x] README: a synchronous HTTP reply is the flow's first result, and a flow that produces none gets 504.
- [x] Found while verifying: right after a stop, `/ready` could say "not ready" instead of "stopping" (the source clears its own ready flag before the application's watcher records the stop; `TestLifecycle_ReadinessEndpoint` failed once in four runs). The application now checks the run's context directly.
- [x] FP16 values were rounded twice (via float32); they are now rounded once from float64. Tests: `TestFloat64ToFloat16_RoundsOnce`, `TestFloat64ToFloat16_IsNearest`.
- [x] Ensemble: evictions counted since the last summary are logged when the ensemble finishes.

Decision:

- [x] WebSocket correlation stays as decided in Phase 2, and arrival-order matching is an accepted feature. A WebSocket node does not pair replies with requests (it also serves streaming services that answer a message several times or not at all). As a consequence, after a reply that never comes, the branch's later replies are one slot off for the rest of the flow, as described in the third review. The README documents this under Ensemble Node and recommends a node that carries the event ID where wrong joins are unacceptable.

## Third pull request review (15 December 2026)

Findings of the review of commit `38e531c` ("PR evaluation fixes"). Every test listed was also run against `38e531c` and failed there, except where noted.

Blocking:

- [x] Ensemble branches matched by arrival order (WebSocket node) still joined results with the wrong event, worse than on `c61a637` in two ways. An upstream error, which the WebSocket node passes on ahead of the replies it still owes, moved the branch past those events (34 of 40 events joined wrongly with an error on the fifth). A reply slower than twice `join_timeout_ms` was presumed lost and joined with newer events. Decision: strict slots, no guessing. A result carrying an ID fills only its own event's slot; the n-th result of the branch goes to the n-th event and to no other, and is discarded as late if that event is resolved or forgotten. Every event resolved without such a branch's result is counted (`servicegraph_ensemble_unanswered_total`) and summarised in the log. Accepted limitation, now documented accurately in the README: after a reply that never comes, the branch is one slot off (one more per further lost reply) for the rest of the flow, with failed events where the slot is already resolved and wrong joins where it is still waiting. Tests: `TestEnsemble_UpstreamErrorDoesNotShiftArrivalOrder`, `TestEnsemble_SlowReplyIsNotJoinedWithAnotherEvent`, and `TestEnsemble_LostReplyFailsLaterEventsRatherThanGuessing` (which fixes the accepted behaviour; not run against `38e531c`, which has no unanswered report).
- [x] The WebSocket sink still hung with `max_retries: -1` when two messages arrived during an outage: the goroutine that was to notice the end of the input was blocked handing over the second message. The same change lost a last message that needed an ordinary reconnection. Sinks may now implement `streams.Aborter`. The application aborts the output sinks when the source has returned (flows drained or stop budget spent), and the error sink when its flush wait ends. The WebSocket sink reads its input directly again and gives up reconnecting only when aborted. Tests: `TestWebSocketSink_DeliversTheLastMessageAfterReconnecting`, `TestWebSocketSink_AbortEndsReconnection` (passes on `38e531c` when given an equivalent `Abort`: the hang it guards against needs the application's abort).

Should fix:

- [x] WebSocket node: the reader closed the output while the writer could still send an error event on it (a data race, and the event was lost). The writer is now the only goroutine that closes the output, once the reader has finished; inputs that arrive after the session ended become error events (502). Test: `TestWebSocketClient_InputsAfterTheSessionEndBecomeErrors` (under the race detector).
- [x] WebSocket node: with `max_retries: -1`, a node whose writer was reconnecting when its input closed never finished (also on `c61a637`). The node now has a factory that tracks its sessions; `Close`, called when the run ends, aborts them. Test: `TestWebSocketFactory_CloseAbortsReconnection` (new API; not run against `38e531c`).
- [x] A stuck error sink still took the whole stop budget with the flows blocked: blocked error reports were released only after the drain. They are now released when the stop begins, and the loss count covers every error event not handed to the error sink (dropped, or still queued); it used to report 1 for about 65 lost. Test: `TestLifecycle_StuckErrorSinkDoesNotHoldTheFlows` (an ordinary event queued behind the errors reaches the output, and the count matches).
- [x] Breaker: the time budget was measured from the event's timestamp, taken after the body had been read, while the deadline starts before. A slow upload made the budget look short, and a healthy service could be blamed. Sources now record the budget's start in the context (`streams.WithTimeBudget`, `streams.BudgetStart`). Test: `TestResilience_SlowUploadDoesNotOpenTheCircuit`.

Not related to the review:

- [x] `TestThrottler_WithDiscard` (stream library) failed about 1 time in 20 under the race detector. Not a timing problem: in `Discard` mode the throttler hands elements to a one-place buffer without blocking, so which elements after the first survive depends on scheduling, and the test expected exactly `a, b`. It now checks what the throttler guarantees (first element `a`, at most two per interval and four in all, input order kept, output closed), with a 100 ms interval instead of 20 ms; `TestThrottler_WithBackpressure` uses 50 ms instead of 10 ms. Both pass 100 runs out of 100, and 50 out of 50 while other tests load the machine.

## Fourth pull request review (15 December 2026)

Findings of the review of commit `a43905d`. Every test listed was also run against `a43905d` and failed there, except where noted.

Blocking:

- [x] The asynchronous WebSocket source waited for its output sink without a limit, and the application aborted the sinks only after the source had returned: with a WebSocket sink reconnecting (`max_retries: -1`) the application never stopped. The source now waits within the stop budget and then aborts the sink (`sources.AwaitSink`). Independently, the application now has a watchdog: when the stop budget is spent it aborts the output and error sinks and the node factories that support it (`nodes.Aborter`), whether or not the source has returned. Test: `TestLifecycle_WebSocketSourceStopsWhileItsSinkIsStuck`.

Should fix:

- [x] A WebSocket node's first connection could not be interrupted: with `max_retries: -1` and the service down, asynchronous HTTP never started serving and ignored the stop signal, and in request/reply mode every request hung. Building a flow now takes a context (`FlowFactory.GenerateFlow(ctx, ...)`, `nodes.Factory.NewFlow(ctx)`): the request's (`process_timeout`) in request/reply mode, the run's otherwise. The node's sessions also live under its factory's context, so aborting the factory stops a first connection too. A request whose flow cannot be built in time gets 504. Tests: `TestLifecycle_StopsWhileANodeIsMakingItsFirstConnection`, `TestLifecycle_RequestGetsTimeoutWhileANodeCannotConnect`.
- [x] During a stop, error events were dropped as soon as the error channel was full, even for an error sink that was only slow (119 of 200 in the test). They now keep waiting while the error sink makes progress, and are dropped only when it has made none for a second, or when a quarter of the budget is left. Test: `TestLifecycle_SlowErrorSinkLosesNothingDuringTheStop`; `TestLifecycle_StuckErrorSinkDoesNotHoldTheFlows` still passes.
- [x] `servicegraph_ensemble_unanswered_total` missed a branch that never answers. The application now marks ensemble branches that contain a WebSocket node, and they are counted from the first event. Test: `TestEnsemble_MarkedBranchThatNeverAnswersIsReported` (new API; not run against `a43905d`). Wrong joins in steady traffic cannot be counted: the README now says so plainly, and the application logs a warning at start-up for every ensemble branch with a WebSocket node in a long-lived flow.
- [x] README: after a lost reply in steady traffic, later events are joined at once with the next event's reply (they do not wait for `max_pending`). Corrected.

Minor:

- [x] A slot filled by an ID-carrying result and then dropped out of the history window counted as owing a reply. Filled slots ahead of the branch's position are now remembered separately (bounded by the window). Test: `TestEnsemble_FilledSlotIsRememberedBeyondTheWindow` (the review's case: lag of 1100 events, error at the 50th).
- [x] Abort and factory `Close` did not interrupt a WebSocket handshake in progress (gorilla waits for its 45 s handshake timeout once TCP is connected). `util.DialWebSocket` closes the raw connection when the context ends; the sink and the node use it. A reconnection that completes after the node was aborted now closes its connection. Test: `TestDialWebSocket_GivesUpDuringTheHandshake` (new function).
- [x] The WebSocket sink had no write deadline: a peer that stops reading blocked it for ever, and Abort could not release it. Writes now time out after 10 s, and Abort closes the connection. Test: `TestWebSocketSink_AbortReleasesABlockedWrite`.
- [x] Error forwarder: each run now has its own error path, so a forwarder left behind by a run cannot change the next run's counts; reports that arrive after the run are counted as lost.
- [x] `TestThrottler_WithDiscard` could not tell a throttler that lets too few events through. `TestThrottler_DiscardModeAppliesTheQuota` checks the quota exactly (discard mode with room for the whole input); it passes on `a43905d` too, as the throttler is unchanged.
- [x] README: a stream source held back by an output that cannot deliver does not notice that its stream has ended, so the application keeps running until it is asked to stop. Documented.

## Defects found while building the new examples (17 December 2026)

- [x] The WebSocket source sent every result as a text message unless its content type was exactly `application/octet-stream`. A picture (`image/jpeg`) or audio returned by the graph went out as a text message with bytes that are not UTF-8, and a browser closes the connection on such a message: the `browser-webcam` example could not work. Results are now sent as text when their content is textual (`text/...`, JSON, XML, or no content type) and valid UTF-8, and as binary otherwise. The README states the rule, and how messages become events.

Regression tests: `pkg/sources/websocket/frames_test.go` (the rule, and a client that sends a picture and must receive a binary message; it fails with the old code).

- [x] `video-anonymization`: the face service required `opencv-python>=4.8.0` with no upper bound. A build now installs OpenCV 5, which removed `cv2.dnn.readNetFromCaffe`, and the service crashed at start-up whenever the DNN model files of its `setup.sh` were present (its container image, which has no models, fell back to the Haar cascade and hid it). Pinned below 5 in `examples/video-anonymization/requirements.txt`; found when `upload-moderation` reused the service with the models mounted.

## Phase 5 — Security and expressiveness

Scheduled by demand.

- [ ] TLS and authentication on sources; TLS, credentials and metadata on the HTTP, WebSocket and gRPC clients.
- [ ] WebSocket source origin check.
- [x] Reject oversized HTTP requests with 413 instead of truncating them at `max_input_size` (done with the pull request review fixes).
- [ ] Expose the existing filter, batch, window and throttle operators as YAML node types.
- [ ] Graphs beyond a tree: named edges, multiple inputs.
- [x] Release image variant with H.264 support for the RTSP source: the media variant (`Dockerfile.media`, image tags with the suffix `-media`), built with the `openh264` and `libjpegturbo` tags and published by the release workflow next to the default image. CI runs vet and the tests with both tags. See "Build Variants" in the README, including the note on H.264 licensing.
- [ ] OpenInference: multi-dimensional template inputs, length-prefixed framing for `BYTES` input tensors (output tensors are done), model version in REST URLs; implement or remove `data_field` and `output_tensor_spec` (since December 2026 `output_tensor_spec` is optional, and both are documented as not used; removing them would refuse the graphs that set them).
