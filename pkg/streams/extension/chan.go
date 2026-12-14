// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package extension

import (
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/flow"
)

// ChanSource represents an inbound connector that creates a stream of
// elements from a channel.
type ChanSource struct {
	in chan any
}

var _ streams.Source = (*ChanSource)(nil)

// NewChanSource returns a new ChanSource connector.
func NewChanSource(in chan any) *ChanSource {
	return &ChanSource{in}
}

// Via asynchronously streams data to the given Flow and returns it.
func (cs *ChanSource) Via(operator streams.Flow) streams.Flow {
	flow.DoStream(cs, operator)
	return operator
}

// Out returns the output channel of the ChanSource connector.
func (cs *ChanSource) Out() <-chan any {
	return cs.in
}

// ChanSink represents an outbound connector that writes streaming data
// to a channel.
type ChanSink struct {
	Out chan any
}

var _ streams.Sink = (*ChanSink)(nil)

// NewChanSink returns a new ChanSink connector.
func NewChanSink(out chan any) *ChanSink {
	return &ChanSink{out}
}

// In returns the input channel of the ChanSink connector.
func (ch *ChanSink) In() chan<- any {
	return ch.Out
}

// AwaitCompletion is a no-op for the ChanSink.
func (ch *ChanSink) AwaitCompletion() {
	// no-op
}

// ReplySink is a ChanSink used by request/reply sources. Unlike a plain
// ChanSink it also receives error events (see streams.ErrorReceiver), so the
// caller waiting on the channel is told about a failure.
type ReplySink struct {
	ChanSink
}

var (
	_ streams.Sink          = (*ReplySink)(nil)
	_ streams.ErrorReceiver = (*ReplySink)(nil)
)

// NewReplySink returns a new ReplySink writing to the given channel.
func NewReplySink(out chan any) *ReplySink {
	return &ReplySink{ChanSink{out}}
}

// ReceivesErrors implements streams.ErrorReceiver.
func (rs *ReplySink) ReceivesErrors() bool {
	return true
}
