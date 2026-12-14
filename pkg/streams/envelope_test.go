// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package streams

import (
	"context"
	"errors"
	"testing"
	"time"
)

// sourceEvent mimics a source event type: it embeds GenericEvent without
// using its constructor and overrides the accessors.
type sourceEvent struct {
	GenericEvent
	headers map[string]string
	created time.Time
}

func (e *sourceEvent) GetHeaders() map[string]string { return e.headers }
func (e *sourceEvent) GetFields() map[string]string  { return map[string]string{"q": "1"} }
func (e *sourceEvent) GetMethod() string             { return "POST" }
func (e *sourceEvent) GetURL() string                { return "/predict?q=1" }
func (e *sourceEvent) GetPath() string               { return "/predict" }
func (e *sourceEvent) GetTimestamp() time.Time       { return e.created }
func (e *sourceEvent) GetContext() context.Context   { return context.Background() }

func TestNewGenericEvent_HasIDAndStableTimestamp(t *testing.T) {
	a, _ := NewGenericEvent(context.Background(), nil, "", "", nil, nil, 200)
	b, _ := NewGenericEvent(context.Background(), nil, "", "", nil, nil, 200)
	if a.GetID() == "" || a.GetID() == b.GetID() {
		t.Fatalf("events need distinct IDs, got %q and %q", a.GetID(), b.GetID())
	}
	first := a.GetTimestamp()
	time.Sleep(2 * time.Millisecond)
	if !a.GetTimestamp().Equal(first) {
		t.Error("the timestamp of an event must not change between calls")
	}
}

func TestAdmit_AssignsIDAndSnapshotsOrigin(t *testing.T) {
	created := time.Now().Add(-time.Minute)
	src := &sourceEvent{headers: map[string]string{"Authorization": "Bearer x", "X-Tenant": "acme"}, created: created}
	if src.GetOrigin() != nil || src.GetID() != "" {
		t.Fatal("a fresh source event has no origin and no ID")
	}
	Admit(src)
	origin := src.GetOrigin()
	if origin == nil || src.GetID() == "" || origin.ID != src.GetID() {
		t.Fatalf("Admit must assign an ID and an origin, got id=%q origin=%+v", src.GetID(), origin)
	}
	if origin.Method != "POST" || origin.Path != "/predict" || origin.URL != "/predict?q=1" || !origin.Timestamp.Equal(created) {
		t.Errorf("origin does not describe the source request: %+v", origin)
	}
	if origin.Header("x-tenant") != "acme" || origin.Fields["q"] != "1" {
		t.Errorf("origin headers/fields missing: %+v", origin)
	}
	// The origin is a snapshot: later changes to the source's map do not show.
	src.headers["X-Tenant"] = "changed"
	if origin.Header("X-Tenant") != "acme" {
		t.Error("origin must be a snapshot of the request headers")
	}
	// Admitting twice keeps the first ID and origin.
	id := src.GetID()
	Admit(src)
	if src.GetID() != id || src.GetOrigin() != origin {
		t.Error("Admit must be idempotent")
	}
	// Non-events pass through.
	if Admit("text") != "text" {
		t.Error("non-event elements must be returned unchanged")
	}
}

func TestDerive_CarriesIDOriginAndTimestamp(t *testing.T) {
	src := &sourceEvent{headers: map[string]string{"X-Tenant": "acme"}, created: time.Now().Add(-time.Hour)}
	Admit(src)

	child, err := Derive(src).WithBody([]byte("response")).WithHeaders(map[string]string{"Server": "upstream"}).WithStatus(201).Build()
	if err != nil {
		t.Fatal(err)
	}
	if child.GetID() != src.GetID() || child.GetOrigin() != src.GetOrigin() || !child.GetTimestamp().Equal(src.GetTimestamp()) {
		t.Errorf("derived event must carry the parent's ID, origin and timestamp")
	}
	// It has its own payload: the parent's headers are not copied.
	if child.GetHeader("X-Tenant") != "" || child.GetHeader("server") != "upstream" || child.GetStatus() != 201 {
		t.Errorf("derived event has the wrong payload: headers=%v status=%d", child.GetHeaders(), child.GetStatus())
	}
	// A second generation still points at the same origin.
	grandchild, _ := Derive(child).Build()
	if grandchild.GetID() != src.GetID() || grandchild.GetOrigin().Header("X-Tenant") != "acme" {
		t.Error("the origin must survive several derivations")
	}

	failure := NewErrorEventFrom(child, errors.New("boom"), 502)
	if failure.GetID() != src.GetID() || failure.GetOrigin() != src.GetOrigin() || failure.GetStatus() != 502 {
		t.Error("an error event must be correlatable with the event that caused it")
	}
	// Without a parent the helpers still work.
	if orphan := NewErrorEventFrom(nil, errors.New("boom"), 500); orphan.GetID() == "" {
		t.Error("an error event without parent still needs an ID")
	}
}

func TestGenericEvent_IsNotModifiedThroughAccessors(t *testing.T) {
	headers := map[string]string{"Content-Type": "application/json"}
	ev, _ := NewGenericEvent(context.Background(), nil, "", "", headers, map[string]string{"a": "1"}, 200)

	headers["Content-Type"] = "text/plain" // the caller's map
	ev.GetHeaders()["X-Injected"] = "1"    // the returned map
	ev.GetFields()["b"] = "2"
	if ev.GetContentType() != "application/json" || ev.GetHeader("X-Injected") != "" || ev.GetField("b") != "" {
		t.Errorf("event was modified from outside: headers=%v fields=%v", ev.GetHeaders(), ev.GetFields())
	}
	// Header lookup ignores case.
	if ev.GetHeader("content-type") != "application/json" {
		t.Error("header lookup must be case-insensitive")
	}
}
