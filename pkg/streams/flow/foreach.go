// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package flow

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// DefaultMaxItems is the default bound on the number of elements one event
// may be fanned out into.
const DefaultMaxItems = 1024

// ItemPart is the name of the part every sub-event of a foreach carries: a
// JSON object with the "index" of its element and the "count" of elements.
const ItemPart = "foreach"

// FailedItemsHeader is set on the result of a foreach running with the
// Partial policy when some elements failed; its value is the comma-separated
// list of their indexes. FailedItemHeader is set on the error a foreach
// reports for an element that failed; its value is the index of the element.
const (
	FailedItemsHeader = "X-Foreach-Failed-Items"
	FailedItemHeader  = "X-Foreach-Failed-Item"
)

// itemSeparator separates the ID of an event from the index of one of its
// elements in the ID of a sub-event.
const itemSeparator = '#'

// ForEachSpec is the configuration of a foreach node ("config.spec").
type ForEachSpec struct {
	// Items is the CEL expression that produces the list to fan out: a list
	// part (parts.crops) or a list of values (body.detections).
	Items string `json:"items"`
	// OnError is what happens when the processing of an element fails:
	// "fail_fast" (default) fails the event with that error; "partial" puts
	// null in the place of the failed elements, and fails the event only
	// when every element failed.
	OnError BranchErrorPolicy `json:"on_error,omitempty"`
	// MaxItems bounds the number of elements of one event (default 1024). An
	// event with more is an error.
	MaxItems int `json:"max_items,omitempty"`

	program *expr.Program
}

// ParseForEachSpec decodes (strictly) and validates a foreach node spec and
// applies defaults.
func ParseForEachSpec(spec map[string]any) (*ForEachSpec, error) {
	parsed := &ForEachSpec{}
	if err := util.Convert(spec, parsed); err != nil {
		return nil, fmt.Errorf("invalid foreach node spec: %w", err)
	}
	if strings.TrimSpace(parsed.Items) == "" {
		return nil, errors.New("foreach node must have items in config spec")
	}
	program, err := expr.Compile(parsed.Items)
	if err != nil {
		return nil, fmt.Errorf("foreach node has invalid items: %w", err)
	}
	parsed.program = program
	switch parsed.OnError {
	case "":
		parsed.OnError = FailFast
	case FailFast, Partial:
	default:
		return nil, fmt.Errorf("foreach node on_error must be %q or %q", FailFast, Partial)
	}
	if parsed.MaxItems < 0 {
		return nil, errors.New("foreach node max_items must not be negative")
	}
	if parsed.MaxItems == 0 {
		parsed.MaxItems = DefaultMaxItems
	}
	return parsed, nil
}

// ForEach processes every element of a list an event holds on its own, and
// gathers the results into one event.
//
// For an event, the items expression gives a list of n elements. The event
// is fanned out into n sub-events, one per element, which go through the
// body (the flow built on Body). A sub-event has the element as its content,
// carries the named parts of the event plus the ItemPart, and has an ID of
// its own, derived from the ID of the event and the index of the element:
// nodes keep the ID of what they process, so the results of the body are
// matched to their event and element by ID, in whatever order and however
// much later they arrive, and an ensemble inside the body does not mix the
// elements up.
//
// When the n results are in, one event is emitted: its content is the list
// of the results, in the order of the elements, and it continues the
// original event (same ID, origin and named parts). The ForEach therefore
// emits exactly one event for every event it receives, like a service node:
// a source that replies to its caller gets its one reply.
//
// The body must answer every sub-event with one event that keeps its ID:
// it may not contain nodes that drop events or that start new events.
//
// Usage:
//
//	fe := NewForEach(outlet, spec, name)
//	out := fe.Join(build(fe.Body()))
type ForEach struct {
	spec *ForEachSpec
	name string

	items *PassThrough
	out   *PassThrough
	// distributed is closed when every incoming event has been fanned out.
	distributed chan struct{}

	mu     sync.Mutex
	groups map[streams.ID]*itemGroup
	// unmatched counts the results of the body that belong to no element
	// waiting for one.
	unmatched uint64

	logger *slog.Logger
}

// itemGroup is one event waiting for the results of its elements.
type itemGroup struct {
	parent  streams.Event
	results []streams.Event
	count   int
	// resolved is set once the result for the event has been emitted (the
	// first failure, with the fail_fast policy): the remaining results are
	// then only counted.
	resolved bool
}

// NewForEach creates the operator and starts fanning the elements of outlet
// out to the body.
func NewForEach(outlet streams.Outlet, spec *ForEachSpec, name string) *ForEach {
	fe := &ForEach{
		spec:        spec,
		name:        name,
		items:       NewPassThrough(),
		out:         NewPassThrough(),
		distributed: make(chan struct{}),
		groups:      map[streams.ID]*itemGroup{},
		logger:      slog.Default().With(slog.Group("node", slog.String("type", "foreach"), slog.String("name", name))),
	}
	go fe.distribute(outlet)
	return fe
}

// Body returns the stream of sub-events: what the body of the foreach is
// built on.
func (fe *ForEach) Body() streams.Flow {
	return fe.items
}

// Join gathers the results of the body and returns the stream of gathered
// events.
func (fe *ForEach) Join(body streams.Outlet) streams.Flow {
	go func() {
		for value := range body.Out() {
			fe.deliver(value)
		}
		// The body is done: nothing more can arrive for what is still
		// waiting. (It ends after the fan-out has, since it ends when its
		// input does.)
		<-fe.distributed
		fe.mu.Lock()
		var failed []streams.Event
		for id, group := range fe.groups {
			if !group.resolved {
				failed = append(failed, streams.NewErrorEventFrom(group.parent,
					fmt.Errorf("foreach %q: the flow ended with %d of %d elements processed", fe.name, group.count, len(group.results)),
					http.StatusBadGateway))
			}
			delete(fe.groups, id)
		}
		unmatched := fe.unmatched
		fe.mu.Unlock()
		for _, ev := range failed {
			fe.out.In() <- ev
		}
		if unmatched > 0 {
			fe.logger.Warn("Results of the body matched no element waiting for one and were discarded",
				slog.Uint64("count", unmatched))
		}
		close(fe.out.In())
	}()
	return fe.out
}

// distribute fans every incoming event out into its sub-events.
func (fe *ForEach) distribute(outlet streams.Outlet) {
	defer close(fe.distributed)
	defer close(fe.items.In())
	for element := range outlet.Out() {
		// Error events go around the node, as they do around service nodes.
		if streams.IsError(element) {
			fe.out.In() <- element
			continue
		}
		parent := streams.NewEventFrom(streams.ExtractContext(element), element)
		subEvents, failure := fe.fanOut(parent)
		if failure != nil {
			fe.out.In() <- failure
			continue
		}
		if len(subEvents) == 0 {
			// Nothing to process: the result is an empty list.
			fe.out.In() <- fe.gathered(parent, nil)
			continue
		}
		for _, sub := range subEvents {
			fe.items.In() <- sub
		}
	}
}

// fanOut registers an event and returns its sub-events, or the error event
// that reports why it cannot be fanned out.
func (fe *ForEach) fanOut(parent streams.Event) ([]streams.Event, streams.Event) {
	fail := func(err error, status int) ([]streams.Event, streams.Event) {
		return nil, streams.NewErrorEventFrom(parent, fmt.Errorf("foreach %q: %w", fe.name, err), status)
	}
	value, err := fe.spec.program.Eval(parent.GetContext(), expr.EventVars(parent))
	if err != nil {
		return fail(fmt.Errorf("items: %w", err), expr.Status(err))
	}
	elements, err := elementsOf(value)
	if err != nil {
		return fail(fmt.Errorf("items: %w", err), http.StatusUnprocessableEntity)
	}
	n := len(elements)
	if n > fe.spec.MaxItems {
		return fail(fmt.Errorf("the event has %d elements, more than max_items (%d)", n, fe.spec.MaxItems), http.StatusUnprocessableEntity)
	}
	if n == 0 {
		return nil, nil
	}
	id := parent.GetID()
	subEvents := make([]streams.Event, n)
	for i, element := range elements {
		position, _ := json.Marshal(map[string]int{"index": i, "count": n})
		sub, err := streams.Derive(parent).
			WithMainPart(element).
			AddHeader("Content-Type", element.ContentType()).
			AddPart(ItemPart, payload.NewRaw(position, payload.ContentTypeJSON)).
			WithURL(parent.GetURL()).
			WithMethod(parent.GetMethod()).
			WithFields(parent.GetFields()).
			Build()
		if err != nil {
			return fail(err, http.StatusInternalServerError)
		}
		sub.SetID(itemID(id, i))
		subEvents[i] = sub
	}
	fe.mu.Lock()
	defer fe.mu.Unlock()
	if _, busy := fe.groups[id]; busy {
		return fail(errors.New("an event with the same ID is still being processed"), http.StatusInternalServerError)
	}
	fe.groups[id] = &itemGroup{parent: parent, results: make([]streams.Event, n)}
	return subEvents, nil
}

// itemID returns the ID of the sub-event for element index of the event id.
func itemID(id streams.ID, index int) streams.ID {
	return streams.ID(string(id) + string(itemSeparator) + strconv.Itoa(index))
}

// elementsOf returns the elements of the value of the items expression as
// parts: the elements of a list part as they are; of a list of values, each
// as a JSON document, or as bytes when it is bytes.
func elementsOf(value any) ([]streams.Part, error) {
	switch v := value.(type) {
	case *payload.List:
		return v.Items(), nil
	case []any:
		elements := make([]streams.Part, len(v))
		for i, element := range v {
			if raw, isBytes := element.([]byte); isBytes {
				elements[i] = payload.NewRaw(raw, "application/octet-stream")
				continue
			}
			encoded, err := json.Marshal(element)
			if err != nil {
				return nil, fmt.Errorf("element %d cannot be encoded as JSON: %w", i, err)
			}
			elements[i] = payload.NewRaw(encoded, payload.ContentTypeJSON)
		}
		return elements, nil
	case nil:
		return nil, errors.New("expected a list, got null")
	case streams.Part:
		return nil, fmt.Errorf("expected a list, got one value of type %s", v.ContentType())
	case map[string]any:
		return nil, errors.New("expected a list, got a map")
	case string:
		return nil, errors.New("expected a list, got text")
	case []byte:
		return nil, errors.New("expected a list, got bytes")
	case bool:
		return nil, errors.New("expected a list, got a boolean")
	}
	return nil, errors.New("expected a list, got a number")
}

// deliver records a result of the body and emits the gathered event when it
// completes one.
func (fe *ForEach) deliver(value any) {
	result, ok := value.(streams.Event)
	if !ok || result == nil {
		fe.noteUnmatched()
		return
	}
	id := string(result.GetID())
	cut := strings.LastIndexByte(id, itemSeparator)
	if cut < 0 {
		fe.noteUnmatched()
		return
	}
	index, err := strconv.Atoi(id[cut+1:])
	if err != nil {
		fe.noteUnmatched()
		return
	}
	parentID := streams.ID(id[:cut])

	fe.mu.Lock()
	group := fe.groups[parentID]
	if group == nil || index < 0 || index >= len(group.results) || group.results[index] != nil {
		fe.unmatched++
		fe.mu.Unlock()
		return
	}
	group.results[index] = result
	group.count++
	var emit streams.Event
	if !group.resolved {
		switch {
		case streams.IsError(result) && fe.spec.OnError != Partial:
			group.resolved = true
			emit = fe.failure(group.parent, index, result)
		case group.count == len(group.results):
			group.resolved = true
			emit = fe.gathered(group.parent, group.results)
		}
	}
	if group.count == len(group.results) {
		delete(fe.groups, parentID)
	}
	fe.mu.Unlock()
	if emit != nil {
		fe.out.In() <- emit
	}
}

func (fe *ForEach) noteUnmatched() {
	fe.mu.Lock()
	fe.unmatched++
	fe.mu.Unlock()
}

// failure returns the error event for an event one of whose elements failed:
// the error of that element (its status, body and headers), as a
// continuation of the event. allFailed, when given, lists the indexes of all
// the elements that failed (the Partial policy, when every element failed).
func (fe *ForEach) failure(parent streams.Event, index int, failed streams.Event, allFailed ...string) streams.Event {
	headers := failed.GetHeaders()
	if headers == nil {
		headers = map[string]string{}
	}
	util.SetHeader(headers, FailedItemHeader, strconv.Itoa(index))
	if len(allFailed) > 0 {
		util.SetHeader(headers, FailedItemsHeader, strings.Join(allFailed, ","))
	}
	built, err := streams.Derive(parent).
		WithBody(failed.GetBody()).
		WithHeaders(headers).
		WithStatus(failed.GetStatus()).
		Build()
	if err != nil {
		return streams.NewErrorEventFrom(parent, err, http.StatusInternalServerError)
	}
	return built
}

// gathered returns the event that holds the results of the elements of an
// event, in their order. With the Partial policy a failed element is null in
// the list; when every element failed the event fails with the first error.
func (fe *ForEach) gathered(parent streams.Event, results []streams.Event) streams.Event {
	parts := make([]streams.Part, len(results))
	var failedIndexes []string
	for i, result := range results {
		if streams.IsError(result) {
			failedIndexes = append(failedIndexes, strconv.Itoa(i))
			parts[i] = payload.NewRaw([]byte("null"), payload.ContentTypeJSON)
			continue
		}
		// A body of an image content type (the reply of an image service,
		// say) stays an image in the list.
		if img := payload.ImageOf(result); img != nil {
			parts[i] = img
			continue
		}
		if main := streams.MainPart(result); main != nil {
			parts[i] = main
			continue
		}
		parts[i] = payload.NewRaw(result.GetBody(), result.GetContentType())
	}
	if len(results) > 0 && len(failedIndexes) == len(results) {
		return fe.failure(parent, 0, results[0], failedIndexes...)
	}
	builder := streams.Derive(parent).
		WithMainPart(payload.NewList(parts)).
		AddHeader("Content-Type", payload.ContentTypeJSON)
	if len(failedIndexes) > 0 {
		builder.AddHeader(FailedItemsHeader, strings.Join(failedIndexes, ","))
	}
	built, err := builder.Build()
	if err != nil {
		return streams.NewErrorEventFrom(parent, err, http.StatusInternalServerError)
	}
	return built
}
