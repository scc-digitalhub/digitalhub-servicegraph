// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package flow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"strings"
	"sync"
	"text/template"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// DoStream streams data from the outlet to inlet.
func DoStream(outlet streams.Outlet, inlet streams.Inlet) {
	go func() {
		for element := range outlet.Out() {
			inlet.In() <- element
		}

		close(inlet.In())
	}()
}

// Split splits the stream into two flows according to the given boolean predicate.
// T specifies the incoming and outgoing element type.
func Split[T any](outlet streams.Outlet, predicate func(T) bool) [2]streams.Flow {
	condTrue := NewPassThrough()
	condFalse := NewPassThrough()

	go func() {
		for element := range outlet.Out() {
			if predicate(element.(T)) {
				condTrue.In() <- element
			} else {
				condFalse.In() <- element
			}
		}

		close(condTrue.In())
		close(condFalse.In())
	}()

	return [...]streams.Flow{condTrue, condFalse}
}

// Split splits the stream into several flows according to the given numeric predicate.
// T specifies the incoming and outgoing element type.
func SplitMulti(outlet streams.Outlet, count int, predicate func(in any) int) []streams.Flow {
	cond := make([]streams.Flow, count)
	for i := range count {
		cond[i] = NewPassThrough()
	}

	go func() {
		for element := range outlet.Out() {
			cond[predicate(element)].In() <- element
		}
		for i := range cond {
			close(cond[i].In())
		}
	}()

	return cond
}

// Route splits the stream into count flows. For every element, route returns
// the index of the flow that receives it and the element to send there, which
// may differ from the input (for example an error event replacing an element
// that cannot be routed). An index outside [0, count) discards the element.
func Route(outlet streams.Outlet, count int, route func(in any) (int, any)) []streams.Flow {
	flows := make([]streams.Flow, count)
	for i := range flows {
		flows[i] = NewPassThrough()
	}
	// The goroutine reads its own copy: callers may overwrite the returned slice.
	targets := append([]streams.Flow(nil), flows...)

	go func() {
		for element := range outlet.Out() {
			if i, out := route(element); i >= 0 && i < count {
				targets[i].In() <- out
			}
		}
		for _, target := range targets {
			close(target.In())
		}
	}()

	return flows
}

// FanOut creates a number of identical flows from the single outlet.
// This can be useful when writing to multiple sinks is required.
func FanOut(outlet streams.Outlet, magnitude int) []streams.Flow {
	out := make([]streams.Flow, magnitude)
	for i := 0; i < magnitude; i++ {
		out[i] = NewPassThrough()
	}

	go func() {
		for element := range outlet.Out() {
			for _, flow := range out {
				flow.In() <- element
			}
		}
		for _, flow := range out {
			close(flow.In())
		}
	}()

	return out
}

// RoundRobin creates a balanced number of flows from the single outlet.
// This can be useful when work can be parallelized across multiple cores.
func RoundRobin(outlet streams.Outlet, magnitude int) []streams.Flow {
	out := make([]streams.Flow, magnitude)
	for i := 0; i < magnitude; i++ {
		out[i] = NewPassThrough()
		go func(o streams.Flow) {
			defer close(o.In())
			for element := range outlet.Out() {
				o.In() <- element
			}
		}(out[i])
	}

	return out
}

// Merge merges multiple flows into a single flow.
// When all specified outlets are closed, the resulting flow will close.
func Merge(outlets ...streams.Flow) streams.Flow {
	merged := NewPassThrough()
	var wg sync.WaitGroup
	wg.Add(len(outlets))

	for _, out := range outlets {
		go func(outlet streams.Outlet) {
			for element := range outlet.Out() {
				merged.In() <- element
			}
			wg.Done()
		}(out)
	}

	// close the in channel on the last outlet close.
	go func() {
		wg.Wait()
		close(merged.In())
	}()

	return merged
}

// ZipWith combines elements from multiple input streams using a combiner function.
// It returns a new Flow with the resulting values. The combiner function is called
// with a slice of elements, where each element is taken from each input outlet.
// The elements in the slice will be in the order of outlets. If an outlet
// is closed, its corresponding element in the slice will be the zero value.
// The returned Flow will close when all the input outlets are closed.
//
// It will panic if provided less than two outlets, or if any of the outlets has an
// element type other than T.
func ZipWith[T, R any](combine func([]T) R, outlets ...streams.Flow) streams.Flow {
	// validate outlets length
	if len(outlets) < 2 {
		panic(fmt.Errorf("outlets length %d must be at least 2", len(outlets)))
	}

	combined := NewPassThrough()
	// asynchronously populate the flow with zipped elements
	go func() {
		var zero T
		head := outlets[0]
		tail := outlets[1:]
		for n := 0; n < len(outlets); n++ {
			for element := range head.Out() {
				// initialize the slice to contain one element per outlet
				zipped := make([]T, len(outlets))
				// fill zero elements for the closed outlets
				for j := 0; j < n; j++ {
					zipped[j] = zero
				}
				// set the value from the head outlet
				zipped[n] = element.(T)
				// read elements from subsequent outlets
				for i, outlet := range tail {
					// this read will block until an element is available
					// for the outlet, or it is closed by the upstream
					e, ok := <-outlet.Out()
					if ok {
						zipped[i+n+1] = e.(T)
					} else {
						zipped[i+n+1] = zero
					}
				}
				// send the result of the combiner function downstream;
				// at this point zipped has at least one non-empty value
				// taken from the current head
				combined.In() <- combine(zipped)
			}
			// when the head channel is closed move the head to the next
			// outlet and advance the tail slice
			switch n {
			case len(outlets) - 1:
				// last iteration
			case len(outlets) - 2:
				head = outlets[n+1]
				tail = nil
			default:
				head = outlets[n+1]
				tail = outlets[n+2:]
			}
		}
		close(combined.In()) // all provided outlets are closed
	}()

	return combined
}

// Flatten creates a Flow to flatten the stream of slices.
// T specifies the outgoing element type, and the incoming element type is []T.
func Flatten[T any](parallelism int) streams.Flow {
	return NewFlatMap(func(element []T) []T {
		return element
	}, parallelism)
}

// MergeFunctionFromSpec builds the ensemble merge function described by spec
// ("merge_mode" and, for "concat_template", "template"; for "expr", "expr";
// optionally "name", the label of the node, which the errors name).
// It returns nil when the merge mode is missing or unknown.
//
// The returned function fails fast: if any branch produced an error event
// (status >= 400) that event is returned as the merge result, so a failed
// branch is reported as an error instead of being concatenated into a
// successful output.
func MergeFunctionFromSpec(spec map[string]any) func([]any) streams.Event {
	mode, _ := spec["merge_mode"].(string)
	name, _ := spec["name"].(string)
	var merge func([]any) streams.Event
	switch strings.ToLower(mode) {
	case "concat":
		merge = Concat
	case "concat_template":
		templateStr, _ := spec["template"].(string)
		// Parse once; a parse error is reported on every merge (validation
		// rejects invalid templates at startup, so this is a safety net).
		tmpl, parseErr := BuildConcatTemplate(templateStr)
		merge = func(values []any) streams.Event {
			ctx := contextOf(values)
			if parseErr != nil {
				return streams.NewErrorEvent(ctx, mergeFailure(name, parseErr), 500)
			}
			result, err := concatWithTemplate(values, tmpl)
			if err != nil {
				return streams.NewErrorEvent(ctx, mergeFailure(name, err), 500)
			}
			return result
		}
	case "expr":
		source, _ := spec["expr"].(string)
		// Compile once; a compile error is reported on every merge
		// (validation rejects invalid expressions at startup, so this is a
		// safety net).
		program, compileErr := expr.CompileMerge(source)
		if compileErr != nil {
			merge = func(values []any) streams.Event {
				return streams.NewErrorEvent(contextOf(values), mergeFailure(name, compileErr), 500)
			}
		} else {
			merge = exprMerge(program, name)
		}
	default:
		return nil
	}
	return failFastMerge(merge)
}

// failFastMerge wraps a merge function so that an error event among the
// branch results is returned as the result of the merge.
func failFastMerge(merge func([]any) streams.Event) func([]any) streams.Event {
	return func(values []any) streams.Event {
		for _, v := range values {
			if streams.IsError(v) {
				return v.(streams.Event)
			}
		}
		return merge(values)
	}
}

// exprMerge returns the merge function of the "expr" merge mode: the merged
// body is the result of program over the branch results (see
// expr.MergeVars). An expression that fails makes the merge an error event
// (see expr.Status). name is the label of the ensemble.
func exprMerge(program *expr.Program, name string) func([]any) streams.Event {
	return func(values []any) streams.Event {
		ctx := contextOf(values)
		result, err := program.EvalResult(ctx, expr.MergeVars(values))
		if err != nil {
			return streams.NewErrorEvent(ctx, mergeFailure(name, err), expr.Status(err))
		}
		if result.Part != nil {
			// A typed part (the image of a branch, say) is passed on as it
			// is, not serialized.
			merged, err := streams.NewGenericEventBuilder(ctx).WithMainPart(result.Part).
				AddHeader("Content-Type", result.Part.ContentType()).WithStatus(200).Build()
			if err != nil {
				return streams.NewErrorEvent(ctx, mergeFailure(name, err), 500)
			}
			return merged
		}
		return newMergedEvent(ctx, result.Body, result.ContentType)
	}
}

// mergeFailure returns err as the failure of the merge of the ensemble name.
func mergeFailure(name string, err error) error {
	if name == "" {
		return fmt.Errorf("ensemble merge failed: %w", err)
	}
	return fmt.Errorf("ensemble %q: merge failed: %w", name, err)
}

// contextOf returns the context of the first event found in values.
func contextOf(values []any) context.Context {
	for _, v := range values {
		if ev, ok := v.(streams.Event); ok && ev != nil && ev.GetContext() != nil {
			return ev.GetContext()
		}
	}
	return context.Background()
}

// baseContentType strips parameters (e.g. "; charset=utf-8") from a content type.
func baseContentType(contentType string) string {
	if mediaType, _, err := mime.ParseMediaType(contentType); err == nil {
		return mediaType
	}
	return strings.ToLower(strings.TrimSpace(contentType))
}

func newMergedEvent(ctx context.Context, body []byte, contentType string) streams.Event {
	var headers map[string]string
	if contentType != "" {
		headers = map[string]string{"Content-Type": contentType}
	}
	event, _ := streams.NewGenericEvent(ctx, body, "", "", headers, nil, 200)
	return event
}

// Concat merges branch results into one event. Entries that are nil (a branch
// that did not contribute) are skipped.
func Concat(values []any) streams.Event {
	present := make([]any, 0, len(values))
	for _, v := range values {
		if v != nil {
			present = append(present, v)
		}
	}
	values = present
	if len(values) == 0 {
		return streams.NewEventFrom(context.TODO(), "")
	}
	switch values[0].(type) {
	case string:
		strValues := make([]string, len(values))
		for i, val := range values {
			strValues[i] = fmt.Sprintf("%v", val)
		}
		return streams.NewEventFrom(context.TODO(), strings.Join(strValues, ""))
	case []byte:
		// return merged byte slice
		var merged []byte
		for _, val := range values {
			if b, ok := val.([]byte); ok {
				merged = append(merged, b...)
			}
		}
		return streams.NewEventFrom(context.TODO(), merged)
	case streams.Event:
		ctx := contextOf(values)
		bodies := make([][]byte, 0, len(values))
		for _, val := range values {
			if ev, ok := val.(streams.Event); ok && ev != nil {
				bodies = append(bodies, ev.GetBody())
			}
		}
		switch baseContentType(values[0].(streams.Event).GetContentType()) {
		case "application/json":
			// merge as JSON array
			merged := append([]byte{'['}, bytes.Join(bodies, []byte{','})...)
			merged = append(merged, ']')
			return newMergedEvent(ctx, merged, "application/json")
		case "text/plain":
			return newMergedEvent(ctx, bytes.Join(bodies, nil), "text/plain")
		default:
			// merge as byte slices
			return newMergedEvent(ctx, bytes.Join(bodies, nil), "")
		}
	default:
		return streams.NewEventFrom(context.TODO(), "")
	}
}

// BuildConcatTemplate parses an ensemble "concat_template" template. It is a
// Go text/template (output is not HTML-escaped) with the same custom functions
// available to node templates (jp, json, tensor, ...).
func BuildConcatTemplate(templateStr string) (*template.Template, error) {
	return util.BuildTemplate(templateStr, "concat")
}

// ConcatTemplate takes a list of values (byte slice, string, or streams.Event),
// unmarshals their contents as JSON to maps, concatenates them, and applies
// a specified text template. Returns the result as a streams.Event object.
func ConcatTemplate(values []any, templateStr string) (streams.Event, error) {
	tmpl, err := BuildConcatTemplate(templateStr)
	if err != nil {
		return nil, fmt.Errorf("failed to parse template: %w", err)
	}
	return concatWithTemplate(values, tmpl)
}

func concatWithTemplate(values []any, tmpl *template.Template) (streams.Event, error) {
	// Concatenate all values into a single slice of maps
	concatenatedData := make([]map[string]any, 0, len(values))
	ctx := contextOf(values)

	for _, value := range values {
		var data []byte

		// Extract content based on type
		switch v := value.(type) {
		case nil:
			// A branch that did not contribute keeps its position, as an
			// empty object, so the template can still index branches.
			concatenatedData = append(concatenatedData, map[string]any{})
			continue
		case streams.Event:
			data = v.GetBody()
		case []byte:
			data = v
		case string:
			data = []byte(v)
		default:
			return nil, fmt.Errorf("unsupported value type: %T", v)
		}

		// Unmarshal to map
		var jsonMap map[string]any
		if err := json.Unmarshal(data, &jsonMap); err != nil {
			return nil, fmt.Errorf("failed to unmarshal JSON: %w", err)
		}

		concatenatedData = append(concatenatedData, jsonMap)
	}

	// Apply template
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, concatenatedData); err != nil {
		return nil, fmt.Errorf("failed to execute template: %w", err)
	}

	// Create and return streams.Event
	result, err := streams.NewGenericEvent(ctx, buf.Bytes(), "", "", nil, nil, 200)
	if err != nil {
		return nil, fmt.Errorf("failed to create event: %w", err)
	}
	return result, nil
}
