// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

// Regression tests for Phase 4 of docs/design/hardening-tasks.md: flow control,
// resilience and observability.

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func metricsText(t *testing.T, a *App) string {
	t.Helper()
	w := httptest.NewRecorder()
	a.HealthHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, w.Code)
	return w.Body.String()
}

// metricValue returns the value of the sample whose line starts with prefix.
func metricValue(text, prefix string) float64 {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, prefix) {
			v, _ := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, prefix)), 64)
			return v
		}
	}
	return -1
}

// Done-criterion: a slow node does not make a live stream fall behind. The
// producer emits an event every 5 ms whether or not the pipeline keeps up
// (as a camera does); the node takes 50 ms per event. With a small
// drop_oldest queue in front of the node, what comes out is always recent.
func TestFlowControl_QueueKeepsLatencyBounded(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		time.Sleep(50 * time.Millisecond)
		_, _ = w.Write(body)
	}))
	defer slow.Close()

	node := httpNode("  ", "slow-model", slow.URL, "")
	y := "input:\n  kind: http\n  spec:\n    port: 0\noutput:\n  kind: capture\n  spec:\n    id: latency\nflow:\n" +
		node + "  queue:\n    size: 2\n    overflow: drop_oldest\n"
	a, port, _, _ := runYAML(t, y)
	// Metrics are process-wide: compare with the value before this run.
	droppedBefore := max(metricValue(metricsText(t, a), `servicegraph_queue_dropped_total{node="slow-model"} `), 0)

	const n = 120
	var sent sync.WaitGroup
	for i := 0; i < n; i++ {
		sent.Add(1)
		go func() {
			defer sent.Done()
			// The body is the time the event was produced.
			postTo(t, port, strconv.FormatInt(time.Now().UnixNano(), 10), nil)
		}()
		time.Sleep(5 * time.Millisecond)
	}
	sent.Wait()
	// Every event ends up delivered or dropped; wait for that instead of
	// sleeping a fixed time.
	droppedMetric := `servicegraph_queue_dropped_total{node="slow-model"} `
	settled := func() bool {
		sink, ok := captures.Load("latency")
		return ok && float64(len(sink.(*captureSink).snapshot()))+metricValue(metricsText(t, a), droppedMetric)-droppedBefore == n
	}
	require.Eventually(t, settled, 5*time.Second, 20*time.Millisecond, "events neither delivered nor dropped")

	sink, _ := captures.Load("latency")
	c := sink.(*captureSink)
	c.mu.Lock()
	items, at := append([]string(nil), c.items...), append([]time.Time(nil), c.at...)
	c.mu.Unlock()
	require.NotEmpty(t, items)

	var worst time.Duration
	for i, item := range items {
		produced, err := strconv.ParseInt(item, 10, 64)
		require.NoError(t, err)
		if age := at[i].Sub(time.Unix(0, produced)); age > worst {
			worst = age
		}
	}
	// Unqueued, the 120 events would take 6 s to get through and the last
	// ones would be seconds old. Queued: one in the node, two waiting.
	assert.Less(t, worst, 500*time.Millisecond, "oldest delivered event")
	assert.Less(t, len(items), n, "a slow node cannot process everything: the rest must have been dropped")

	dropped := metricValue(metricsText(t, a), droppedMetric) - droppedBefore
	assert.Equal(t, float64(n-len(items)), dropped, "every event is either delivered or counted as dropped")
}

func TestFlowControl_QueueValidation(t *testing.T) {
	named := func(name string, queue *model.QueueSpec) model.Node {
		return model.Node{Type: model.Service, Name: name, Queue: queue,
			Config: model.NodeConfig{Kind: "http", Spec: map[string]any{"url": "http://example.com"}}}
	}
	service := func(queue *model.QueueSpec) model.Node { return named("svc", queue) }
	for name, queue := range map[string]*model.QueueSpec{
		"size zero":      {Size: 0},
		"unknown policy": {Size: 4, Overflow: "drop_random"},
	} {
		node := service(queue)
		assert.Error(t, validateNode(&node), name)
	}
	node := service(&model.QueueSpec{Size: 4, Overflow: "drop_oldest"})
	assert.NoError(t, validateNode(&node))

	// Inside an ensemble a branch must not drop: the ensemble would wait for
	// results that never come.
	ensemble := func(queue *model.QueueSpec) model.Node {
		return model.Node{Type: model.Ensemble, Config: model.NodeConfig{Spec: map[string]any{"merge_mode": "concat"}},
			Nodes: []model.Node{service(queue), named("other", nil)}}
	}
	node = ensemble(&model.QueueSpec{Size: 4, Overflow: "drop_oldest"})
	err := validateNode(&node)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "inside an ensemble")
	node = ensemble(&model.QueueSpec{Size: 4}) // block: nothing is lost
	assert.NoError(t, validateNode(&node))
}

// A node's timeout bounds one call; it used to be fixed at 30 s.
func TestResilience_NodeTimeout(t *testing.T) {
	stuck := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(5 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer stuck.Close()
	port := startYAML(t, syncGraph(httpNode("  ", "svc", stuck.URL, "timeout: 1\n")))

	r := postTo(t, port, `{}`, nil)
	assert.Equal(t, http.StatusGatewayTimeout, r.status)
	assert.Less(t, r.elapsed, 3*time.Second, "the call must be given up after the node's timeout")
}

// A service that keeps failing stops being called; after the reset timeout
// one trial call decides whether it is back.
func TestResilience_CircuitBreaker(t *testing.T) {
	var calls atomic.Int32
	var healthy atomic.Bool
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if !healthy.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, "ok")
	}))
	defer service.Close()

	a, port, _, _ := runYAML(t, syncGraph(httpNode("  ", "flaky", service.URL,
		"circuit_breaker:\n  failure_threshold: 3\n  reset_timeout: 1\n")))
	rejectedMetric := `servicegraph_circuit_breaker_rejected_total{kind="http",node="flaky"} `
	stateMetric := `servicegraph_circuit_breaker_state{kind="http",node="flaky"} `
	// Metrics are process-wide: compare with the values before this run.
	rejectedBefore := max(metricValue(metricsText(t, a), rejectedMetric), 0)
	assert.Equal(t, float64(0), metricValue(metricsText(t, a), stateMetric), "a new breaker is closed")

	for i := 0; i < 3; i++ {
		assert.Equal(t, http.StatusInternalServerError, postTo(t, port, `{}`, nil).status)
	}
	// The circuit is open: the failure is immediate and the service is spared.
	r := postTo(t, port, `{}`, nil)
	assert.Equal(t, http.StatusServiceUnavailable, r.status)
	assert.Contains(t, r.body, "circuit breaker is open")
	assert.Equal(t, int32(3), calls.Load(), "an open circuit must not call the service")

	text := metricsText(t, a)
	assert.Equal(t, float64(1), metricValue(text, stateMetric))
	assert.Equal(t, rejectedBefore+1, metricValue(text, rejectedMetric))

	// The service recovers; after the reset timeout a trial call closes the circuit.
	healthy.Store(true)
	time.Sleep(1100 * time.Millisecond)
	assert.Equal(t, http.StatusOK, postTo(t, port, `{}`, nil).status)
	assert.Equal(t, http.StatusOK, postTo(t, port, `{}`, nil).status)
	assert.Equal(t, float64(0), metricValue(metricsText(t, a), stateMetric))

	// A client error says nothing about the service's health.
	bad := model.Node{Type: model.Service, Config: model.NodeConfig{Kind: "http", Spec: map[string]any{
		"url": "http://example.com", "circuit_breaker": map[string]any{"failure_threshold": 0}}}}
	assert.Error(t, validateNode(&bad), "an invalid circuit breaker is rejected at start-up")
}

// Per-node metrics are served in the Prometheus format.
func TestObservability_NodeMetrics(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") }))
	defer ok.Close()
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadRequest) }))
	defer failing.Close()

	a, port, _, _ := runYAML(t, syncGraph("  type: sequence\n  nodes:\n"+
		httpNode("  - ", "metrics-first", ok.URL, "")+httpNode("  - ", "metrics-second", failing.URL, "")))
	// Metrics are process-wide: compare with the values before this run.
	series := []string{
		`servicegraph_node_events_total{kind="http",node="metrics-first",result="ok"} `,
		`servicegraph_node_events_total{kind="http",node="metrics-second",result="error"} `,
		`servicegraph_node_duration_seconds_count{kind="http",node="metrics-first"} `,
		"servicegraph_events_in_total ",
	}
	before := map[string]float64{}
	initial := metricsText(t, a)
	for _, s := range series {
		before[s] = max(metricValue(initial, s), 0)
	}

	for i := 0; i < 3; i++ {
		postTo(t, port, `{}`, nil)
	}
	text := metricsText(t, a)
	for _, s := range series {
		assert.Equal(t, before[s]+3, metricValue(text, s), s)
	}
	assert.Equal(t, float64(0), metricValue(text, `servicegraph_node_in_flight{kind="http",node="metrics-first"} `))
	assert.Contains(t, text, "go_goroutines", "runtime metrics are included")
}

// The span opened for an asynchronous event ends when the event leaves the
// flow, whether it succeeded or failed; it used to stay open for ever.
func TestObservability_AsyncSpansEnd(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	defer otel.SetTracerProvider(previous)

	var fail atomic.Bool
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer service.Close()
	y := "input:\n  kind: http\n  spec:\n    port: 0\noutput:\n  kind: ignore\nflow:\n" + httpNode("  ", "svc", service.URL, "")
	_, port, _, _ := runYAML(t, y)

	ended := func(name string) int {
		count := 0
		for _, span := range recorder.Ended() {
			if span.Name() == name {
				count++
			}
		}
		return count
	}
	postTo(t, port, `{}`, nil)
	require.Eventually(t, func() bool { return ended("HTTPSourceAsync") == 1 }, 3*time.Second, 20*time.Millisecond,
		"the span of a delivered event must end")
	fail.Store(true)
	postTo(t, port, `{}`, nil)
	require.Eventually(t, func() bool { return ended("HTTPSourceAsync") == 2 }, 3*time.Second, 20*time.Millisecond,
		"the span of a failed event must end too")
}

// A service that hangs must open the circuit even when the request's own
// deadline (the HTTP source's process_timeout) expires before the node's
// timeout does. The node used to treat that as "the caller went away" and
// record nothing, so the breaker never opened.
func TestResilience_CircuitBreakerOpensOnHangingService(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	hanging := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer hanging.Close()
	defer close(release)

	y := "input:\n  kind: http\n  spec:\n    port: 0\n    process_timeout: 1\nflow:\n" +
		httpNode("  ", "hangs", hanging.URL, "circuit_breaker:\n  failure_threshold: 2\n  reset_timeout: 60\n")
	port := startYAML(t, y)

	for i := 0; i < 2; i++ {
		assert.Equal(t, http.StatusGatewayTimeout, postTo(t, port, `{}`, nil).status)
	}
	// The two timed-out calls count as failures: the circuit is open, so the
	// third request fails at once without reaching the service.
	r := postTo(t, port, `{}`, nil)
	assert.Equal(t, http.StatusServiceUnavailable, r.status, r.body)
	assert.Less(t, r.elapsed, 500*time.Millisecond)
	assert.Equal(t, int32(2), calls.Load())
}

// A step that starts with only a sliver of the event's time left, because an
// earlier step used up the rest, must not have its timeout blamed on its
// service: in a sequence [slow, healthy] that used to open the healthy
// service's circuit.
func TestResilience_SlowEarlierStepDoesNotOpenTheNextCircuit(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "slow") {
			time.Sleep(900 * time.Millisecond)
		}
		_, _ = w.Write(body)
	}))
	defer slow.Close()
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer healthy.Close()

	y := "input:\n  kind: http\n  spec:\n    port: 0\n    process_timeout: 1\nflow:\n  type: sequence\n  nodes:\n" +
		httpNode("    - ", "slow", slow.URL, "") +
		httpNode("    - ", "healthy", healthy.URL, "circuit_breaker:\n  failure_threshold: 2\n  reset_timeout: 60\n")
	port := startYAML(t, y)

	for i := 0; i < 3; i++ {
		assert.Equal(t, http.StatusGatewayTimeout, postTo(t, port, `{"slow":true}`, nil).status)
	}
	r := postTo(t, port, `{}`, nil)
	assert.Equal(t, http.StatusOK, r.status, "the healthy service's circuit was opened: %s", r.body)
}

// The event's time budget starts when the request arrives, before its body
// is read. It used to be measured from when the body had been read, so a
// slow upload made the budget look short, and a call that started with
// little time left was blamed on the service.
func TestResilience_SlowUploadDoesNotOpenTheCircuit(t *testing.T) {
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "slow") {
			select { // longer than what the slow upload leaves
			case <-time.After(600 * time.Millisecond):
			case <-r.Context().Done():
			}
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer service.Close()

	y := "input:\n  kind: http\n  spec:\n    port: 0\n    process_timeout: 2\nflow:\n" +
		httpNode("  ", "svc", service.URL, "circuit_breaker:\n  failure_threshold: 2\n  reset_timeout: 60\n")
	port := startYAML(t, y)

	slowUpload := func() int {
		pr, pw := io.Pipe()
		go func() {
			_, _ = pw.Write([]byte(`{"slow":`))
			time.Sleep(1600 * time.Millisecond) // most of process_timeout
			_, _ = pw.Write([]byte(`true}`))
			_ = pw.Close()
		}()
		resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/", port), "application/json", pr)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for i := 0; i < 2; i++ {
		assert.Equal(t, http.StatusGatewayTimeout, slowUpload())
	}
	r := postTo(t, port, `{}`, nil)
	assert.Equal(t, http.StatusOK, r.status, "the service's circuit was opened: %s", r.body)
}
