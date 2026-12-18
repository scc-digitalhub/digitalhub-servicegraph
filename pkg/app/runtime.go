// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"expvar"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/ohler55/ojg/jp"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/metrics"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks/errorlog"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/flow"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// Lifecycle states reported by the readiness endpoint.
const (
	stateStarting int32 = iota
	stateRunning
	stateStopping
	stateStopped
)

// prepare builds, once per run, everything the flows of the graph share: a
// Factory for each service node (parsed configuration, HTTP connection pool,
// gRPC connection), the parsed spec of each ensemble and the label of each
// node. A node that cannot be configured makes prepare fail, which is
// reported at start-up.
//
// The resources belong to a run: RunWithContext builds them (startRun) and
// releaseShared frees them when the run ends. A flow requested after that,
// until the next run, is refused.
func (a *App) prepare(startRun bool) (*sharedResources, error) {
	a.prepMu.Lock()
	defer a.prepMu.Unlock()
	if startRun {
		a.released = false
	}
	if a.shared != nil {
		return a.shared, nil
	}
	if a.released {
		return nil, errors.New("the application has stopped")
	}
	res := &sharedResources{
		factories: map[*model.Node]nodes.Factory{},
		ensembles: map[*model.Node]*flow.EnsembleSpec{},
		foreachs:  map[*model.Node]*flow.ForEachSpec{},
		whens:     map[*model.Node]*expr.Program{},
		labels:    map[*model.Node]string{},
	}
	// Expressions are compiled with the graph's cost limit. Validation set
	// it too, but another App may have been created since.
	if err := applyExpressionSettings(a.graph); err != nil {
		return nil, err
	}
	a.dropMu.Lock()
	a.drops = map[string]*dropLog{}
	a.dropMu.Unlock()
	model.AssignLabels(a.graph.Flow)
	if err := res.prepareNode(a.graph.Flow); err != nil {
		res.close()
		return nil, err
	}
	a.shared = res
	return res, nil
}

func (res *sharedResources) prepareNode(node *model.Node) error {
	// Every node has a label for logs, metrics and errors (see
	// model.AssignLabels, called on the whole flow first).
	label := node.Label()
	res.labels[node] = label

	switch node.Type {
	case model.Service:
		node.Config.NodeName = label
		factory, err := nodes.RegistrySingleton.FactoryFor(node.Config.Kind, &node.Config)
		if err != nil {
			return fmt.Errorf("failed to create node %q (%s): %w", label, node.Config.Kind, err)
		}
		res.factories[node] = factory
		return nil
	case model.Ensemble:
		spec, err := flow.ParseEnsembleSpec(node.Config.Spec)
		if err != nil {
			return err
		}
		spec.Name = label
		res.ensembles[node] = spec
	case model.ForEach:
		spec, err := flow.ParseForEachSpec(node.Config.Spec)
		if err != nil {
			return err
		}
		res.foreachs[node] = spec
	case model.Switch:
		for i := range node.Nodes {
			branch := &node.Nodes[i]
			if branch.When == "" {
				continue
			}
			program, err := expr.CompileCondition(branch.When)
			if err != nil {
				return fmt.Errorf("switch node %q: branch %q has an invalid when: %w", label, branchName(branch, i), err)
			}
			res.whens[branch] = program
		}
	}
	for i := range node.Nodes {
		if err := res.prepareNode(&node.Nodes[i]); err != nil {
			return err
		}
	}
	return nil
}

// branchName is how an ensemble names its branch i in logs, metrics and the
// failed-branches header: the node's name, or its index.
func branchName(node *model.Node, i int) string {
	if node.Name != "" {
		return node.Name
	}
	return strconv.Itoa(i)
}

// containsWebSocketNode reports whether node is, or contains, a WebSocket
// service node: its results are new events that do not carry the event ID,
// so an ensemble branch containing one is matched by arrival order.
func containsWebSocketNode(node *model.Node) bool {
	if node.Type == model.Service {
		return node.Config.Kind == "websocket"
	}
	for i := range node.Nodes {
		if containsWebSocketNode(&node.Nodes[i]) {
			return true
		}
	}
	return false
}

// warnArrivalOrder logs, once per run, every ensemble branch matched by
// arrival order in a flow that lives long: there a single lost reply puts the
// branch out of step for the rest of the flow (see flow.Ensemble). In HTTP
// request/reply mode every request has a flow of its own, which starts in
// step.
func (a *App) warnArrivalOrder(longLived bool) {
	if !longLived {
		return
	}
	a.prepMu.Lock()
	res := a.shared
	a.prepMu.Unlock()
	if res == nil {
		return
	}
	var walk func(node *model.Node)
	walk = func(node *model.Node) {
		if node.Type == model.Ensemble {
			for i := range node.Nodes {
				branch := &node.Nodes[i]
				if containsWebSocketNode(branch) {
					slog.Warn("An ensemble branch contains a WebSocket node, so its results are joined by arrival order: "+
						"in this long-lived flow, a reply the service never sends puts the branch one event out of step for the rest of the flow "+
						"(watch servicegraph_ensemble_unanswered_total)",
						slog.String("ensemble", res.labels[node]), slog.String("branch", branchName(branch, i)))
				}
			}
		}
		for i := range node.Nodes {
			walk(&node.Nodes[i])
		}
	}
	walk(a.graph.Flow)
}

// abortShared aborts the node factories that support it (see nodes.Aborter):
// connections still being made or re-made give up.
func (a *App) abortShared() {
	a.prepMu.Lock()
	defer a.prepMu.Unlock()
	if a.shared == nil {
		return
	}
	for _, factory := range a.shared.factories {
		if aborter, ok := factory.(nodes.Aborter); ok {
			aborter.Abort()
		}
	}
}

// releaseShared closes the node factories. It is called when the run ends,
// after every flow has finished (or the stop budget has run out).
func (a *App) releaseShared() {
	a.prepMu.Lock()
	defer a.prepMu.Unlock()
	if a.shared != nil {
		a.shared.close()
		a.shared = nil
	}
	a.released = true
}

// close closes the node factories.
func (res *sharedResources) close() {
	for node, factory := range res.factories {
		if err := factory.Close(); err != nil {
			slog.Warn("Error releasing node resources", slog.String("node", node.Label()), slog.Any("error", err))
		}
	}
}

// instance is one node of a flow being built: the flow of a service node, or
// the instances of the children of a composite node.
type instance struct {
	node     *model.Node
	label    string
	spec     *flow.EnsembleSpec // ensembles only
	foreach  *flow.ForEachSpec  // foreach nodes only
	when     *expr.Program      // switch branches with a "when" only
	flow     streams.Flow
	children []*instance
}

// instantiate creates the flows of all the service nodes under node. This is
// the only step of building a flow that can fail (a node may need a resource
// of its own, such as a WebSocket session); the flows created so far are
// recorded in created so the caller can release them.
func (a *App) instantiate(ctx context.Context, res *sharedResources, node *model.Node, created *[]streams.Flow) (*instance, error) {
	inst := &instance{node: node, label: res.labels[node], spec: res.ensembles[node], foreach: res.foreachs[node], when: res.whens[node]}
	if node.Type == model.Service {
		factory, ok := res.factories[node]
		if !ok {
			return nil, fmt.Errorf("node %q (%s) was not prepared", node.Label(), node.Config.Kind)
		}
		f, err := factory.NewFlow(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to create node %q (%s): %w", node.Label(), node.Config.Kind, err)
		}
		inst.flow = f
		*created = append(*created, f)
		return inst, nil
	}
	if !validNodeTypes[node.Type] {
		return nil, fmt.Errorf("unsupported node type: %s", node.Type)
	}
	for i := range node.Nodes {
		child, err := a.instantiate(ctx, res, &node.Nodes[i], created)
		if err != nil {
			return nil, err
		}
		inst.children = append(inst.children, child)
	}
	return inst, nil
}

// release stops flows that were created but will not be wired into a flow.
func release(flows []streams.Flow) {
	for _, f := range flows {
		close(f.In())
		go func(out <-chan any) {
			for range out {
			}
		}(f.Out())
	}
}

// Observer is told of every event that enters and that leaves a node of a
// flow (see App.Observe): node is the node, label how logs name it, leaving
// says which side of the node the event was seen on. It is called from the
// goroutines of the flow, several at once for the branches of an ensemble
// and the elements of a foreach, and must not hold them up.
type Observer func(node *model.Node, label string, leaving bool, event any)

// Observe makes the flows the application builds from now on report the
// events of their nodes to o. It is how a dry run (package dryrun) follows
// an event through a graph; an application that serves traffic has none.
func (a *App) Observe(o Observer) {
	a.observer = o
}

// Release closes what the flows built with GenerateFlow share (connection
// pools, gRPC connections), for a caller that builds flows without running
// the application. RunWithContext does it itself when the run ends.
func (a *App) Release() {
	a.releaseShared()
}

// wire connects the instantiated nodes to outlet according to the structure
// of the graph and returns the end of the resulting flow. It cannot fail.
// With an observer, every node is wired between two taps that report what
// enters and what leaves it.
func (a *App) wire(outlet streams.Source, inst *instance) streams.Flow {
	observe := a.observer
	if observe == nil {
		return a.wireNode(outlet, inst)
	}
	tap := func(leaving bool) streams.Flow {
		return flow.NewMap(func(e any) any {
			observe(inst.node, inst.label, leaving, e)
			return e
		}, 1)
	}
	return a.wireNode(outlet.Via(tap(false)), inst).Via(tap(true))
}

func (a *App) wireNode(outlet streams.Source, inst *instance) streams.Flow {
	node := inst.node
	if node.Queue != nil {
		outlet = outlet.Via(a.newQueue(node, inst.label))
	}
	switch node.Type {
	case model.Service:
		return outlet.Via(inst.flow)

	case model.Sequence:
		var f streams.Flow
		for _, child := range inst.children {
			if f == nil {
				f = a.wire(outlet, child)
			} else {
				f = a.wire(f, child)
			}
		}
		return f

	case model.ForEach:
		// The children are the body, run in sequence on every element; the
		// foreach gathers their results into one event per incoming event.
		each := flow.NewForEach(outlet, inst.foreach, inst.label)
		body := each.Body()
		for _, child := range inst.children {
			body = a.wire(body, child)
		}
		return each.Join(body)

	case model.Ensemble:
		spec := inst.spec
		names := make([]string, len(inst.children))
		for i, child := range inst.children {
			names[i] = child.node.Name
		}
		// The ensemble joins branch results by event ID, so branches may
		// reorder or delay their outputs without mixing up events.
		ensemble := flow.NewEnsemble(outlet, len(inst.children), spec.MergeFunction(), spec, names)
		ensembleLabel := inst.label
		ensemble.OnUnanswered(func(branch string) { metrics.EnsembleUnanswered(ensembleLabel, branch) })
		for i, child := range inst.children {
			if containsWebSocketNode(child.node) {
				ensemble.MarkArrivalOrder(i)
			}
		}
		branches := make([]streams.Flow, len(inst.children))
		for i, child := range inst.children {
			branches[i] = a.wire(ensemble.Branch(i), child)
		}
		return ensemble.Join(branches...)

	default: // model.Switch
		// A branch without a condition is the default branch: it receives the
		// events that match no condition.
		// A branch has a JSONPath condition or a "when" expression.
		n := len(inst.children)
		conditions := make([]jp.Expr, n)
		whens := make([]*expr.Program, n)
		defaultBranch := -1
		for i := range node.Nodes {
			switch {
			case inst.children[i].when != nil:
				whens[i] = inst.children[i].when
			case node.Nodes[i].Condition == "":
				defaultBranch = i
			default:
				conditions[i] = node.Nodes[i].ConditionExpression()
			}
		}
		switchName := inst.label
		// Flow n is a bypass around the branches, for events no branch should
		// process: error events from upstream and events that match nothing.
		routed := flow.Route(outlet, n+1, func(in any) (int, any) {
			if streams.IsError(in) {
				return n, in
			}
			// The variables of the "when" expressions are built at most
			// once per event, so the body is decoded once whatever the
			// number of branches.
			var vars map[string]any
			for i, condition := range conditions {
				if when := whens[i]; when != nil {
					ev, isEvent := in.(streams.Event)
					if !isEvent {
						continue
					}
					if vars == nil {
						vars = expr.EventVars(ev)
					}
					matches, err := when.EvalBool(ev.GetContext(), vars)
					if err != nil {
						// An expression that cannot be evaluated is not a
						// "no": the event is reported instead of being
						// routed somewhere by mistake.
						failure := fmt.Errorf("switch %q: branch %q: when: %w", switchName, branchName(&node.Nodes[i], i), err)
						return n, streams.NewErrorEventFrom(ev, failure, expr.Status(err))
					}
					if matches {
						return i, in
					}
					continue
				}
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
		for i, child := range inst.children {
			outputs[i] = a.wire(routed[i], child)
		}
		outputs[n] = routed[n]
		return flow.Merge(outputs...)
	}
}

// dropLog accumulates the events a node's queue dropped since the last log
// line about it.
type dropLog struct {
	count uint64
	last  time.Time
}

// dropLogInterval is the minimum time between two log lines about the events
// dropped by one queue.
const dropLogInterval = 10 * time.Second

// newQueue creates the bounded queue configured in front of node.
func (a *App) newQueue(node *model.Node, label string) *flow.Buffer {
	policy, _ := flow.ParseOverflowPolicy(node.Queue.Overflow) // validated at start-up
	m := metrics.ForQueue(label)
	return flow.NewBuffer(node.Queue.Size, policy, m.SetDepth, func(any) {
		m.Dropped()
		a.noteDrop(label, policy)
	})
}

// noteDrop logs dropped events without flooding the log: dropping is the
// normal behaviour of a queue that protects a slow node, so it is summarised
// at most every dropLogInterval per queue. The exact count is in the
// servicegraph_queue_dropped_total metric.
func (a *App) noteDrop(label string, policy flow.OverflowPolicy) {
	a.dropMu.Lock()
	defer a.dropMu.Unlock()
	entry := a.drops[label]
	if entry == nil {
		entry = &dropLog{}
		a.drops[label] = entry
	}
	entry.count++
	if time.Since(entry.last) < dropLogInterval {
		return
	}
	slog.Warn("Queue is full: events dropped",
		slog.String("node", label),
		slog.String("overflow", string(policy)),
		slog.Uint64("dropped_since_last_report", entry.count))
	entry.count = 0
	entry.last = time.Now()
}

// GenerateFlow implements sources.FlowFactory. It builds a flow that runs the
// events of source through the graph into sink and starts it. Flows are cheap:
// the connections of the nodes belong to the node factories and are shared by
// all the flows of the application.
func (a *App) GenerateFlow(ctx context.Context, source streams.Source, sink streams.Sink) (<-chan struct{}, error) {
	res, err := a.prepare(false)
	if err != nil {
		return nil, err
	}

	// Create every node's flow before wiring anything, so a failure leaves
	// nothing half-connected.
	var created []streams.Flow
	inst, err := a.instantiate(ctx, res, a.graph.Flow, &created)
	if err != nil {
		release(created)
		return nil, fmt.Errorf("failed to build processing flow: %w", err)
	}

	// Every event entering the flow is counted and admitted: it gets its ID
	// and a snapshot of the original request (see streams.Admit) before any
	// node sees it.
	counted := source.Via(flow.NewMap(func(e any) any {
		metricEventsIn.Add(1)
		metrics.EventsIn.Inc()
		return streams.Admit(e)
	}, 1))
	f := a.wire(counted, inst)

	done := make(chan struct{})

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
		go func() {
			defer close(done)
			f.Via(tap).To(sink)
		}()
		return done, nil
	}

	// Otherwise insert a graph-level ErrorFilter so that error events (status
	// >= 400) are diverted to the dedicated error sink instead of reaching the
	// output sink.
	//
	// This is also where an event leaves the flow: the span that the source
	// opened for it, if any, ends here (sources that reply to their caller
	// manage their spans themselves).
	ef := flow.NewErrorFilter(1)
	errorsReported := make(chan struct{})
	go func() {
		defer close(errorsReported)
		for e := range ef.ErrOut() {
			endSpan(e)
			a.reportError(e)
		}
	}()
	leaving := flow.NewMap(func(e any) any {
		endSpan(e)
		return e
	}, 1)
	go func() {
		defer close(done)
		f.Via(ef).Via(leaving).To(sink)
		<-errorsReported
	}()
	return done, nil
}

// endSpan ends the span carried by an event's context, if there is one.
func endSpan(element any) {
	if ev, ok := element.(streams.Event); ok && ev != nil {
		util.EndSpan(ev.GetContext())
	}
}

// stopRemaining returns what is left of the stop budget, with a small floor
// so that a last flush is still attempted.
func stopRemaining(runCtx context.Context) time.Duration {
	return max(sources.DrainRemaining(runCtx), 100*time.Millisecond)
}

// healthPort returns the port of the health server from the HEALTH_PORT
// environment variable (default 8090), or "" when it is disabled (HEALTH_PORT
// set to 0 or "disabled", which is needed when several App instances run in
// one process, as in tests).
func healthPort() string {
	port := os.Getenv("HEALTH_PORT")
	if port == "" {
		port = "8090"
	}
	if port == "0" || port == "disabled" {
		return ""
	}
	return port
}

// shutdownTimeout returns how long a stopping application waits for the
// events in flight, from the SHUTDOWN_TIMEOUT environment variable (seconds;
// default sources.DefaultDrainTimeout).
func shutdownTimeout() time.Duration {
	if value := os.Getenv("SHUTDOWN_TIMEOUT"); value != "" {
		if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
			return time.Duration(seconds) * time.Second
		}
		slog.Warn("Ignoring invalid SHUTDOWN_TIMEOUT; it must be a positive number of seconds", slog.String("value", value))
	}
	return sources.DefaultDrainTimeout
}

// Ready reports whether the application can currently process input: it is
// running (not starting, stopping or stopped) and its source is ready.
func (a *App) Ready() bool {
	if a.state.Load() != stateRunning || a.stopping() {
		return false
	}
	a.srcMu.RLock()
	source := a.source
	a.srcMu.RUnlock()
	if reporter, ok := source.(sources.ReadinessReporter); ok {
		return reporter.Ready()
	}
	return source != nil
}

// HealthHandler returns the handler of the health server:
//
//	GET /health      liveness: 200 while the process is up
//	GET /ready       readiness: 200 while the application can process input,
//	                 503 while it is starting, stopping, or its source is not
//	                 ready (listener not bound, stream not connected)
//	GET /metrics     Prometheus metrics
//	GET /debug/vars  expvar counters
func (a *App) HealthHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"status":"ok"}`)
	})
	mux.HandleFunc("/ready", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if a.Ready() {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"status":"ready"}`)
			return
		}
		status := "not ready"
		switch {
		case a.stopping(), a.state.Load() == stateStopping, a.state.Load() == stateStopped:
			status = "stopping"
		case a.state.Load() == stateStarting:
			status = "starting"
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintf(w, `{"status":%q}`, status)
	})
	mux.Handle("/metrics", metrics.Handler())
	// Expose process and servicegraph counters at /debug/vars.
	mux.Handle("/debug/vars", expvar.Handler())
	return mux
}

// startHealthServer starts the health server and returns a function that
// shuts it down. A port that cannot be bound is logged, not fatal.
func (a *App) startHealthServer() (stop func()) {
	port := healthPort()
	if port == "" {
		return func() {}
	}
	ln, err := net.Listen("tcp", ":"+port)
	if err != nil {
		slog.Error("Health server could not start", slog.String("port", port), slog.Any("error", err))
		return func() {}
	}
	srv := &http.Server{Handler: a.HealthHandler()}
	slog.Info("health server listening on :" + port)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("Health server error", slog.Any("error", err))
		}
	}()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
}

func (a *App) Run() error {
	return a.RunWithContext(context.Background())
}

// RunWithContext runs the application until its source stops.
//
// Cancelling ctx (the caller typically ties it to SIGINT/SIGTERM) stops the
// application gracefully: the source stops accepting input, the events it
// already accepted are processed and delivered to the sinks (for at most the
// shutdown timeout), the error sink is flushed and the node connections are
// closed. The source may also stop on its own - its stream ended, or it gave
// up reconnecting - in which case its error, if any, is returned.
func (a *App) RunWithContext(ctx context.Context) error {
	a.state.Store(stateStarting)
	a.stopRequested.Store(false)
	done := ctx.Done()
	a.runDone.Store(&done)
	defer a.state.Store(stateStopped)

	// SHUTDOWN_TIMEOUT bounds the whole stop. Its clock starts when the stop
	// is requested (see the watcher below), and every phase - the source's
	// shutdown and drain, the error sink, tracing - uses what remains.
	runCtx := sources.WithDrainTimeout(ctx, shutdownTimeout())

	stopHealth := a.startHealthServer()
	defer stopHealth()

	// Tracing is set up once, for every source, node and sink, and flushed
	// when the application stops.
	if util.IsOTelTracingEnabled() {
		shutdownTracing, err := util.SetupOTelSDK(ctx)
		if err != nil {
			return fmt.Errorf("failed to set up OpenTelemetry: %w", err)
		}
		slog.Info("OpenTelemetry tracing enabled")
		defer func() {
			flushCtx, cancel := context.WithTimeout(context.Background(), min(5*time.Second, stopRemaining(runCtx)))
			defer cancel()
			if err := shutdownTracing(flushCtx); err != nil {
				slog.Warn("Error shutting down OpenTelemetry", slog.Any("error", err))
			}
		}()
	}

	// Build what the flows share. A node that cannot be configured is
	// reported here, before anything is started.
	if _, err := a.prepare(true); err != nil {
		return err
	}
	defer a.releaseShared()

	// Resolve (or create) the error sink.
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

	converter, err := sources.RegistrySingleton.GetConverter(a.graph.Input.Kind)
	if err != nil {
		return fmt.Errorf("failed to get source converter for kind %s: %w", a.graph.Input.Kind, err)
	}
	source, err := converter.Convert(*a.graph.Input)
	if err != nil {
		return err
	}

	sink, async, err := a.outputSink()
	if err != nil {
		return err
	}
	a.warnArrivalOrder(async || a.graph.Input.Kind != "http")

	// Forward error events from the fan-in channel to the error sink. It is
	// closed, and the error sink flushed, once the source has stopped and its
	// flows have drained.
	errPath := a.openErrors()
	var errFlushed sync.WaitGroup
	errFlushed.Add(1)
	go func() {
		defer errFlushed.Done()
		for e := range errPath.ch {
			errSink.In() <- e
			errPath.handed.Add(1)
			errPath.progress.Store(time.Now().UnixNano())
		}
		close(errSink.In())
		errSink.AwaitCompletion()
	}()
	defer func() {
		a.closeErrors(errPath)
		// Bounded by what remains of the stop budget: an error sink that
		// cannot deliver must not hold the process past its grace period.
		flushed := make(chan struct{})
		go func() {
			errFlushed.Wait()
			close(flushed)
		}()
		select {
		case <-flushed:
		case <-time.After(stopRemaining(runCtx)):
			slog.Warn("The error sink did not finish in time; error events still being delivered are lost")
			abortSink(errSink)
		}
		if lost := errPath.lost(); lost > 0 {
			slog.Warn("Error events were counted but not delivered to the error sink",
				slog.Int64("events", lost))
		}
	}()

	a.srcMu.Lock()
	a.source = source
	a.srcMu.Unlock()

	// Readiness follows the context: once it is cancelled the application is
	// stopping and must not be sent more work.
	running := make(chan struct{})
	defer close(running)
	go func() {
		select {
		case <-ctx.Done():
			// Start the stop budget's clock now, and stop reporting ready
			// even if the run has not reached the running state yet.
			deadline := sources.DrainDeadline(runCtx)
			a.stopRequested.Store(true)
			a.state.CompareAndSwap(stateRunning, stateStopping)
			// Error reports waiting for a stalled error sink are given up,
			// so that the flows can drain.
			go watchErrorSink(runCtx, errPath, running)
			// When the stop budget is spent, whatever is still trying to
			// deliver or to connect gives up, whether or not the source
			// has returned: a source may be waiting for its sink, or for a
			// node making its first connection.
			select {
			case <-time.After(time.Until(deadline)):
				slog.Warn("The stop budget is spent; aborting the sinks and node connections still in progress")
				if sink != nil {
					abortSink(sink)
				}
				abortSink(errSink)
				a.abortShared()
			case <-running:
			}
		case <-running:
		}
	}()

	if testHookBeforeRunning != nil {
		testHookBeforeRunning()
	}
	a.state.Store(stateRunning)
	if async {
		err := source.StartAsync(runCtx, a, sink)
		// The source has drained its flows, or the stop budget is spent:
		// what the output sinks are still trying to deliver is given up.
		abortSink(sink)
		return err
	}
	// Request/reply mode: results go back to whoever sent the request.
	return source.Start(runCtx, a)
}

// testHookBeforeRunning, when set by a test, runs just before the run is
// marked as running, so that a test can make a stop arrive first.
var testHookBeforeRunning func()

// outputSink creates the sink the flow writes to. async is false when the
// graph declares no output, i.e. the source works in request/reply mode. The
// outputs list takes precedence over the legacy single output.
func (a *App) outputSink() (sink streams.Sink, async bool, err error) {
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
				return nil, false, fmt.Errorf("failed to get outputs sink converter for kind %s: %w", entry.Kind, err)
			}
			s, err := outConverter.Convert(entry.OutputSpec)
			if err != nil {
				return nil, false, fmt.Errorf("failed to create outputs sink %s: %w", entry.Kind, err)
			}
			activeSinks = append(activeSinks, s)
		}
		return newMultiSink(activeSinks), true, nil
	}
	if a.graph.Output != nil {
		outConverter, err := sinks.RegistrySingleton.GetConverter(a.graph.Output.Kind)
		if err != nil {
			return nil, false, fmt.Errorf("failed to get output sink converter for kind %s: %w", a.graph.Output.Kind, err)
		}
		sink, err := outConverter.Convert(*a.graph.Output)
		if err != nil {
			return nil, false, err
		}
		return sink, true, nil
	}
	return nil, false, nil
}
