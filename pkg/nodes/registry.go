// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package nodes

import (
	"context"
	"fmt"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/registry"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
)

type Registry struct {
	registry.Registry
}

// RegistrySingleton is a trigger global singleton
var RegistrySingleton = Registry{
	Registry: *registry.NewRegistry("services"),
}

type Converter interface {
	// Convert constructs a Flow from the node's configuration.
	// The pointer allows Convert to cache parsed config on the NodeConfig
	// so subsequent calls skip re-parsing (safe for concurrent use).
	Convert(spec *model.NodeConfig) (streams.Flow, error)
}

// Factory creates the flows of one service node of the graph.
//
// A factory is built once, when the application starts, and owns what all the
// flows of that node share: the parsed configuration and long-lived clients
// such as an HTTP connection pool or a gRPC connection. A flow, by contrast,
// is cheap: sources that work in request/reply mode create one per request or
// per connection, and all of them reuse the factory's resources.
type Factory interface {
	// NewFlow creates a running flow for the node. It fails only when the
	// flow needs a resource of its own that cannot be obtained, such as a
	// WebSocket session.
	//
	// ctx bounds creating the flow (for instance opening the flow's own
	// session), not running it.
	NewFlow(ctx context.Context) (streams.Flow, error)
	// Close releases the shared resources. It is called once, after every
	// flow of the node has finished.
	Close() error
}

// Aborter is an optional capability of a Factory. Abort ends at once what
// the factory's flows are still waiting for (a connection being made or
// re-made), and refuses new flows: it is called when the application's stop
// budget is spent. Close is still called afterwards.
type Aborter interface {
	Abort()
}

// FactoryProvider is implemented by node plugins that share resources between
// the flows of a node. Plugins that only implement Converter still work: each
// of their flows is then built independently (see FactoryFor).
type FactoryProvider interface {
	NewFactory(spec *model.NodeConfig) (Factory, error)
}

// FactoryFor returns the Factory for a node of the given kind.
func (r *Registry) FactoryFor(kind string, spec *model.NodeConfig) (Factory, error) {
	v, err := r.Registry.Get(kind)
	if err != nil {
		return nil, err
	}
	if provider, ok := v.(FactoryProvider); ok {
		return provider.NewFactory(spec)
	}
	converter, ok := v.(Converter)
	if !ok {
		return nil, fmt.Errorf("node %q does not implement Converter", kind)
	}
	// Fail at start-up, not at the first request, if the node cannot be
	// configured at all.
	if validator, ok := v.(Validator); ok {
		if err := validator.Validate(spec); err != nil {
			return nil, err
		}
	}
	return &converterFactory{converter: converter, spec: spec}, nil
}

// converterFactory adapts a plain Converter: every flow is built from scratch.
type converterFactory struct {
	converter Converter
	spec      *model.NodeConfig
}

func (f *converterFactory) NewFlow(ctx context.Context) (streams.Flow, error) {
	return f.converter.Convert(f.spec)
}
func (f *converterFactory) Close() error { return nil }

// EventDropper is an optional capability of a node plugin: DropsEvents
// reports whether a node with the given configuration may emit nothing for
// an event it receives (a media node that drops audio without speech). Such
// a node cannot be used where every event must be answered: in a graph that
// replies to its caller, and in the branch of an ensemble.
type EventDropper interface {
	DropsEvents(spec *model.NodeConfig) bool
}

type Validator interface {
	// Validate checks the node configuration for correctness without building
	// the full Flow.
	Validate(spec *model.NodeConfig) error
}

// processor is the union of capabilities every node plugin must implement.
type processor interface {
	Converter
	Validator
}

// Register stores a node plugin under the given kind. The plugin must
// implement both Converter and Validator; registering anything else panics.
func (r *Registry) Register(kind string, p interface{}) {
	if _, ok := p.(processor); !ok {
		panic(fmt.Sprintf("nodes.Registry: %q must implement both Converter and Validator", kind))
	}
	r.Registry.Register(kind, p)
}

// GetConverter returns the Converter for the given kind.
func (r *Registry) GetConverter(kind string) (Converter, error) {
	v, err := r.Registry.Get(kind)
	if err != nil {
		return nil, err
	}
	c, ok := v.(Converter)
	if !ok {
		return nil, fmt.Errorf("node %q does not implement Converter", kind)
	}
	return c, nil
}

// GetValidator returns the Validator for the given kind.
func (r *Registry) GetValidator(kind string) (Validator, error) {
	v, err := r.Registry.Get(kind)
	if err != nil {
		return nil, err
	}
	val, ok := v.(Validator)
	if !ok {
		return nil, fmt.Errorf("node %q does not implement Validator", kind)
	}
	return val, nil
}
