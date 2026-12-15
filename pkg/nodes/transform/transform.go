// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// Package transform implements the "transform" node: a step of a graph that
// rewrites an event with CEL expressions and calls no service.
package transform

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/metrics"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/flow"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// Kind is the node kind under which the transform node is registered.
const Kind = "transform"

// Configuration is the spec of a transform node.
type Configuration struct {
	// Expr is the CEL expression that produces the body of the resulting
	// event from the incoming one (see expr.EventVars for its variables and
	// expr.Program.EvalBody for how its result becomes a body). When it is
	// omitted the body is passed on unchanged.
	Expr string `json:"expr,omitempty"`
	// Headers are CEL expressions, by header name, each producing the value
	// of a header of the resulting event. The other headers of the incoming
	// event are kept.
	Headers map[string]string `json:"headers,omitempty"`
	// NumInstances is the number of events transformed in parallel (default
	// 1, which also keeps events in order).
	NumInstances int `json:"num_instances,omitempty"`

	body    *expr.Program
	headers []header
}

// header is one compiled entry of Configuration.Headers.
type header struct {
	name    string
	program *expr.Program
}

// parseConfiguration is the single entry point turning a node spec into a
// Configuration: decode (strict), validate, apply defaults, compile the
// expressions. Both Validate and Convert use it so they always agree.
func parseConfiguration(spec map[string]any) (*Configuration, error) {
	conf := &Configuration{}
	if err := util.Convert(spec, conf); err != nil {
		return nil, err
	}
	if conf.Expr == "" && len(conf.Headers) == 0 {
		return nil, errors.New("transform node requires an expr or headers")
	}
	if conf.NumInstances < 0 {
		return nil, errors.New("transform node requires a non-negative num_instances")
	}
	if conf.NumInstances == 0 {
		conf.NumInstances = 1
	}
	if conf.Expr != "" {
		program, err := expr.Compile(conf.Expr)
		if err != nil {
			return nil, fmt.Errorf("transform node has invalid expr: %w", err)
		}
		conf.body = program
	}
	names := make([]string, 0, len(conf.Headers))
	for name := range conf.Headers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if name == "" {
			return nil, errors.New("transform node has a header without a name")
		}
		program, err := expr.Compile(conf.Headers[name])
		if err != nil {
			return nil, fmt.Errorf("transform node has an invalid expression for header %q: %w", name, err)
		}
		conf.headers = append(conf.headers, header{name: name, program: program})
	}
	return conf, nil
}

// transformer applies the configuration of one node to events.
type transformer struct {
	conf    *Configuration
	name    string
	metrics *metrics.Node
	logger  *slog.Logger
}

func newTransformer(conf *Configuration, name string, m *metrics.Node) *transformer {
	if name == "" {
		name = Kind
	}
	return &transformer{
		conf:    conf,
		name:    name,
		metrics: m,
		logger:  slog.Default().With(slog.Group("node", slog.String("type", Kind), slog.String("name", name))),
	}
}

// newFlow returns a running flow that transforms the events it receives.
func (t *transformer) newFlow() streams.Flow {
	return flow.NewMap(func(element any) any {
		// Error events go around the node, as they do around service nodes.
		if streams.IsError(element) {
			return element
		}
		return t.process(streams.NewEventFrom(streams.ExtractContext(element), element))
	}, t.conf.NumInstances)
}

// process transforms one event. It always returns an event: a failed
// expression, or an unexpected panic, becomes an error event for this event.
func (t *transformer) process(msg streams.Event) (result streams.Event) {
	end := t.metrics.Begin()
	defer func() {
		if r := recover(); r != nil {
			t.logger.Error("Panic while processing an event", slog.Any("panic", r))
			result = streams.NewErrorEventFrom(msg, fmt.Errorf("node %q failed unexpectedly: %v", t.name, r),
				http.StatusInternalServerError)
		}
		end(!streams.IsError(result))
	}()

	// All the expressions of the node see the incoming event, and share its
	// variables: the body is decoded once.
	vars := expr.EventVars(msg)
	ctx := msg.GetContext()

	body := msg.GetBody()
	headers := msg.GetHeaders()
	if headers == nil {
		headers = map[string]string{}
	}
	if t.conf.body != nil {
		var contentType string
		var err error
		body, contentType, err = t.conf.body.EvalBody(ctx, vars)
		if err != nil {
			return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: expr: %w", t.name, err), expr.Status(err))
		}
		// Bytes do not say what they are: the content type of the event is
		// kept for them.
		if contentType != "" {
			util.SetHeader(headers, "Content-Type", contentType)
		}
	}
	for _, h := range t.conf.headers {
		value, err := h.program.EvalString(ctx, vars)
		if err != nil {
			return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: header %q: %w", t.name, h.name, err), expr.Status(err))
		}
		util.SetHeader(headers, h.name, value)
	}

	// The result continues the processing of msg: same ID and origin.
	built, err := streams.Derive(msg).
		WithBody(body).
		WithURL(msg.GetURL()).
		WithMethod(msg.GetMethod()).
		WithHeaders(headers).
		WithFields(msg.GetFields()).
		WithStatus(msg.GetStatus()).
		Build()
	if err != nil {
		return streams.NewErrorEventFrom(msg, err, http.StatusInternalServerError)
	}
	return built
}

// factory creates the flows of one transform node; they share its compiled
// configuration.
type factory struct {
	transformer *transformer
}

func (f *factory) NewFlow(context.Context) (streams.Flow, error) {
	return f.transformer.newFlow(), nil
}

func (f *factory) Close() error { return nil }

func init() {
	nodes.RegistrySingleton.Register(Kind, &Processor{})
}

// Processor is the node plugin of the transform node.
type Processor struct {
	nodes.Converter
	nodes.Validator
}

func (p *Processor) Convert(spec *model.NodeConfig) (streams.Flow, error) {
	conf, err := parseConfiguration(spec.Spec)
	if err != nil {
		return nil, err
	}
	return newTransformer(conf, spec.NodeName, nil).newFlow(), nil
}

// NewFactory implements nodes.FactoryProvider: the node's expressions are
// compiled once, at start-up.
func (p *Processor) NewFactory(spec *model.NodeConfig) (nodes.Factory, error) {
	conf, err := parseConfiguration(spec.Spec)
	if err != nil {
		return nil, err
	}
	name := spec.NodeName
	if name == "" {
		name = Kind
	}
	return &factory{transformer: newTransformer(conf, name, metrics.ForNode(name, Kind))}, nil
}

func (p *Processor) Validate(spec *model.NodeConfig) error {
	_, err := parseConfiguration(spec.Spec)
	return err
}
