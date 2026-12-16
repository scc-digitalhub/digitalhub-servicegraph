// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package transform

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/jpeg"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// frame returns an event carrying a decoded video frame, as the RTSP source
// produces for an H.264 stream, and the frame.
func frame(t *testing.T) (streams.Event, *payload.Image) {
	t.Helper()
	img, err := payload.NewI420Image(make([]byte, 16*8*3/2), 16, 8, 80)
	require.NoError(t, err)
	ev, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(img).
		AddHeader("Content-Type", "image/jpeg").AddHeader("X-Frame-Number", "4").Build()
	require.NoError(t, err)
	return streams.Admit(ev).(streams.Event), img
}

// A node that keeps the frame under a name, for a later node, and sets a
// header does not encode the frame: it is passed on as it is.
func TestTransform_KeepsAFrameAsANamedPart(t *testing.T) {
	in, img := frame(t)
	out := newNode(t, map[string]any{
		"parts":   map[string]any{"image": `body`, "size": `{"width": body.width, "height": body.height}`},
		"headers": map[string]any{"X-Width": `body.width`},
	}).process(in)

	// (Reading the body of the result would encode the frame.)
	require.Equal(t, 200, out.GetStatus())
	assert.Same(t, img, streams.MainPart(out), "the content is passed on unchanged")
	parts := streams.NamedParts(out)
	require.Len(t, parts, 2)
	assert.Same(t, img, parts["image"])
	size, err := parts["size"].Bytes()
	require.NoError(t, err)
	assert.JSONEq(t, `{"width": 16, "height": 8}`, string(size))
	assert.Equal(t, "application/json", parts["size"].ContentType())
	assert.Equal(t, "16", out.GetHeader("X-Width"))
	assert.Equal(t, "4", out.GetHeader("X-Frame-Number"))
	assert.False(t, img.IsEncoded(), "nothing here needs the frame as a JPEG")
	assert.Empty(t, streams.NamedParts(in), "the incoming event is not modified")

	// The body of the result is still the frame as a JPEG, for whoever reads
	// it.
	assert.Equal(t, "image/jpeg", out.GetContentType())
	assert.NotEmpty(t, out.GetBody())
	assert.True(t, img.IsEncoded())
}

// The parts set by a node reach the nodes after it, which can make one of
// them the content again.
func TestTransform_PartsTravelAndComeBack(t *testing.T) {
	in, img := frame(t)
	kept := newNode(t, map[string]any{"parts": map[string]any{"image": `body`}}).process(in)

	// What a detector would answer: a new event derived from the one it got.
	detected, err := streams.Derive(kept).WithBody([]byte(`{"detections": [{"label": "dog", "score": 0.9}]}`)).
		AddHeader("Content-Type", "application/json").Build()
	require.NoError(t, err)

	described := newNode(t, map[string]any{
		"expr": `{"labels": body.detections.map(d, d.label), "width": parts.image.width}`,
	}).process(detected)
	require.Equal(t, 200, described.GetStatus(), string(described.GetBody()))
	assert.JSONEq(t, `{"labels": ["dog"], "width": 16}`, string(described.GetBody()))
	assert.Same(t, img, streams.NamedParts(described)["image"], "the part is still carried")

	restored := newNode(t, map[string]any{"expr": `parts.image`, "parts": map[string]any{"detections": `body.detections`}}).process(detected)
	require.Equal(t, 200, restored.GetStatus())
	assert.Same(t, img, streams.MainPart(restored), "the frame is the content again, still not encoded")
	assert.Equal(t, "image/jpeg", restored.GetContentType())
	assert.False(t, img.IsEncoded())
	detections, err := streams.NamedParts(restored)["detections"].Bytes()
	require.NoError(t, err)
	assert.JSONEq(t, `[{"label": "dog", "score": 0.9}]`, string(detections))

	// A tensor made from the frame becomes the content, with its JSON form
	// as the body.
	tensor := newNode(t, map[string]any{"expr": `pixels(parts.image, "gray")`}).process(detected)
	require.Equal(t, 200, tensor.GetStatus(), string(tensor.GetBody()))
	main, ok := streams.MainPart(tensor).(*payload.Tensor)
	require.True(t, ok)
	assert.Equal(t, []int64{8, 16, 1}, main.Shape())
	assert.Equal(t, "application/json", tensor.GetContentType())
	assert.False(t, img.IsEncoded())
}

// Bytes kept as a part have no type of their own.
func TestTransform_PartFromBytes(t *testing.T) {
	out := newNode(t, map[string]any{"parts": map[string]any{"blob": `base64.decode(body.data)`, "text": `body.note`}}).
		process(request(t, `{"data": "aGk=", "note": "hello"}`, "application/json"))
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	parts := streams.NamedParts(out)
	blob, _ := parts["blob"].Bytes()
	assert.Equal(t, "hi", string(blob))
	assert.Equal(t, "application/octet-stream", parts["blob"].ContentType())
	assert.Equal(t, "text/plain", parts["text"].ContentType())
	assert.JSONEq(t, `{"data": "aGk=", "note": "hello"}`, string(out.GetBody()), "the body is passed on")

	failed := newNode(t, map[string]any{"parts": map[string]any{"x": `body.missing`}}).process(request(t, `{}`, "application/json"))
	assert.Equal(t, 422, failed.GetStatus())
	assert.Contains(t, string(failed.GetBody()), `part \"x\"`)
}

// image(bytes) gives the content the content type of the image the bytes
// encode: a JSON request whose body becomes a JPEG is a JPEG event, not one
// labelled as JSON. Bytes that are not an image fail the event with 422.
func TestTransform_ImageFromBytesHasItsContentType(t *testing.T) {
	var encoded bytes.Buffer
	require.NoError(t, jpeg.Encode(&encoded, image.NewGray(image.Rect(0, 0, 8, 4)), nil))
	body := `{"image_b64": "` + base64.StdEncoding.EncodeToString(encoded.Bytes()) + `", "other": "aGk="}`
	node := newNode(t, map[string]any{"expr": `image(base64.decode(body.image_b64))`})

	out := node.process(request(t, body, "application/json"))
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.Equal(t, "image/jpeg", out.GetContentType())
	assert.Equal(t, encoded.Bytes(), out.GetBody())

	failed := newNode(t, map[string]any{"expr": `image(base64.decode(body.other))`}).
		process(request(t, body, "application/json"))
	assert.Equal(t, 422, failed.GetStatus())
	assert.Contains(t, string(failed.GetBody()), "not a supported image")
}
