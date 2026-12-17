// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package streams

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

// countingPart is a part that counts how often it is serialized.
type countingPart struct {
	contentType string
	data        []byte
	err         error
	calls       atomic.Int32
}

func (p *countingPart) ContentType() string { return p.contentType }
func (p *countingPart) Bytes() ([]byte, error) {
	p.calls.Add(1)
	return p.data, p.err
}

// The body and the content type of an event whose content is a typed part
// are those of the part; the part is serialized only when the body is read.
func TestEvent_MainPart(t *testing.T) {
	part := &countingPart{contentType: "image/jpeg", data: []byte("jpeg")}
	ev, err := NewGenericEventBuilder(context.Background()).WithMainPart(part).AddHeader("X-Frame-Number", "3").Build()
	if err != nil {
		t.Fatal(err)
	}
	if MainPart(ev) != part {
		t.Fatal("the main part is not that of the event")
	}
	if ev.GetContentType() != "image/jpeg" || ev.GetStatus() != 200 || ev.GetHeader("X-Frame-Number") != "3" {
		t.Fatalf("content type %q, status %d", ev.GetContentType(), ev.GetStatus())
	}
	if part.calls.Load() != 0 {
		t.Fatal("building the event and reading its metadata must not serialize the part")
	}
	if string(ev.GetBody()) != "jpeg" {
		t.Fatalf("body: %q", ev.GetBody())
	}

	// A Content-Type header wins over the part's.
	ev, _ = NewGenericEventBuilder(context.Background()).WithMainPart(part).AddHeader("content-type", "image/png").Build()
	if ev.GetContentType() != "image/png" {
		t.Fatalf("content type %q", ev.GetContentType())
	}

	// WithBody and WithMainPart replace each other.
	ev, _ = NewGenericEventBuilder(context.Background()).WithMainPart(part).WithBody([]byte("plain")).Build()
	if MainPart(ev) != nil || string(ev.GetBody()) != "plain" {
		t.Fatalf("expected a plain body, got part %v, body %q", MainPart(ev), ev.GetBody())
	}
	ev, _ = NewGenericEventBuilder(context.Background()).WithBody([]byte("plain")).WithMainPart(part).Build()
	if MainPart(ev) != part || string(ev.GetBody()) != "jpeg" {
		t.Fatalf("expected the part, got body %q", ev.GetBody())
	}

	// A part that cannot be serialized gives no body.
	broken := &countingPart{contentType: "image/jpeg", err: errors.New("cannot encode")}
	ev, _ = NewGenericEventBuilder(context.Background()).WithMainPart(broken).Build()
	if ev.GetBody() != nil {
		t.Fatalf("expected no body, got %q", ev.GetBody())
	}

	// An event without parts.
	plain, _ := NewGenericEvent(context.Background(), []byte("x"), "", "", nil, nil, 200)
	if MainPart(plain) != nil || NamedParts(plain) != nil || ClonedParts(plain) != nil {
		t.Fatal("an event built from a body has no parts")
	}
	if MainPart(nil) != nil || NamedParts(nil) != nil {
		t.Fatal("a nil event has no parts")
	}
}

// Named parts travel with the event from node to node: the events derived
// from an event carry them, and may replace or add to them.
func TestEvent_NamedPartsAreInherited(t *testing.T) {
	image := &countingPart{contentType: "image/jpeg", data: []byte("jpeg")}
	meta := &countingPart{contentType: "application/json", data: []byte(`{}`)}
	source, err := NewGenericEventBuilder(context.Background()).WithBody([]byte("in")).
		AddPart("image", image).AddPart("meta", meta).Build()
	if err != nil {
		t.Fatal(err)
	}
	admitted := Admit(source).(Event)

	// A node's result: a new body, the parts of its input.
	result, err := Derive(admitted).WithBody([]byte("out")).Build()
	if err != nil {
		t.Fatal(err)
	}
	parts := NamedParts(result)
	if len(parts) != 2 || parts["image"] != image || parts["meta"] != meta {
		t.Fatalf("the result does not carry the parts of its input: %v", parts)
	}
	if MainPart(result) != nil || string(result.GetBody()) != "out" {
		t.Fatal("the content of the input must not be inherited")
	}

	// A part of the same name replaces the inherited one; others are added.
	newMeta := &countingPart{contentType: "application/json", data: []byte(`{"v": 2}`)}
	tensor := &countingPart{contentType: "application/json"}
	next, err := Derive(result).WithBody(nil).AddPart("meta", newMeta).AddPart("tensor", tensor).Build()
	if err != nil {
		t.Fatal(err)
	}
	parts = NamedParts(next)
	if len(parts) != 3 || parts["image"] != image || parts["meta"] != newMeta || parts["tensor"] != tensor {
		t.Fatalf("unexpected parts: %v", parts)
	}
	if len(NamedParts(result)) != 2 || NamedParts(result)["meta"] != meta {
		t.Fatal("deriving an event must not modify its parent")
	}

	// Error events carry them too, so the error sink can still see them.
	failed := NewErrorEventFrom(next, errors.New("boom"), 502)
	if len(NamedParts(failed)) != 3 {
		t.Fatalf("error event parts: %v", NamedParts(failed))
	}

	// ClonedParts may be modified without touching the event.
	cloned := ClonedParts(next)
	delete(cloned, "image")
	if len(NamedParts(next)) != 3 {
		t.Fatal("ClonedParts must return a copy")
	}
	if image.calls.Load() != 0 {
		t.Fatal("carrying a part must not serialize it")
	}
}

// Memo builds a value once per event and key, whatever the number of
// goroutines asking for it.
func TestMemo(t *testing.T) {
	type keyA struct{}
	type keyB struct{}
	ev, _ := NewGenericEvent(context.Background(), []byte("x"), "", "", nil, nil, 200)

	var builds atomic.Int32
	var wg sync.WaitGroup
	values := make([]any, 32)
	for i := range values {
		wg.Add(1)
		go func() {
			defer wg.Done()
			values[i] = Memo(ev, keyA{}, func() any {
				builds.Add(1)
				return new(int)
			})
		}()
	}
	wg.Wait()
	if builds.Load() != 1 {
		t.Fatalf("the value was built %d times", builds.Load())
	}
	for _, v := range values {
		if v != values[0] {
			t.Fatal("the callers did not get the same value")
		}
	}

	// Another key, and another event, have values of their own.
	if Memo(ev, keyB{}, func() any { return "b" }) != "b" || Memo(ev, keyB{}, func() any { return "again" }) != "b" {
		t.Fatal("unexpected value for the second key")
	}
	other, _ := NewGenericEvent(context.Background(), []byte("x"), "", "", nil, nil, 200)
	if Memo(other, keyB{}, func() any { return "other" }) != "other" {
		t.Fatal("events must not share values")
	}

	// A building function may use Memo for another key of the same event.
	nested := Memo(ev, "outer", func() any {
		return Memo(ev, "inner", func() any { return 1 }).(int) + 1
	})
	if nested != 2 {
		t.Fatalf("nested: %v", nested)
	}

	// An event that derives from another starts without its values.
	derived, _ := Derive(ev).WithBody([]byte("y")).Build()
	if Memo(derived, keyB{}, func() any { return "fresh" }) != "fresh" {
		t.Fatal("a derived event must not inherit cached values")
	}
}
