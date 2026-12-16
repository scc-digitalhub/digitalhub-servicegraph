// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// Package payload implements the typed parts events carry (see
// streams.Part): images, audio buffers, tensors and plain bytes.
//
// Parts are immutable and safe for concurrent use. A part keeps the forms it
// was given or asked for: an image built from a decoded frame is encoded only
// when something needs its bytes, an image built from a JPEG is decoded only
// when something needs its pixels, and either happens at most once.
package payload

import (
	"mime"
	"strings"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
)

// ContentTypeOctetStream is the content type of bytes that are nothing more
// specific.
const ContentTypeOctetStream = "application/octet-stream"

// Raw is a part made of bytes of a known content type: a JSON document, a
// text, or data this package has no type for.
type Raw struct {
	data        []byte
	contentType string
}

var _ streams.Part = (*Raw)(nil)

// NewRaw returns a part holding data, which must not be modified afterwards.
func NewRaw(data []byte, contentType string) *Raw {
	return &Raw{data: data, contentType: contentType}
}

func (r *Raw) ContentType() string    { return r.contentType }
func (r *Raw) Bytes() ([]byte, error) { return r.data, nil }

// MediaType returns the media type of a content type, in lower case and
// without parameters: "image/jpeg" for "Image/JPEG; q=0.9".
func MediaType(contentType string) string {
	if parsed, _, err := mime.ParseMediaType(contentType); err == nil {
		return parsed
	}
	return strings.ToLower(strings.TrimSpace(contentType))
}

// imageKey is the key under which the image of an event's body is cached
// (see streams.Memo).
type imageKey struct{}

// IsImageType reports whether a content type is an image type ("image/...").
func IsImageType(contentType string) bool {
	return strings.HasPrefix(MediaType(contentType), "image/")
}

// AsImage returns a part as an image: the part itself when it is an image,
// or an image built on its bytes when it is a raw part of an image content
// type ("image/..."). It returns nil for anything else, and for an empty raw
// part. A body with an image content type is an image wherever it comes from.
func AsImage(part streams.Part) *Image {
	switch p := part.(type) {
	case *Image:
		return p
	case *Raw:
		if IsImageType(p.contentType) && len(p.data) > 0 {
			return NewEncodedImage(p.data, p.contentType)
		}
	}
	return nil
}

// ImageOf returns the content of ev as an image: its main part when that is
// an image, or holds bytes of an image content type, or its body when its
// content type is an image type. In the last two cases the image is built
// once per event, so the nodes that use the image share its decoded form. It
// returns nil when the content of ev is not an image.
func ImageOf(ev streams.Event) *Image {
	if ev == nil {
		return nil
	}
	if main := streams.MainPart(ev); main != nil {
		switch part := main.(type) {
		case *Image:
			return part
		case *Raw:
			if !IsImageType(part.contentType) || len(part.data) == 0 {
				return nil
			}
			image, _ := streams.Memo(ev, imageKey{}, func() any {
				return AsImage(part)
			}).(*Image)
			return image
		}
		return nil
	}
	contentType := ev.GetContentType()
	if !IsImageType(contentType) {
		return nil
	}
	body := ev.GetBody()
	if len(body) == 0 {
		return nil
	}
	image, _ := streams.Memo(ev, imageKey{}, func() any {
		return NewEncodedImage(body, contentType)
	}).(*Image)
	return image
}
