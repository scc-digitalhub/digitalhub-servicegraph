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
)

// EventVars returns the variables of an expression evaluated over ev:
//
//   - body: the body of the event (see DecodeBody);
//   - headers: its headers, with lower-case names;
//   - fields: its query parameters;
//   - status: its status;
//   - content_type: its content type;
//   - id: its ID;
//   - origin: the request the event descends from, as a map with the keys id,
//     method, url, path, headers (lower-case names) and fields. An event that
//     did not enter the graph through a source is its own origin.
//
// The body is decoded when the expression first uses it, and at most once.
// The returned map belongs to one evaluation: it must not be shared between
// goroutines.
func EventVars(ev streams.Event) map[string]any {
	return map[string]any{
		VarBody:        lazyBody(ev),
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
			results := make([]any, len(values))
			for i, v := range values {
				var decoded any
				var err error
				switch value := v.(type) {
				case nil:
					continue
				case streams.Event:
					decoded, err = DecodeBody(value.GetBody(), value.GetContentType())
				case []byte:
					decoded, err = DecodeBody(value, "")
				case string:
					decoded, err = DecodeBody([]byte(value), "")
				default:
					err = fmt.Errorf("unsupported value of type %T", v)
				}
				if err != nil {
					return types.NewErr("result %d: %v", i, err)
				}
				results[i] = decoded
			}
			return types.DefaultTypeAdapter.NativeToValue(results)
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

// lazyBody returns a binding that decodes the body of ev on first use.
func lazyBody(ev streams.Event) func() ref.Val {
	return func() ref.Val {
		decoded, err := DecodeBody(ev.GetBody(), ev.GetContentType())
		if err != nil {
			return types.NewErr("%v", err)
		}
		return types.DefaultTypeAdapter.NativeToValue(decoded)
	}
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

// DecodeBody turns the body of an event into the value expressions see:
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
