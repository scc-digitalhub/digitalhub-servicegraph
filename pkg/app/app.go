// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/metrics"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/flow"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// sharedResources is what the flows of a run share: the factory of every
// service node, the parsed spec of every ensemble, the compiled conditions of
// the switch branches and the label of every node.
type sharedResources struct {
	factories map[*model.Node]nodes.Factory
	ensembles map[*model.Node]*flow.EnsembleSpec
	// foreachs holds the parsed spec of every foreach node.
	foreachs map[*model.Node]*flow.ForEachSpec
	// whens holds the compiled "when" condition of every switch branch that
	// has one.
	whens map[*model.Node]*expr.Program
	// labels names every node in logs and metrics: its own name, or a
	// generated one ("http-2") for an unnamed node.
	labels map[*model.Node]string
}

type App struct {
	sources.FlowFactory
	graph  *model.Graph
	source sources.Source

	// errPath is the current (or last) run's path from the flows to the
	// error sink. errMu guards it, and its channel against being closed
	// while a flow is still reporting an error event.
	errMu   sync.RWMutex
	errPath *errorPath

	// srcMu guards source, which is set by RunWithContext and read by
	// SourcePort from other goroutines.
	srcMu sync.RWMutex

	// What the flows of the graph share (see prepare), built for a run and
	// released when it ends, so an App can be run again. prepMu guards shared
	// and released; the resources themselves are not modified once built.
	// released is set when a run has released them: a flow requested after
	// that (a late connection, say) is refused rather than given resources
	// that nothing would release.
	prepMu   sync.Mutex
	shared   *sharedResources
	released bool
	// drops rate-limits the log lines about events dropped by node queues.
	dropMu sync.Mutex
	drops  map[string]*dropLog
	// observer, when set, is told of the events of every node (see Observe).
	observer Observer

	// state is the lifecycle state reported by the readiness endpoint.
	state atomic.Int32
	// stopRequested is set as soon as the run's context ends, whatever the
	// state at that moment (it may still be starting). runDone is that
	// context's Done channel, so that the end is known even before the
	// goroutine that sets stopRequested has run.
	stopRequested atomic.Bool
	runDone       atomic.Pointer[<-chan struct{}]
}

// stopping reports whether the current run has been asked to stop.
func (a *App) stopping() bool {
	if a.stopRequested.Load() {
		return true
	}
	if done := a.runDone.Load(); done != nil {
		select {
		case <-*done:
			return true
		default:
		}
	}
	return false
}

// errorPath carries the error events of one run from the flows to the error
// sink. Each run has its own, so that a forwarder left behind by a run
// (its error sink never finished) cannot touch the next run's counts.
type errorPath struct {
	ch chan any
	// closed is set, under App.errMu, when ch is closed.
	closed bool
	// stop is closed (release) when reports that find ch full must stop
	// waiting for room: see watchErrorSink.
	stop    chan struct{}
	stopped atomic.Bool
	// dropped counts the reports given up (stop closed, or ch already
	// closed), queued those put on ch, handed those the forwarder handed to
	// the error sink: what was queued but not handed is lost too when the
	// error sink does not finish.
	dropped, queued, handed atomic.Int64
	// progress is the time (Unix nanoseconds) of the last sign that the
	// error sink keeps up: an event handed to it, or ch found with room.
	progress atomic.Int64
}

// errorChannelSize is how many error events can wait for the error sink.
const errorChannelSize = 64

func newErrorPath() *errorPath {
	p := &errorPath{ch: make(chan any, errorChannelSize), stop: make(chan struct{})}
	p.progress.Store(time.Now().UnixNano())
	return p
}

// release makes reports that find the channel full give up instead of
// waiting for room.
func (p *errorPath) release() {
	if p.stopped.CompareAndSwap(false, true) {
		close(p.stop)
	}
}

// lost returns how many error events were reported but not handed to the
// error sink.
func (p *errorPath) lost() int64 {
	return p.dropped.Load() + p.queued.Load() - p.handed.Load()
}

// reportError counts an error event and hands a copy to the error sink. It is
// safe to call from any flow goroutine, including after shutdown has closed
// the error channel (the event is then counted as lost).
func (a *App) reportError(e any) {
	metricEventsErr.Add(1)
	metrics.EventsError.Inc()
	a.errMu.RLock()
	defer a.errMu.RUnlock()
	p := a.errPath
	if p == nil {
		return
	}
	if p.closed {
		p.dropped.Add(1)
		return
	}
	// A slow error sink slows the flows down (back-pressure), until the
	// path is released during the stop (see watchErrorSink).
	select {
	case p.ch <- e:
		p.queued.Add(1)
		return
	default:
	}
	select {
	case p.ch <- e:
		p.queued.Add(1)
	case <-p.stop:
		p.dropped.Add(1)
	}
}

// errorsLost returns how many error events of the current (or last) run were
// reported but not handed to the error sink: dropped during the stop, still
// queued when the error sink stopped taking them, or reported after the run.
func (a *App) errorsLost() int64 {
	a.errMu.RLock()
	defer a.errMu.RUnlock()
	if a.errPath == nil {
		return 0
	}
	return a.errPath.lost()
}

// openErrors creates the error path of a run.
func (a *App) openErrors() *errorPath {
	p := newErrorPath()
	a.errMu.Lock()
	defer a.errMu.Unlock()
	a.errPath = p
	return p
}

// closeErrors closes the run's error channel. Reports still waiting for room
// on it are released first (see reportError).
func (a *App) closeErrors(p *errorPath) {
	p.release()
	a.errMu.Lock()
	defer a.errMu.Unlock()
	if !p.closed {
		p.closed = true
		close(p.ch)
	}
}

// errorSinkStall is how long, during the stop, the error sink may make no
// progress with reports waiting before they are given up.
const errorSinkStall = time.Second

// watchErrorSink runs during the stop. Error reports keep waiting for the
// error sink while it makes progress, so a merely slow sink loses nothing;
// they are given up (release) when it has made no progress for
// errorSinkStall with reports waiting, or when only a quarter of the stop
// budget is left, so that the flows can still drain.
func watchErrorSink(runCtx context.Context, p *errorPath, done <-chan struct{}) {
	reserve := sources.DrainTimeout(runCtx) / 4
	deadline := sources.DrainDeadline(runCtx)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-p.stop:
			return
		case <-ticker.C:
		}
		if len(p.ch) < cap(p.ch) {
			p.progress.Store(time.Now().UnixNano()) // nobody is waiting for room
		}
		stalled := time.Since(time.Unix(0, p.progress.Load())) >= errorSinkStall
		if stalled || time.Until(deadline) <= reserve {
			if stalled {
				slog.Warn("The error sink makes no progress; error events that find no room for it are dropped from now on")
			}
			p.release()
			return
		}
	}
}

// SourcePort returns the TCP port the configured source is listening on, if
// it exposes a Port() method. Returns 0 if the source is not yet started or
// does not implement port reporting. Useful for tests using port 0.
func (a *App) SourcePort() int {
	a.srcMu.RLock()
	source := a.source
	a.srcMu.RUnlock()
	if source == nil {
		return 0
	}
	if p, ok := source.(interface{ Port() int }); ok {
		return p.Port()
	}
	return 0
}

var validNodeTypes = map[model.NodeType]bool{
	model.Sequence: true,
	model.Ensemble: true,
	model.Switch:   true,
	model.Service:  true,
	model.ForEach:  true,
}

func NewApp(graph model.Graph) (*App, error) {
	if err := validateGraph(&graph); err != nil {
		return nil, err
	}
	return &App{
		graph: &graph,
	}, nil
}

// validateGraph returns the first thing that is wrong with the graph: what
// stops it from starting.
func validateGraph(graph *model.Graph) error {
	if found := diagnose(graph); len(found) > 0 {
		return found[0].err
	}
	return nil
}

// Diagnostic is one thing found in a graph: an error, which stops the graph
// from starting, or a warning, which does not.
type Diagnostic struct {
	// Severity is "error" or "warning".
	Severity string `json:"severity"`
	// Node is the node it is about (its name, or its label when it has
	// none); empty for what is not about a node.
	Node string `json:"node,omitempty"`
	// Path is where in the graph it is: "input", "outputs[1]",
	// "flow.nodes[2].nodes[0]".
	Path string `json:"path,omitempty"`
	// Message says what is wrong.
	Message string `json:"message"`

	err error
}

const (
	SeverityError   = "error"
	SeverityWarning = "warning"
)

// Diagnose returns everything that stops the graph from starting, not only
// the first: the errors that do not depend on one another, in the order the
// graph is checked at start-up. NewApp fails with the first of them. Like
// NewApp, it applies the expression and media settings of the graph to the
// process.
func Diagnose(graph model.Graph) []Diagnostic {
	return diagnose(&graph)
}

// collector gathers the errors of a graph.
type collector struct {
	found []Diagnostic
}

func (c *collector) add(node, path string, err error) {
	c.found = append(c.found, Diagnostic{Severity: SeverityError, Node: node, Path: path, Message: err.Error(), err: err})
}

func diagnose(graph *model.Graph) []Diagnostic {
	c := &collector{}
	// Guard against missing required fields to avoid nil-pointer panics.
	if graph.Input == nil {
		c.add("", "input", fmt.Errorf("graph is missing required 'input' field"))
	}
	if graph.Flow == nil {
		c.add("", "flow", fmt.Errorf("graph is missing required 'flow' field"))
	}
	if graph.Input == nil || graph.Flow == nil {
		return c.found
	}
	// Errors name a node without a name by its label, as the running graph
	// does.
	model.AssignLabels(graph.Flow)
	// validate input
	inputValidator, err := sources.RegistrySingleton.GetValidator(graph.Input.Kind)
	if err != nil {
		c.add("", "input", err)
	} else {
		if err := inputValidator.Validate(*graph.Input); err != nil {
			c.add("", "input", err)
		}
		// Sources that only produce a stream (no request/reply mode) need
		// somewhere to send the results.
		if req, ok := inputValidator.(sources.OutputRequirer); ok && req.RequiresOutput() &&
			graph.Output == nil && len(graph.Outputs) == 0 {
			c.add("", "input", fmt.Errorf("source kind %q has no request/reply mode and requires an 'output' or 'outputs' section", graph.Input.Kind))
		}
	}
	// validate output
	if graph.Output != nil {
		outputValidator, err := sinks.RegistrySingleton.GetValidator(graph.Output.Kind)
		if err != nil {
			c.add("", "output", err)
		} else if err := outputValidator.Validate(*graph.Output); err != nil {
			c.add("", "output", err)
		}
	}
	// validate outputs list
	if len(graph.Outputs) > 0 {
		seenKinds := make(map[string]int, len(graph.Outputs))
		for i := range graph.Outputs {
			entry := &graph.Outputs[i]
			path := fmt.Sprintf("outputs[%d]", i)
			// Outputs are addressed by kind in run-time params; duplicate
			// kinds make that addressing ambiguous.
			if prev, dup := seenKinds[entry.Kind]; dup {
				c.add("", path, fmt.Errorf("duplicate outputs entry for kind %q (indices %d and %d); each kind must appear at most once", entry.Kind, prev, i))
				continue
			}
			seenKinds[entry.Kind] = i
			outputValidator, err := sinks.RegistrySingleton.GetValidator(entry.Kind)
			if err != nil {
				c.add("", path, fmt.Errorf("unknown outputs[%d] sink kind %q: %w", i, entry.Kind, err))
				continue
			}
			if err := outputValidator.Validate(entry.OutputSpec); err != nil {
				c.add("", path, fmt.Errorf("invalid outputs[%d] (%s) configuration: %w", i, entry.Kind, err))
			}
		}
		// At least one enabled output must exist when using the outputs list.
		hasEnabled := false
		for _, entry := range graph.Outputs {
			if entry.Enabled {
				hasEnabled = true
				break
			}
		}
		if !hasEnabled {
			c.add("", "outputs", fmt.Errorf("outputs list is present but no entry has 'enabled: true'"))
		}
	}
	// validate error_sink (optional)
	if graph.Error != nil {
		errSinkValidator, err := sinks.RegistrySingleton.GetValidator(graph.Error.Kind)
		if err != nil {
			c.add("", "error", fmt.Errorf("unknown error sink kind %q: %w", graph.Error.Kind, err))
		} else if err := errSinkValidator.Validate(*graph.Error); err != nil {
			c.add("", "error", fmt.Errorf("invalid error_sink configuration: %w", err))
		}
	}
	c.nodeNamesUnique(graph.Flow)
	// The cost limit must be in place before the expressions of the graph
	// are compiled, which validating the nodes does.
	if err := applyExpressionSettings(graph); err != nil {
		c.add("", "", err)
	}
	before := len(c.found)
	c.node(graph.Flow, "flow", false)
	if len(c.found) > before {
		// What may drop events is asked of nodes that are valid.
		return c.found
	}
	replies := graph.Output == nil && len(graph.Outputs) == 0
	c.droppingNodes(graph.Flow, "flow", dropRules{
		replies: replies,
		// Only the WebSocket source runs a graph that replies in a flow
		// that carries many events (one per connection), where a queue can
		// fill and drop. In HTTP request/reply mode every request has a
		// flow of its own, and a queue never drops.
		longLivedReplies: replies && graph.Input.Kind == "websocket",
	}, false)
	return c.found
}

// droppingNodes refuses the nodes that may drop events (see
// nodes.EventDropper) where every event must be answered: in a graph that
// replies to its caller, which would be left waiting, and in the branch of
// an ensemble, which would wait for a result that never comes. The nodes
// themselves were validated before.
// dropRules says where events must not be dropped.
type dropRules struct {
	// replies: the graph replies to its caller (it has no output).
	replies bool
	// longLivedReplies: the graph replies to its caller in flows that carry
	// many events, where a queue can fill.
	longLivedReplies bool
}

func (c *collector) droppingNodes(node *model.Node, path string, rules dropRules, insideEnsemble bool) {
	// A queue that drops is refused in a branch by validateQueue. In a graph
	// that replies in long-lived flows (the WebSocket source), a dropped
	// event leaves its caller waiting for a reply until it gives up.
	if rules.longLivedReplies && node.Queue != nil {
		if policy, err := flow.ParseOverflowPolicy(node.Queue.Overflow); err == nil && policy != flow.OverflowBlock {
			c.add(node.Label(), path, fmt.Errorf("node %q has a queue that drops events (overflow %q), so it cannot be used in a WebSocket graph that replies to its caller: "+
				"add an 'output' or 'outputs' section, or use overflow %q", node.Label(), policy, flow.OverflowBlock))
		}
	}
	if node.Type == model.Service {
		plugin, err := nodes.RegistrySingleton.GetValidator(node.Config.Kind)
		if err != nil {
			c.add(node.Label(), path, err)
		} else if dropper, ok := plugin.(nodes.EventDropper); ok && dropper.DropsEvents(&node.Config) {
			switch {
			case insideEnsemble:
				c.add(node.Label(), path, fmt.Errorf("node %q may drop events, so it cannot be in the branch of an ensemble or in a foreach, which need a result for every event", node.Label()))
			case rules.replies:
				c.add(node.Label(), path, fmt.Errorf("node %q may drop events, so it cannot be used in a graph that replies to its caller: add an 'output' or 'outputs' section", node.Label()))
			}
		}
	}
	for i := range node.Nodes {
		c.droppingNodes(&node.Nodes[i], fmt.Sprintf("%s.nodes[%d]", path, i), rules, insideEnsemble || node.Type == model.Ensemble || node.Type == model.ForEach)
	}
}

// applyExpressionSettings validates the graph's expression and media settings
// and makes them those of the expressions compiled, and of the images
// decoded, from now on. The settings are process-wide (see expr.SetCostLimit
// and payload.SetMaxImagePixels): a process runs one graph.
func applyExpressionSettings(graph *model.Graph) error {
	var limit int64
	if graph.Expressions != nil {
		limit = graph.Expressions.CostLimit
	}
	if limit < 0 {
		return fmt.Errorf("expressions.cost_limit must not be negative")
	}
	var maxPixels int64
	if graph.Media != nil {
		maxPixels = graph.Media.MaxImagePixels
	}
	if maxPixels < 0 {
		return fmt.Errorf("media.max_image_pixels must not be negative")
	}
	expr.SetCostLimit(uint64(limit))
	payload.SetMaxImagePixels(maxPixels)
	return nil
}

// nodeNamesUnique checks that every named node in the flow tree has a
// unique name, which is required for unambiguous parameter resolution.
func (c *collector) nodeNamesUnique(flow *model.Node) {
	seen := map[string]bool{}
	var check func(node *model.Node, path string)
	check = func(node *model.Node, path string) {
		if node.Name != "" {
			if seen[node.Name] {
				c.add(node.Name, path, fmt.Errorf("duplicate node name %q in graph", node.Name))
			}
			seen[node.Name] = true
		}
		for i := range node.Nodes {
			check(&node.Nodes[i], fmt.Sprintf("%s.nodes[%d]", path, i))
		}
	}
	check(flow, "flow")
}

// validateNode returns the first thing that is wrong with node or with a
// node inside it.
func validateNode(node *model.Node) error {
	c := &collector{}
	c.node(node, "flow", false)
	if len(c.found) > 0 {
		return c.found[0].err
	}
	return nil
}

// node checks node and its children, which are at path in the graph.
// insideEnsemble says whether node is (part of) a branch of an ensemble. The
// checks are made in the order in which a graph that starts makes them: the
// first error found is the one that stops it.
func (c *collector) node(node *model.Node, path string, insideEnsemble bool) {
	fail := func(err error) { c.add(node.Label(), path, err) }
	children := func(inside bool) {
		for i := range node.Nodes {
			c.node(&node.Nodes[i], fmt.Sprintf("%s.nodes[%d]", path, i), inside)
		}
	}
	if !validNodeTypes[node.Type] {
		// Nothing says what the nodes inside such a node are for.
		fail(fmt.Errorf("invalid node type: %s", node.Type))
		return
	}
	if err := validateQueue(node, insideEnsemble); err != nil {
		fail(err)
	}

	switch node.Type {
	case model.Sequence:
		if len(node.Nodes) == 0 {
			fail(fmt.Errorf("%s node must have child nodes", node.Type))
		}
		children(insideEnsemble)
	case model.Ensemble:
		if len(node.Nodes) < 2 {
			fail(fmt.Errorf("ensemble node must have at least two child nodes"))
		}
		if _, err := flow.ParseEnsembleSpec(node.Config.Spec); err != nil {
			fail(err)
		}
		children(true)
	case model.ForEach:
		if len(node.Nodes) == 0 {
			fail(fmt.Errorf("foreach node must have child nodes"))
		}
		if _, err := flow.ParseForEachSpec(node.Config.Spec); err != nil {
			fail(err)
		}
		// The results of the elements are matched to them by event ID: a
		// node that starts new events cannot be part of the body.
		for i := range node.Nodes {
			if containsWebSocketNode(&node.Nodes[i]) {
				fail(fmt.Errorf("foreach node %q contains a WebSocket node, whose results do not say which element they answer", node.Label()))
				break
			}
		}
		// Like an ensemble, a foreach needs a result for everything it sends:
		// nothing inside it may drop events.
		children(true)
	case model.Switch:
		if len(node.Nodes) < 2 {
			fail(fmt.Errorf("switch node must have at least two child nodes"))
		}
		defaults := 0
		for i := range node.Nodes {
			branch := &node.Nodes[i]
			switch {
			case branch.Condition != "" && branch.When != "":
				fail(fmt.Errorf("switch node %q: branch %q has both a condition and a when: set one", node.Label(), branchName(branch, i)))
			case branch.Condition == "" && branch.When == "":
				defaults++
			case branch.When != "":
				if _, err := expr.CompileCondition(branch.When); err != nil {
					fail(fmt.Errorf("switch node %q: branch %q has an invalid when: %w", node.Label(), branchName(branch, i), err))
				}
			}
		}
		if defaults > 1 {
			fail(fmt.Errorf("switch node can have at most one branch without a condition (the default branch), found %d", defaults))
		}
		for i := range node.Nodes {
			if node.Nodes[i].Condition != "" {
				node.Nodes[i].Condition = util.NormalizeJSONPath(node.Nodes[i].Condition)
				if err := util.ValidateJSONPath(node.Nodes[i].Condition); err != nil {
					fail(fmt.Errorf("invalid JSONPath condition in switch node: %s", err.Error()))
				}
			}
		}
		children(insideEnsemble)
	default:
		// validate node config. The error says which node it is about.
		named := func(err error) error {
			return fmt.Errorf("node %q: %w", node.Label(), err)
		}
		nodeValidator, err := nodes.RegistrySingleton.GetValidator(node.Config.Kind)
		if err != nil {
			fail(named(err))
		} else if err := nodeValidator.Validate(&node.Config); err != nil {
			fail(named(err))
		}
		children(insideEnsemble)
	}
}

// validateQueue checks the queue configured in front of a node.
func validateQueue(node *model.Node, insideEnsemble bool) error {
	queue := node.Queue
	if queue == nil {
		return nil
	}
	if queue.Size < 1 {
		return fmt.Errorf("node %q: queue size must be at least 1", node.Label())
	}
	policy, err := flow.ParseOverflowPolicy(queue.Overflow)
	if err != nil {
		return fmt.Errorf("node %q: queue: %w", node.Label(), err)
	}
	// An ensemble needs one result per branch for every event: a branch that
	// drops events would leave the ensemble waiting for results that never
	// come. Dropping belongs in front of the ensemble.
	if insideEnsemble && policy != flow.OverflowBlock {
		return fmt.Errorf("node %q: a queue inside an ensemble branch or a foreach cannot drop events (overflow %q); put the queue on the ensemble or foreach node", node.Label(), policy)
	}
	return nil
}

// multiSink fans out every incoming event to all underlying sinks in parallel.
// It satisfies streams.Sink and is used when multiple enabled outputs are configured.
//
// Each downstream sink receives events through its own bounded buffer
// (multiSinkBuffer). A slow sink does not block the others or the upstream
// producer: when its buffer is full, new events for that sink are dropped and
// counted; the count is logged once when the sink is closed.
type multiSink struct {
	in    chan any
	done  chan struct{}
	sinks []streams.Sink
}

// Abort passes the abort on to the sinks that support it.
func (ms *multiSink) Abort() {
	for _, s := range ms.sinks {
		abortSink(s)
	}
}

// abortSink aborts s if it supports it (see streams.Aborter).
func abortSink(s streams.Sink) {
	if a, ok := s.(streams.Aborter); ok {
		a.Abort()
	}
}

// multiSinkBuffer is the per-sink buffer depth used by newMultiSink. Events
// queued beyond this depth for an individual slow sink are dropped (with a
// counter) so that one slow sink cannot back-pressure the whole pipeline.
const multiSinkBuffer = 256

// newMultiSink creates a multiSink that broadcasts to all provided sinks.
// Each sink must be non-nil. If sinks has exactly one element a plain reference
// to that element is returned instead (avoids wrapping overhead).
func newMultiSink(ss []streams.Sink) streams.Sink {
	if len(ss) == 1 {
		return ss[0]
	}
	ms := &multiSink{
		in:    make(chan any),
		done:  make(chan struct{}),
		sinks: ss,
	}
	go ms.process(ss)
	return ms
}

func (ms *multiSink) process(ss []streams.Sink) {
	// Per-sink fan-out buffers and pumps. Each pump owns a single downstream
	// sink; it forwards everything it receives and drops on overflow.
	type pump struct {
		ch      chan any
		dropped uint64
	}
	pumps := make([]*pump, len(ss))
	var wg sync.WaitGroup
	for i, s := range ss {
		p := &pump{ch: make(chan any, multiSinkBuffer)}
		pumps[i] = p
		wg.Add(1)
		go func(p *pump, s streams.Sink) {
			defer wg.Done()
			for msg := range p.ch {
				s.In() <- msg
			}
			close(s.In())
			s.AwaitCompletion()
		}(p, s)
	}

	// Pump from the multiSink input to each per-sink buffer with non-blocking
	// sends so a slow sink cannot block the others.
	for msg := range ms.in {
		for _, p := range pumps {
			select {
			case p.ch <- msg:
			default:
				// Buffer full → drop and count.
				p.dropped++
				metricMultiSinkDrops.Add(1)
				metrics.SinkDrops.Inc()
			}
		}
	}

	// Close every per-sink buffer and wait for all pumps to drain.
	for i, p := range pumps {
		close(p.ch)
		if p.dropped > 0 {
			slog.Default().Warn("multiSink dropped events for slow sink",
				slog.Int("sink_index", i),
				slog.Uint64("dropped", p.dropped))
		}
	}
	wg.Wait()
	close(ms.done)
}

func (ms *multiSink) In() chan<- any {
	return ms.in
}

func (ms *multiSink) AwaitCompletion() {
	<-ms.done
}
