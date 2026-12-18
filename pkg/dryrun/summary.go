// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package dryrun

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
)

// describeAny describes an element of a flow in one line.
func describeAny(element any) string {
	if ev, ok := element.(streams.Event); ok && ev != nil {
		return describe(ev)
	}
	if element == nil {
		return ""
	}
	return fmt.Sprintf("%T", element)
}

// describe says in one line what an event holds: its content by its form (a
// picture by its size, a tensor by its name, type and shape, JSON by its
// structure, with the values left out), then its named parts. An error event
// is its status and message.
func describe(ev streams.Event) string {
	if ev.GetStatus() >= 400 {
		return fmt.Sprintf("error %d: %s", ev.GetStatus(), errorText(ev))
	}
	var content string
	if part := streams.MainPart(ev); part != nil {
		content = describePart(part)
	} else {
		content = describeBody(ev.GetBody(), ev.GetContentType())
	}
	if parts := streams.NamedParts(ev); len(parts) > 0 {
		names := make([]string, 0, len(parts))
		for name := range parts {
			names = append(names, name)
		}
		sort.Strings(names)
		content += ", parts: " + strings.Join(names, ", ")
	}
	return content
}

func describePart(part streams.Part) string {
	switch p := part.(type) {
	case *payload.Image:
		if width, height, err := p.Size(); err == nil {
			return fmt.Sprintf("%s %dx%d", p.ContentType(), width, height)
		}
		return p.ContentType() + " (not a picture that can be read)"
	case *payload.Audio:
		return fmt.Sprintf("audio %d Hz, %d bit, %d channel(s), %.2f s", p.SampleRate(), p.BitDepth(), p.Channels(), p.Duration().Seconds())
	case *payload.Tensor:
		return fmt.Sprintf("tensor %s %s %v", p.Name(), p.DataType(), p.Shape())
	case *payload.List:
		if p.Len() == 0 {
			return "list [0]"
		}
		return fmt.Sprintf("list [%d] of %s", p.Len(), describePart(p.Items()[0]))
	}
	data, err := part.Bytes()
	if err != nil {
		return part.ContentType()
	}
	return describeBody(data, part.ContentType())
}

func describeBody(body []byte, contentType string) string {
	mediaType := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	switch {
	case len(body) == 0:
		return "empty"
	case strings.HasPrefix(mediaType, "image/"):
		return describePart(payload.NewEncodedImage(body, mediaType))
	}
	var value any
	if json.Unmarshal(body, &value) == nil {
		switch value.(type) {
		case map[string]any, []any:
			return "json " + shape(value, 0)
		}
		if mediaType == "application/json" {
			return "json " + shape(value, 0)
		}
	}
	if utf8.Valid(body) && (textual(mediaType) || mediaType == "") {
		return "text " + quote(string(body))
	}
	if mediaType == "" {
		mediaType = "bytes"
	}
	return fmt.Sprintf("%s (%d bytes)", mediaType, len(body))
}

// shape describes a JSON value by its structure: the keys of an object, the
// length of a list and the structure of its first element, and no values but
// short ones at the top.
func shape(value any, depth int) string {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		if depth >= 2 {
			return "{" + strings.Join(keys, ", ") + "}"
		}
		fields := make([]string, len(keys))
		for i, key := range keys {
			switch item := v[key].(type) {
			case map[string]any, []any:
				fields[i] = key + ": " + shape(item, depth+1)
			default:
				fields[i] = key
			}
		}
		return "{" + strings.Join(fields, ", ") + "}"
	case []any:
		if len(v) == 0 {
			return "[0]"
		}
		switch v[0].(type) {
		case map[string]any, []any:
			return fmt.Sprintf("[%d] of %s", len(v), shape(v[0], depth+1))
		}
		return fmt.Sprintf("[%d]", len(v))
	case string:
		return quote(v)
	case nil:
		return "null"
	}
	return fmt.Sprint(value)
}

func quote(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 80 {
		cut := 80
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + "..."
	}
	return `"` + text + `"`
}

// errorText returns the message of an error event: the "error" of its JSON
// body, as the application writes it and most services do, or the body.
func errorText(ev streams.Event) string {
	body := ev.GetBody()
	var document map[string]any
	if json.Unmarshal(body, &document) == nil {
		switch message := document["error"].(type) {
		case string:
			return message
		case map[string]any:
			if text, ok := message["message"].(string); ok {
				return text
			}
		}
	}
	text := strings.Join(strings.Fields(string(body)), " ")
	if len(text) > 300 {
		text = text[:300] + "..."
	}
	return text
}
