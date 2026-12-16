// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package media

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// kind is what a value flowing through the operations of a node is, as far
// as it is known when the graph is loaded. It lets a list of operations that
// cannot work (a crop after a conversion to a tensor) be refused at start-up.
type kind int

const (
	// unknownKind: the content of the event, whose type depends on the event.
	unknownKind kind = iota
	bytesKind
	// imageKind: one image.
	imageKind
	// imageListKind: a list of images (the result of a crop with boxes).
	imageListKind
	audioKind
	tensorKind
	// wavKind: a WAV file, which no operation takes: wav comes last.
	wavKind
)

func (k kind) String() string {
	switch k {
	case bytesKind:
		return "bytes"
	case imageKind:
		return "an image"
	case imageListKind:
		return "a list of images"
	case wavKind:
		return "WAV bytes"
	case audioKind:
		return "audio"
	case tensorKind:
		return "a tensor"
	}
	return "the content of the event"
}

// call is the processing of one event by a node.
type call struct {
	ctx  context.Context
	ev   streams.Event
	vars map[string]any
}

// variables returns the variables of the expressions of the node for this
// event. They are shared by all the expressions, so the body of the event is
// decoded once.
func (c *call) variables() map[string]any {
	if c.vars == nil {
		c.vars = expr.EventVars(c.ev)
	}
	return c.vars
}

// errDrop is returned by an operation that decides the event is not to be
// passed on (audio without speech): the node then emits nothing for it.
var errDrop = errors.New("the event is dropped")

// operation transforms the value flowing through a node.
type operation func(c *call, value streams.Part) (streams.Part, error)

// opSpec describes an operation of the catalog.
type opSpec struct {
	// accepts lists the kinds of value the operation can be given.
	accepts []kind
	// produces is the kind of value it produces.
	produces kind
	// producesFor, when set, gives the kind of value it produces from its
	// parameters, in place of produces.
	producesFor func(params map[string]any) kind
	// mapsLists says the operation works on each image of a list and then
	// produces a list: given imageListKind, it produces imageListKind.
	mapsLists bool
	// perEvent, when set, returns the parameter among params that is given
	// for the event (boxes from an expression over the event), or "". Such
	// a parameter cannot apply to each image of a list, whose coordinates
	// differ: the operation then does not take a list.
	perEvent func(params map[string]any) string
	// drops says the operation may drop events (see errDrop).
	drops bool
	// build creates the operation from its parameters.
	build func(params map[string]any) (operation, error)
}

// catalog holds the operations of the media node, by name.
var catalog = map[string]opSpec{}

// register adds an operation to the catalog.
func register(name string, spec opSpec) {
	catalog[name] = spec
}

// operationNames returns the names of the catalog, sorted.
func operationNames() []string {
	names := make([]string, 0, len(catalog))
	for name := range catalog {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// step is one operation of a node, built.
type step struct {
	name  string
	apply operation
	drops bool
}

// buildSteps builds the operations of a node from the "ops" list of its
// spec, and checks that each can follow the one before. An element of the
// list is the name of an operation without parameters ("decode") or a map
// with one key, the name, whose value holds the parameters.
func buildSteps(ops []any) ([]step, error) {
	if len(ops) == 0 {
		return nil, errors.New("media node requires at least one operation in ops")
	}
	steps := make([]step, 0, len(ops))
	current := unknownKind
	previous := ""
	for i, item := range ops {
		name, params, err := opEntry(item)
		if err != nil {
			return nil, fmt.Errorf("ops[%d]: %w", i, err)
		}
		spec, ok := catalog[name]
		if !ok {
			return nil, fmt.Errorf("ops[%d]: unknown operation %q (known: %s)", i, name, strings.Join(operationNames(), ", "))
		}
		accepted := false
		for _, k := range spec.accepts {
			if k == current {
				accepted = true
			}
		}
		if accepted && current == imageListKind && spec.perEvent != nil {
			if param := spec.perEvent(params); param != "" {
				return nil, fmt.Errorf("ops[%d]: %s with %s cannot follow %s, which produces %s: %s are given for the event, "+
					"not for each image (a foreach node processes the images of a list one by one)", i, name, param, previous, current, param)
			}
		}
		if !accepted {
			hint := ""
			if current == imageListKind {
				hint = " (a foreach node processes the images of a list one by one)"
			}
			return nil, fmt.Errorf("ops[%d]: %s cannot follow %s, which produces %s%s", i, name, previous, current, hint)
		}
		apply, err := spec.build(params)
		if err != nil {
			return nil, fmt.Errorf("ops[%d] (%s): %w", i, name, err)
		}
		steps = append(steps, step{name: name, apply: apply, drops: spec.drops})
		next := spec.produces
		if spec.producesFor != nil {
			next = spec.producesFor(params)
		}
		if spec.mapsLists && current == imageListKind {
			next = imageListKind
		}
		current, previous = next, name
	}
	return steps, nil
}

// opEntry reads one element of the "ops" list.
func opEntry(item any) (name string, params map[string]any, err error) {
	switch v := item.(type) {
	case string:
		return v, nil, nil
	case map[string]any:
		if len(v) != 1 {
			return "", nil, errors.New("an operation is a map with one key, its name")
		}
		for key, value := range v {
			name = key
			switch p := value.(type) {
			case nil:
			case map[string]any:
				params = p
			default:
				return "", nil, fmt.Errorf("the parameters of %s must be a map", key)
			}
		}
		return name, params, nil
	}
	return "", nil, errors.New("an operation is a name or a map with one key, its name")
}

// decode decodes (strictly: unknown parameters are refused) the parameters of
// an operation into a struct.
func decode(params map[string]any, into any) error {
	if params == nil {
		params = map[string]any{}
	}
	return util.Convert(params, into)
}

// dynamic is a parameter of an operation that is either a literal value or,
// when it is given as a string, a CEL expression evaluated for every event:
// the boxes to crop, say, which come from the detections in the body.
type dynamic struct {
	set     bool
	literal any
	program *expr.Program
}

// newDynamic reads a dynamic parameter.
func newDynamic(name string, value any) (dynamic, error) {
	switch v := value.(type) {
	case nil:
		return dynamic{}, nil
	case string:
		program, err := expr.Compile(v)
		if err != nil {
			return dynamic{}, fmt.Errorf("%s: %w", name, err)
		}
		return dynamic{set: true, program: program}, nil
	}
	return dynamic{set: true, literal: value}, nil
}

// value returns the value of the parameter for an event: nil, bool, a
// number, a string, []any or map[string]any.
func (d dynamic) value(c *call) (any, error) {
	if d.program == nil {
		return d.literal, nil
	}
	return d.program.Eval(c.ctx, c.variables())
}

// number converts a value of a decoded parameter or of an expression to a
// float64.
func number(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case uint64:
		return float64(v), true
	}
	return 0, false
}
