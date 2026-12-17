// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

// Regression tests for Phase 3 of docs/design/hardening-tasks.md: runtime lifecycle.

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/extension"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runYAML starts the graph and returns the app, its source port (0 for
// sources without one), a function that stops it and the channel on which
// RunWithContext's result arrives.
func runYAML(t *testing.T, y string) (a *App, port int, stop context.CancelFunc, result chan error) {
	t.Helper()
	reader, err := model.NewReader()
	require.NoError(t, err)
	graph, err := reader.ReadYAML(strings.NewReader(y))
	require.NoError(t, err)
	if graph.Input.Kind == "http" || graph.Input.Kind == "websocket" {
		graph.Input.Spec["host"] = "127.0.0.1" // see startYAML
	}
	a, err = NewApp(*graph)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	result = make(chan error, 1)
	go func() { result <- a.RunWithContext(ctx) }()
	if graph.Input.Kind == "http" || graph.Input.Kind == "websocket" {
		port = waitForPort(a, 5*time.Second)
		require.NotZero(t, port, "source failed to bind")
	}
	return a, port, cancel, result
}

func waitResult(t *testing.T, result chan error, timeout time.Duration) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(timeout):
		t.Fatal("the application did not stop")
		return nil
	}
}

// Done-criterion: requests reuse the connection to a service instead of
// opening one per request, and per-request flows leave nothing behind.
func TestLifecycle_RequestsReuseServiceConnections(t *testing.T) {
	var opened atomic.Int32
	service := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		fmt.Fprint(w, "ok")
	}))
	service.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	service.Start()
	defer service.Close()

	port := startYAML(t, syncGraph("  type: sequence\n  nodes:\n"+httpNode("  - ", "a", service.URL, "")+httpNode("  - ", "b", service.URL, "")))

	client := &http.Client{}
	post := func() {
		resp, err := client.Post(fmt.Sprintf("http://127.0.0.1:%d/", port), "text/plain", strings.NewReader("x"))
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
	}
	post() // warm up: connections are opened here
	before := runtime.NumGoroutine()

	const n = 200
	for i := 0; i < n; i++ {
		post()
	}
	// Two nodes call the service: a couple of connections in total, however
	// many requests are made (it used to be one per node per request).
	assert.LessOrEqual(t, int(opened.Load()), 4, "connections opened to the service for %d requests", n+1)

	// The flows of finished requests are gone.
	assert.Eventually(t, func() bool { return runtime.NumGoroutine() <= before+10 }, 5*time.Second, 50*time.Millisecond,
		"goroutines before=%d after=%d", before, runtime.NumGoroutine())
}

// Done-criterion: stopping delivers every acknowledged event. The original
// experiment returned with 1 of 3 delivered and the sink never flushed.
func TestLifecycle_StopDrainsAcknowledgedEvents(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write(body)
	}))
	defer slow.Close()

	y := "input:\n  kind: http\n  spec:\n    port: 0\noutput:\n  kind: capture\n  spec:\n    id: drain\nflow:\n" + httpNode("  ", "slow", slow.URL, "")
	_, port, stop, result := runYAML(t, y)

	const n = 3
	var acked sync.WaitGroup
	for i := 0; i < n; i++ {
		acked.Add(1)
		go func(i int) {
			defer acked.Done()
			assert.Equal(t, http.StatusOK, postTo(t, port, fmt.Sprint(i), nil).status)
		}(i)
	}
	acked.Wait() // all acknowledged; the last ones are still being processed

	stop()
	require.NoError(t, waitResult(t, result, 10*time.Second))

	// RunWithContext has returned: everything must already be in the sink,
	// and the sink must have been closed.
	assert.Len(t, captured("drain"), n, "acknowledged events delivered when the application stopped")
	sink, _ := captures.Load("drain")
	select {
	case <-sink.(*captureSink).done:
	default:
		t.Error("the output sink was not flushed and closed")
	}
}

// A flow that cannot be built is an error, not a panic: a 502 for the request
// in request/reply mode, and the reason the application stops in async mode.
func TestLifecycle_FlowBuildFailureIsAnErrorNotAPanic(t *testing.T) {
	unreachable := "ws://" + unusedAddr(t) + "/ws"
	wsNode := "  type: service\n  name: session\n  config:\n    kind: websocket\n    spec:\n      url: " + unreachable + "\n      msg_type: 1\n"

	// Request/reply: every request gets its own flow, hence its own session.
	port := startYAML(t, syncGraph(wsNode))
	r := postTo(t, port, `{}`, nil)
	assert.Equal(t, http.StatusBadGateway, r.status)
	assert.Contains(t, r.body, "session")
	// The application is still serving.
	assert.Equal(t, http.StatusBadGateway, postTo(t, port, `{}`, nil).status)

	// Asynchronous: the single flow is built at start-up, before the source
	// starts listening, so the application stops with the error.
	reader, _ := model.NewReader()
	graph, err := reader.ReadYAML(strings.NewReader("input:\n  kind: http\n  spec:\n    port: 0\n    host: 127.0.0.1\noutput:\n  kind: ignore\nflow:\n" + wsNode))
	require.NoError(t, err)
	a, err := NewApp(*graph)
	require.NoError(t, err)
	result := make(chan error, 1)
	go func() { result <- a.RunWithContext(context.Background()) }()
	err = waitResult(t, result, 10*time.Second)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "session")
}

// echoWS is a WebSocket service that echoes messages and counts its sessions.
type echoWS struct {
	*httptest.Server
	open   atomic.Int32
	opened atomic.Int32
}

func newEchoWS() *echoWS {
	e := &echoWS{}
	upgrader := websocket.Upgrader{}
	e.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		e.open.Add(1)
		e.opened.Add(1)
		defer e.open.Add(-1)
		defer conn.Close()
		for {
			kind, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if conn.WriteMessage(kind, append([]byte("echo:"), msg...)) != nil {
				return
			}
		}
	}))
	return e
}

func (e *echoWS) wsURL() string { return "ws" + strings.TrimPrefix(e.URL, "http") }

// A WebSocket node's session ends with its flow: it used to stay open for
// ever, one per request.
func TestLifecycle_WebSocketNodeClosesItsSession(t *testing.T) {
	service := newEchoWS()
	defer service.Close()
	wsNode := "  type: service\n  name: session\n  config:\n    kind: websocket\n    spec:\n      url: " + service.wsURL() + "\n      msg_type: 1\n"
	port := startYAML(t, syncGraph(wsNode))

	for i := 1; i <= 3; i++ {
		r := postTo(t, port, fmt.Sprintf("m%d", i), nil)
		require.Equal(t, http.StatusOK, r.status)
		assert.Equal(t, fmt.Sprintf("echo:m%d", i), r.body)
	}
	assert.Equal(t, int32(3), service.opened.Load(), "one session per request")
	assert.Eventually(t, func() bool { return service.open.Load() == 0 }, 5*time.Second, 20*time.Millisecond,
		"sessions still open after their requests finished: %d", service.open.Load())
}

// A stream source that gives up reconnecting stops the application with an
// error instead of leaving it idle, and a stop request ends it promptly.
func TestLifecycle_StreamSourceStopsTheApplication(t *testing.T) {
	y := func(extra string) string {
		return "input:\n  kind: mjpeg\n  spec:\n    url: http://" + unusedAddr(t) + "/stream\n    retry_backoff_ms: 20\n" + extra +
			"output:\n  kind: ignore\nflow:\n" + httpNode("  ", "svc", "http://127.0.0.1:1/", "")
	}

	_, _, _, result := runYAML(t, y("    max_retries: 2\n"))
	err := waitResult(t, result, 10*time.Second)
	require.Error(t, err, "giving up must stop the application")
	assert.Contains(t, err.Error(), "giving up after 2 reconnect attempts")

	// Unlimited retries: it keeps trying until it is stopped.
	a, _, stop, result := runYAML(t, y(""))
	// The source keeps failing to connect; it must never report ready.
	for i := 0; i < 20; i++ {
		assert.False(t, a.Ready(), "a source without a stream is not ready")
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	assert.NoError(t, waitResult(t, result, 5*time.Second))
}

// The readiness endpoint follows the lifecycle; liveness stays up.
func TestLifecycle_ReadinessEndpoint(t *testing.T) {
	// The service holds a request until released, to keep the stop draining.
	release := make(chan struct{})
	held := make(chan struct{}, 1)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("hold") == "1" {
			held <- struct{}{}
			<-release
		}
	}))
	defer service.Close()

	reader, _ := model.NewReader()
	graph, err := reader.ReadYAML(strings.NewReader(syncGraph(httpNode("  ", "svc", service.URL, "forward_params: [\"hold\"]\n"))))
	require.NoError(t, err)
	graph.Input.Spec["host"] = "127.0.0.1"
	a, err := NewApp(*graph)
	require.NoError(t, err)

	get := func(path string) (int, string) {
		w := httptest.NewRecorder()
		a.HealthHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w.Code, w.Body.String()
	}

	code, body := get("/ready")
	assert.Equal(t, http.StatusServiceUnavailable, code)
	assert.JSONEq(t, `{"status":"starting"}`, body)

	ctx, stop := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- a.RunWithContext(ctx) }()
	require.NotZero(t, waitForPort(a, 5*time.Second))
	require.Eventually(t, func() bool { code, _ := get("/ready"); return code == http.StatusOK }, 2*time.Second, 10*time.Millisecond)
	code, body = get("/ready")
	assert.Equal(t, http.StatusOK, code)
	assert.JSONEq(t, `{"status":"ready"}`, body)

	// Stop while a request is in progress: until it is done the application
	// is draining, and /ready must say so.
	go func() {
		req, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/?hold=1", a.SourcePort()), strings.NewReader("{}"))
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("the request did not reach the service")
	}
	stop()
	require.Eventually(t, func() bool { code, _ := get("/ready"); return code == http.StatusServiceUnavailable },
		2*time.Second, 5*time.Millisecond)
	code, body = get("/ready")
	assert.JSONEq(t, `{"status":"stopping"}`, body, "while draining")
	select {
	case <-result:
		t.Fatal("the application stopped before the request in progress had finished")
	default:
	}
	close(release)
	require.NoError(t, waitResult(t, result, 5*time.Second))
	code, body = get("/ready")
	assert.Equal(t, http.StatusServiceUnavailable, code)
	assert.JSONEq(t, `{"status":"stopping"}`, body)

	code, _ = get("/health")
	assert.Equal(t, http.StatusOK, code, "liveness does not depend on the lifecycle")
}

// Stopping a WebSocket source closes its client connections after delivering
// what they are owed.
func TestLifecycle_WebSocketSourceClosesClientsOnStop(t *testing.T) {
	received := make(chan struct{}, 1)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		received <- struct{}{}
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write(append([]byte("done:"), body...))
	}))
	defer service.Close()

	y := "input:\n  kind: websocket\n  spec:\n    port: 0\nflow:\n" + httpNode("  ", "svc", service.URL, "")
	_, port, stop, result := runYAML(t, y)

	conn, _, err := websocket.DefaultDialer.Dial(fmt.Sprintf("ws://127.0.0.1:%d/ws", port), nil)
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte("job")))
	select { // the message is being processed by the service
	case <-received:
	case <-time.After(5 * time.Second):
		t.Fatal("the message did not reach the service")
	}

	stop()

	// The reply to the message already sent still arrives, then the close.
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, msg, err := conn.ReadMessage()
	require.NoError(t, err, "the result of a message accepted before the stop must be delivered")
	assert.Equal(t, "done:job", string(msg))
	_, _, err = conn.ReadMessage()
	assert.True(t, websocket.IsCloseError(err, websocket.CloseGoingAway), "expected a going-away close, got %v", err)
	// A client that answers the close lets the server finish at once.
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))

	assert.NoError(t, waitResult(t, result, 8*time.Second))
}

// blockedSink accepts nothing, so flushing into it never finishes.
type blockedSink struct{}

func (blockedSink) In() chan<- any   { return make(chan any) }
func (blockedSink) AwaitCompletion() { select {} }

type blockedSinkProcessor struct{}

func (blockedSinkProcessor) Convert(model.OutputSpec) (streams.Sink, error) {
	return blockedSink{}, nil
}
func (blockedSinkProcessor) Validate(model.OutputSpec) error { return nil }

func init() { sinks.RegistrySingleton.Register("blocked", blockedSinkProcessor{}) }

// SHUTDOWN_TIMEOUT bounds the whole stop. Each phase used to get the full
// value, and flushing the error sink had no limit at all.
func TestLifecycle_ShutdownTimeoutBoundsTheWholeStop(t *testing.T) {
	t.Setenv("SHUTDOWN_TIMEOUT", "1")
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select { // longer than the whole budget
		case <-time.After(10 * time.Second):
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusBadGateway) // an error event for the stuck error sink
	}))
	defer slow.Close()

	y := "input:\n  kind: http\n  spec:\n    port: 0\n    process_timeout: 30\noutput:\n  kind: ignore\nerror:\n  kind: blocked\nflow:\n" +
		httpNode("  ", "slow", slow.URL, "")
	_, port, stop, result := runYAML(t, y)
	require.Equal(t, http.StatusOK, postTo(t, port, `{}`, nil).status) // acknowledged, now in flight

	start := time.Now()
	stop()
	_ = waitResult(t, result, 10*time.Second)
	assert.Less(t, time.Since(start), 2500*time.Millisecond, "the stop must take about SHUTDOWN_TIMEOUT (1 s)")
}

// Error events waiting for room in front of a stuck error sink must not hold
// the stop. As soon as the stop begins they give up, so the flows drain and
// the ordinary events queued behind them still reach the output. (They used
// to wait until the drain was over: the stop hung for ever at first, then
// took the whole budget with the flows blocked.) Every error event not handed
// to the error sink is counted as lost.
func TestLifecycle_StuckErrorSinkDoesNotHoldTheFlows(t *testing.T) {
	t.Setenv("SHUTDOWN_TIMEOUT", "3")
	var failed atomic.Int64
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "fail") {
			failed.Add(1)
			w.WriteHeader(http.StatusUnprocessableEntity) // an error event, not retried
			return
		}
		_, _ = w.Write([]byte("good"))
	}))
	defer service.Close()

	y := "input:\n  kind: http\n  spec:\n    port: 0\n    process_timeout: 30\noutput:\n  kind: capture\n  spec:\n    id: stuck-error-sink\nerror:\n  kind: blocked\nflow:\n" +
		httpNode("  ", "svc", service.URL, "")
	a, port, stop, result := runYAML(t, y)
	// Far more error events than the error channel holds. Once it is full
	// the flow waits for the error sink, so later requests are not even
	// acknowledged: they are sent concurrently, and their answers ignored.
	client := &http.Client{Timeout: 5 * time.Second}
	url := fmt.Sprintf("http://127.0.0.1:%d/", port)
	post := func(body string) {
		if resp, err := client.Post(url, "application/json", strings.NewReader(body)); err == nil {
			resp.Body.Close()
		}
	}
	for i := 0; i < 100; i++ {
		go post(`{"fail":true}`)
	}
	time.Sleep(500 * time.Millisecond) // the flow is now blocked
	go post(`{}`)                      // an ordinary event, queued behind the errors
	time.Sleep(200 * time.Millisecond)

	stop()
	require.NoError(t, waitResult(t, result, 10*time.Second))
	assert.Contains(t, captured("stuck-error-sink"), "good", "the ordinary event did not reach the output")
	assert.Equal(t, failed.Load(), a.errorsLost(), "every error event is lost, and counted")
}

// An App can be run more than once; the second run used to answer every
// request with 502 because the node resources released by the first run
// were never built again.
func TestLifecycle_AppCanRunTwice(t *testing.T) {
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") }))
	defer service.Close()

	reader, _ := model.NewReader()
	graph, err := reader.ReadYAML(strings.NewReader(syncGraph(httpNode("  ", "svc", service.URL, ""))))
	require.NoError(t, err)
	graph.Input.Spec["host"] = "127.0.0.1"
	a, err := NewApp(*graph)
	require.NoError(t, err)

	for run := 1; run <= 2; run++ {
		ctx, stop := context.WithCancel(context.Background())
		result := make(chan error, 1)
		go func() { result <- a.RunWithContext(ctx) }()
		port := 0
		require.Eventually(t, func() bool { port = a.SourcePort(); return port > 0 && a.Ready() }, 5*time.Second, 10*time.Millisecond)
		r := postTo(t, port, `{}`, nil)
		assert.Equal(t, http.StatusOK, r.status, "run %d: %s", run, r.body)
		stop()
		require.NoError(t, waitResult(t, result, 5*time.Second))
	}
}

// A flow requested after the run has released the node resources (a
// connection completing as the application stops) is refused. It used to
// build a new set of resources that nothing released, racing with the next
// run's.
func TestLifecycle_NoFlowAfterTheRunEnds(t *testing.T) {
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") }))
	defer service.Close()
	reader, _ := model.NewReader()
	graph, err := reader.ReadYAML(strings.NewReader(syncGraph(httpNode("  ", "svc", service.URL, ""))))
	require.NoError(t, err)
	graph.Input.Spec["host"] = "127.0.0.1"
	a, err := NewApp(*graph)
	require.NoError(t, err)

	ctx, stop := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- a.RunWithContext(ctx) }()
	require.Eventually(t, a.Ready, 5*time.Second, 10*time.Millisecond)
	stop()
	require.NoError(t, waitResult(t, result, 5*time.Second))

	_, err = a.GenerateFlow(context.Background(), extension.NewChanSource(make(chan any)), extension.NewChanSink(make(chan any, 1)))
	assert.Error(t, err, "a flow was built after the run ended")
}

// alwaysReadySource reports ready whatever happens, and takes a while to stop,
// so that only the application can tell that it is stopping.
type alwaysReadySource struct{}

func (alwaysReadySource) Ready() bool { return true }
func (alwaysReadySource) Start(ctx context.Context, _ sources.FlowFactory) error {
	<-ctx.Done()
	time.Sleep(300 * time.Millisecond)
	return nil
}
func (s alwaysReadySource) StartAsync(ctx context.Context, f sources.FlowFactory, _ streams.Sink) error {
	return s.Start(ctx, f)
}

type alwaysReadyProcessor struct{}

func (alwaysReadyProcessor) Convert(model.InputSpec) (sources.Source, error) {
	return alwaysReadySource{}, nil
}
func (alwaysReadyProcessor) Validate(model.InputSpec) error { return nil }

func init() { sources.RegistrySingleton.Register("always-ready", alwaysReadyProcessor{}) }

// A stop requested while the App is still starting must not leave /ready
// answering "ready" while the source stops. (The source used here reports
// ready throughout: it is the application that must know.)
func TestLifecycle_NotReadyWhenStoppedDuringStartup(t *testing.T) {
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer service.Close()
	reader, _ := model.NewReader()
	graph, err := reader.ReadYAML(strings.NewReader("input:\n  kind: always-ready\nflow:\n" + httpNode("  ", "svc", service.URL, "")))
	require.NoError(t, err)
	a, err := NewApp(*graph)
	require.NoError(t, err)

	// The stop is seen before the run is marked as running (which is
	// otherwise a matter of goroutine scheduling).
	testHookBeforeRunning = func() { time.Sleep(50 * time.Millisecond) }
	t.Cleanup(func() { testHookBeforeRunning = nil })

	ctx, stop := context.WithCancel(context.Background())
	stop() // before the run starts
	result := make(chan error, 1)
	go func() { result <- a.RunWithContext(ctx) }()
	require.Eventually(t, func() bool { return a.state.Load() == stateRunning }, 2*time.Second, time.Millisecond,
		"the run did not start")
	for i := 0; i < 50; i++ {
		assert.False(t, a.Ready(), "ready while stopping")
		time.Sleep(2 * time.Millisecond)
	}
	_ = waitResult(t, result, 5*time.Second)
}

// abortOnlySink takes everything and completes only when it is aborted, like
// a WebSocket sink reconnecting to a peer that is gone.
type abortOnlySink struct {
	in      chan any
	aborted chan struct{}
	once    sync.Once
}

func (s *abortOnlySink) In() chan<- any { return s.in }
func (s *abortOnlySink) AwaitCompletion() {
	for range s.in {
	}
	<-s.aborted
}
func (s *abortOnlySink) Abort() { s.once.Do(func() { close(s.aborted) }) }

var lastAbortOnlySink atomic.Pointer[abortOnlySink]

type abortOnlyProcessor struct{}

func (abortOnlyProcessor) Convert(model.OutputSpec) (streams.Sink, error) {
	s := &abortOnlySink{in: make(chan any), aborted: make(chan struct{})}
	lastAbortOnlySink.Store(s)
	return s, nil
}
func (abortOnlyProcessor) Validate(model.OutputSpec) error { return nil }

func init() { sinks.RegistrySingleton.Register("abort-only", abortOnlyProcessor{}) }

// The asynchronous WebSocket source waited for its output sink without a
// limit, and the application aborted the sinks only after the source had
// returned: a sink that was reconnecting kept the application running until
// a second signal.
func TestLifecycle_WebSocketSourceStopsWhileItsSinkIsStuck(t *testing.T) {
	t.Setenv("SHUTDOWN_TIMEOUT", "1")
	y := "input:\n  kind: websocket\n  spec:\n    port: 0\noutput:\n  kind: abort-only\nflow:\n" + httpNode("  ", "svc", "http://127.0.0.1:1/", "")
	_, _, stop, result := runYAML(t, y)

	start := time.Now()
	stop()
	_ = waitResult(t, result, 10*time.Second)
	assert.Less(t, time.Since(start), 2500*time.Millisecond, "the stop must take about SHUTDOWN_TIMEOUT (1 s)")
	select {
	case <-lastAbortOnlySink.Load().aborted:
	default:
		t.Error("the output sink was not aborted")
	}
}

// A WebSocket node with max_retries: -1 whose service is down keeps trying
// to make its first connection. Asynchronous HTTP builds its flow at
// start-up, so the stop signal used to be ignored; the connection attempt
// now ends with the run's context.
func TestLifecycle_StopsWhileANodeIsMakingItsFirstConnection(t *testing.T) {
	t.Setenv("SHUTDOWN_TIMEOUT", "2")
	down := "ws://" + unusedAddr(t) + "/ws"
	wsNode := "  type: service\n  name: session\n  config:\n    kind: websocket\n    spec:\n      url: " + down + "\n      msg_type: 1\n      max_retries: -1\n      retry_backoff_ms: 50\n"
	reader, _ := model.NewReader()
	graph, err := reader.ReadYAML(strings.NewReader("input:\n  kind: http\n  spec:\n    port: 0\n    host: 127.0.0.1\noutput:\n  kind: ignore\nflow:\n" + wsNode))
	require.NoError(t, err)
	a, err := NewApp(*graph)
	require.NoError(t, err)
	ctx, stop := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- a.RunWithContext(ctx) }()
	time.Sleep(300 * time.Millisecond) // still connecting

	start := time.Now()
	stop()
	_ = waitResult(t, result, 10*time.Second)
	assert.Less(t, time.Since(start), time.Second, "the stop waited for the node's first connection")
}

// In request/reply mode the same node made every request hang while the
// service was down; the request now gets 504 when process_timeout expires.
func TestLifecycle_RequestGetsTimeoutWhileANodeCannotConnect(t *testing.T) {
	down := "ws://" + unusedAddr(t) + "/ws"
	wsNode := "  type: service\n  name: session\n  config:\n    kind: websocket\n    spec:\n      url: " + down + "\n      msg_type: 1\n      max_retries: -1\n      retry_backoff_ms: 50\n"
	port := startYAML(t, "input:\n  kind: http\n  spec:\n    port: 0\n    process_timeout: 1\nflow:\n"+wsNode)
	r := postTo(t, port, `{}`, nil)
	assert.Equal(t, http.StatusGatewayTimeout, r.status, r.body)
	assert.Less(t, r.elapsed, 3*time.Second)
}

// slowSink takes 20 ms per event: slow, but it keeps up.
type slowSink struct {
	in   chan any
	done chan struct{}
	got  atomic.Int64
}

func (s *slowSink) In() chan<- any   { return s.in }
func (s *slowSink) AwaitCompletion() { <-s.done }

var lastSlowSink atomic.Pointer[slowSink]

type slowSinkProcessor struct{}

func (slowSinkProcessor) Convert(model.OutputSpec) (streams.Sink, error) {
	s := &slowSink{in: make(chan any), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		for range s.in {
			time.Sleep(20 * time.Millisecond)
			s.got.Add(1)
		}
	}()
	lastSlowSink.Store(s)
	return s, nil
}
func (slowSinkProcessor) Validate(model.OutputSpec) error { return nil }

func init() { sinks.RegistrySingleton.Register("slow", slowSinkProcessor{}) }

// An error sink that is slow but keeps up loses nothing during the stop when
// the budget allows: error reports used to be dropped as soon as the stop
// began and the channel was full (120 of 200 in the review's test).
func TestLifecycle_SlowErrorSinkLosesNothingDuringTheStop(t *testing.T) {
	t.Setenv("SHUTDOWN_TIMEOUT", "10")
	var failed atomic.Int64
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		failed.Add(1)
		w.WriteHeader(http.StatusUnprocessableEntity) // an error event, not retried
	}))
	defer service.Close()

	y := "input:\n  kind: http\n  spec:\n    port: 0\n    process_timeout: 30\noutput:\n  kind: ignore\nerror:\n  kind: slow\nflow:\n" +
		httpNode("  ", "svc", service.URL, "")
	a, port, stop, result := runYAML(t, y)
	client := &http.Client{Timeout: 10 * time.Second}
	url := fmt.Sprintf("http://127.0.0.1:%d/", port)
	var sent sync.WaitGroup
	for i := 0; i < 200; i++ {
		sent.Add(1)
		go func() {
			defer sent.Done()
			if resp, err := client.Post(url, "application/json", strings.NewReader(`{}`)); err == nil {
				resp.Body.Close()
			}
		}()
	}
	time.Sleep(300 * time.Millisecond) // the error channel is full

	stop()
	require.NoError(t, waitResult(t, result, 15*time.Second))
	sent.Wait()
	assert.Zero(t, a.errorsLost(), "error events were dropped although the error sink kept up")
	assert.Equal(t, failed.Load(), lastSlowSink.Load().got.Load())
}
