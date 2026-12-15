// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/metrics"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/flow"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// sharedResources is what the flows of a run share: the factory of every
// service node, the parsed spec of every ensemble and the label of every node.
type sharedResources struct {
	factories map[*model.Node]nodes.Factory
	ensembles map[*model.Node]*flow.EnsembleSpec
	// labels names every node in logs and metrics: its own name, or a
	// generated one ("http-2") for an unnamed node.
	labels map[*model.Node]string
}

type App struct {
	sources.FlowFactory
	graph   *model.Graph
	errorCh chan any // fan-in channel that receives error events from all flows
	source  sources.Source

	// errMu guards errorCh against being closed (at shutdown) while a flow is
	// still reporting an error event. errStop is closed as soon as the stop
	// begins (releaseErrorReports): from then on a report that finds no room
	// on the channel gives up at once, so that flows blocked on an error
	// sink that does not keep up can drain. errDropped counts those reports,
	// errQueued the reports put on the channel, errHanded those the
	// forwarder handed to the error sink: what was queued but not handed is
	// lost too when the error sink does not finish.
	errMu       sync.RWMutex
	errorClosed bool
	errStop     chan struct{}
	errStopped  atomic.Bool
	errDropped  atomic.Int64
	errQueued   atomic.Int64
	errHanded   atomic.Int64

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

// reportError counts an error event and hands a copy to the error sink. It is
// safe to call from any flow goroutine, including after shutdown has closed
// the error channel (the event is then only counted).
func (a *App) reportError(e any) {
	metricEventsErr.Add(1)
	metrics.EventsError.Inc()
	a.errMu.RLock()
	defer a.errMu.RUnlock()
	if a.errorCh == nil || a.errorClosed {
		return
	}
	// While the application runs, a slow error sink slows the flows down
	// (back-pressure); once the stop has begun, it can no longer hold them.
	select {
	case a.errorCh <- e:
		a.errQueued.Add(1)
		return
	default:
	}
	select {
	case a.errorCh <- e:
		a.errQueued.Add(1)
	case <-a.errStop:
		a.errDropped.Add(1)
	}
}

// releaseErrorReports makes reports that find the error channel full give up
// instead of waiting (see reportError). It is called when the stop begins.
func (a *App) releaseErrorReports() {
	a.errMu.RLock()
	stop := a.errStop
	a.errMu.RUnlock()
	if stop != nil && a.errStopped.CompareAndSwap(false, true) {
		close(stop)
	}
}

// errorsLost returns how many error events were reported but not handed to
// the error sink: dropped during the stop, or still queued when the error
// sink stopped taking them.
func (a *App) errorsLost() int64 {
	return a.errDropped.Load() + a.errQueued.Load() - a.errHanded.Load()
}

// openErrors creates the error fan-in channel for a run.
func (a *App) openErrors() chan any {
	a.errMu.Lock()
	defer a.errMu.Unlock()
	a.errorCh = make(chan any, 64)
	a.errStop = make(chan struct{})
	a.errorClosed = false
	a.errStopped.Store(false)
	a.errDropped.Store(0)
	a.errQueued.Store(0)
	a.errHanded.Store(0)
	return a.errorCh
}

// closeErrors closes the error fan-in channel exactly once. Reports still
// waiting for room on it are released first (see reportError).
func (a *App) closeErrors() {
	a.releaseErrorReports()
	a.errMu.Lock()
	defer a.errMu.Unlock()
	if a.errorCh != nil && !a.errorClosed {
		a.errorClosed = true
		close(a.errorCh)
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
}

func NewApp(graph model.Graph) (*App, error) {
	if err := validateGraph(&graph); err != nil {
		return nil, err
	}
	return &App{
		graph: &graph,
	}, nil
}

// Enhanced validateGraph to validate nodes recursively
func validateGraph(graph *model.Graph) error {
	// Guard against missing required fields to avoid nil-pointer panics.
	if graph.Input == nil {
		return fmt.Errorf("graph is missing required 'input' field")
	}
	if graph.Flow == nil {
		return fmt.Errorf("graph is missing required 'flow' field")
	}
	// validate input
	inputValidator, err := sources.RegistrySingleton.GetValidator(graph.Input.Kind)
	if err != nil {
		return err
	}
	if err := inputValidator.Validate(*graph.Input); err != nil {
		return err
	}
	// Sources that only produce a stream (no request/reply mode) need somewhere
	// to send the results.
	if req, ok := inputValidator.(sources.OutputRequirer); ok && req.RequiresOutput() &&
		graph.Output == nil && len(graph.Outputs) == 0 {
		return fmt.Errorf("source kind %q has no request/reply mode and requires an 'output' or 'outputs' section", graph.Input.Kind)
	}
	// validate output
	if graph.Output != nil {
		outputValidator, err := sinks.RegistrySingleton.GetValidator(graph.Output.Kind)
		if err != nil {
			return err
		}
		if err := outputValidator.Validate(*graph.Output); err != nil {
			return err
		}
	}
	// validate outputs list
	if len(graph.Outputs) > 0 {
		seenKinds := make(map[string]int, len(graph.Outputs))
		for i := range graph.Outputs {
			entry := &graph.Outputs[i]
			// Outputs are addressed by kind in run-time params; duplicate
			// kinds make that addressing ambiguous.
			if prev, dup := seenKinds[entry.Kind]; dup {
				return fmt.Errorf("duplicate outputs entry for kind %q (indices %d and %d); each kind must appear at most once", entry.Kind, prev, i)
			}
			seenKinds[entry.Kind] = i
			outputValidator, err := sinks.RegistrySingleton.GetValidator(entry.Kind)
			if err != nil {
				return fmt.Errorf("unknown outputs[%d] sink kind %q: %w", i, entry.Kind, err)
			}
			if err := outputValidator.Validate(entry.OutputSpec); err != nil {
				return fmt.Errorf("invalid outputs[%d] (%s) configuration: %w", i, entry.Kind, err)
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
			return fmt.Errorf("outputs list is present but no entry has 'enabled: true'")
		}
	}
	// validate error_sink (optional)
	if graph.Error != nil {
		errSinkValidator, err := sinks.RegistrySingleton.GetValidator(graph.Error.Kind)
		if err != nil {
			return fmt.Errorf("unknown error sink kind %q: %w", graph.Error.Kind, err)
		}
		if err := errSinkValidator.Validate(*graph.Error); err != nil {
			return fmt.Errorf("invalid error_sink configuration: %w", err)
		}
	}
	if err := validateNodeNamesUnique(graph.Flow); err != nil {
		return err
	}
	return validateNode(graph.Flow)
}

// validateNodeNamesUnique checks that every named node in the flow tree has a
// unique name, which is required for unambiguous parameter resolution.
func validateNodeNamesUnique(flow *model.Node) error {
	seen := map[string]bool{}
	var check func(*model.Node) error
	check = func(node *model.Node) error {
		if node.Name != "" {
			if seen[node.Name] {
				return fmt.Errorf("duplicate node name %q in graph", node.Name)
			}
			seen[node.Name] = true
		}
		for i := range node.Nodes {
			if err := check(&node.Nodes[i]); err != nil {
				return err
			}
		}
		return nil
	}
	return check(flow)
}

func validateNode(node *model.Node) error {
	return validateNodeIn(node, false)
}

// validateNodeIn validates node and its children. insideEnsemble says whether
// node is (part of) a branch of an ensemble.
func validateNodeIn(node *model.Node, insideEnsemble bool) error {
	if !validNodeTypes[node.Type] {
		return fmt.Errorf("invalid node type: %s", node.Type)
	}
	if err := validateQueue(node, insideEnsemble); err != nil {
		return err
	}

	switch node.Type {
	case model.Sequence:
		if len(node.Nodes) == 0 {
			return fmt.Errorf("%s node must have child nodes", node.Type)
		}
		for i := range node.Nodes {
			if err := validateNodeIn(&node.Nodes[i], insideEnsemble); err != nil {
				return err
			}
		}
	case model.Ensemble:
		if len(node.Nodes) < 2 {
			return fmt.Errorf("ensemble node must have at least two child nodes")
		}
		if _, err := flow.ParseEnsembleSpec(node.Config.Spec); err != nil {
			return err
		}
		for i := range node.Nodes {
			if err := validateNodeIn(&node.Nodes[i], true); err != nil {
				return err
			}
		}
	case model.Switch:
		if len(node.Nodes) < 2 {
			return fmt.Errorf("switch node must have at least two child nodes")
		}
		defaults := 0
		for i := range node.Nodes {
			if node.Nodes[i].Condition == "" {
				defaults++
			}
		}
		if defaults > 1 {
			return fmt.Errorf("switch node can have at most one branch without a condition (the default branch), found %d", defaults)
		}
		for i := range node.Nodes {
			if node.Nodes[i].Condition != "" {
				node.Nodes[i].Condition = util.NormalizeJSONPath(node.Nodes[i].Condition)
				if err := util.ValidateJSONPath(node.Nodes[i].Condition); err != nil {
					return fmt.Errorf("invalid JSONPath condition in switch node: %s", err.Error())
				}
			}
		}
		for i := range node.Nodes {
			if err := validateNodeIn(&node.Nodes[i], insideEnsemble); err != nil {
				return err
			}
		}
	default:
		// validate node config
		nodeValidator, err := nodes.RegistrySingleton.GetValidator(node.Config.Kind)
		if err != nil {
			return err
		}
		if err := nodeValidator.Validate(&node.Config); err != nil {
			return err
		}

		for i := range node.Nodes {
			if err := validateNodeIn(&node.Nodes[i], insideEnsemble); err != nil {
				return err
			}
		}
	}

	return nil
}

// validateQueue checks the queue configured in front of a node.
func validateQueue(node *model.Node, insideEnsemble bool) error {
	queue := node.Queue
	if queue == nil {
		return nil
	}
	if queue.Size < 1 {
		return fmt.Errorf("node %q: queue size must be at least 1", node.Name)
	}
	policy, err := flow.ParseOverflowPolicy(queue.Overflow)
	if err != nil {
		return fmt.Errorf("node %q: queue: %w", node.Name, err)
	}
	// An ensemble needs one result per branch for every event: a branch that
	// drops events would leave the ensemble waiting for results that never
	// come. Dropping belongs in front of the ensemble.
	if insideEnsemble && policy != flow.OverflowBlock {
		return fmt.Errorf("node %q: a queue inside an ensemble branch cannot drop events (overflow %q); put the queue on the ensemble node", node.Name, policy)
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
