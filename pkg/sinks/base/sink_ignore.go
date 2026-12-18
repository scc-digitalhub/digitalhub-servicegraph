// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package base

import (
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// IgnoreSink represents a simple outbound connector that discards
// all elements of a stream.
type IgnoreSink struct {
	in chan any
}

var _ streams.Sink = (*IgnoreSink)(nil)

// NewIgnoreSink returns a new IgnoreSink connector.
func NewIgnoreSink() *IgnoreSink {
	ignoreSink := &IgnoreSink{
		in: make(chan any),
	}

	// asynchronously process stream data
	go ignoreSink.process()

	return ignoreSink
}

func (ignore *IgnoreSink) process() {
	for elem := range ignore.in {
		switch elem := elem.(type) {
		case streams.Event:
			util.FinalizeOTelSpans(elem.GetContext())
		}
	}
}

// In returns the input channel of the IgnoreSink connector.
func (ignore *IgnoreSink) In() chan<- any {
	return ignore.in
}

// AwaitCompletion is a no-op for the IgnoreSink.
func (ignore *IgnoreSink) AwaitCompletion() {
	// no-op
}

func init() {
	sinks.RegistrySingleton.Register("ignore", &IgnoreConverter{})
}

type IgnoreConverter struct {
	sinks.Converter
	sinks.Validator
}

func (c *IgnoreConverter) Convert(input model.OutputSpec) (streams.Sink, error) {
	src := NewIgnoreSink()
	return src, nil
}

// Validate refuses any setting: the sink has none, and a setting that does
// not exist is an error for every kind.
func (c *IgnoreConverter) Validate(spec model.OutputSpec) error {
	return util.Convert(spec.Spec, &struct{}{})
}
