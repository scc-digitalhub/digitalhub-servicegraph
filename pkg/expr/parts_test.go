// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package expr

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"net/http"
	"runtime"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func jpegBytes(t testing.TB, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{200, 100, 50, 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}))
	return buf.Bytes()
}

// frameEvent returns an event carrying a decoded video frame, as the RTSP
// source produces for an H.264 stream, and the frame.
func frameEvent(t testing.TB, width, height int) (streams.Event, *payload.Image) {
	t.Helper()
	cw, ch := (width+1)/2, (height+1)/2
	yuv := make([]byte, width*height+2*cw*ch)
	for i := range yuv {
		yuv[i] = 128
	}
	frame, err := payload.NewI420Image(yuv, width, height, 80)
	require.NoError(t, err)
	ev, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(frame).
		AddHeader("X-Frame-Number", "7").Build()
	require.NoError(t, err)
	return ev, frame
}

func evalOver(t testing.TB, ev streams.Event, source string) any {
	t.Helper()
	program, err := Compile(source)
	require.NoError(t, err, source)
	value, err := program.Eval(context.Background(), EventVars(ev))
	require.NoError(t, err, source)
	return value
}

func evalError(t testing.TB, ev streams.Event, source string) string {
	t.Helper()
	program, err := Compile(source)
	require.NoError(t, err, source)
	_, err = program.Eval(context.Background(), EventVars(ev))
	require.Error(t, err, source)
	return err.Error()
}

// A body with an image content type is an image.
func TestImageBody(t *testing.T) {
	data := jpegBytes(t, 32, 20)
	ev, err := streams.NewGenericEvent(context.Background(), data, "", "", map[string]string{"Content-Type": "image/jpeg"}, nil, 200)
	require.NoError(t, err)

	assert.Equal(t, []any{int64(32), int64(20), "image/jpeg"}, evalOver(t, ev, `[body.width, body.height, body.content_type]`))
	assert.Equal(t, true, evalOver(t, ev, `body.width > body.height && has(body.width) && !has(body.depth)`))
	assert.Equal(t, "image(32x20)", evalOver(t, ev, `string(body)`))
	assert.Equal(t, data, evalOver(t, ev, `bytes(body)`))
	assert.Equal(t, int64(len(data)), evalOver(t, ev, `size(bytes(body))`))
	assert.Equal(t, true, evalOver(t, ev, `type(body) == type(image(bytes(body)))`))
	assert.Contains(t, evalError(t, ev, `body.depth`), "no such property: depth")
	assert.Contains(t, evalError(t, ev, `body[0]`), "named properties only")

	// Inside a JSON result the image is a base64 string.
	embedded := evalOver(t, ev, `{"image_b64": body, "list": [body]}`).(map[string]any)
	assert.Equal(t, data, embedded["image_b64"])
	encoded, err := json.Marshal(embedded)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), base64.StdEncoding.EncodeToString(data))

	// As the whole result it is the image itself: nothing is re-encoded.
	img, ok := evalOver(t, ev, `body`).(*payload.Image)
	require.True(t, ok)
	assert.Same(t, payload.ImageOf(ev), img, "the image of the event is shared")
	program, err := Compile(`body`)
	require.NoError(t, err)
	result, err := program.EvalResult(context.Background(), EventVars(ev))
	require.NoError(t, err)
	assert.Same(t, img, result.Part)
	assert.Nil(t, result.Body)
}

// A frame is read, and turned into a tensor, without being encoded.
func TestFrameBody(t *testing.T) {
	ev, frame := frameEvent(t, 16, 8)

	assert.Equal(t, []any{int64(16), int64(8)}, evalOver(t, ev, `[body.width, body.height]`))
	assert.Equal(t, "7", evalOver(t, ev, `headers["x-frame-number"]`))

	tensor, ok := evalOver(t, ev, `pixels(body)`).(*payload.Tensor)
	require.True(t, ok)
	assert.Equal(t, "UINT8", tensor.DataType())
	assert.Equal(t, []int64{8, 16, 3}, tensor.Shape())
	assert.Len(t, tensor.Data(), 8*16*3)

	assert.Equal(t, []any{"UINT8", []any{int64(8), int64(16), int64(1)}, int64(128)},
		evalOver(t, ev, `[pixels(body, "gray").datatype, pixels(body, "gray").shape, pixels(body, "gray").elements]`))
	assert.Equal(t, tensor.Data()[:3], evalOver(t, ev, `bytes(pixels(body, "bgr"))`).([]byte)[:3], "a gray frame is the same in any order")
	assert.Contains(t, evalError(t, ev, `pixels(body, "hsv")`), "unknown channel order")
	assert.False(t, frame.IsEncoded(), "nothing above needs the frame as a JPEG")

	// Its bytes are the JPEG, produced when asked for.
	encoded := evalOver(t, ev, `bytes(body)`).([]byte)
	assert.True(t, frame.IsEncoded())
	_, err := jpeg.Decode(bytes.NewReader(encoded))
	require.NoError(t, err)
}

func TestImageFunctionsOnBytes(t *testing.T) {
	data := jpegBytes(t, 6, 4)
	ev := jsonEvent(t, `{"image_b64": "`+base64.StdEncoding.EncodeToString(data)+`", "other": "aGk="}`)

	assert.Equal(t, []any{int64(6), int64(4)}, evalOver(t, ev,
		`cel.bind(img, image(base64.decode(body.image_b64)), [img.width, img.height])`))
	tensor, ok := evalOver(t, ev, `pixels(base64.decode(body.image_b64))`).(*payload.Tensor)
	require.True(t, ok)
	assert.Equal(t, []int64{4, 6, 3}, tensor.Shape())
	assert.InDelta(t, 200, int(tensor.Data()[0]), 4)
	assert.InDelta(t, 50, int(tensor.Data()[2]), 4)

	assert.Contains(t, evalError(t, ev, `pixels(base64.decode(body.other))`), "not a supported image")
	assert.Contains(t, evalError(t, ev, `image(body.other)`), "must be an image or bytes, got string")
	assert.Contains(t, evalError(t, ev, `pixels(body)`), "must be an image or bytes, got map")
	assert.Contains(t, evalError(t, ev, `image(b"")`), "the bytes are empty")
}

func TestAudioBody(t *testing.T) {
	pcm := make([]byte, 8000*2)
	audio := payload.NewPCM(pcm, 8000, 16, 1, "g711-ulaw")
	ev, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(audio).Build()
	require.NoError(t, err)

	assert.Equal(t, []any{int64(8000), int64(16), int64(1), "g711-ulaw", int64(8000), 1.0, "audio/pcm"},
		evalOver(t, ev, `[body.sample_rate, body.bit_depth, body.channels, body.codec, body.frames, body.duration, body.content_type]`))
	assert.Equal(t, int64(16000), evalOver(t, ev, `size(bytes(body))`))
	assert.Equal(t, true, evalOver(t, ev, `body.duration >= 1 && body.sample_rate != 16000`))
	assert.Same(t, audio, evalOver(t, ev, `body`))
	assert.Equal(t, "audio/pcm", evalOver(t, ev, `content_type`))
}

func TestTensorBodyAndParts(t *testing.T) {
	raw := make([]byte, 8)
	binary.LittleEndian.PutUint32(raw, math.Float32bits(0.25))
	binary.LittleEndian.PutUint32(raw[4:], math.Float32bits(0.75))
	scores, err := payload.NewTensor("scores", "FP32", []int64{1, 2}, raw)
	require.NoError(t, err)
	frame, err := payload.NewI420Image(make([]byte, 4*4*3/2), 4, 4, 80)
	require.NoError(t, err)
	data := jpegBytes(t, 10, 6)

	ev, err := streams.NewGenericEventBuilder(context.Background()).
		WithBody([]byte(`{"detections": [{"label": "dog"}]}`)).AddHeader("Content-Type", "application/json").
		AddPart("scores", scores).
		AddPart("frame", frame).
		AddPart("photo", payload.NewRaw(data, "image/jpeg")).
		AddPart("meta", payload.NewRaw([]byte(`{"camera": "north", "fps": 25}`), "application/json")).
		AddPart("note", payload.NewRaw([]byte("hello"), "text/plain")).
		Build()
	require.NoError(t, err)

	assert.Equal(t, []any{"scores", "FP32", []any{int64(1), int64(2)}, int64(2)},
		evalOver(t, ev, `[parts.scores.name, parts.scores.datatype, parts.scores.shape, parts.scores.elements]`))
	assert.Equal(t, raw, evalOver(t, ev, `bytes(parts.scores)`), "the bytes of a tensor are its raw elements")
	assert.Equal(t, []any{int64(4), int64(10), "north", 25.0, "hello", "dog"},
		evalOver(t, ev, `[parts.frame.width, parts.photo.width, parts.meta.camera, parts.meta.fps, parts.note, body.detections[0].label]`))
	assert.Equal(t, []any{true, false, int64(5)}, evalOver(t, ev, `["frame" in parts, "nope" in parts, size(parts)]`))
	assert.Contains(t, evalError(t, ev, `parts.nope.width`), "no such key: nope")
	assert.Same(t, frame, evalOver(t, ev, `parts.frame`))
	assert.False(t, frame.IsEncoded())

	// In a JSON result a tensor is its Open Inference object, an image a
	// base64 string.
	program, err := Compile(`{"tensor": parts.scores, "photo": parts.photo, "label": body.detections[0].label}`)
	require.NoError(t, err)
	body, contentType, err := program.EvalBody(context.Background(), EventVars(ev))
	require.NoError(t, err)
	assert.Equal(t, ContentTypeJSON, contentType)
	assert.JSONEq(t, `{"label": "dog", "photo": "`+base64.StdEncoding.EncodeToString(data)+`",
		"tensor": {"name": "scores", "datatype": "FP32", "shape": [1, 2], "data": [0.25, 0.75]}}`, string(body))

	// As the whole result a tensor is its JSON object too.
	program, err = Compile(`parts.scores`)
	require.NoError(t, err)
	body, contentType, err = program.EvalBody(context.Background(), EventVars(ev))
	require.NoError(t, err)
	assert.Equal(t, ContentTypeJSON, contentType)
	assert.JSONEq(t, `{"name": "scores", "datatype": "FP32", "shape": [1, 2], "data": [0.25, 0.75]}`, string(body))

	// A tensor as the content of the event.
	tensorEvent, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(scores).Build()
	require.NoError(t, err)
	assert.Equal(t, "FP32", evalOver(t, tensorEvent, `body.datatype`))
	assert.Equal(t, "application/json", tensorEvent.GetContentType())

	// An event without parts has an empty map.
	assert.Equal(t, int64(0), evalOver(t, jsonEvent(t, `{}`), `size(parts)`))
}

// The decoded body is kept on the event: a second expression, in the same
// node or another, does not decode it again.
func TestBodyIsDecodedOncePerEvent(t *testing.T) {
	ev := jsonEvent(t, `{"n": 1, "items": [1, 2, 3]}`)
	assert.Equal(t, 1.0, evalOver(t, ev, `body.n`))
	assert.Equal(t, int64(3), evalOver(t, ev, `size(body.items)`))

	cached := streams.Memo(ev, bodyKey{}, func() any {
		t.Fatal("the body was not cached by the first evaluation")
		return nil
	}).(decoded)
	require.NoError(t, cached.err)

	// The cached value is never modified by the functions that return
	// modified copies.
	assert.Equal(t, 9.0, evalOver(t, ev, `with(body, "n", 9.0).n`))
	assert.Equal(t, []any{1.0, 2.0}, evalOver(t, ev, `merge(body, {"items": body.items.slice(0, 2)}).items`))
	assert.Equal(t, map[string]any{"n": 1.0, "items": []any{1.0, 2.0, 3.0}}, cached.value)
	assert.Equal(t, 1.0, evalOver(t, ev, `body.n`))

	// A body that cannot be decoded fails every time, and is still parsed
	// only once.
	broken := jsonEvent(t, `{"n": `)
	assert.Contains(t, evalError(t, broken, `body.n`), "not valid JSON")
	assert.Contains(t, evalError(t, broken, `body.n`), "not valid JSON")
}

func TestMergeOfTypedResults(t *testing.T) {
	frameA, _ := frameEvent(t, 8, 4)
	frameB, _ := frameEvent(t, 6, 4)
	program, err := CompileMerge(`results.map(r, r.width)`)
	require.NoError(t, err)
	value, err := program.Eval(context.Background(), MergeVars([]any{frameA, frameB}))
	require.NoError(t, err)
	assert.Equal(t, []any{int64(8), int64(6)}, value)
}

// pixels costs in proportion to the image, so the cost limit bounds it.
func TestPixelsCost(t *testing.T) {
	t.Cleanup(func() { SetCostLimit(0) })
	ev, _ := frameEvent(t, 640, 480)

	SetCostLimit(100) // 640x480x3 elements cost 9216
	program, err := Compile(`pixels(body).elements`)
	require.NoError(t, err)
	_, err = program.Eval(context.Background(), EventVars(ev))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cost limit")

	SetCostLimit(0)
	program, err = Compile(`pixels(body).elements`)
	require.NoError(t, err)
	value, err := program.Eval(context.Background(), EventVars(ev))
	require.NoError(t, err)
	assert.Equal(t, int64(640*480*3), value)
}

// image(bytes) reads the format of the bytes from their header: the image has
// the content type of that format, which the event it becomes the content of
// then has. Bytes that are not an image are an evaluation error (422).
func TestImageOfBytesHasTheContentTypeOfItsFormat(t *testing.T) {
	var pngData bytes.Buffer
	require.NoError(t, png.Encode(&pngData, image.NewGray(image.Rect(0, 0, 3, 2))))
	ev := jsonEvent(t, `{"jpeg": "`+base64.StdEncoding.EncodeToString(jpegBytes(t, 6, 4))+
		`", "png": "`+base64.StdEncoding.EncodeToString(pngData.Bytes())+`", "other": "aGk="}`)

	for field, contentType := range map[string]string{"jpeg": "image/jpeg", "png": "image/png"} {
		program, err := Compile(`image(base64.decode(body.` + field + `))`)
		require.NoError(t, err)
		result, err := program.EvalResult(context.Background(), EventVars(ev))
		require.NoError(t, err)
		require.NotNil(t, result.Part, field)
		assert.Equal(t, contentType, result.Part.ContentType(), field)
		assert.Equal(t, contentType, evalOver(t, ev, `image(base64.decode(body.`+field+`)).content_type`), field)
	}

	program, err := Compile(`image(base64.decode(body.other))`)
	require.NoError(t, err)
	_, err = program.EvalResult(context.Background(), EventVars(ev))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a supported image")
	assert.Equal(t, http.StatusUnprocessableEntity, Status(err))
}

// A body of an image content type is an image wherever it comes from: as the
// main part of an event (a sub-event of a foreach over gathered results) and
// as an element of a list (the results a foreach gathered).
func TestRawImagePartsAreImages(t *testing.T) {
	data := jpegBytes(t, 6, 4)

	asMain, err := streams.NewGenericEventBuilder(context.Background()).
		WithMainPart(payload.NewRaw(data, "image/jpeg")).Build()
	require.NoError(t, err)
	assert.Equal(t, []any{int64(6), int64(4)}, evalOver(t, asMain, `[body.width, body.height]`))
	tensor, ok := evalOver(t, asMain, `pixels(body)`).(*payload.Tensor)
	require.True(t, ok)
	assert.Equal(t, []int64{4, 6, 3}, tensor.Shape())

	list := payload.NewList([]streams.Part{
		payload.NewRaw(data, "image/jpeg"),
		payload.NewRaw([]byte(`{"label": "dog"}`), payload.ContentTypeJSON),
	})
	inList, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(list).Build()
	require.NoError(t, err)
	assert.Equal(t, []any{int64(6), "dog"}, evalOver(t, inList, `[body[0].width, body[1].label]`))
}

// Converting a list of parts that repeats one image is charged per element:
// a result cannot multiply an image past the cost limit.
func TestCostLimitBoundsAListOfParts(t *testing.T) {
	ev, _ := frameEvent(t, 640, 480)
	program, err := Compile(`lists.range(1000).map(i, body)`)
	require.NoError(t, err)
	_, err = program.EvalResult(context.Background(), EventVars(ev))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the result is too large")
	assert.Equal(t, http.StatusUnprocessableEntity, Status(err))

	program, err = Compile(`[body, body]`)
	require.NoError(t, err)
	result, err := program.EvalResult(context.Background(), EventVars(ev))
	require.NoError(t, err)
	assert.Equal(t, 2, result.Part.(*payload.List).Len())
}

// A list of parts may hold nulls (the failed elements of a foreach gathered
// with on_error: partial): it stays a list part, the nulls as JSON null.
func TestListOfPartsWithNullsStaysTyped(t *testing.T) {
	ev, frame := frameEvent(t, 8, 8)
	program, err := Compile(`[body, null, body]`)
	require.NoError(t, err)
	result, err := program.EvalResult(context.Background(), EventVars(ev))
	require.NoError(t, err)
	list, ok := result.Part.(*payload.List)
	require.True(t, ok, "expected a list part, got %T", result.Part)
	require.Equal(t, 3, list.Len())
	assert.Same(t, frame, list.Items()[0])
	null, _ := list.Items()[1].Bytes()
	assert.Equal(t, "null", string(null))

	// Only nulls, or values that are not parts, are JSON as before.
	for _, source := range []string{`[null, null]`, `[body, 1]`} {
		program, err := Compile(source)
		require.NoError(t, err)
		result, err := program.EvalResult(context.Background(), EventVars(ev))
		require.NoError(t, err)
		assert.Nil(t, result.Part, source)
		assert.Equal(t, ContentTypeJSON, result.ContentType, source)
	}
}

// Pricing a list of tensors does not encode them as JSON: a tensor is charged
// by the size of its raw elements.
func TestCostOfTensorsDoesNotEncodeThem(t *testing.T) {
	tensor, err := payload.NewTensor("scores", "UINT8", []int64{4_000_000}, make([]byte, 4_000_000))
	require.NoError(t, err)
	ev, err := streams.NewGenericEventBuilder(context.Background()).WithBody([]byte(`{}`)).
		AddHeader("Content-Type", ContentTypeJSON).AddPart("scores", tensor).Build()
	require.NoError(t, err)
	program, err := Compile(`[parts.scores, parts.scores]`)
	require.NoError(t, err)

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	result, err := program.EvalResult(context.Background(), EventVars(ev))
	runtime.ReadMemStats(&after)
	require.NoError(t, err)
	assert.Equal(t, 2, result.Part.(*payload.List).Len())
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(1<<20), "the tensors are not encoded as JSON to be priced")

	// The charge still bounds the result: 4 MB of raw elements is 40,000
	// units, so 30 copies exceed a limit of 1,000,000.
	program, err = Compile(`lists.range(30).map(i, parts.scores)`)
	require.NoError(t, err)
	_, err = program.EvalResult(context.Background(), EventVars(ev))
	require.ErrorContains(t, err, "the result is too large")
}
