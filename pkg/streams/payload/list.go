// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package payload

import (
	"bytes"
	"encoding/base64"
	"sync"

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

// NewList returns a list of the given parts. The slice must not be modified
// afterwards.
func NewList(items []streams.Part) *List {
	return &List{items: items}
}

// Items returns the elements of the list. The result must not be modified.
func (l *List) Items() []streams.Part { return l.items }

// Len is the number of elements.
func (l *List) Len() int { return len(l.items) }

func (l *List) ContentType() string { return ContentTypeJSON }

// Bytes returns the list as a JSON array, produced on first use: a tensor is
// its JSON object, a nested list an array, and any other element (an image,
// an audio buffer, bytes) its serialized form as a base64 string.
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
			switch item.(type) {
			case *Tensor, *List:
				buf.Write(data)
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
