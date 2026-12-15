// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package streams

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// ErrUnsupported is returned when an unsupported interface on the event is called
var ErrUnsupported = errors.New("event does not support this interface")

// ErrTypeConversion is returned when a type conversion for headers / fields fails
var ErrTypeConversion = errors.New("cannot convert to this type")

type ID string

// Event allows access to the concrete event
type Event interface {

	// GetID returns the ID of the event
	GetID() ID

	// SetID sets the ID of the event
	SetID(ID)

	// GetContentType returns the content type of the body
	GetContentType() string

	// GetBody returns the body of the event
	GetBody() []byte

	// GetBodyObject returns the body of the event as an object
	GetBodyObject() interface{}

	// GetHeader returns the header by name as an string
	GetHeader(string) string

	// GetHeaders loads all headers into a map of string / string
	GetHeaders() map[string]string

	// GetField returns the field by name as an string
	GetField(string) string

	// GetFields loads all fields into a map of string / string
	GetFields() map[string]string

	// GetTimestamp returns when the event originated
	GetTimestamp() time.Time

	// GetPath returns the path of the event
	GetPath() string

	// GetURL returns the URL of the event
	GetURL() string

	// GetMethod returns the method of the event, if applicable
	GetMethod() string

	// GetTopic returns the topic of the event
	GetTopic() string

	// GetStatus returns the status of the event, if applicable
	GetStatus() int

	// GetContext returns the context of the event
	GetContext() context.Context

	// GetOrigin returns the description of the request (or source message)
	// this event descends from, or nil if the event did not enter a flow
	// through a source. The returned value is shared and must not be modified.
	GetOrigin() *Origin
}

// EventIDHeader is the header in which the ID of the event being processed is
// sent to the services called on its behalf, and returned to the caller of a
// request/reply source. It lets service logs, servicegraph's error log and
// the caller's own records be matched.
const EventIDHeader = "X-Event-Id"

// Origin describes the request (or source message) that started the
// processing of an event. It is captured once, when the event enters the
// flow, and shared by every event derived from it, so a node deep in the flow
// can still see what the caller originally sent even though the event body and
// headers have since been replaced by the responses of earlier nodes.
//
// An Origin is immutable: its maps must not be modified.
type Origin struct {
	// ID is the ID of the source event; all events derived from it carry it.
	ID ID
	// Timestamp is when the source event was created.
	Timestamp time.Time
	// Method, URL and Path of the source request, when applicable.
	Method string
	URL    string
	Path   string
	// Headers of the source request (or the metadata headers of a stream
	// source, e.g. X-Frame-Number).
	Headers map[string]string
	// Fields are the query parameters of the source request.
	Fields map[string]string
}

// Header returns the origin header with the given name (case-insensitive).
func (o *Origin) Header(name string) string {
	if o == nil {
		return ""
	}
	return lookupHeader(o.Headers, name)
}

var (
	idPrefix  = newIDPrefix()
	idCounter atomic.Uint64
)

func newIDPrefix() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(b[:])
}

// NewID returns an event ID that is unique within the process (and, thanks to
// a random per-process prefix, across restarts and replicas for practical
// purposes).
func NewID() ID {
	return ID(idPrefix + "-" + strconv.FormatUint(idCounter.Add(1), 36))
}

// lookupHeader finds a header by name, ignoring case.
func lookupHeader(headers map[string]string, name string) string {
	if v, ok := headers[name]; ok {
		return v
	}
	for k, v := range headers {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

type GenericEvent struct {
	Event
	id        ID
	body      []byte
	method    string
	url       *url.URL
	headers   map[string]string
	fields    map[string]string
	status    int
	context   context.Context
	timestamp time.Time
	origin    *Origin
	// main, when set, is the content of the event in typed form; body is
	// then nil and GetBody serializes main on demand. parts are the named
	// parts the event carries next to its content. See Part.
	main  Part
	parts map[string]Part
	// memo caches values derived from the event (see Memo).
	memo memoTable
}

var _ Event = (*GenericEvent)(nil)

// NewGenericEvent creates an event with a fresh ID and the current time as its
// timestamp. The header and field maps are copied.
//
// An event is immutable once created: nodes never modify the event they
// receive (it may be shared between ensemble branches) but create a new one
// with Derive, which carries the ID, origin and timestamp of its parent.
func NewGenericEvent(ctx context.Context, body []byte, rawUrl string, method string, headers, fields map[string]string, status int) (*GenericEvent, error) {
	event := &GenericEvent{status: status, context: ctx}
	event.body = body
	event.method = method
	parsed, err := url.Parse(rawUrl)
	if err != nil {
		return nil, err
	}
	event.url = parsed
	event.headers = make(map[string]string, len(headers))
	maps.Copy(event.headers, headers)
	event.fields = make(map[string]string, len(fields))
	maps.Copy(event.fields, fields)
	if event.status == 0 {
		event.status = 200
	}
	event.id = NewID()
	event.timestamp = time.Now()
	return event, nil
}

// GetID returns the ID of the event
func (ae *GenericEvent) GetID() ID {
	return ae.id
}

// SetID sets the ID of the event. It must only be called by the code that
// created the event, before the event is handed to a flow.
func (ae *GenericEvent) SetID(id ID) {
	ae.id = id
}

// GetOrigin returns the origin shared by this event and its ancestors.
func (ae *GenericEvent) GetOrigin() *Origin {
	return ae.origin
}

// generic gives Admit and Inherit access to the envelope fields of any event
// type that embeds GenericEvent.
func (ae *GenericEvent) generic() *GenericEvent {
	return ae
}

type envelope interface {
	generic() *GenericEvent
}

// Admit prepares a source event for processing: it makes sure the event has
// an ID and records its Origin (a snapshot of the request as the source
// received it). It is called once, where events enter a flow, before the event
// is shared with any other goroutine. Elements that are not events, and events
// that were already admitted, are returned unchanged.
func Admit(element any) any {
	ev, ok := element.(Event)
	if !ok || ev == nil {
		return element
	}
	env, ok := element.(envelope)
	if !ok {
		return element
	}
	g := env.generic()
	if g == nil {
		return element
	}
	if g.id == "" {
		g.id = NewID()
	}
	if g.origin == nil {
		g.origin = &Origin{
			ID:        g.id,
			Timestamp: ev.GetTimestamp(),
			Method:    ev.GetMethod(),
			URL:       ev.GetURL(),
			Path:      ev.GetPath(),
			Headers:   maps.Clone(ev.GetHeaders()),
			Fields:    maps.Clone(ev.GetFields()),
		}
	}
	return element
}

// Inherit marks child as a continuation of parent: it takes over the parent's
// ID, origin and timestamp, so the two can be correlated (for example when
// the results of ensemble branches are joined). It returns child. Events that
// do not embed GenericEvent are returned unchanged.
//
// Like SetID it must only be applied to an event that has not been handed to
// a flow yet.
func Inherit(child Event, parent Event) Event {
	if child == nil || parent == nil {
		return child
	}
	env, ok := child.(envelope)
	if !ok {
		return child
	}
	g := env.generic()
	if g == nil {
		return child
	}
	if id := parent.GetID(); id != "" {
		g.id = id
	}
	g.origin = parent.GetOrigin()
	g.timestamp = parent.GetTimestamp()
	// The named parts travel with the event; a part the child carries under
	// the same name replaces the parent's.
	for name, part := range NamedParts(parent) {
		if _, own := g.parts[name]; own {
			continue
		}
		if g.parts == nil {
			g.parts = make(map[string]Part)
		}
		g.parts[name] = part
	}
	return child
}

// GetContentType returns the content type of the body: the Content-Type
// header, or else the content type of the event's main part.
func (ae *GenericEvent) GetContentType() string {
	if contentType := lookupHeader(ae.headers, "Content-Type"); contentType != "" {
		return contentType
	}
	if ae.main != nil {
		return ae.main.ContentType()
	}
	return ""
}

// GetBody returns the body of the event. For an event whose content is a
// typed part (see Part) it is the serialized form of that part, produced on
// first use; a part that cannot be serialized gives a nil body, and the
// failure is logged.
func (ae *GenericEvent) GetBody() []byte {
	if ae.body == nil && ae.main != nil {
		return SerializedPart(ae.main)
	}
	return ae.body
}

// GetBodyObject returns the body of the event as an object
func (ae *GenericEvent) GetBodyObject() interface{} {
	return ae.GetBody()
}

// GetHeader returns the header with the given name (case-insensitive)
func (ae *GenericEvent) GetHeader(key string) string {
	return lookupHeader(ae.headers, key)
}

// GetHeaders returns a copy of the event headers; modifying it does not
// affect the event.
func (ae *GenericEvent) GetHeaders() map[string]string {
	return maps.Clone(ae.headers)
}

// GetTimestamp returns when the event originated: for an event derived from
// another one this is the timestamp of the source event, not the time the
// derived event was built.
func (ae *GenericEvent) GetTimestamp() time.Time {
	if ae.timestamp.IsZero() {
		// Not created through NewGenericEvent (e.g. a zero value embedded in
		// a source event that does not override GetTimestamp).
		return time.Now()
	}
	return ae.timestamp
}

// GetPath returns the path of the event
func (ae *GenericEvent) GetPath() string {
	if ae.url == nil {
		return ""
	}
	return ae.url.Path
}

// GetURL returns the URL of the event
func (ae *GenericEvent) GetURL() string {
	if ae.url == nil {
		return ""
	}
	return ae.url.String()
}

// GetMethod returns the method of the event, if applicable
func (ae *GenericEvent) GetMethod() string {
	return ae.method
}

// GetField returns the field by name as an string
func (ae *GenericEvent) GetField(key string) string {
	if ae.fields != nil {
		return ae.fields[key]
	}
	return ""
}

// GetFields returns a copy of the event fields; modifying it does not affect
// the event.
func (ae *GenericEvent) GetFields() map[string]string {
	return maps.Clone(ae.fields)
}

// GetTopic returns the topic of the event
func (ae *GenericEvent) GetTopic() string {
	return ""
}

// GetStatus returns the status of the event, if applicable
func (ae *GenericEvent) GetStatus() int {
	return ae.status
}
func (ae *GenericEvent) GetContext() context.Context {
	return ae.context
}

// GenericEventBuilder provides a builder pattern for creating GenericEvent instances incrementally
type GenericEventBuilder struct {
	parent  Event
	ctx     context.Context
	body    []byte
	main    Part
	parts   map[string]Part
	rawUrl  string
	method  string
	headers map[string]string
	fields  map[string]string
	status  int
}

// NewGenericEventBuilder creates a new builder for GenericEvent with the required context
func NewGenericEventBuilder(ctx context.Context) *GenericEventBuilder {
	return &GenericEventBuilder{
		ctx:     ctx,
		headers: make(map[string]string),
		fields:  make(map[string]string),
		status:  200, // default status
	}
}

// Derive returns a builder for an event that continues the processing of
// parent: the built event carries the parent's ID, origin, timestamp and
// named parts (see Inherit) and its context, but none of its body, headers
// or status. Nodes
// use it for every event they emit in response to an input event - results
// and errors alike - so the output can be traced back to the input.
func Derive(parent Event) *GenericEventBuilder {
	ctx := context.Background()
	if parent != nil && parent.GetContext() != nil {
		ctx = parent.GetContext()
	}
	b := NewGenericEventBuilder(ctx)
	b.parent = parent
	return b
}

// WithBody sets the body of the event
func (b *GenericEventBuilder) WithBody(body []byte) *GenericEventBuilder {
	b.body = body
	b.main = nil
	return b
}

// WithMainPart makes a typed part the content of the event, in place of a
// body: GetBody then serializes the part on demand (see Part).
func (b *GenericEventBuilder) WithMainPart(part Part) *GenericEventBuilder {
	b.main = part
	b.body = nil
	return b
}

// AddPart attaches a named part to the event. A part with the same name
// inherited from the parent (see Derive) is replaced.
func (b *GenericEventBuilder) AddPart(name string, part Part) *GenericEventBuilder {
	if b.parts == nil {
		b.parts = make(map[string]Part)
	}
	b.parts[name] = part
	return b
}

// WithURL sets the URL of the event
func (b *GenericEventBuilder) WithURL(rawUrl string) *GenericEventBuilder {
	b.rawUrl = rawUrl
	return b
}

// WithMethod sets the HTTP method of the event
func (b *GenericEventBuilder) WithMethod(method string) *GenericEventBuilder {
	b.method = method
	return b
}

// WithHeaders sets the headers map of the event
func (b *GenericEventBuilder) WithHeaders(headers map[string]string) *GenericEventBuilder {
	if headers != nil {
		b.headers = headers
	} else {
		b.headers = make(map[string]string)
	}
	return b
}

// AddHeader adds a single header to the event
func (b *GenericEventBuilder) AddHeader(key, value string) *GenericEventBuilder {
	b.headers[key] = value
	return b
}

// WithFields sets the fields map of the event
func (b *GenericEventBuilder) WithFields(fields map[string]string) *GenericEventBuilder {
	if fields != nil {
		b.fields = fields
	} else {
		b.fields = make(map[string]string)
	}
	return b
}

// AddField adds a single field to the event
func (b *GenericEventBuilder) AddField(key, value string) *GenericEventBuilder {
	b.fields[key] = value
	return b
}

// WithStatus sets the status code of the event
func (b *GenericEventBuilder) WithStatus(status int) *GenericEventBuilder {
	b.status = status
	return b
}

// Build creates the GenericEvent instance
func (b *GenericEventBuilder) Build() (*GenericEvent, error) {
	event, err := NewGenericEvent(b.ctx, b.body, b.rawUrl, b.method, b.headers, b.fields, b.status)
	if err != nil {
		return nil, err
	}
	event.main = b.main
	if len(b.parts) > 0 {
		event.parts = maps.Clone(b.parts)
	}
	if b.parent != nil {
		Inherit(event, b.parent)
	}
	return event, nil
}

func NewEventFrom(ctx context.Context, value any) Event {
	switch body := value.(type) {
	case Event:
		return body
	case string:
		event, _ := NewGenericEvent(ctx, []byte(body), "", "", nil, nil, 200)
		return event
	case []byte:
		event, _ := NewGenericEvent(ctx, body, "", "", nil, nil, 200)
		return event
	default:
		event, _ := NewGenericEvent(ctx, []byte(fmt.Sprintf("%v", value)), "", "", nil, nil, 200)
		return event

	}
}

func ExtractContext(value any) context.Context {
	switch body := value.(type) {
	case Event:
		return body.GetContext()
	default:
		return context.Background()
	}
}

// NewErrorEvent builds an error event with the given status. The body is a
// JSON object of the form {"error": "<message>"}; the message is JSON-escaped
// so the body is always valid JSON regardless of the error text.
func NewErrorEvent(ctx context.Context, err error, status int) Event {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	return NewErrorEventWithMessage(ctx, msg, status)
}

// NewErrorEventWithMessage is like NewErrorEvent but takes the message directly.
func NewErrorEventWithMessage(ctx context.Context, msg string, status int) Event {
	body, _ := json.Marshal(map[string]string{"error": msg})
	headers := map[string]string{"Content-Type": "application/json"}
	event, _ := NewGenericEvent(ctx, body, "", "", headers, nil, status)
	return event
}

// NewErrorEventFrom builds an error event (see NewErrorEvent) that continues
// the processing of parent: it carries the parent's ID, origin, timestamp and
// context, so a failure can be correlated with the event that caused it.
func NewErrorEventFrom(parent Event, err error, status int) Event {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	ctx := context.Background()
	if parent != nil && parent.GetContext() != nil {
		ctx = parent.GetContext()
	}
	return Inherit(NewErrorEventWithMessage(ctx, msg, status), parent)
}

// IsError reports whether the stream element is an Event carrying an error
// status (>= 400). Non-event elements are never errors.
func IsError(element any) bool {
	ev, ok := element.(Event)
	return ok && ev != nil && ev.GetStatus() >= 400
}

// ErrorStatus returns the HTTP status code to report for an error event. Event
// statuses outside the 400-599 range are mapped to 502 (Bad Gateway).
func ErrorStatus(ev Event) int {
	status := ev.GetStatus()
	if status < 400 || status > 599 {
		return http.StatusBadGateway
	}
	return status
}

// ErrorBody returns the JSON body to report for an error event. A body that is
// already a JSON object is passed through unchanged (this preserves the error
// payload of an upstream service); any other body is wrapped as
// {"error": "<text>"}. An empty body yields the standard status text.
func ErrorBody(ev Event) []byte {
	body := bytes.TrimSpace(ev.GetBody())
	if len(body) > 0 && body[0] == '{' && json.Valid(body) {
		return body
	}
	msg := string(body)
	if msg == "" {
		msg = http.StatusText(ErrorStatus(ev))
	}
	out, _ := json.Marshal(map[string]string{"error": msg})
	return out
}

// ErrorReceiver is an optional capability of a Sink. A sink that returns true
// from ReceivesErrors is delivered error events (status >= 400) in-band, in
// addition to the copy sent to the graph's error sink. Request/reply sources
// use it so the caller that issued a request receives the failure instead of
// waiting for a timeout.
type ErrorReceiver interface {
	ReceivesErrors() bool
}
