// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package httpclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image/jpeg"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func frameEvent(t *testing.T) (streams.Event, *payload.Image) {
	t.Helper()
	img, err := payload.NewI420Image(make([]byte, 32*16*3/2), 32, 16, 80)
	require.NoError(t, err)
	ev, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(img).
		AddHeader("Content-Type", "image/jpeg").Build()
	require.NoError(t, err)
	return streams.Admit(ev).(streams.Event), img
}

// Without an input mapping the service receives the frame as a JPEG, encoded
// when the request is made.
func TestFrame_IsSentAsJPEG(t *testing.T) {
	hc, received, body := exprClient(t, map[string]any{}, `{"detections": []}`, "application/json")
	in, img := frameEvent(t)
	require.False(t, img.IsEncoded())

	out, _ := hc.call(in)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.Equal(t, "image/jpeg", received.Header.Get("Content-Type"))
	decoded, err := jpeg.Decode(bytes.NewReader(*body))
	require.NoError(t, err)
	assert.Equal(t, 32, decoded.Bounds().Dx())
	assert.True(t, img.IsEncoded())
}

// A request built by an expression that does not use the pixels as bytes
// does not encode the frame.
func TestFrame_IsNotEncodedForARequestThatDoesNotSendIt(t *testing.T) {
	hc, _, body := exprClient(t, map[string]any{
		"input_expr": `{"width": body.width, "height": body.height}`,
	}, `{"ok": true}`, "application/json")
	in, img := frameEvent(t)

	out, _ := hc.call(in)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.JSONEq(t, `{"width": 32, "height": 16}`, string(*body))
	assert.False(t, img.IsEncoded())
}

// The named parts of the event survive the call: the result carries them,
// and a later request can send one, as bytes or inside JSON.
func TestNamedPartsSurviveACall(t *testing.T) {
	in, img := frameEvent(t)
	withPart, err := streams.Derive(in).WithMainPart(img).AddHeader("Content-Type", "image/jpeg").AddPart("image", img).Build()
	require.NoError(t, err)

	detector, _, _ := exprClient(t, map[string]any{}, `{"detections": [{"bbox": [1, 2, 3, 4]}]}`, "application/json")
	detected, _ := detector.call(withPart)
	require.Equal(t, 200, detected.GetStatus(), string(detected.GetBody()))
	assert.Same(t, img, streams.NamedParts(detected)["image"])
	assert.Nil(t, streams.MainPart(detected), "the content is the response of the service")

	cropper, received, body := exprClient(t, map[string]any{
		"input_expr": `{"image_b64": parts.image, "boxes": body.detections.map(d, d.bbox)}`,
	}, `{"ok": true}`, "application/json")
	out, _ := cropper.call(detected)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.Equal(t, "application/json", received.Header.Get("Content-Type"))
	var sent struct {
		Image string  `json:"image_b64"`
		Boxes [][]int `json:"boxes"`
	}
	require.NoError(t, json.Unmarshal(*body, &sent))
	assert.Equal(t, [][]int{{1, 2, 3, 4}}, sent.Boxes)
	encoded, err := base64.StdEncoding.DecodeString(sent.Image)
	require.NoError(t, err)
	_, err = jpeg.Decode(bytes.NewReader(encoded))
	require.NoError(t, err, "the image is sent as a base64 JPEG")

	sender, received, body := exprClient(t, map[string]any{"input_expr": `parts.image`}, `ok`, "")
	out, _ = sender.call(detected)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.Equal(t, "image/jpeg", received.Header.Get("Content-Type"), "a part sent as the body brings its content type")
	assert.Equal(t, encoded, *body)
}

// A service that answers with an image gives an event whose body is an
// image for the expressions after it.
func TestImageResponse(t *testing.T) {
	var buf bytes.Buffer
	img, _ := payload.NewI420Image(make([]byte, 8*8*3/2), 8, 8, 80)
	data, err := img.Bytes()
	require.NoError(t, err)
	buf.Write(data)

	hc, _, _ := exprClient(t, map[string]any{"output_expr": `{"width": body.width, "image_b64": body}`}, buf.String(), "image/jpeg")
	out, _ := hc.call(jsonRequest(t, `{}`))
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	var result struct {
		Width int    `json:"width"`
		Image string `json:"image_b64"`
	}
	require.NoError(t, json.Unmarshal(out.GetBody(), &result))
	assert.Equal(t, 8, result.Width)
	assert.Equal(t, base64.StdEncoding.EncodeToString(data), result.Image)
}
