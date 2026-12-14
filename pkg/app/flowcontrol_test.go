// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

// Regression tests for Phase 4 of docs/hardening-tasks.md: flow control,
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
	time.Sleep(300 * time.Millisecond) // let the last events through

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

	text := metricsText(t, a)
	dropped := metricValue(text, `servicegraph_queue_dropped_total{node="slow-model"} `)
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

	for i := 0; i < 3; i++ {
		assert.Equal(t, http.StatusInternalServerError, postTo(t, port, `{}`, nil).status)
	}
	// The circuit is open: the failure is immediate and the service is spared.
	r := postTo(t, port, `{}`, nil)
	assert.Equal(t, http.StatusServiceUnavailable, r.status)
	assert.Contains(t, r.body, "circuit breaker is open")
	assert.Equal(t, int32(3), calls.Load(), "an open circuit must not call the service")

	text := metricsText(t, a)
	assert.Equal(t, float64(1), metricValue(text, `servicegraph_circuit_breaker_state{kind="http",node="flaky"} `))
	assert.Equal(t, float64(1), metricValue(text, `servicegraph_circuit_breaker_rejected_total{kind="http",node="flaky"} `))

	// The service recovers; after the reset timeout a trial call closes the circuit.
	healthy.Store(true)
	time.Sleep(1100 * time.Millisecond)
	assert.Equal(t, http.StatusOK, postTo(t, port, `{}`, nil).status)
	assert.Equal(t, http.StatusOK, postTo(t, port, `{}`, nil).status)
	assert.Equal(t, float64(0), metricValue(metricsText(t, a), `servicegraph_circuit_breaker_state{kind="http",node="flaky"} `))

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
	before := metricValue(metricsText(t, a), "servicegraph_events_in_total ")

	for i := 0; i < 3; i++ {
		postTo(t, port, `{}`, nil)
	}
	text := metricsText(t, a)
	assert.Equal(t, float64(3), metricValue(text, `servicegraph_node_events_total{kind="http",node="metrics-first",result="ok"} `))
	assert.Equal(t, float64(3), metricValue(text, `servicegraph_node_events_total{kind="http",node="metrics-second",result="error"} `))
	assert.Equal(t, float64(3), metricValue(text, `servicegraph_node_duration_seconds_count{kind="http",node="metrics-first"} `))
	assert.Equal(t, float64(0), metricValue(text, `servicegraph_node_in_flight{kind="http",node="metrics-first"} `))
	assert.Equal(t, before+3, metricValue(text, "servicegraph_events_in_total "))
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
