// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// Package metrics holds the Prometheus metrics of Service Graph. They are
// served by the health server at /metrics.
//
// Handles returned by ForNode and ForQueue are safe to use when nil, so code
// that is built without the application (tests, library use) needs no
// special casing.
package metrics

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Registry holds every Service Graph metric plus the Go runtime and process
// collectors.
var Registry = newRegistry()

var (
	// EventsIn counts the events accepted from the source.
	EventsIn = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "servicegraph_events_in_total",
		Help: "Events accepted from the source.",
	})
	// EventsError counts the error events (status >= 400) that left a flow.
	EventsError = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "servicegraph_events_error_total",
		Help: "Error events (status >= 400) produced by the flows.",
	})
	// SinkDrops counts the events dropped because an output sink was too slow.
	SinkDrops = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "servicegraph_multisink_drops_total",
		Help: "Events dropped by the multi-output fan-out because a sink's buffer was full.",
	})

	nodeEvents = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "servicegraph_node_events_total",
		Help: "Events processed by a service node, by result (ok, error).",
	}, []string{"node", "kind", "result"})
	nodeDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "servicegraph_node_duration_seconds",
		Help:    "Time a service node took to process an event, retries included.",
		Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60},
	}, []string{"node", "kind"})
	nodeInFlight = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "servicegraph_node_in_flight",
		Help: "Events a service node is processing right now.",
	}, []string{"node", "kind"})
	breakerState = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "servicegraph_circuit_breaker_state",
		Help: "State of a node's circuit breaker: 0 closed, 1 open, 2 half-open.",
	}, []string{"node", "kind"})
	breakerRejected = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "servicegraph_circuit_breaker_rejected_total",
		Help: "Events failed without calling the service because the node's circuit breaker was open.",
	}, []string{"node", "kind"})
	queueDepth = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "servicegraph_queue_depth",
		Help: "Events waiting in the queue in front of a node.",
	}, []string{"node"})
	queueDropped = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "servicegraph_queue_dropped_total",
		Help: "Events dropped by the queue in front of a node because it was full.",
	}, []string{"node"})
	modelTokens = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "servicegraph_openai_tokens_total",
		Help: "Tokens an OpenAI-compatible service reported for the calls of a node, by type (input, output).",
	}, []string{"node", "type"})
	modelLimited = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "servicegraph_openai_limited_total",
		Help: "Events an OpenAI node refused because its limit of tokens per minute was reached.",
	}, []string{"node"})
	modelFirstToken = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "servicegraph_openai_first_token_seconds",
		Help:    "Time from sending a streamed request of an OpenAI node to the first piece of the answer.",
		Buckets: []float64{.05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120},
	}, []string{"node"})
	ensembleUnanswered = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "servicegraph_ensemble_unanswered_total",
		Help: "Events an ensemble resolved without a result from a branch matched by arrival order (the branch may be out of step).",
	}, []string{"ensemble", "branch"})
)

func newRegistry() *prometheus.Registry {
	r := prometheus.NewRegistry()
	r.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return r
}

func init() {
	Registry.MustRegister(EventsIn, EventsError, SinkDrops,
		nodeEvents, nodeDuration, nodeInFlight, breakerState, breakerRejected, queueDepth, queueDropped,
		ensembleUnanswered, modelTokens, modelFirstToken, modelLimited)
}

// Handler serves the metrics in the Prometheus text format.
func Handler() http.Handler {
	return promhttp.HandlerFor(Registry, promhttp.HandlerOpts{})
}

// Node records the metrics of one service node.
type Node struct {
	ok, failed prometheus.Counter
	duration   prometheus.Observer
	inFlight   prometheus.Gauge
	breaker    prometheus.Gauge
	rejected   prometheus.Counter
}

// ForNode returns the metrics handle of the service node with the given name
// and kind.
func ForNode(name, kind string) *Node {
	return &Node{
		ok:       nodeEvents.WithLabelValues(name, kind, "ok"),
		failed:   nodeEvents.WithLabelValues(name, kind, "error"),
		duration: nodeDuration.WithLabelValues(name, kind),
		inFlight: nodeInFlight.WithLabelValues(name, kind),
		breaker:  breakerState.WithLabelValues(name, kind),
		rejected: breakerRejected.WithLabelValues(name, kind),
	}
}

// Begin marks the start of the processing of an event and returns the
// function to call when it is over, with whether it succeeded.
func (n *Node) Begin() (end func(ok bool)) {
	if n == nil {
		return func(bool) {}
	}
	start := time.Now()
	n.inFlight.Inc()
	return func(ok bool) {
		n.inFlight.Dec()
		n.duration.Observe(time.Since(start).Seconds())
		if ok {
			n.ok.Inc()
		} else {
			n.failed.Inc()
		}
	}
}

// BreakerState records the state of the node's circuit breaker (0 closed,
// 1 open, 2 half-open).
func (n *Node) BreakerState(state int) {
	if n != nil {
		n.breaker.Set(float64(state))
	}
}

// BreakerRejected counts an event failed because the circuit breaker was open.
func (n *Node) BreakerRejected() {
	if n != nil {
		n.rejected.Inc()
		n.failed.Inc()
	}
}

// Tokens records the tokens a language model reported for the calls of one
// node.
type Tokens struct {
	input, output prometheus.Counter
	firstToken    prometheus.Observer
	limited       prometheus.Counter
}

// ForTokens returns the token counters of the named node.
func ForTokens(node string) *Tokens {
	return &Tokens{
		input:      modelTokens.WithLabelValues(node, "input"),
		output:     modelTokens.WithLabelValues(node, "output"),
		firstToken: modelFirstToken.WithLabelValues(node),
		limited:    modelLimited.WithLabelValues(node),
	}
}

// Add counts the tokens of one call.
func (t *Tokens) Add(input, output int64) {
	if t == nil {
		return
	}
	if input > 0 {
		t.input.Add(float64(input))
	}
	if output > 0 {
		t.output.Add(float64(output))
	}
}

// Limited counts an event refused for the limit of tokens of the node.
func (t *Tokens) Limited() {
	if t != nil {
		t.limited.Inc()
	}
}

// FirstToken records the time a streamed answer took to begin.
func (t *Tokens) FirstToken(d time.Duration) {
	if t != nil {
		t.firstToken.Observe(d.Seconds())
	}
}

// Queue records the metrics of the queue in front of a node.
type Queue struct {
	depth   prometheus.Gauge
	dropped prometheus.Counter
}

// ForQueue returns the metrics handle of the queue in front of the named node.
func ForQueue(node string) *Queue {
	return &Queue{depth: queueDepth.WithLabelValues(node), dropped: queueDropped.WithLabelValues(node)}
}

// SetDepth records how many events are waiting.
func (q *Queue) SetDepth(n int) {
	if q != nil {
		q.depth.Set(float64(n))
	}
}

// Dropped counts a dropped event.
func (q *Queue) Dropped() {
	if q != nil {
		q.dropped.Inc()
	}
}

// EnsembleUnanswered counts an event the named ensemble resolved without a
// result from the named branch, which is matched by arrival order.
func EnsembleUnanswered(ensemble, branch string) {
	ensembleUnanswered.WithLabelValues(ensemble, branch).Inc()
}
