// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package sources

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
)

// FlowFactory builds processing flows for a source.
type FlowFactory interface {
	// GenerateFlow builds a flow that reads events from source, runs them
	// through the graph and writes the results to sink, and starts it.
	//
	// It returns as soon as the flow is running. The returned channel is
	// closed when the flow has finished: source was closed, every event in
	// flight was processed and sink completed. Closing the source and waiting
	// for this channel is how a flow is drained.
	//
	// An error means the flow could not be built (for example a node could
	// not connect to its service); nothing is left running in that case.
	//
	// ctx bounds building the flow, not running it: a node that opens a
	// session of its own (a WebSocket node) stops trying to connect when ctx
	// ends - the request it is built for has timed out, or the application
	// is stopping. The flow itself runs until source is closed.
	GenerateFlow(ctx context.Context, source streams.Source, sink streams.Sink) (<-chan struct{}, error)
}

// Source is an entry point of the graph.
//
// Start and StartAsync run the source and block until it stops. A source
// stops for one of two reasons:
//
//   - ctx is cancelled. This is a graceful stop: the source stops accepting
//     input, lets the events it already accepted run to completion (bounded
//     by DrainTimeout) and returns nil.
//   - the source ends on its own: its stream finished (nil), it gave up
//     reconnecting, or it could not start (an error).
//
// Sources do not install signal handlers: turning a signal into the
// cancellation of ctx is the caller's job.
type Source interface {
	// Start runs the source in request/reply mode: results are returned to
	// whoever sent the request.
	Start(ctx context.Context, generator FlowFactory) error
	// StartAsync runs the source in asynchronous mode: results go to sink.
	StartAsync(ctx context.Context, generator FlowFactory, sink streams.Sink) error
}

// ReadinessReporter is an optional capability of a Source: Ready reports
// whether the source is currently able to receive input (its listener is
// bound, or it is connected to its stream).
type ReadinessReporter interface {
	Ready() bool
}

// OutputRequirer is an optional capability of a source plugin (the value
// registered in the registry). A plugin returning true from RequiresOutput
// only supports StartAsync: it has no request/reply mode, so a graph using it
// must declare an output. Graph validation rejects such graphs up front.
type OutputRequirer interface {
	RequiresOutput() bool
}

// DefaultDrainTimeout is how long stopping may take when the context carries
// no other value.
const DefaultDrainTimeout = 10 * time.Second

type drainBudgetKey struct{}

// drainBudget is the time allowed for stopping as a whole. Its clock starts
// once, at the first call of DrainDeadline - which the application makes as
// soon as the stop is requested - and every phase of the stop (closing the
// listener, draining the flow, flushing sinks) uses what remains.
type drainBudget struct {
	timeout  time.Duration
	once     sync.Once
	deadline time.Time
}

// WithDrainTimeout returns a context that tells sources how long stopping
// may take in total.
func WithDrainTimeout(ctx context.Context, timeout time.Duration) context.Context {
	return context.WithValue(ctx, drainBudgetKey{}, &drainBudget{timeout: timeout})
}

// DrainTimeout returns the total time allowed for stopping, or
// DefaultDrainTimeout.
func DrainTimeout(ctx context.Context) time.Duration {
	if b, ok := ctx.Value(drainBudgetKey{}).(*drainBudget); ok && b.timeout > 0 {
		return b.timeout
	}
	return DefaultDrainTimeout
}

// DrainDeadline returns the time by which stopping must be complete. The
// first call fixes it (now plus the drain timeout); later calls return the
// same time. Without a budget in ctx every call returns now plus
// DefaultDrainTimeout.
func DrainDeadline(ctx context.Context) time.Time {
	b, ok := ctx.Value(drainBudgetKey{}).(*drainBudget)
	if !ok {
		return time.Now().Add(DefaultDrainTimeout)
	}
	b.once.Do(func() {
		timeout := b.timeout
		if timeout <= 0 {
			timeout = DefaultDrainTimeout
		}
		b.deadline = time.Now().Add(timeout)
	})
	return b.deadline
}

// DrainRemaining returns what is left of the time allowed for stopping
// (zero once it has run out).
func DrainRemaining(ctx context.Context) time.Duration {
	return max(time.Until(DrainDeadline(ctx)), 0)
}

// WaitDrained waits for a flow to finish after its source was closed, for at
// most timeout. It reports whether the flow finished in time and logs a
// warning when it did not: events still in flight are then lost.
func WaitDrained(done <-chan struct{}, timeout time.Duration, logger *slog.Logger) bool {
	if done == nil {
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		if logger == nil {
			logger = slog.Default()
		}
		logger.Warn("Flow did not drain in time; events still being processed are lost",
			slog.Duration("timeout", timeout))
		return false
	}
}

// abortGrace is how long a sink has to finish once it has been aborted.
const abortGrace = time.Second

// AwaitSink closes sink's input and waits for it to complete, for at most
// what remains of the stop budget. A sink that has not completed by then is
// aborted if it supports it (streams.Aborter) and given abortGrace more.
// It reports whether the sink completed.
func AwaitSink(ctx context.Context, sink streams.Sink, logger *slog.Logger) bool {
	if logger == nil {
		logger = slog.Default()
	}
	close(sink.In())
	done := make(chan struct{})
	go func() {
		sink.AwaitCompletion()
		close(done)
	}()
	timer := time.NewTimer(DrainRemaining(ctx))
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
	}
	logger.Warn("The output sink did not finish in time; aborting what it is still delivering")
	if aborter, ok := sink.(streams.Aborter); ok {
		aborter.Abort()
	}
	select {
	case <-done:
		return true
	case <-time.After(abortGrace):
		logger.Warn("The output sink did not finish after it was aborted")
		return false
	}
}
