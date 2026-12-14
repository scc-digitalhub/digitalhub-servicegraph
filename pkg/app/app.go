// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"expvar"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/ohler55/ojg/jp"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks/errorlog"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/flow"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

type App struct {
	sources.FlowFactory
	graph   *model.Graph
	errorCh chan any // fan-in channel that receives error events from all flows
	source  sources.Source

	// errMu guards errorCh against being closed (at shutdown) while a flow is
	// still reporting an error event.
	errMu       sync.RWMutex
	errorClosed bool

	// srcMu guards source, which is set by RunWithContext and read by
	// SourcePort from other goroutines.
	srcMu sync.RWMutex
}

// reportError counts an error event and hands a copy to the error sink. It is
// safe to call from any flow goroutine, including after shutdown has closed
// the error channel (the event is then only counted).
func (a *App) reportError(e any) {
	metricEventsErr.Add(1)
	a.errMu.RLock()
	defer a.errMu.RUnlock()
	if a.errorCh == nil || a.errorClosed {
		return
	}
	a.errorCh <- e
}

// closeErrors closes the error fan-in channel exactly once.
func (a *App) closeErrors() {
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

func (a *App) GenerateFlow(source streams.Source, sink streams.Sink) {
	// Every event entering the flow is counted and admitted: it gets its ID
	// and a snapshot of the original request (see streams.Admit) before any
	// node sees it.
	counted := source.Via(flow.NewMap(func(e any) any {
		metricEventsIn.Add(1)
		return streams.Admit(e)
	}, 1))

	f, err := generateFlow(counted, a.graph.Flow)
	if err != nil {
		// generateFlow is called from inside a running source goroutine via the
		// FlowFactory interface (which cannot return an error). Log and panic so
		// the error is visible rather than producing a silent nil-pointer crash.
		panic(fmt.Sprintf("failed to build processing flow: %v", err))
	}

	// Request/reply sinks (synchronous sources) receive error events in-band so
	// the caller that issued the request is told about the failure; the error
	// sink still gets a copy of every error event.
	if receiver, ok := sink.(streams.ErrorReceiver); ok && receiver.ReceivesErrors() {
		tap := flow.NewMap(func(e any) any {
			if streams.IsError(e) {
				a.reportError(e)
			}
			return e
		}, 1)
		f.Via(tap).To(sink)
		return
	}

	// Otherwise insert a graph-level ErrorFilter so that error events (status
	// >= 400) are diverted to the dedicated error sink instead of reaching the
	// output sink.
	ef := flow.NewErrorFilter(1)
	go func() {
		for e := range ef.ErrOut() {
			a.reportError(e)
		}
	}()
	f.Via(ef).To(sink)
}

func generateFlow(outlet streams.Source, node *model.Node) (streams.Flow, error) {
	switch node.Type {
	case model.Sequence:
		var f streams.Flow
		for i := range node.Nodes {
			var err error
			if f == nil {
				f, err = generateFlow(outlet, &node.Nodes[i])
			} else {
				f, err = generateFlow(f, &node.Nodes[i])
			}
			if err != nil {
				return nil, err
			}
		}
		return f, nil
	case model.Ensemble:
		spec, err := flow.ParseEnsembleSpec(node.Config.Spec)
		if err != nil {
			return nil, err
		}
		names := make([]string, len(node.Nodes))
		for i := range node.Nodes {
			names[i] = node.Nodes[i].Name
		}
		// The ensemble joins branch results by event ID, so branches may
		// reorder or delay their outputs without mixing up events.
		ensemble := flow.NewEnsemble(outlet, len(node.Nodes), spec.MergeFunction(), spec, names)
		branches := make([]streams.Flow, len(node.Nodes))
		for i := range node.Nodes {
			f, err := generateFlow(ensemble.Branch(i), &node.Nodes[i])
			if err != nil {
				return nil, err
			}
			branches[i] = f
		}
		return ensemble.Join(branches...), nil
	case model.Switch:
		// A branch without a condition is the default branch: it receives the
		// events that match no condition.
		n := len(node.Nodes)
		conditions := make([]jp.Expr, n)
		defaultBranch := -1
		for i := range node.Nodes {
			if node.Nodes[i].Condition == "" {
				defaultBranch = i
				continue
			}
			conditions[i] = node.Nodes[i].ConditionExpression()
		}
		switchName := node.Name
		// Flow n is a bypass around the branches, for events no branch should
		// process: error events from upstream and events that match nothing.
		routed := flow.Route(outlet, n+1, func(in any) (int, any) {
			if streams.IsError(in) {
				return n, in
			}
			for i, condition := range conditions {
				if condition == nil {
					continue
				}
				if res, err := util.EvaluateJSONPathOnExpr(in, condition); err == nil && len(res) > 0 {
					return i, in
				}
			}
			if defaultBranch >= 0 {
				return defaultBranch, in
			}
			parent, _ := in.(streams.Event)
			err := fmt.Errorf("switch %q: the event matches no branch condition and there is no default branch", switchName)
			return n, streams.NewErrorEventFrom(parent, err, http.StatusUnprocessableEntity)
		})
		outputs := make([]streams.Flow, n+1)
		for i := range node.Nodes {
			f, err := generateFlow(routed[i], &node.Nodes[i])
			if err != nil {
				return nil, err
			}
			outputs[i] = f
		}
		outputs[n] = routed[n]
		return flow.Merge(outputs...), nil
	case model.Service:
		converter, err := nodes.RegistrySingleton.GetConverter(node.Config.Kind)
		if err != nil {
			return nil, fmt.Errorf("unknown node kind %q: %w", node.Config.Kind, err)
		}
		nodeFlow, err := converter.Convert(&node.Config)
		if err != nil {
			return nil, fmt.Errorf("failed to create node %q: %w", node.Config.Kind, err)
		}
		return outlet.Via(nodeFlow), nil
	}
	return nil, fmt.Errorf("unsupported node type: %s", node.Type)
}

// startHealthServer starts a lightweight HTTP server that exposes GET /health.
// The listening port is read from the HEALTH_PORT environment variable
// (default: 8090). Set HEALTH_PORT=0 (or to the literal value "disabled") to
// skip starting the health server, which is required when running multiple
// App instances in parallel (e.g. tests).
func startHealthServer() {
	port := os.Getenv("HEALTH_PORT")
	if port == "" {
		port = "8090"
	}
	if port == "0" || port == "disabled" {
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"status":"ok"}`)
	})
	// Expose process and servicegraph counters at /debug/vars.
	mux.Handle("/debug/vars", expvar.Handler())
	srv := &http.Server{
		Addr:    ":" + port,
		Handler: mux,
	}
	log.Printf("health server listening on :%s", port)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Printf("health server error: %v", err)
	}
}

func (a *App) Run() error {
	return a.RunWithContext(context.Background())
}

// RunWithContext runs the App and returns when the source completes.
// If ctx is canceled (e.g. via signal handling at the call site), the source
// is asked to stop gracefully via the optional sources.Stoppable interface.
func (a *App) RunWithContext(ctx context.Context) error {
	go startHealthServer()

	// Initialise the error fan-in channel and resolve (or create) the error sink.
	a.errorCh = make(chan any, 64)
	var errSink streams.Sink
	if a.graph.Error != nil {
		c, err := sinks.RegistrySingleton.GetConverter(a.graph.Error.Kind)
		if err != nil {
			return fmt.Errorf("failed to get error sink converter for kind %s: %w", a.graph.Error.Kind, err)
		}
		errSink, err = c.Convert(*a.graph.Error)
		if err != nil {
			return fmt.Errorf("failed to create error sink %s: %w", a.graph.Error.Kind, err)
		}
	} else {
		errSink = errorlog.NewLogSink()
	}
	// Forward error events from the fan-in channel to the error sink.
	// errDone is closed once the error sink has flushed all events.
	errDone := make(chan struct{})
	go func() {
		defer close(errDone)
		for e := range a.errorCh {
			errSink.In() <- e
		}
		close(errSink.In())
		errSink.AwaitCompletion()
	}()

	converter, err := sources.RegistrySingleton.GetConverter(a.graph.Input.Kind)
	if err != nil {
		return fmt.Errorf("failed to get source converter for kind %s: %w", a.graph.Input.Kind, err)
	}
	source, err := converter.Convert(*a.graph.Input)
	if err != nil {
		return err
	}
	a.srcMu.Lock()
	a.source = source
	a.srcMu.Unlock()

	// If the source supports graceful shutdown, hook it up to ctx cancellation.
	stopDone := make(chan struct{})
	if stoppable, ok := source.(sources.Stoppable); ok {
		go func() {
			defer close(stopDone)
			<-ctx.Done()
			shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := stoppable.Stop(shutCtx); err != nil {
				// Best-effort log; do not fail the run.
				log.Printf("source stop error: %v", err)
			}
		}()
	} else {
		close(stopDone)
	}

	// The outputs list takes precedence over the legacy single output.
	var runErr error
	if len(a.graph.Outputs) > 0 {
		// Collect only enabled outputs.
		var activeSinks []streams.Sink
		for i := range a.graph.Outputs {
			entry := &a.graph.Outputs[i]
			if !entry.Enabled {
				continue
			}
			outConverter, err := sinks.RegistrySingleton.GetConverter(entry.Kind)
			if err != nil {
				return fmt.Errorf("failed to get outputs sink converter for kind %s: %w", entry.Kind, err)
			}
			s, err := outConverter.Convert(entry.OutputSpec)
			if err != nil {
				return fmt.Errorf("failed to create outputs sink %s: %w", entry.Kind, err)
			}
			activeSinks = append(activeSinks, s)
		}
		sink := newMultiSink(activeSinks)
		runErr = source.StartAsync(a, sink)
	} else if a.graph.Output != nil {
		outConverter, err := sinks.RegistrySingleton.GetConverter(a.graph.Output.Kind)
		if err != nil {
			return fmt.Errorf("failed to get output sink converter for kind %s: %w", a.graph.Output.Kind, err)
		}
		sink, err := outConverter.Convert(*a.graph.Output)
		if err != nil {
			return err
		}
		runErr = source.StartAsync(a, sink)
	} else {
		// Synchronous source: Start blocks until the source finishes.
		runErr = source.Start(a)
	}

	// All start paths block until the source completes (either naturally or
	// because Stop was called via ctx cancellation). Close the error fan-in
	// channel so the forwarding goroutine exits and the error sink flushes.
	a.closeErrors()
	<-errDone
	if runErr != nil {
		// The source failed on its own (e.g. could not bind its port); there is
		// no Stop goroutine to wait for unless ctx is also done.
		return runErr
	}
	// Wait for the optional ctx-driven Stop goroutine to finish.
	<-stopDone

	return nil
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
	if !validNodeTypes[node.Type] {
		return fmt.Errorf("invalid node type: %s", node.Type)
	}

	switch node.Type {
	case model.Sequence:
		if len(node.Nodes) == 0 {
			return fmt.Errorf("%s node must have child nodes", node.Type)
		}
		for i := range node.Nodes {
			if err := validateNode(&node.Nodes[i]); err != nil {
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
			if err := validateNode(&node.Nodes[i]); err != nil {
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
			if err := validateNode(&node.Nodes[i]); err != nil {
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
			if err := validateNode(&node.Nodes[i]); err != nil {
				return err
			}
		}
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
	in   chan any
	done chan struct{}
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
		in:   make(chan any),
		done: make(chan struct{}),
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
