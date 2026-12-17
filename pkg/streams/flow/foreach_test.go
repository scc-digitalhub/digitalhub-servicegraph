// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package flow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/extension"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/flow"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
)

func jsonEvent(body string) streams.Event {
	ev, _ := streams.NewGenericEvent(context.Background(), []byte(body), "", "", map[string]string{"Content-Type": "application/json"}, nil, 200)
	return streams.Admit(ev).(streams.Event)
}

// item answers a sub-event of a foreach: it is a node of the body.
type item func(in streams.Event) streams.Event

// reply builds the result of a body node for a sub-event.
func reply(in streams.Event, body string, status int) streams.Event {
	out, _ := streams.Derive(in).WithBody([]byte(body)).WithHeaders(map[string]string{"Content-Type": "application/json"}).WithStatus(status).Build()
	return out
}

// runForEach sends inputs through a foreach whose body is fn, run by the
// given number of workers, and returns what comes out.
func runForEach(t *testing.T, spec map[string]any, workers int, inputs []any, fn item) []streams.Event {
	t.Helper()
	parsed, err := flow.ParseForEachSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	in := make(chan any)
	each := flow.NewForEach(extension.NewChanSource(in), parsed, "each")
	body := each.Body().Via(flow.NewMap(func(element any) any { return fn(element.(streams.Event)) }, workers))
	out := each.Join(body)
	go func() {
		for _, input := range inputs {
			in <- input
		}
		close(in)
	}()
	var results []streams.Event
	timeout := time.After(10 * time.Second)
	for {
		select {
		case value, ok := <-out.Out():
			if !ok {
				return results
			}
			results = append(results, value.(streams.Event))
		case <-timeout:
			t.Fatalf("the foreach did not finish; got %d results", len(results))
		}
	}
}

// double answers the number n in the element with 2n, after a random delay:
// the results of the elements arrive in any order.
func double(in streams.Event) streams.Event {
	time.Sleep(time.Duration(rand.Intn(5)) * time.Millisecond)
	var n float64
	_ = json.Unmarshal(in.GetBody(), &n)
	return reply(in, fmt.Sprint(2*n), 200)
}

// Every element is processed on its own and the results come back as one
// list, in the order of the elements, whatever the order they finish in and
// however many events are in the flow at once.
func TestForEach_GathersInOrder(t *testing.T) {
	var inputs []any
	byID := map[streams.ID]int{}
	for n := 0; n < 30; n++ {
		items := make([]string, n%7)
		for i := range items {
			items[i] = fmt.Sprint(n*100 + i)
		}
		ev := jsonEvent(`{"numbers": [` + strings.Join(items, ",") + `]}`)
		byID[ev.GetID()] = n
		inputs = append(inputs, ev)
	}
	results := runForEach(t, map[string]any{"items": "body.numbers"}, 8, inputs, double)
	if len(results) != len(inputs) {
		t.Fatalf("expected one result per event (%d), got %d", len(inputs), len(results))
	}
	for _, result := range results {
		n, known := byID[result.GetID()]
		if !known {
			t.Fatalf("a result has the ID %q, which is not that of an event", result.GetID())
		}
		delete(byID, result.GetID())
		var got []float64
		if err := json.Unmarshal(result.GetBody(), &got); err != nil {
			t.Fatalf("event %d: %v: %s", n, err, result.GetBody())
		}
		if len(got) != n%7 {
			t.Fatalf("event %d: expected %d results, got %v", n, n%7, got)
		}
		for i, v := range got {
			if v != float64(2*(n*100+i)) {
				t.Fatalf("event %d: result %d is %v: %v", n, i, v, got)
			}
		}
		if result.GetStatus() != 200 || result.GetContentType() != "application/json" || result.GetOrigin() == nil {
			t.Fatalf("event %d: status %d, content type %q, origin %v", n, result.GetStatus(), result.GetContentType(), result.GetOrigin())
		}
	}
	if len(byID) != 0 {
		t.Fatalf("%d events got no result", len(byID))
	}
}

// A sub-event has the element as its content, an ID that says which element
// of which event it is, the parts of the event, and its position.
func TestForEach_SubEvents(t *testing.T) {
	picture := payload.NewEncodedImage([]byte{0xff, 0xd8, 0xff}, "image/jpeg")
	crops := payload.NewList([]streams.Part{
		payload.NewEncodedImage([]byte("crop-0"), "image/jpeg"),
		payload.NewEncodedImage([]byte("crop-1"), "image/png"),
	})
	parent, _ := streams.NewGenericEventBuilder(context.Background()).WithBody([]byte(`{"detections": ["dog", "cat"]}`)).
		AddHeader("Content-Type", "application/json").AddPart("image", picture).AddPart("crops", crops).Build()
	parent = streams.Admit(parent).(*streams.GenericEvent)

	label, err := expr.Compile(`{"index": parts.foreach.index, "of": parts.foreach.count, "type": content_type, "size": size(bytes(body)), "picture": parts.image.content_type}`)
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	results := runForEach(t, map[string]any{"items": "parts.crops"}, 1, []any{parent}, func(in streams.Event) streams.Event {
		seen = append(seen, string(in.GetID()))
		if _, isImage := streams.MainPart(in).(*payload.Image); !isImage {
			t.Errorf("the content of a sub-event is the element itself, got %T", streams.MainPart(in))
		}
		if in.GetOrigin() != parent.GetOrigin() {
			t.Errorf("a sub-event keeps the origin of its event")
		}
		body, _, err := label.EvalEvent(in)
		if err != nil {
			t.Error(err)
		}
		return reply(in, string(body), 200)
	})
	if want := []string{string(parent.GetID()) + "#0", string(parent.GetID()) + "#1"}; fmt.Sprint(seen) != fmt.Sprint(want) {
		t.Fatalf("sub-event IDs %v, want %v", seen, want)
	}
	if len(results) != 1 {
		t.Fatalf("expected one result, got %d", len(results))
	}
	result := results[0]
	want := `[{"index":0,"of":2,"picture":"image/jpeg","size":6,"type":"image/jpeg"},{"index":1,"of":2,"picture":"image/jpeg","size":6,"type":"image/png"}]`
	if string(result.GetBody()) != want {
		t.Fatalf("got  %s\nwant %s", result.GetBody(), want)
	}
	if result.GetID() != parent.GetID() || result.GetOrigin() != parent.GetOrigin() {
		t.Fatal("the result must continue the event: same ID and origin")
	}
	parts := streams.NamedParts(result)
	if parts["image"] != picture || parts["crops"] != crops {
		t.Fatal("the result must carry the parts of the event")
	}
	if _, leaked := parts[flow.ItemPart]; leaked {
		t.Fatal("the position of an element must not leak into the result")
	}

	// The results of the elements are a list for the expressions after it.
	count, err := expr.Compile(`body.map(r, r.index + 1.0)`)
	if err != nil {
		t.Fatal(err)
	}
	body, _, err := count.EvalEvent(result)
	if err != nil || string(body) != `[1,2]` {
		t.Fatalf("got %s, %v", body, err)
	}
}

// Results that are typed parts (an image per element) are gathered as such.
func TestForEach_TypedResults(t *testing.T) {
	parent := jsonEvent(`{"sizes": [1, 2, 3]}`)
	results := runForEach(t, map[string]any{"items": "body.sizes"}, 3, []any{parent}, func(in streams.Event) streams.Event {
		var n float64
		_ = json.Unmarshal(in.GetBody(), &n)
		out, _ := streams.Derive(in).WithMainPart(payload.NewEncodedImage([]byte(strings.Repeat("x", int(n))), "image/jpeg")).Build()
		return out
	})
	list, ok := streams.MainPart(results[0]).(*payload.List)
	if !ok || list.Len() != 3 {
		t.Fatalf("expected a list of three parts, got %T", streams.MainPart(results[0]))
	}
	for i, part := range list.Items() {
		data, _ := part.Bytes()
		if _, isImage := part.(*payload.Image); !isImage || len(data) != i+1 {
			t.Fatalf("element %d: %T of %d bytes", i, part, len(data))
		}
	}
	if string(results[0].GetBody()) != `["eA==","eHg=","eHh4"]` {
		t.Fatalf("serialized: %s", results[0].GetBody())
	}
}

// A result whose body is an image (the reply of an HTTP service with an
// image content type) is gathered as an image: the gathered list is a list of
// images for the expressions and for a second foreach over it.
func TestForEach_ImageBodiesAreGatheredAsImages(t *testing.T) {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewGray(image.Rect(0, 0, 5, 3))); err != nil {
		t.Fatal(err)
	}
	parent := jsonEvent(`{"sizes": [1, 2]}`)
	results := runForEach(t, map[string]any{"items": "body.sizes"}, 2, []any{parent}, func(in streams.Event) streams.Event {
		out, _ := streams.Derive(in).WithBody(encoded.Bytes()).
			WithHeaders(map[string]string{"Content-Type": "image/png"}).WithStatus(200).Build()
		return out
	})
	if len(results) != 1 {
		t.Fatalf("expected one result, got %d", len(results))
	}
	list, ok := streams.MainPart(results[0]).(*payload.List)
	if !ok || list.Len() != 2 {
		t.Fatalf("expected a list of two parts, got %T", streams.MainPart(results[0]))
	}
	for i, part := range list.Items() {
		if img, isImage := part.(*payload.Image); !isImage || img.ContentType() != "image/png" {
			t.Fatalf("element %d: %T (%s), expected an image/png image", i, part, part.ContentType())
		}
	}
	program, err := expr.Compile(`body.map(img, [img.width, img.height])`)
	if err != nil {
		t.Fatal(err)
	}
	sizes, err := program.Eval(context.Background(), expr.EventVars(results[0]))
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(sizes) != "[[5 3] [5 3]]" {
		t.Fatalf("sizes: %v", sizes)
	}

	// A second foreach over the list: each sub-event's content is an image.
	widths := runForEach(t, map[string]any{"items": "body"}, 2, []any{results[0]}, func(in streams.Event) streams.Event {
		width, err := expr.Compile(`{"width": body.width}`)
		if err != nil {
			t.Fatal(err)
		}
		body, _, err := width.EvalEvent(in)
		if err != nil {
			return streams.NewErrorEventFrom(in, err, 422)
		}
		return reply(in, string(body), 200)
	})
	if len(widths) != 1 || string(widths[0].GetBody()) != `[{"width":5},{"width":5}]` {
		t.Fatalf("second foreach: %d results, %s", len(widths), widths[0].GetBody())
	}
}

// With on_error: partial, the gathered list holds images and a null for the
// failed element. It stays a list of images: a second foreach over it gives
// its body images, and the null as JSON.
func TestForEach_PartialListKeepsItsImages(t *testing.T) {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewGray(image.Rect(0, 0, 5, 3))); err != nil {
		t.Fatal(err)
	}
	parent := jsonEvent(`{"sizes": [1, 2, 3]}`)
	results := runForEach(t, map[string]any{"items": "body.sizes", "on_error": "partial"}, 3, []any{parent}, func(in streams.Event) streams.Event {
		if string(in.GetBody()) == "2" {
			return streams.NewErrorEventFrom(in, fmt.Errorf("no picture"), 502)
		}
		out, _ := streams.Derive(in).WithBody(encoded.Bytes()).
			WithHeaders(map[string]string{"Content-Type": "image/png"}).WithStatus(200).Build()
		return out
	})
	if len(results) != 1 || streams.IsError(results[0]) {
		t.Fatalf("expected one gathered event, got %d (%s)", len(results), results[0].GetBody())
	}
	if got := results[0].GetHeaders()[flow.FailedItemsHeader]; got != "1" {
		t.Fatalf("failed items: %q", got)
	}

	widths := runForEach(t, map[string]any{"items": "body"}, 3, []any{results[0]}, func(in streams.Event) streams.Event {
		width, err := expr.Compile(`{"width": type(body) == null_type ? null : body.width}`)
		if err != nil {
			t.Fatal(err)
		}
		body, _, err := width.EvalEvent(in)
		if err != nil {
			return streams.NewErrorEventFrom(in, err, 422)
		}
		return reply(in, string(body), 200)
	})
	if len(widths) != 1 || string(widths[0].GetBody()) != `[{"width":5},{"width":null},{"width":5}]` {
		t.Fatalf("second foreach: %d results, %s", len(widths), widths[0].GetBody())
	}
}

func TestForEach_EdgeCases(t *testing.T) {
	never := func(in streams.Event) streams.Event {
		t.Errorf("the body must not be called (got %s)", in.GetBody())
		return in
	}
	// No element: an empty list, and the body is not called.
	results := runForEach(t, map[string]any{"items": "body.numbers"}, 2, []any{jsonEvent(`{"numbers": []}`)}, never)
	if len(results) != 1 || string(results[0].GetBody()) != `[]` || results[0].GetStatus() != 200 {
		t.Fatalf("empty list: %d results, %s", len(results), results[0].GetBody())
	}

	// What is not a list, an expression that fails and too many elements
	// are errors of the event.
	for want, input := range map[string]streams.Event{
		"items: expected a list, got a map":                 jsonEvent(`{"numbers": {"a": 1}}`),
		"items: expected a list, got a number":              jsonEvent(`{"numbers": 5}`),
		"items: expected a list, got text":                  jsonEvent(`{"numbers": "1,2"}`),
		"items: expected a list, got null":                  jsonEvent(`{"numbers": null}`),
		"items: expression failed: no such key: numbers":    jsonEvent(`{}`),
		"the event has 4 elements, more than max_items (3)": jsonEvent(`{"numbers": [1, 2, 3, 4]}`),
	} {
		results = runForEach(t, map[string]any{"items": "body.numbers", "max_items": 3}, 2, []any{input}, never)
		if len(results) != 1 || results[0].GetStatus() != 422 || !strings.Contains(string(results[0].GetBody()), want) {
			t.Fatalf("expected a 422 with %q, got %d %s", want, results[0].GetStatus(), results[0].GetBody())
		}
		if !strings.Contains(string(results[0].GetBody()), `foreach \"each\"`) || results[0].GetID() != input.GetID() {
			t.Fatalf("the error must name the node and continue the event: %s", results[0].GetBody())
		}
	}

	// An error from an earlier node goes around the foreach.
	failed := streams.NewErrorEvent(context.Background(), fmt.Errorf("upstream"), 502)
	results = runForEach(t, map[string]any{"items": "body.numbers"}, 2, []any{failed, jsonEvent(`{"numbers": [1]}`)}, double)
	if len(results) != 2 {
		t.Fatalf("expected two results, got %d", len(results))
	}
	if results[0] != failed && results[1] != failed {
		t.Fatal("the error event must be passed on as it is")
	}

	// Elements that are not events of a source are processed too.
	results = runForEach(t, map[string]any{"items": "body"}, 2, []any{[]byte(`[1, 2]`)}, double)
	if len(results) != 1 || string(results[0].GetBody()) != `[2,4]` {
		t.Fatalf("got %s", results[0].GetBody())
	}
}

// oddFails answers odd numbers with an error.
func oddFails(in streams.Event) streams.Event {
	var n float64
	_ = json.Unmarshal(in.GetBody(), &n)
	if int(n)%2 == 1 {
		time.Sleep(2 * time.Millisecond)
		return reply(in, fmt.Sprintf(`{"error": "cannot process %v"}`, n), 418)
	}
	time.Sleep(10 * time.Millisecond)
	return reply(in, fmt.Sprint(n), 200)
}

// With fail_fast (the default) an element that fails fails the event, with
// the error of the element.
func TestForEach_FailFast(t *testing.T) {
	ok, bad := jsonEvent(`{"numbers": [2, 4, 6]}`), jsonEvent(`{"numbers": [2, 3, 4, 5]}`)
	results := runForEach(t, map[string]any{"items": "body.numbers"}, 4, []any{bad, ok}, oddFails)
	if len(results) != 2 {
		t.Fatalf("expected one result per event, got %d", len(results))
	}
	for _, result := range results {
		switch result.GetID() {
		case ok.GetID():
			if string(result.GetBody()) != `[2,4,6]` {
				t.Fatalf("the other event must not be affected: %s", result.GetBody())
			}
		case bad.GetID():
			if result.GetStatus() != 418 || !strings.Contains(string(result.GetBody()), "cannot process") {
				t.Fatalf("expected the error of the element, got %d %s", result.GetStatus(), result.GetBody())
			}
			if index := result.GetHeader(flow.FailedItemHeader); index != "1" && index != "3" {
				t.Fatalf("the error must say which element failed, got %q", index)
			}
			if result.GetOrigin() != bad.GetOrigin() {
				t.Fatal("the error must continue the event")
			}
		default:
			t.Fatalf("unexpected ID %q", result.GetID())
		}
	}
}

// With partial the failed elements are null in the result, which says which
// they are; an event all of whose elements failed fails.
func TestForEach_Partial(t *testing.T) {
	mixed, allBad := jsonEvent(`{"numbers": [2, 3, 4, 5]}`), jsonEvent(`{"numbers": [1, 3]}`)
	results := runForEach(t, map[string]any{"items": "body.numbers", "on_error": "partial"}, 4, []any{mixed, allBad}, oddFails)
	if len(results) != 2 {
		t.Fatalf("expected one result per event, got %d", len(results))
	}
	for _, result := range results {
		switch result.GetID() {
		case mixed.GetID():
			if result.GetStatus() != 200 || string(result.GetBody()) != `[2,null,4,null]` {
				t.Fatalf("got %d %s", result.GetStatus(), result.GetBody())
			}
			if result.GetHeader(flow.FailedItemsHeader) != "1,3" {
				t.Fatalf("failed items: %q", result.GetHeader(flow.FailedItemsHeader))
			}
		case allBad.GetID():
			if result.GetStatus() != 418 || result.GetHeader(flow.FailedItemHeader) != "0" {
				t.Fatalf("got %d %s (%q)", result.GetStatus(), result.GetBody(), result.GetHeader(flow.FailedItemHeader))
			}
			// The error is that of the first element, and the header lists
			// every element that failed, as it does when some succeeded.
			if result.GetHeader(flow.FailedItemsHeader) != "0,1" {
				t.Fatalf("failed items when all failed: %q", result.GetHeader(flow.FailedItemsHeader))
			}
		}
	}
}

// A foreach inside the body of a foreach: lists of lists.
func TestForEach_Nested(t *testing.T) {
	outerSpec, err := flow.ParseForEachSpec(map[string]any{"items": "body.rows"})
	if err != nil {
		t.Fatal(err)
	}
	innerSpec, err := flow.ParseForEachSpec(map[string]any{"items": "body"})
	if err != nil {
		t.Fatal(err)
	}
	in := make(chan any)
	outer := flow.NewForEach(extension.NewChanSource(in), outerSpec, "rows")
	inner := flow.NewForEach(outer.Body(), innerSpec, "cells")
	cells := inner.Body().Via(flow.NewMap(func(element any) any { return double(element.(streams.Event)) }, 6))
	out := outer.Join(inner.Join(cells))

	first, second := jsonEvent(`{"rows": [[1, 2], [], [3]]}`), jsonEvent(`{"rows": [[10], [20, 30]]}`)
	go func() {
		in <- first
		in <- second
		close(in)
	}()
	got := map[streams.ID]string{}
	timeout := time.After(10 * time.Second)
	for done := false; !done; {
		select {
		case value, ok := <-out.Out():
			if !ok {
				done = true
				break
			}
			got[value.(streams.Event).GetID()] = string(value.(streams.Event).GetBody())
		case <-timeout:
			t.Fatal("the nested foreach did not finish")
		}
	}
	if got[first.GetID()] != `[[2,4],[],[6]]` || got[second.GetID()] != `[[20],[40,60]]` {
		t.Fatalf("got %v", got)
	}
}

// A body that loses a result is reported when the flow ends, and results
// that belong to nothing are discarded.
func TestForEach_LostAndForeignResults(t *testing.T) {
	parsed, err := flow.ParseForEachSpec(map[string]any{"items": "body.numbers"})
	if err != nil {
		t.Fatal(err)
	}
	in := make(chan any)
	each := flow.NewForEach(extension.NewChanSource(in), parsed, "each")
	body := each.Body().Via(flow.NewFlatMap(func(element any) []any {
		sub := element.(streams.Event)
		if strings.HasSuffix(string(sub.GetID()), "#1") {
			return nil // lost
		}
		// A result, a duplicate of it, and an event that answers nothing.
		return []any{double(sub), double(sub), jsonEvent(`"stray"`)}
	}, 1))
	out := each.Join(body)
	parent := jsonEvent(`{"numbers": [1, 2]}`)
	go func() {
		in <- parent
		close(in)
	}()
	var results []streams.Event
	timeout := time.After(10 * time.Second)
	for done := false; !done; {
		select {
		case value, ok := <-out.Out():
			if !ok {
				done = true
				break
			}
			results = append(results, value.(streams.Event))
		case <-timeout:
			t.Fatal("the foreach did not finish")
		}
	}
	if len(results) != 1 || results[0].GetStatus() != 502 || !strings.Contains(string(results[0].GetBody()), "1 of 2 elements processed") {
		t.Fatalf("expected one 502 for the event, got %d results: %v", len(results), results)
	}
	if results[0].GetID() != parent.GetID() {
		t.Fatal("the error must continue the event")
	}
}

func TestParseForEachSpec(t *testing.T) {
	for want, spec := range map[string]map[string]any{
		"must have items":      {},
		"invalid items":        {"items": "body."},
		"on_error must be":     {"items": "body", "on_error": "ignore"},
		"must not be negative": {"items": "body", "max_items": -1},
		"invalid foreach node": {"items": "body", "item": "x"},
	} {
		if _, err := flow.ParseForEachSpec(spec); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: expected an error with %q, got %v", spec, want, err)
		}
	}
	parsed, err := flow.ParseForEachSpec(map[string]any{"items": "parts.crops"})
	if err != nil || parsed.OnError != flow.FailFast || parsed.MaxItems != flow.DefaultMaxItems {
		t.Fatalf("defaults: %+v, %v", parsed, err)
	}
}
