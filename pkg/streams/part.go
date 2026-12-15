// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package streams

import (
	"log/slog"
	"maps"
	"sync"
)

// Part is a typed value an event carries: a decoded image, an audio buffer,
// a tensor, or plain bytes of a known content type (see package payload for
// the implementations).
//
// A part is immutable and safe for concurrent use: an event, and so its
// parts, may be shared by several ensemble branches. A part converts between
// its forms (decoded and serialized) on demand, and each conversion happens
// at most once.
//
// An event has at most one main part, which is its content, and any number
// of named parts next to it. A node replaces the content of the events it
// processes; the named parts travel with the event from node to node, like
// its ID and origin (see Inherit), so that a later node can still use, say,
// the image an earlier node sent to a detector.
type Part interface {
	// ContentType is the content type of the serialized form.
	ContentType() string
	// Bytes returns the serialized form of the part: what a service or a
	// sink receives. The result must not be modified.
	Bytes() ([]byte, error)
}

// PartCarrier is implemented by events that can carry parts.
type PartCarrier interface {
	// MainPart returns the typed content of the event, or nil when the
	// content of the event is only its body.
	MainPart() Part
	// NamedParts returns the named parts of the event. The map must not be
	// modified.
	NamedParts() map[string]Part
}

// MainPart returns the typed content of the event, or nil.
func (ae *GenericEvent) MainPart() Part {
	return ae.main
}

// NamedParts returns the named parts of the event. The map must not be
// modified.
func (ae *GenericEvent) NamedParts() map[string]Part {
	return ae.parts
}

// SetMainPart makes a typed part the content of the event. Like SetID it
// must only be called by the code that created the event, before the event
// is handed to a flow.
func (ae *GenericEvent) SetMainPart(part Part) {
	ae.main = part
	ae.body = nil
}

// MainPart returns the typed content of ev, or nil when ev has none or is
// not a PartCarrier.
func MainPart(ev Event) Part {
	if carrier, ok := ev.(PartCarrier); ok && carrier != nil {
		return carrier.MainPart()
	}
	return nil
}

// NamedParts returns the named parts of ev (nil when it has none). The map
// must not be modified.
func NamedParts(ev Event) map[string]Part {
	if carrier, ok := ev.(PartCarrier); ok && carrier != nil {
		return carrier.NamedParts()
	}
	return nil
}

// ClonedParts returns a copy of the named parts of ev that the caller may
// modify.
func ClonedParts(ev Event) map[string]Part {
	return maps.Clone(NamedParts(ev))
}

// SerializedPart returns the serialized form of part, or nil when it cannot
// be produced; the failure is logged.
func SerializedPart(part Part) []byte {
	body, err := part.Bytes()
	if err != nil {
		slog.Error("The content of an event cannot be serialized", slog.String("content_type", part.ContentType()), slog.Any("error", err))
		return nil
	}
	return body
}

// memoTable caches values derived from an event. The zero value is ready to
// use.
type memoTable struct {
	mu      sync.Mutex
	entries map[any]*memoEntry
}

type memoEntry struct {
	once  sync.Once
	value any
}

func (t *memoTable) get(key any, build func() any) any {
	t.mu.Lock()
	if t.entries == nil {
		t.entries = make(map[any]*memoEntry)
	}
	entry := t.entries[key]
	if entry == nil {
		entry = &memoEntry{}
		t.entries[key] = entry
	}
	t.mu.Unlock()
	entry.once.Do(func() { entry.value = build() })
	return entry.value
}

// Memo returns the value build produces for key, computing it at most once
// per event: nodes use it for what they derive from an event and other nodes
// may need again, such as the decoded form of its body. The value is shared
// by every user of the event, on any goroutine, so it must not be modified.
// key should be of a type private to the caller.
//
// For an event that does not embed GenericEvent the value is built on every
// call.
func Memo(ev Event, key any, build func() any) any {
	if env, ok := ev.(envelope); ok && env != nil {
		if g := env.generic(); g != nil {
			return g.memo.get(key, build)
		}
	}
	return build()
}
