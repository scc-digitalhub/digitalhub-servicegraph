// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package base

import (
	"fmt"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// StdoutSink represents a simple outbound connector that writes
// streaming data to standard output.
type StdoutSink struct {
	in   chan any
	done chan struct{}
}

var _ streams.Sink = (*StdoutSink)(nil)

// NewStdoutSink returns a new StdoutSink connector.
func NewStdoutSink() *StdoutSink {
	stdoutSink := &StdoutSink{
		in:   make(chan any),
		done: make(chan struct{}),
	}

	// asynchronously process stream data
	go stdoutSink.process()

	return stdoutSink
}

func (stdout *StdoutSink) process() {
	defer close(stdout.done)
	for elem := range stdout.in {
		switch v := elem.(type) {
		case error:
			fmt.Printf("Error: %v\n", v)
		case streams.Event:
			fmt.Printf("Event Status: %v\n", v.GetStatus())
			fmt.Printf("Event Body: %s\n", string(v.GetBody()))
			util.FinalizeOTelSpans(v.GetContext())
		case string:
			fmt.Println(v)
		case []byte:
			fmt.Println(string(v))
		default:
			fmt.Println(v)
		}
	}
}

// In returns the input channel of the StdoutSink connector.
func (stdout *StdoutSink) In() chan<- any {
	return stdout.in
}

// AwaitCompletion blocks until the StdoutSink has processed all received data.
func (stdout *StdoutSink) AwaitCompletion() {
	<-stdout.done
}

func init() {
	sinks.RegistrySingleton.Register("stdout", &StdOutConverter{})
}

type StdOutConverter struct {
	sinks.Converter
	sinks.Validator
}

func (c *StdOutConverter) Convert(input model.OutputSpec) (streams.Sink, error) {
	src := NewStdoutSink()
	return src, nil
}

// Validate refuses any setting: the sink has none, and a setting that does
// not exist is an error for every kind.
func (c *StdOutConverter) Validate(spec model.OutputSpec) error {
	return util.Convert(spec.Spec, &struct{}{})
}
