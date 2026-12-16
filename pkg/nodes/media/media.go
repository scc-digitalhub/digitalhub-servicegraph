// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// Package media implements the "media" node: a step of a graph that works
// on images and audio (crop, resize, blur, resample, conversion to a
// tensor, ...) without calling a service.
//
// A node applies an ordered list of operations from a catalog to a value:
// by default the content of the event. The operations are native code; what
// varies from event to event (the boxes to crop, which come from the
// detections in the body) is given as CEL expressions.
package media

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"go.opentelemetry.io/otel"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/metrics"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/flow"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// Kind is the node kind under which the media node is registered.
const Kind = "media"

// Configuration is the spec of a media node.
type Configuration struct {
	// Input is a CEL expression giving the value the operations work on: a
	// named part (parts.image), or an image inside a JSON body
	// (image(base64.decode(body.image_b64))). Omitted: the content of the
	// event.
	Input string `json:"input,omitempty"`
	// Ops is the list of operations, applied in order. An element is the
	// name of an operation, or a map with one key, the name, whose value
	// holds the parameters.
	Ops []any `json:"ops"`
	// OutputPart, when set, stores the result as the named part of that
	// name and leaves the content of the event as it is. Omitted: the result
	// becomes the content of the event.
	OutputPart string `json:"output_part,omitempty"`
	// NumInstances is the number of events processed in parallel (default
	// 1, which also keeps events in order).
	NumInstances int `json:"num_instances,omitempty"`

	input *expr.Program
	steps []step
}

// parseConfiguration is the single entry point turning a node spec into a
// Configuration: decode (strict), validate, apply defaults, build the
// operations and compile their expressions. Both Validate and Convert use it
// so they always agree.
func parseConfiguration(spec map[string]any) (*Configuration, error) {
	conf := &Configuration{}
	if err := util.Convert(spec, conf); err != nil {
		return nil, err
	}
	if conf.NumInstances < 0 {
		return nil, errors.New("media node requires a non-negative num_instances")
	}
	if conf.NumInstances == 0 {
		conf.NumInstances = 1
	}
	if conf.Input != "" {
		program, err := expr.Compile(conf.Input)
		if err != nil {
			return nil, fmt.Errorf("media node has invalid input: %w", err)
		}
		conf.input = program
	}
	steps, err := buildSteps(conf.Ops)
	if err != nil {
		return nil, fmt.Errorf("media node: %w", err)
	}
	conf.steps = steps
	return conf, nil
}

// drops reports whether an operation of the node may drop events.
func (conf *Configuration) drops() bool {
	for _, s := range conf.steps {
		if s.drops {
			return true
		}
	}
	return false
}

// processor applies the configuration of one node to events.
type processor struct {
	conf    *Configuration
	name    string
	metrics *metrics.Node
	logger  *slog.Logger
}

func newProcessor(conf *Configuration, name string, m *metrics.Node) *processor {
	if name == "" {
		name = Kind
	}
	return &processor{
		conf:    conf,
		name:    name,
		metrics: m,
		logger:  slog.Default().With(slog.Group("node", slog.String("type", Kind), slog.String("name", name))),
	}
}

// newFlow returns a running flow that processes the events it receives.
func (p *processor) newFlow() streams.Flow {
	return flow.NewFlatMap(func(element any) []any {
		// Error events go around the node, as they do around service nodes.
		if streams.IsError(element) {
			return []any{element}
		}
		result := p.process(streams.NewEventFrom(streams.ExtractContext(element), element))
		if result == nil {
			return nil
		}
		return []any{result}
	}, p.conf.NumInstances)
}

// process applies the operations to one event. It returns the resulting
// event, an error event when an operation fails (or panics), or nil when an
// operation dropped the event.
func (p *processor) process(msg streams.Event) (result streams.Event) {
	end := p.metrics.Begin()
	ctx := msg.GetContext()
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, span := otel.Tracer("servicegraph/node/media").Start(ctx, "Media Node")
	defer span.End()
	defer func() {
		if r := recover(); r != nil {
			p.logger.Error("Panic while processing an event", slog.Any("panic", r))
			result = streams.NewErrorEventFrom(msg, fmt.Errorf("node %q failed unexpectedly: %v", p.name, r),
				http.StatusInternalServerError)
		}
		end(result == nil || !streams.IsError(result))
	}()

	// An event whose deadline has passed is not worth the work.
	if err := ctx.Err(); err != nil {
		return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: %w", p.name, err), expr.Status(err))
	}
	c := &call{ctx: ctx, ev: msg}
	value, err := p.input(c)
	if err != nil {
		return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: input: %w", p.name, err), status(err))
	}
	// lastAudio is the last audio the operations went through: the result
	// derives from it, also when it is no longer audio (WAV bytes, a tensor).
	lastAudio, _ := value.(*payload.Audio)
	for i, s := range p.conf.steps {
		value, err = s.apply(c, value)
		if errors.Is(err, errDrop) {
			return nil
		}
		if err != nil {
			return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: ops[%d] (%s): %w", p.name, i, s.name, err), status(err))
		}
		if audio, ok := value.(*payload.Audio); ok {
			lastAudio = audio
		}
	}
	return p.output(msg, value, lastAudio)
}

// status is the status of the error event for a failed operation: that of a
// failed expression (see expr.Status), and otherwise 422: the event does not
// hold what the operations of the node need.
func status(err error) int {
	var exprErr *expr.Error
	if errors.As(err, &exprErr) {
		return expr.Status(err)
	}
	return http.StatusUnprocessableEntity
}

// input returns the value the operations start from.
func (p *processor) input(c *call) (streams.Part, error) {
	if p.conf.input != nil {
		result, err := p.conf.input.EvalResult(c.ctx, c.variables())
		if err != nil {
			return nil, err
		}
		if result.Part != nil {
			return result.Part, nil
		}
		return payload.NewRaw(result.Body, result.ContentType), nil
	}
	// An image first: a main part that holds bytes of an image content
	// type is one too.
	if img := payload.ImageOf(c.ev); img != nil {
		return img, nil
	}
	if main := streams.MainPart(c.ev); main != nil {
		return main, nil
	}
	return payload.NewRaw(c.ev.GetBody(), c.ev.GetContentType()), nil
}

// output builds the resulting event: the result as a named part next to the
// unchanged content of msg, or as the new content.
func (p *processor) output(msg streams.Event, value streams.Part, lastAudio *payload.Audio) streams.Event {
	headers := msg.GetHeaders()
	if headers == nil {
		headers = map[string]string{}
	}
	// The result continues the processing of msg: same ID and origin.
	builder := streams.Derive(msg)
	if p.conf.OutputPart != "" {
		builder.AddPart(p.conf.OutputPart, value)
		if main := streams.MainPart(msg); main != nil {
			builder.WithMainPart(main)
		} else {
			builder.WithBody(msg.GetBody())
		}
	} else {
		builder.WithMainPart(value)
		util.SetHeader(headers, "Content-Type", value.ContentType())
		// Audio says what it is in headers too (see the RTSP source): they
		// follow the audio when its format changes, and describe the last
		// audio the result derives from when it is no longer audio (WAV
		// bytes, a tensor).
		if lastAudio != nil {
			setAudioHeaders(headers, lastAudio)
		}
	}
	built, err := builder.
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

// factory creates the flows of one media node; they share its compiled
// configuration.
type factory struct {
	processor *processor
}

func (f *factory) NewFlow(context.Context) (streams.Flow, error) {
	return f.processor.newFlow(), nil
}

func (f *factory) Close() error { return nil }

func init() {
	nodes.RegistrySingleton.Register(Kind, &Processor{})
}

// Processor is the node plugin of the media node.
type Processor struct {
	nodes.Converter
	nodes.Validator
}

func (p *Processor) Convert(spec *model.NodeConfig) (streams.Flow, error) {
	conf, err := parseConfiguration(spec.Spec)
	if err != nil {
		return nil, err
	}
	return newProcessor(conf, spec.NodeName, nil).newFlow(), nil
}

// NewFactory implements nodes.FactoryProvider: the operations of the node
// are built, and their expressions compiled, once, at start-up.
func (p *Processor) NewFactory(spec *model.NodeConfig) (nodes.Factory, error) {
	conf, err := parseConfiguration(spec.Spec)
	if err != nil {
		return nil, err
	}
	name := spec.NodeName
	if name == "" {
		name = Kind
	}
	return &factory{processor: newProcessor(conf, name, metrics.ForNode(name, Kind))}, nil
}

func (p *Processor) Validate(spec *model.NodeConfig) error {
	_, err := parseConfiguration(spec.Spec)
	return err
}

// DropsEvents implements nodes.EventDropper: a node with an operation that
// may drop events (vad) does not answer every event it receives.
func (p *Processor) DropsEvents(spec *model.NodeConfig) bool {
	conf, err := parseConfiguration(spec.Spec)
	return err == nil && conf.drops()
}

// Sample formats of the X-Audio-Sample-Format header.
const (
	SampleFormatInt   = "int"
	SampleFormatFloat = "float"
)

// setAudioHeaders sets the headers that describe audio: its sample rate, the
// size of its samples, whether they are integers or floats, and its number of
// channels.
func setAudioHeaders(headers map[string]string, audio *payload.Audio) {
	format := SampleFormatInt
	if audio.IsFloat() {
		format = SampleFormatFloat
	}
	util.SetHeader(headers, "X-Audio-Sample-Rate", strconv.Itoa(audio.SampleRate()))
	util.SetHeader(headers, "X-Audio-Bit-Depth", strconv.Itoa(audio.BitDepth()))
	util.SetHeader(headers, "X-Audio-Sample-Format", format)
	util.SetHeader(headers, "X-Audio-Channels", strconv.Itoa(audio.Channels()))
}
