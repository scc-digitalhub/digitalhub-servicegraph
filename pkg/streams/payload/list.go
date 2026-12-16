// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package payload

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
)

// List is a part made of several parts of one kind in a fixed order: the
// crops of an image, say. An operation that works on one image works on each
// element of a list of images.
type List struct {
	items []streams.Part

	jsonOnce sync.Once
	json     []byte
	jsonErr  error
}

var _ streams.Part = (*List)(nil)

// rawElement returns bytes of a content type as an element of a JSON array,
// by the rules expressions read a body with: a JSON document (declared, or
// an object or array that is not declared as anything else) as it is, text
// as a string, an empty value as null, anything else as base64.
func rawElement(data []byte, contentType string) []byte {
	if len(data) == 0 {
		return []byte("null")
	}
	mediaType := MediaType(contentType)
	declaredJSON := mediaType == ContentTypeJSON || strings.HasSuffix(mediaType, "+json")
	undeclared := mediaType == "" || mediaType == "text/plain"
	if declaredJSON || undeclared {
		trimmed := bytes.TrimLeft(data, " \t\r\n")
		looksStructured := len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[')
		if (declaredJSON || looksStructured) && json.Valid(data) {
			return data
		}
	}
	if (strings.HasPrefix(mediaType, "text/") || mediaType == "" || declaredJSON) && utf8.Valid(data) {
		text, _ := json.Marshal(string(data))
		return text
	}
	encoded, _ := json.Marshal(data) // a base64 string
	return encoded
}

// NewList returns a list of the given parts. The slice must not be modified
// afterwards. An element that holds bytes of an image content type becomes
// an image here, once: every reader of the list then shares its decoded form.
func NewList(items []streams.Part) *List {
	converted, copied := items, false
	for i, item := range items {
		raw, isRaw := item.(*Raw)
		if !isRaw {
			continue
		}
		if img := AsImage(raw); img != nil {
			if !copied {
				// Copied before the first change: the slice is the caller's.
				converted, copied = append([]streams.Part(nil), items...), true
			}
			converted[i] = img
		}
	}
	return &List{items: converted}
}

// Items returns the elements of the list. The result must not be modified.
func (l *List) Items() []streams.Part { return l.items }

// Len is the number of elements.
func (l *List) Len() int { return len(l.items) }

func (l *List) ContentType() string { return ContentTypeJSON }

// Bytes returns the list as a JSON array, produced on first use: a tensor is
// its JSON object, a nested list an array, a JSON document itself, a text a
// string, and any other element (an image, an audio buffer, bytes) its
// serialized form as a base64 string.
func (l *List) Bytes() ([]byte, error) {
	l.jsonOnce.Do(func() {
		var buf bytes.Buffer
		buf.WriteByte('[')
		for i, item := range l.items {
			if i > 0 {
				buf.WriteByte(',')
			}
			data, err := item.Bytes()
			if err != nil {
				l.jsonErr = err
				return
			}
			switch part := item.(type) {
			case *Tensor, *List:
				buf.Write(data)
			case *Raw:
				buf.Write(rawElement(data, part.ContentType()))
			default:
				buf.WriteByte('"')
				buf.WriteString(base64.StdEncoding.EncodeToString(data))
				buf.WriteByte('"')
			}
		}
		buf.WriteByte(']')
		l.json = buf.Bytes()
	})
	return l.json, l.jsonErr
}
