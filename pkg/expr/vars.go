// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package expr

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime"
	"strings"
	"unicode/utf8"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"github.com/ohler55/ojg/oj"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
)

// EventVars returns the variables of an expression evaluated over ev:
//
//   - body: the content of the event: an image or an audio buffer when the
//     event carries one (see BodyValue), its decoded body otherwise (see
//     DecodeBody);
//   - parts: the named parts of the event, by name;
//   - headers: its headers, with lower-case names;
//   - fields: its query parameters;
//   - status: its status;
//   - content_type: its content type;
//   - id: its ID;
//   - origin: the request the event descends from, as a map with the keys id,
//     method, url, path, headers (lower-case names) and fields. An event that
//     did not enter the graph through a source is its own origin.
//
// The body and the parts are decoded when an expression first uses them, and
// at most once per event, whatever the number of expressions and nodes that
// use them. The returned map belongs to one evaluation: it must not be
// shared between goroutines.
func EventVars(ev streams.Event) map[string]any {
	return map[string]any{
		VarBody:        func() ref.Val { return BodyValue(ev) },
		VarParts:       func() ref.Val { return partsValue(ev) },
		VarHeaders:     lowerKeys(ev.GetHeaders()),
		VarFields:      nonNil(ev.GetFields()),
		VarStatus:      int64(ev.GetStatus()),
		VarContentType: ev.GetContentType(),
		VarID:          string(ev.GetID()),
		VarOrigin:      originOf(ev),
	}
}

// EvalEvent evaluates the program over ev (see EventVars), in the context of
// ev, and returns the result as the body of an event (see EvalBody).
func (p *Program) EvalEvent(ev streams.Event) (body []byte, contentType string, err error) {
	return p.EvalBody(ev.GetContext(), EventVars(ev))
}

// MergeVars returns the variables of an expression that merges the results of
// the branches of an ensemble:
//
//   - results: the bodies of the branch results (see DecodeBody), in branch
//     order; null for a branch that did not contribute;
//   - id and origin, as in EventVars, of the event the branches processed.
//
// Elements of values that are not events are decoded as bodies without a
// content type.
func MergeVars(values []any) map[string]any {
	var first streams.Event
	for _, v := range values {
		if ev, ok := v.(streams.Event); ok && ev != nil {
			first = ev
			break
		}
	}
	vars := map[string]any{
		VarResults: func() ref.Val {
			results := make([]ref.Val, len(values))
			for i, v := range values {
				var result ref.Val
				switch value := v.(type) {
				case nil:
					result = types.NullValue
				case streams.Event:
					result = BodyValue(value)
				case []byte:
					result = decodedValue(DecodeBody(value, ""))
				case string:
					result = decodedValue(DecodeBody([]byte(value), ""))
				default:
					result = types.NewErr("unsupported value of type %T", v)
				}
				if types.IsError(result) {
					return types.NewErr("result %d: %v", i, result)
				}
				results[i] = result
			}
			return types.NewRefValList(types.DefaultTypeAdapter, results)
		},
		VarID:     "",
		VarOrigin: map[string]any{},
	}
	if first != nil {
		vars[VarID] = string(first.GetID())
		vars[VarOrigin] = originOf(first)
	}
	return vars
}

// bodyKey and partKey are the keys under which the decoded body and the
// decoded named parts of an event are cached (see streams.Memo).
type bodyKey struct{}
type partKey struct{ name string }

// decoded is a cached result of DecodeBody.
type decoded struct {
	value any
	err   error
}

// decodedValue returns the result of DecodeBody as a CEL value.
func decodedValue(value any, err error) ref.Val {
	if err != nil {
		return types.NewErr("%v", err)
	}
	return types.DefaultTypeAdapter.NativeToValue(value)
}

// BodyValue returns the content of ev as the CEL value of the "body"
// variable:
//
//   - an image, when the event carries one or its content type is an image
//     type ("image/..."): body.width, body.height, bytes(body), pixels(body);
//   - an audio buffer or a tensor, when the event carries one;
//   - otherwise its body, decoded according to its content type (see
//     DecodeBody).
//
// The decoded body is cached on the event: an event that passes several
// expressions, in one node or in several, is decoded once. The cached value
// is shared and never modified.
func BodyValue(ev streams.Event) ref.Val {
	switch main := streams.MainPart(ev).(type) {
	case *payload.Image, *payload.Audio, *payload.Tensor, *payload.List:
		return newPartValue(main)
	}
	if img := payload.ImageOf(ev); img != nil {
		return newPartValue(img)
	}
	cached := streams.Memo(ev, bodyKey{}, func() any {
		value, err := DecodeBody(ev.GetBody(), ev.GetContentType())
		return decoded{value: value, err: err}
	}).(decoded)
	return decodedValue(cached.value, cached.err)
}

// partsValue returns the named parts of ev as the CEL value of the "parts"
// variable: images, audio buffers and tensors as they are, other parts
// decoded according to their content type, like a body.
func partsValue(ev streams.Event) ref.Val {
	named := streams.NamedParts(ev)
	values := make(map[ref.Val]ref.Val, len(named))
	for name, part := range named {
		values[types.String(name)] = partAsValue(ev, name, part)
	}
	return types.NewRefValMap(types.DefaultTypeAdapter, values)
}

func partAsValue(ev streams.Event, name string, part streams.Part) ref.Val {
	switch part.(type) {
	case *payload.Image, *payload.Audio, *payload.Tensor, *payload.List:
		return newPartValue(part)
	}
	if strings.HasPrefix(payload.MediaType(part.ContentType()), "image/") {
		// Bytes that are an image: wrapped once per event, so that the
		// decoded form is shared.
		img := streams.Memo(ev, partKey{name}, func() any {
			data, err := part.Bytes()
			if err != nil {
				return err
			}
			return payload.NewEncodedImage(data, part.ContentType())
		})
		if err, failed := img.(error); failed {
			return types.NewErr("part %q: %v", name, err)
		}
		return newPartValue(img.(*payload.Image))
	}
	cached := streams.Memo(ev, partKey{name}, func() any {
		data, err := part.Bytes()
		if err != nil {
			return decoded{err: err}
		}
		value, err := DecodeBody(data, part.ContentType())
		return decoded{value: value, err: err}
	}).(decoded)
	if cached.err != nil {
		return types.NewErr("part %q: %v", name, cached.err)
	}
	return types.DefaultTypeAdapter.NativeToValue(cached.value)
}

// originOf returns the origin of ev as the value of the "origin" variable.
func originOf(ev streams.Event) map[string]any {
	if origin := ev.GetOrigin(); origin != nil {
		return map[string]any{
			"id":      string(origin.ID),
			"method":  origin.Method,
			"url":     origin.URL,
			"path":    origin.Path,
			"headers": lowerKeys(origin.Headers),
			"fields":  nonNil(origin.Fields),
		}
	}
	return map[string]any{
		"id":      string(ev.GetID()),
		"method":  ev.GetMethod(),
		"url":     ev.GetURL(),
		"path":    ev.GetPath(),
		"headers": lowerKeys(ev.GetHeaders()),
		"fields":  nonNil(ev.GetFields()),
	}
}

// lowerKeys returns a copy of headers with lower-case names, so that an
// expression does not depend on how a header was capitalised on the wire.
func lowerKeys(headers map[string]string) map[string]string {
	out := make(map[string]string, len(headers))
	for name, value := range headers {
		out[strings.ToLower(name)] = value
	}
	return out
}

func nonNil(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// DecodeBody turns a body into the value expressions see (BodyValue, which
// expressions use, first recognises images):
//
//   - an empty body is null;
//   - a JSON content type ("application/json", "...+json"): the decoded JSON
//     value. Numbers are doubles. A body that is not valid JSON is an error;
//   - a text content type other than "text/plain" ("text/csv", ...): a
//     string;
//   - another known media content type (image, audio, video,
//     "application/octet-stream"): bytes;
//   - "text/plain", any other content type, or none: the decoded JSON value
//     when the body is a JSON object or array, else a string when it is valid
//     UTF-8, else bytes. Callers and services often send JSON without
//     declaring it, and "text/plain" is what servers call a body they were
//     not told the type of.
func DecodeBody(body []byte, contentType string) (any, error) {
	if len(body) == 0 {
		return nil, nil
	}
	mediaType := contentType
	if parsed, _, err := mime.ParseMediaType(contentType); err == nil {
		mediaType = parsed
	}
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	switch {
	case mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"):
		value, err := parseJSON(body)
		if err != nil {
			return nil, fmt.Errorf("the body is not valid JSON: %w", err)
		}
		return value, nil
	case strings.HasPrefix(mediaType, "text/") && mediaType != "text/plain":
		return string(body), nil
	case strings.HasPrefix(mediaType, "image/"), strings.HasPrefix(mediaType, "audio/"),
		strings.HasPrefix(mediaType, "video/"), mediaType == "application/octet-stream":
		return body, nil
	}
	if trimmed := bytes.TrimLeft(body, " \t\r\n"); len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
		if value, err := parseJSON(body); err == nil {
			return value, nil
		}
	}
	if utf8.Valid(body) {
		return string(body), nil
	}
	return body, nil
}

// parseJSON decodes a JSON document into nil, bool, float64, string, []any
// and map[string]any values. Every number is a float64, as JSON does not tell
// integers from other numbers.
func parseJSON(body []byte) (any, error) {
	// This parser is about twice as fast as encoding/json on the bodies a
	// graph carries (a few fields and a long base64 string); it returns
	// integers as int64, which doubles converts.
	value, err := oj.Parse(body)
	if err != nil {
		return nil, err
	}
	return doubles(value), nil
}

// doubles replaces, in place, the integers of a decoded JSON document by
// float64 values.
func doubles(value any) any {
	switch v := value.(type) {
	case int64:
		return float64(v)
	case json.Number:
		// A number too large for an int64.
		if f, err := v.Float64(); err == nil {
			return f
		}
		return v.String()
	case []any:
		for i, element := range v {
			switch element.(type) {
			case int64, json.Number, []any, map[string]any:
				v[i] = doubles(element)
			}
		}
	case map[string]any:
		for key, element := range v {
			switch element.(type) {
			case int64, json.Number, []any, map[string]any:
				v[key] = doubles(element)
			}
		}
	}
	return value
}
