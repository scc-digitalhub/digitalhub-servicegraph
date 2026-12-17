// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package media

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"net/http"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
)

// node builds a media node from the YAML of its spec.
func node(t testing.TB, specYAML string) *processor {
	t.Helper()
	spec := map[string]any{}
	require.NoError(t, yaml.Unmarshal([]byte(specYAML), &spec))
	conf, err := parseConfiguration(spec)
	require.NoError(t, err)
	return newProcessor(conf, "media", nil)
}

// eventOf returns an event whose body is data.
func eventOf(t testing.TB, data []byte, contentType string) streams.Event {
	t.Helper()
	ev, err := streams.NewGenericEvent(context.Background(), data, "", "", map[string]string{"Content-Type": contentType}, nil, 200)
	require.NoError(t, err)
	return ev
}

// pngOf encodes an image as a PNG.
func pngOf(t testing.TB, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

// floats reads little-endian 32-bit floats.
func floats(data []byte) []float32 {
	out := make([]float32, len(data)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[4*i:]))
	}
	return out
}

// picture returns a width x height picture whose pixel (x, y) is the colour
// (x, y, 100): every pixel says where it comes from.
func picture(width, height int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, color.RGBA{uint8(x), uint8(y), 100, 255})
		}
	}
	return img
}

func pictureEvent(t testing.TB, width, height int) streams.Event {
	t.Helper()
	return eventOf(t, pngOf(t, picture(width, height)), "image/png")
}

// run processes an event with a node built from the YAML of its spec.
func run(t testing.TB, specYAML string, ev streams.Event) streams.Event {
	t.Helper()
	return node(t, specYAML).process(ev)
}

func mustImage(t testing.TB, part streams.Part) (*payload.Image, image.Image) {
	t.Helper()
	img, ok := part.(*payload.Image)
	require.True(t, ok, "expected an image, got %T", part)
	decoded, err := img.Decode()
	require.NoError(t, err)
	return img, decoded
}

func pixelAt(img image.Image, x, y int) [3]uint8 {
	r, g, b, _ := img.At(img.Bounds().Min.X+x, img.Bounds().Min.Y+y).RGBA()
	return [3]uint8{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8)}
}

func TestConfiguration(t *testing.T) {
	tests := []struct {
		name string
		spec string
		want string
	}{
		{"no operations", `ops: []`, "at least one operation"},
		{"unknown operation", `ops: [sharpen]`, `unknown operation "sharpen"`},
		{"unknown parameter", `ops: [{resize: {width: 10, heigth: 10}}]`, "heigth"},
		{"unknown key of the node", `{ops: [decode], output: crops}`, "output"},
		{"two operations in one element", `ops: [{decode: {}, resize: {width: 1}}]`, "one key"},
		{"parameters that are not a map", `ops: [{resize: 10}]`, "must be a map"},
		{"an element that is neither", `ops: [42]`, "a name or a map"},
		{"image operation after a tensor", `ops: [{to_tensor: {}}, {crop: {box: [0, 0, 1, 1]}}]`, "crop cannot follow to_tensor, which produces a tensor"},
		{"audio operation after an image one", `ops: [decode, {resample: {rate: 16000}}]`, "resample cannot follow decode, which produces an image"},
		{"image operation after wav", `ops: [wav, decode]`, "decode cannot follow wav, which produces WAV bytes"},
		{"tensor after wav", `ops: [wav, to_tensor]`, "to_tensor cannot follow wav"},
		{"crop of a list", `ops: [{crop: {boxes: [[0, 0, 1, 1]]}}, {crop: {box: [0, 0, 1, 1]}}]`, "crop cannot follow crop, which produces a list of images"},
		{"regions on a list", `ops: [{crop: {boxes: [[0, 0, 1, 1]]}}, {blur: {regions: "body.faces", sigma: 1}}]`, "blur with regions cannot follow crop, which produces a list of images: regions are given for the event"},
		{"regions on a resized list", `ops: [{crop: {boxes: [[0, 0, 1, 1]]}}, {resize: {width: 2, height: 2}}, {pixelate: {regions: [[0, 0, 1, 1]]}}]`, "pixelate with regions cannot follow resize"},
		{"boxes drawn on a list", `ops: [{crop: {boxes: [[0, 0, 1, 1]]}}, {draw_boxes: {boxes: [[0, 0, 1, 1]]}}]`, "draw_boxes with boxes cannot follow crop"},
		{"crop of a resized list", `ops: [{crop: {boxes: [[0, 0, 1, 1]]}}, {resize: {width: 2, height: 2}}, {crop: {boxes: [[0, 0, 1, 1]]}}]`, "crop cannot follow resize, which produces a list of images"},
		{"from_tensor on an image", `ops: [decode, {from_tensor: {}}]`, "from_tensor cannot follow decode"},
		{"crop without a box", `ops: [{crop: {}}]`, "requires a box or boxes"},
		{"crop with both", `ops: [{crop: {box: [0, 0, 1, 1], boxes: [[0, 0, 1, 1]]}}]`, "requires a box or boxes"},
		{"crop with a bad expression", `ops: [{crop: {boxes: "body."}}]`, "boxes: invalid expression"},
		{"crop with a bad format", `ops: [{crop: {box: [0, 0, 1, 1], format: cxcywh}}]`, "format must be"},
		{"resize without a size", `ops: [{resize: {}}]`, "positive width or height"},
		{"resize with a bad mode", `ops: [{resize: {width: 10, height: 10, mode: squash}}]`, "mode must be"},
		{"fit without a height", `ops: [{resize: {width: 10, mode: fit}}]`, "requires both width and height"},
		{"resize with a bad interpolation", `ops: [{resize: {width: 10, interpolation: lanczos}}]`, "interpolation must be"},
		{"pad colour without letterbox", `ops: [{resize: {width: 10, height: 10, pad_color: [0, 0, 0]}}]`, "letterbox"},
		{"bad pad colour", `ops: [{resize: {width: 10, height: 10, mode: letterbox, pad_color: [0, 300, 0]}}]`, "0 to 255"},
		{"blur without a strength", `ops: [{blur: {}}]`, "positive sigma or kernel"},
		{"blur with an even kernel", `ops: [{blur: {kernel: 20}}]`, "odd"},
		{"pixelate with a tiny block", `ops: [{pixelate: {block: 1}}]`, "at least 2"},
		{"draw_boxes without boxes", `ops: [{draw_boxes: {}}]`, "requires boxes"},
		{"encode with a bad format", `ops: [{encode: {format: gif}}]`, "format must be"},
		{"encode png with quality", `ops: [{encode: {format: png, quality: 90}}]`, "jpeg format only"},
		{"color without a target", `ops: [{color: {}}]`, "to must be"},
		{"to_tensor with a bad dtype", `ops: [{to_tensor: {dtype: INT8}}]`, "dtype must be"},
		{"to_tensor with a bad layout", `ops: [{to_tensor: {layout: WHC}}]`, "layout must be"},
		{"to_tensor UINT8 with a mean", `ops: [{to_tensor: {dtype: UINT8, mean: [1]}}]`, "do not apply to a UINT8 tensor"},
		{"to_tensor with two means", `ops: [{to_tensor: {mean: [1, 2]}}]`, "one per channel (3)"},
		{"to_tensor with a zero std", `ops: [{to_tensor: {std: [1, 0, 1]}}]`, "std must not be 0"},
		{"resample without a rate", `ops: [{resample: {}}]`, "positive rate"},
		{"pcm without anything", `ops: [{pcm: {}}]`, "requires a format or channels"},
		{"pcm with a bad format", `ops: [{pcm: {format: s8}}]`, "format must be"},
		{"pad_or_trim with both", `ops: [{pad_or_trim: {seconds: 1, samples: 10}}]`, "seconds or samples"},
		{"vad with a positive threshold", `ops: [{vad: {threshold_db: 3}}]`, "at most 0"},
		{"bad input", `{input: "parts.", ops: [decode]}`, "invalid input"},
		{"negative instances", `{ops: [decode], num_instances: -1}`, "non-negative num_instances"},
	}
	processor := &Processor{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := map[string]any{}
			require.NoError(t, yaml.Unmarshal([]byte(tt.spec), &spec))
			err := processor.Validate(&model.NodeConfig{Kind: Kind, Spec: spec})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}

func TestCrop(t *testing.T) {
	ev := pictureEvent(t, 40, 30)

	// One box: one image. The pixels say where they come from.
	out := run(t, `ops: [{crop: {box: [5, 10, 25, 22]}}]`, ev)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	_, crop := mustImage(t, streams.MainPart(out))
	assert.Equal(t, image.Pt(20, 12), crop.Bounds().Size())
	assert.Equal(t, [3]uint8{5, 10, 100}, pixelAt(crop, 0, 0))
	assert.Equal(t, [3]uint8{24, 21, 100}, pixelAt(crop, 19, 11))

	// A box that sticks out of the picture is cut to it; fractions are
	// rounded to whole pixels.
	out = run(t, `ops: [{crop: {box: [29.6, -5, 100, 10.4]}}]`, ev)
	_, crop = mustImage(t, streams.MainPart(out))
	assert.Equal(t, image.Pt(10, 10), crop.Bounds().Size())
	assert.Equal(t, [3]uint8{30, 0, 100}, pixelAt(crop, 0, 0))

	// Coordinates as fractions of the size of the picture.
	out = run(t, `ops: [{crop: {box: [0.5, 0.5, 1, 1], normalized: true}}]`, ev)
	_, crop = mustImage(t, streams.MainPart(out))
	assert.Equal(t, image.Pt(20, 15), crop.Bounds().Size())
	assert.Equal(t, [3]uint8{20, 15, 100}, pixelAt(crop, 0, 0))

	// A box outside the picture is an error of the event.
	out = run(t, `ops: [{crop: {box: [50, 50, 60, 60]}}]`, ev)
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), `ops[0] (crop)`)
	assert.Contains(t, string(out.GetBody()), "covers no pixel of the 40x30 image")
	out = run(t, `ops: [{crop: {box: [1, 2, 3]}}]`, ev)
	assert.Contains(t, string(out.GetBody()), "a list of 4 numbers, got 3")
}

// The boxes come from the detections in the body, the picture from a named
// part; the crops are stored as a named part and the body is left alone.
func TestCrop_BoxesFromTheBody(t *testing.T) {
	frame := payload.NewEncodedImage(pngOf(t, picture(60, 40)), "image/png")
	body := `{"detections": [
		{"label": "dog", "score": 0.9, "box": {"xmin": 2, "ymin": 3, "xmax": 22, "ymax": 13}},
		{"label": "cat", "score": 0.3, "box": {"xmin": 0, "ymin": 0, "xmax": 5, "ymax": 5}},
		{"label": "dog", "score": 0.8, "box": {"xmin": 30, "ymin": 20, "xmax": 70, "ymax": 50}}]}`
	ev, err := streams.NewGenericEventBuilder(context.Background()).WithBody([]byte(body)).
		AddHeader("Content-Type", "application/json").AddPart("image", frame).Build()
	require.NoError(t, err)

	out := run(t, `
input: parts.image
ops:
  - crop:
      boxes: "body.detections.filter(d, d.score > 0.5).map(d, d.box)"
  - encode: {quality: 95}
output_part: crops
`, ev)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.JSONEq(t, body, string(out.GetBody()), "the body is left as it is")
	assert.Equal(t, "application/json", out.GetContentType())
	assert.Same(t, frame, streams.NamedParts(out)["image"])

	crops, ok := streams.NamedParts(out)["crops"].(*payload.List)
	require.True(t, ok)
	require.Equal(t, 2, crops.Len())
	_, first := mustImage(t, crops.Items()[0])
	_, second := mustImage(t, crops.Items()[1])
	assert.Equal(t, image.Pt(20, 10), first.Bounds().Size())
	assert.Equal(t, [3]uint8{2, 3, 100}, pixelAt(first, 0, 0))
	assert.Equal(t, image.Pt(30, 20), second.Bounds().Size(), "cut to the picture")

	// Serialized, the list is a JSON array of base64 JPEGs.
	serialized, err := crops.Bytes()
	require.NoError(t, err)
	var encoded []string
	require.NoError(t, json.Unmarshal(serialized, &encoded))
	require.Len(t, encoded, 2)
	data, err := base64.StdEncoding.DecodeString(encoded[0])
	require.NoError(t, err)
	decoded, err := jpeg.Decode(bytes.NewReader(data))
	require.NoError(t, err)
	assert.Equal(t, image.Pt(20, 10), decoded.Bounds().Size())

	// Without output_part the list is the content of the event.
	out = run(t, `{input: parts.image, ops: [{crop: {boxes: "body.detections.map(d, d.box)"}}]}`, ev)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	list, ok := streams.MainPart(out).(*payload.List)
	require.True(t, ok)
	assert.Equal(t, 3, list.Len())
	assert.Equal(t, "application/json", out.GetContentType())

	// No detection: an empty list, not an error.
	empty, _ := streams.NewGenericEventBuilder(context.Background()).WithBody([]byte(`{"detections": []}`)).
		AddHeader("Content-Type", "application/json").AddPart("image", frame).Build()
	out = run(t, `{input: parts.image, ops: [{crop: {boxes: "body.detections.map(d, d.box)"}}]}`, empty)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.Equal(t, `[]`, string(out.GetBody()))

	// Failures name the operation: an expression that fails, boxes that are
	// not boxes, a second crop of a list.
	out = run(t, `{input: parts.image, ops: [{crop: {boxes: "body.faces"}}]}`, ev)
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), "ops[0] (crop): boxes: expression failed: no such key: faces")
	out = run(t, `{input: parts.image, ops: [{crop: {boxes: "body.detections"}}]}`, ev)
	assert.Contains(t, string(out.GetBody()), "boxes: box 0: a box given as a map has the keys")
	// A crop of a list is refused at start-up (see TestConfiguration); a
	// list known only when the event arrives fails the event.
	listEvent, err := streams.NewGenericEventBuilder(context.Background()).
		WithMainPart(payload.NewList([]streams.Part{payload.ImageOf(pictureEvent(t, 4, 4))})).Build()
	require.NoError(t, err)
	out = run(t, `{ops: [{crop: {box: [0, 0, 1, 1]}}]}`, listEvent)
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), "ops[0] (crop): expected an image, got a list of 1")
	out = run(t, `{input: parts.nope, ops: [decode]}`, ev)
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), "input: expression failed: no such key: nope")
}

func TestResize(t *testing.T) {
	ev := pictureEvent(t, 40, 20)
	size := func(spec string) image.Point {
		out := run(t, spec, ev)
		require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
		_, img := mustImage(t, streams.MainPart(out))
		return img.Bounds().Size()
	}
	assert.Equal(t, image.Pt(10, 10), size(`ops: [{resize: {width: 10, height: 10}}]`), "stretch")
	assert.Equal(t, image.Pt(20, 10), size(`ops: [{resize: {width: 20}}]`), "the height follows")
	assert.Equal(t, image.Pt(80, 40), size(`ops: [{resize: {height: 40}}]`), "the width follows")
	assert.Equal(t, image.Pt(16, 8), size(`ops: [{resize: {width: 16, height: 16, mode: fit}}]`))
	assert.Equal(t, image.Pt(16, 16), size(`ops: [{resize: {width: 16, height: 16, mode: fill}}]`))
	assert.Equal(t, image.Pt(16, 16), size(`ops: [{resize: {width: 16, height: 16, mode: letterbox}}]`))

	// letterbox: the picture in the middle, padding above and below.
	out := run(t, `ops: [{resize: {width: 16, height: 16, mode: letterbox, pad_color: [114, 114, 114], interpolation: nearest}}]`, ev)
	_, boxed := mustImage(t, streams.MainPart(out))
	assert.Equal(t, [3]uint8{114, 114, 114}, pixelAt(boxed, 8, 0))
	assert.Equal(t, [3]uint8{114, 114, 114}, pixelAt(boxed, 8, 15))
	assert.Equal(t, uint8(100), pixelAt(boxed, 8, 8)[2])

	// fill: the middle of the picture, nothing from its left and right ends.
	out = run(t, `ops: [{resize: {width: 20, height: 20, mode: fill, interpolation: nearest}}]`, ev)
	_, filled := mustImage(t, streams.MainPart(out))
	assert.Equal(t, uint8(10), pixelAt(filled, 0, 0)[0], "the left edge of the result is column 10 of the picture")
	assert.Equal(t, uint8(29), pixelAt(filled, 19, 0)[0])
}

// The pipeline of a classifier: crop the detections, bring the crops to one
// size, make one batch tensor of them.
func TestCropResizeToTensor(t *testing.T) {
	// A decoded video frame, as the RTSP source emits it for H.264.
	frame, err := payload.NewI420Image(make([]byte, 64*48*3/2), 64, 48, 80)
	require.NoError(t, err)
	ev, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(frame).
		AddPart("boxes", payload.NewRaw([]byte(`[[0, 0, 20, 30], [10, 10, 60, 40], [5, 5, 15, 15]]`), "application/json")).Build()
	require.NoError(t, err)

	out := run(t, `
ops:
  - crop: {boxes: "parts.boxes"}
  - resize: {width: 8, height: 8}
  - to_tensor: {name: input__0, scale: 0.00392156862745098, mean: [0.485, 0.456, 0.406], std: [0.229, 0.224, 0.225]}
`, ev)
	require.Equal(t, 200, out.GetStatus())
	tensor, ok := streams.MainPart(out).(*payload.Tensor)
	require.True(t, ok)
	assert.Equal(t, "input__0", tensor.Name())
	assert.Equal(t, "FP32", tensor.DataType())
	assert.Equal(t, []int64{3, 3, 8, 8}, tensor.Shape(), "a batch of three crops, channels first")
	assert.Equal(t, "application/json", out.GetContentType())
	assert.False(t, frame.IsEncoded(), "the frame is cropped, resized and converted without becoming a JPEG")

	// Crops of different sizes cannot be one batch.
	out = run(t, `ops: [{crop: {boxes: "parts.boxes"}}, {to_tensor: {}}]`, ev)
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), "must have the same size")
	assert.Contains(t, string(out.GetBody()), "resize them first")
	// A layout without N holds one image.
	out = run(t, `ops: [{crop: {boxes: "parts.boxes"}}, {resize: {width: 4, height: 4}}, {to_tensor: {layout: CHW}}]`, ev)
	assert.Contains(t, string(out.GetBody()), "layout CHW holds one image, there are 3")
}

func TestToTensor_TypesAndLayouts(t *testing.T) {
	ev := pictureEvent(t, 3, 2)
	tensor := func(spec string) *payload.Tensor {
		out := run(t, spec, ev)
		require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
		return streams.MainPart(out).(*payload.Tensor)
	}
	hwc := tensor(`ops: [{to_tensor: {dtype: UINT8, layout: HWC}}]`)
	assert.Equal(t, []int64{2, 3, 3}, hwc.Shape())
	assert.Equal(t, []byte{0, 0, 100, 1, 0, 100, 2, 0, 100, 0, 1, 100, 1, 1, 100, 2, 1, 100}, hwc.Data())

	chw := tensor(`ops: [{to_tensor: {dtype: UINT8, layout: NCHW, order: bgr}}]`)
	assert.Equal(t, []int64{1, 3, 2, 3}, chw.Shape())
	assert.Equal(t, []byte{100, 100, 100, 100, 100, 100 /* blue */, 0, 0, 0, 1, 1, 1 /* green */, 0, 1, 2, 0, 1, 2 /* red */}, chw.Data())

	gray := tensor(`ops: [{to_tensor: {dtype: UINT8, layout: HWC, order: gray}}]`)
	assert.Equal(t, []int64{2, 3, 1}, gray.Shape())

	fp32 := tensor(`ops: [{to_tensor: {layout: HWC, scale: 0.5, mean: [1], std: [2]}}]`)
	assert.Equal(t, "FP32", fp32.DataType())
	assert.Equal(t, []float32{-0.5, -0.5, 24.5}, floats(fp32.Data())[:3], "(pixel * 0.5 - 1) / 2")

	fp16 := tensor(`ops: [{to_tensor: {dtype: FP16, layout: HWC}}]`)
	assert.Equal(t, "FP16", fp16.DataType())
	assert.Len(t, fp16.Data(), 2*3*3*2)
	assert.Equal(t, uint16(0x5640), binary.LittleEndian.Uint16(fp16.Data()[4:]), "100 as a half-precision float")

	out := run(t, `ops: [{to_tensor: {dtype: INT16}}]`, ev)
	assert.Contains(t, string(out.GetBody()), "INT16 is for audio")
}

// A tensor that is an image (the output of a model) becomes an image again.
func TestFromTensor(t *testing.T) {
	ev := pictureEvent(t, 5, 4)
	for _, spec := range []string{
		`ops: [{to_tensor: {dtype: UINT8, layout: HWC}}, {from_tensor: {layout: HWC}}]`,
		`ops: [{to_tensor: {dtype: UINT8, layout: NCHW}}, from_tensor]`,
		`ops: [{to_tensor: {layout: CHW, scale: 0.00392156862745098}}, {from_tensor: {scale: 255}}]`,
		`ops: [{to_tensor: {dtype: FP16, layout: NHWC, order: bgr}}, {from_tensor: {layout: NHWC, order: bgr}}]`,
	} {
		out := run(t, spec, ev)
		require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
		_, img := mustImage(t, streams.MainPart(out))
		require.Equal(t, image.Pt(5, 4), img.Bounds().Size(), spec)
		assert.Equal(t, [3]uint8{4, 3, 100}, pixelAt(img, 4, 3), spec)
		assert.Equal(t, "image/jpeg", out.GetContentType())
	}
	out := run(t, `ops: [{to_tensor: {dtype: UINT8, layout: HWC, order: gray}}, {from_tensor: {layout: HWC}}]`, ev)
	_, gray := mustImage(t, streams.MainPart(out))
	assert.IsType(t, &image.Gray{}, gray)

	out = run(t, `ops: [{to_tensor: {dtype: UINT8, layout: HWC}}, {from_tensor: {layout: NCHW}}]`, ev)
	assert.Contains(t, string(out.GetBody()), "is not an image in layout")
	out = run(t, `ops: [from_tensor]`, ev)
	assert.Contains(t, string(out.GetBody()), "expected a tensor, got an image")
}

func TestEncodeDecodeColor(t *testing.T) {
	ev := pictureEvent(t, 12, 8)
	out := run(t, `ops: [{encode: {format: png}}]`, ev)
	assert.Equal(t, "image/png", out.GetContentType())
	assert.Equal(t, "\x89PNG", string(out.GetBody()[:4]))

	out = run(t, `ops: [{encode: {quality: 30}}]`, ev)
	low := out.GetBody()
	out = run(t, `ops: [{encode: {quality: 95}}]`, ev)
	assert.Equal(t, "image/jpeg", out.GetContentType())
	assert.Less(t, len(low), len(out.GetBody()), "a lower quality gives a smaller JPEG")

	out = run(t, `ops: [{color: {to: gray}}]`, ev)
	_, gray := mustImage(t, streams.MainPart(out))
	assert.IsType(t, &image.Gray{}, gray)

	// An image inside a JSON body, and bytes that are not an image.
	wrapped := eventOf(t, []byte(`{"image_b64": "`+base64.StdEncoding.EncodeToString(pngOf(t, picture(6, 4)))+`", "junk": "aGVsbG8="}`), "application/json")
	out = run(t, `{input: "base64.decode(body.image_b64)", ops: [{resize: {width: 3}}]}`, wrapped)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	_, small := mustImage(t, streams.MainPart(out))
	assert.Equal(t, image.Pt(3, 2), small.Bounds().Size())
	out = run(t, `{input: "base64.decode(body.junk)", ops: [decode]}`, wrapped)
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), "ops[0] (decode): decoding the image")
	out = run(t, `ops: [decode]`, wrapped)
	assert.Contains(t, string(out.GetBody()), "decoding the image")
}

func TestBlurPixelateDraw(t *testing.T) {
	// A picture that is black on the left half and white on the right.
	img := image.NewRGBA(image.Rect(0, 0, 40, 20))
	for y := 0; y < 20; y++ {
		for x := 20; x < 40; x++ {
			img.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
		}
	}
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	ev := eventOf(t, pngOf(t, img), "image/png")

	// Blurring a region mixes what is inside it and leaves the rest alone.
	out := run(t, `ops: [{blur: {sigma: 3, regions: [[10, 0, 30, 20]]}}]`, ev)
	_, blurred := mustImage(t, streams.MainPart(out))
	edge := pixelAt(blurred, 20, 10)[0]
	assert.Greater(t, int(edge), 60)
	assert.Less(t, int(edge), 200, "the edge is smeared")
	assert.Equal(t, [3]uint8{0, 0, 0}, pixelAt(blurred, 5, 10), "outside the region nothing changes")
	assert.Equal(t, [3]uint8{255, 255, 255}, pixelAt(blurred, 35, 10))
	assert.Equal(t, [3]uint8{0, 0, 0}, pixelAt(img, 19, 10), "the picture itself is not modified")

	// Regions from an expression, in another format; one outside the picture
	// is ignored.
	regions := eventOf(t, []byte(`{"faces": [[10, 0, 20, 20], [100, 100, 5, 5]], "image_b64": "`+base64.StdEncoding.EncodeToString(pngOf(t, img))+`"}`), "application/json")
	out = run(t, `{input: "image(base64.decode(body.image_b64))", ops: [{blur: {kernel: 15, regions: "body.faces", format: xywh}}]}`, regions)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	_, blurred = mustImage(t, streams.MainPart(out))
	assert.Greater(t, int(pixelAt(blurred, 20, 10)[0]), 60)

	// Pixelating: blocks of one colour, the mean of what they cover.
	out = run(t, `ops: [{pixelate: {block: 8, regions: [[16, 0, 24, 8]]}}]`, ev)
	_, blocks := mustImage(t, streams.MainPart(out))
	assert.Equal(t, [3]uint8{128, 128, 128}, pixelAt(blocks, 16, 0), "half black, half white")
	assert.Equal(t, pixelAt(blocks, 16, 0), pixelAt(blocks, 23, 7))
	assert.Equal(t, [3]uint8{0, 0, 0}, pixelAt(blocks, 15, 0))

	// Boxes are outlined inside their rectangle, labels written above it.
	out = run(t, `ops: [{draw_boxes: {boxes: [[4, 16, 16, 20]], labels: ["dog"], color: [255, 0, 0], thickness: 1}}]`, ev)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	_, drawn := mustImage(t, streams.MainPart(out))
	assert.Equal(t, [3]uint8{255, 0, 0}, pixelAt(drawn, 4, 16))
	assert.Equal(t, [3]uint8{255, 0, 0}, pixelAt(drawn, 15, 19))
	assert.Equal(t, [3]uint8{0, 0, 0}, pixelAt(drawn, 8, 18), "the inside is untouched")
	assert.Equal(t, [3]uint8{255, 0, 0}, pixelAt(drawn, 4, 1), "the strip of the label, above the box")
	assert.Equal(t, [3]uint8{255, 255, 255}, pixelAt(drawn, 35, 5), "nothing is drawn elsewhere")
	// Without room above, the label goes inside the box.
	out = run(t, `ops: [{draw_boxes: {boxes: [[4, 2, 36, 20]], labels: ["dog"], color: [255, 0, 0], thickness: 1}}]`, ev)
	_, drawn = mustImage(t, streams.MainPart(out))
	assert.Equal(t, [3]uint8{255, 0, 0}, pixelAt(drawn, 5, 3))
	out = run(t, `ops: [{draw_boxes: {boxes: [[4, 4, 16, 16]], labels: ["a", "b"]}}]`, ev)
	assert.Contains(t, string(out.GetBody()), "one element per box (1)")
}

// ---- audio

// tone returns 16-bit mono audio: a sine of the given amplitude (0 to 1).
func tone(rate int, seconds, amplitude float64) *payload.Audio {
	n := int(float64(rate) * seconds)
	data := make([]byte, 0, 2*n)
	for i := 0; i < n; i++ {
		v := amplitude * math.Sin(2*math.Pi*440*float64(i)/float64(rate))
		data = binary.LittleEndian.AppendUint16(data, uint16(int16(v*32767)))
	}
	return payload.NewPCM(data, rate, 16, 1, "g711-ulaw")
}

func audioEvent(t testing.TB, audio *payload.Audio) streams.Event {
	t.Helper()
	ev, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(audio).
		AddHeader("Content-Type", "audio/pcm").AddHeader("X-Audio-Sample-Rate", "8000").
		AddHeader("X-Audio-Bit-Depth", "16").AddHeader("X-Audio-Channels", "1").AddHeader("X-Audio-Codec", "g711-ulaw").Build()
	require.NoError(t, err)
	return ev
}

// Telephone audio becomes what a speech model takes: 16 kHz, and the headers
// that describe the audio follow.
func TestResample(t *testing.T) {
	ev := audioEvent(t, tone(8000, 0.5, 0.5))
	out := run(t, `ops: [{resample: {rate: 16000}}]`, ev)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	audio := streams.MainPart(out).(*payload.Audio)
	assert.Equal(t, 16000, audio.SampleRate())
	assert.Equal(t, 8000, audio.Frames(), "half a second at 16 kHz")
	assert.Equal(t, 16, audio.BitDepth())
	assert.False(t, audio.IsFloat(), "integers stay integers")
	assert.Equal(t, "g711-ulaw", audio.Codec())
	assert.Equal(t, "16000", out.GetHeader("X-Audio-Sample-Rate"))
	assert.Equal(t, "audio/pcm", out.GetContentType())
	assert.Len(t, out.GetBody(), 16000, "the body is the resampled PCM")

	// The tone is still a tone of the same level: its power is kept.
	values, err := samples(audio)
	require.NoError(t, err)
	sum := 0.0
	for _, v := range values[1000:7000] {
		sum += float64(v) * float64(v)
	}
	assert.InDelta(t, 0.125, sum/6000, 0.002, "the mean square of a sine of amplitude 0.5")

	// The same rate: nothing to do.
	same := run(t, `ops: [{resample: {rate: 8000}}]`, ev)
	assert.Same(t, streams.MainPart(ev), streams.MainPart(same))

	// What is not audio is refused.
	out = run(t, `ops: [{resample: {rate: 16000}}]`, pictureEvent(t, 4, 4))
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), "expected audio, got an image")
}

func TestPCMFormats(t *testing.T) {
	// Stereo: a loud left channel and a silent right one.
	stereo := make([]byte, 0, 8)
	for _, v := range []int16{16384, 0, -16384, 0} {
		stereo = binary.LittleEndian.AppendUint16(stereo, uint16(v))
	}
	ev := audioEvent(t, payload.NewPCM(stereo, 16000, 16, 2, "lpcm"))

	out := run(t, `ops: [{pcm: {channels: mono}}]`, ev)
	mono := streams.MainPart(out).(*payload.Audio)
	assert.Equal(t, 1, mono.Channels())
	assert.Equal(t, "1", out.GetHeader("X-Audio-Channels"))
	data, _ := mono.Bytes()
	assert.Equal(t, int16(8192), int16(binary.LittleEndian.Uint16(data)), "the mean of the two channels")
	assert.Equal(t, int16(-8192), int16(binary.LittleEndian.Uint16(data[2:])))

	out = run(t, `ops: [{pcm: {format: f32}}]`, ev)
	float := streams.MainPart(out).(*payload.Audio)
	assert.True(t, float.IsFloat())
	assert.Equal(t, 2, float.Channels())
	assert.Equal(t, "32", out.GetHeader("X-Audio-Bit-Depth"))
	assert.Equal(t, "float", out.GetHeader("X-Audio-Sample-Format"), "f32 and s32 are told apart")
	data, _ = float.Bytes()
	assert.Equal(t, []float32{0.5, 0, -0.5, 0}, floats(data))

	// 24-bit audio becomes 16-bit.
	wide := payload.NewPCM([]byte{0x00, 0x00, 0x40, 0x00, 0x00, 0xC0}, 48000, 24, 1, "lpcm")
	out = run(t, `ops: [{pcm: {format: s16}}]`, audioEvent(t, wide))
	narrow := streams.MainPart(out).(*payload.Audio)
	data, _ = narrow.Bytes()
	assert.Equal(t, 16, narrow.BitDepth())
	assert.Equal(t, []int16{16384, -16384}, []int16{int16(binary.LittleEndian.Uint16(data)), int16(binary.LittleEndian.Uint16(data[2:]))})
}

func TestPadOrTrimAndWAV(t *testing.T) {
	ev := audioEvent(t, tone(16000, 0.25, 0.5))
	out := run(t, `ops: [{pad_or_trim: {seconds: 1}}]`, ev)
	padded := streams.MainPart(out).(*payload.Audio)
	assert.Equal(t, 16000, padded.Frames())
	data, _ := padded.Bytes()
	assert.Equal(t, make([]byte, 100), data[len(data)-100:], "padded with silence")

	out = run(t, `ops: [{pad_or_trim: {samples: 100}}]`, ev)
	assert.Equal(t, 100, streams.MainPart(out).(*payload.Audio).Frames())

	out = run(t, `ops: [{pad_or_trim: {samples: 100}}, wav]`, ev)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.Equal(t, "audio/wav", out.GetContentType())
	wav := out.GetBody()
	require.Len(t, wav, 44+200)
	assert.Equal(t, "RIFF", string(wav[:4]))
	assert.Equal(t, "WAVEfmt ", string(wav[8:16]))
	assert.Equal(t, uint16(1), binary.LittleEndian.Uint16(wav[20:]), "integer PCM")
	assert.Equal(t, uint16(1), binary.LittleEndian.Uint16(wav[22:]), "channels")
	assert.Equal(t, uint32(16000), binary.LittleEndian.Uint32(wav[24:]), "sample rate")
	assert.Equal(t, uint16(16), binary.LittleEndian.Uint16(wav[34:]), "bits per sample")
	assert.Equal(t, uint32(200), binary.LittleEndian.Uint32(wav[40:]), "data size")
}

func TestAudioToTensor(t *testing.T) {
	ev := audioEvent(t, tone(16000, 0.01, 0.5))
	out := run(t, `ops: [{to_tensor: {name: audio}}]`, ev)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	tensor := streams.MainPart(out).(*payload.Tensor)
	assert.Equal(t, "FP32", tensor.DataType())
	assert.Equal(t, []int64{160}, tensor.Shape())
	values := floats(tensor.Data())
	assert.InDelta(t, 0.5*math.Sin(2*math.Pi*440/16000), float64(values[1]), 1e-4, "samples from -1 to 1")

	out = run(t, `ops: [{to_tensor: {dtype: INT16}}]`, ev)
	assert.Equal(t, "INT16", streams.MainPart(out).(*payload.Tensor).DataType())
	out = run(t, `ops: [{to_tensor: {layout: NCHW}}]`, ev)
	assert.Contains(t, string(out.GetBody()), "apply to images, not to audio")
}

// Audio without speech is dropped: the node emits nothing for it.
func TestVAD(t *testing.T) {
	speech := audioEvent(t, tone(16000, 1, 0.3))
	quiet := audioEvent(t, tone(16000, 1, 0.001))
	// A short burst in a second of silence.
	burst := tone(16000, 1, 0.001)
	data, _ := burst.Bytes()
	loud, _ := tone(16000, 0.1, 0.3).Bytes()
	copy(data[8000:], loud)
	short := audioEvent(t, burst)

	vad := node(t, `ops: [{vad: {threshold_db: -40, min_speech_ms: 300}}]`)
	assert.Same(t, streams.MainPart(speech), streams.MainPart(vad.process(speech)), "speech is passed on as it is")
	assert.Nil(t, vad.process(quiet), "silence is dropped")
	assert.Nil(t, vad.process(short), "a tenth of a second of sound is not 300 ms of speech")
	assert.NotNil(t, node(t, `ops: [{vad: {min_speech_ms: 50}}]`).process(short))
	assert.True(t, vad.conf.drops())
	assert.False(t, node(t, `ops: [{resample: {rate: 16000}}]`).conf.drops())

	// In a flow: error events pass through, dropped events leave nothing.
	spec := map[string]any{}
	require.NoError(t, yaml.Unmarshal([]byte(`ops: [{resample: {rate: 16000}}, vad]`), &spec))
	config := &model.NodeConfig{Kind: Kind, NodeName: "speech", Spec: spec}
	factory, err := nodes.RegistrySingleton.FactoryFor(Kind, config)
	require.NoError(t, err)
	defer factory.Close()
	f, err := factory.NewFlow(context.Background())
	require.NoError(t, err)
	failed := streams.NewErrorEvent(context.Background(), assert.AnError, 502)
	go func() {
		f.In() <- quiet
		f.In() <- failed
		f.In() <- speech
		close(f.In())
	}()
	var got []streams.Event
	timeout := time.After(5 * time.Second)
	for done := false; !done; {
		select {
		case out, ok := <-f.Out():
			if !ok {
				done = true
				break
			}
			got = append(got, out.(streams.Event))
		case <-timeout:
			t.Fatal("the flow did not finish")
		}
	}
	require.Len(t, got, 2, "nothing is emitted for the silent event")
	assert.Same(t, failed, got[0])
	assert.Equal(t, 16000, streams.MainPart(got[1]).(*payload.Audio).SampleRate())

	dropper, ok := any(&Processor{}).(nodes.EventDropper)
	require.True(t, ok)
	assert.True(t, dropper.DropsEvents(config))
}

// An image whose header declares a huge size is refused with 422 before
// its pixels are allocated: a few bytes cannot exhaust the memory.
func TestDecompressionBombIsUnprocessable(t *testing.T) {
	// A PNG header that declares 8000 x 8000 pixels, and no pixels.
	var bomb bytes.Buffer
	bomb.WriteString("\x89PNG\r\n\x1a\n")
	header := make([]byte, 13)
	binary.BigEndian.PutUint32(header[0:], 8000)
	binary.BigEndian.PutUint32(header[4:], 8000)
	header[8], header[9] = 8, 2
	_ = binary.Write(&bomb, binary.BigEndian, uint32(len(header)))
	bomb.WriteString("IHDR")
	bomb.Write(header)
	_ = binary.Write(&bomb, binary.BigEndian, crc32.ChecksumIEEE(append([]byte("IHDR"), header...)))

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	out := run(t, `ops: [{resize: {width: 10, height: 10}}]`, eventOf(t, bomb.Bytes(), "image/png"))
	runtime.ReadMemStats(&after)
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), "the image is too large")
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(16<<20), "nothing the size of the image is allocated")
}

// An event whose content is a raw part of an image content type (the
// sub-event of a foreach over gathered images, say) is an image to the
// operations, shared with the expressions of the event.
func TestRawImagePartIsAnImage(t *testing.T) {
	ev, err := streams.NewGenericEventBuilder(context.Background()).
		WithMainPart(payload.NewRaw(pngOf(t, picture(6, 4)), "image/png")).Build()
	require.NoError(t, err)
	out := run(t, `ops: [{resize: {width: 3, height: 2}}]`, ev)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	_, decoded := mustImage(t, streams.MainPart(out))
	assert.Equal(t, image.Rect(0, 0, 3, 2), decoded.Bounds())
	assert.True(t, payload.ImageOf(ev).IsDecoded(), "the image of the event was decoded, not a copy")
}

// The X-Audio-* headers describe the last audio the result derives from,
// also when the result is no longer audio: after resample then wav or
// to_tensor they give the new rate, not the rate of the input.
func TestAudioHeadersFollowTheLastAudio(t *testing.T) {
	ev := audioEvent(t, tone(8000, 0.5, 0.5))
	for _, ops := range []string{
		`ops: [{resample: {rate: 16000}}, wav]`,
		`ops: [{resample: {rate: 16000}}, {to_tensor: {}}]`,
		`ops: [{resample: {rate: 16000}}, {pcm: {format: f32}}, wav]`,
	} {
		out := run(t, ops, ev)
		require.Equal(t, 200, out.GetStatus(), "%s: %s", ops, out.GetBody())
		assert.Equal(t, "16000", out.GetHeader("X-Audio-Sample-Rate"), ops)
		assert.Equal(t, "1", out.GetHeader("X-Audio-Channels"), ops)
	}
	out := run(t, `ops: [{resample: {rate: 16000}}, {pcm: {format: f32}}, wav]`, ev)
	assert.Equal(t, "32", out.GetHeader("X-Audio-Bit-Depth"))
	assert.Equal(t, "float", out.GetHeader("X-Audio-Sample-Format"))
	out = run(t, `ops: [{resample: {rate: 16000}}, wav]`, ev)
	assert.Equal(t, "16", out.GetHeader("X-Audio-Bit-Depth"))
	assert.Equal(t, "int", out.GetHeader("X-Audio-Sample-Format"))

	// A result that does not derive from audio leaves them alone.
	picture := pictureEvent(t, 4, 4)
	out = run(t, `ops: [{resize: {width: 2, height: 2}}]`, picture)
	assert.Empty(t, out.GetHeader("X-Audio-Sample-Rate"))
}

// A frame without detections gives no crops: to_tensor refuses an empty
// batch with 422, and says how to route such events.
func TestToTensorOfNoCrops(t *testing.T) {
	out := run(t, `ops: [{crop: {boxes: []}}, {resize: {width: 2, height: 2}}, {to_tensor: {}}]`, pictureEvent(t, 4, 4))
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), "ops[2] (to_tensor): the list of images is empty")
	assert.Contains(t, string(out.GetBody()), "a switch in front of the node")
}

// from_tensor builds an image only within the pixel limit, as decoding does.
func TestFromTensorRespectsThePixelLimit(t *testing.T) {
	t.Cleanup(func() { payload.SetMaxImagePixels(0) })
	payload.SetMaxImagePixels(100)
	tensor, err := payload.NewTensor("image", "UINT8", []int64{3, 10, 11}, make([]byte, 3*10*11))
	require.NoError(t, err)
	ev, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(tensor).Build()
	require.NoError(t, err)
	out := run(t, `ops: [{from_tensor: {layout: CHW}}]`, ev)
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), "the image is too large")

	payload.SetMaxImagePixels(0)
	out = run(t, `ops: [{from_tensor: {layout: CHW}}]`, ev)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
}

// A box with reversed corners, or a negative width or height, is refused,
// for every operation: it is a mistake upstream, not a rectangle. A huge
// coordinate is beyond the edge of the image, on every processor.
func TestInvalidBoxesAreRefused(t *testing.T) {
	ev := pictureEvent(t, 8, 6)
	for _, ops := range []string{
		`ops: [{crop: {box: [6, 1, 2, 4]}}]`,
		`ops: [{crop: {box: [1, 1, -3, 2], format: xywh}}]`,
		`ops: [{blur: {regions: [[1, 5, 3, 2]], sigma: 1}}]`,
		`ops: [{pixelate: {regions: [[1, 1, 0, 2]], block: 2}}]`,
		`ops: [{draw_boxes: {boxes: [[4, 4, 1, 1]]}}]`,
	} {
		out := run(t, ops, ev)
		assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus(), ops)
		assert.Contains(t, string(out.GetBody()), "has its right or bottom edge before its left or top edge", ops)
	}

	out := run(t, `ops: [{crop: {box: [2, 1, 1e300, 1e300]}}]`, ev)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	_, decoded := mustImage(t, streams.MainPart(out))
	assert.Equal(t, image.Rect(0, 0, 6, 5), image.Rect(0, 0, decoded.Bounds().Dx(), decoded.Bounds().Dy()))
	out = run(t, `ops: [{crop: {box: [-1e300, -1e300, 3, 2]}}]`, ev)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	_, decoded = mustImage(t, streams.MainPart(out))
	assert.Equal(t, 3, decoded.Bounds().Dx())
}

// The number of boxes one operation takes for one event is bounded:
// max_boxes, 1024 by default.
func TestMaxBoxes(t *testing.T) {
	ev := pictureEvent(t, 8, 6)
	three := `[[0, 0, 1, 1], [1, 1, 2, 2], [2, 2, 3, 3]]`
	out := run(t, `ops: [{crop: {boxes: `+three+`, max_boxes: 2}}]`, ev)
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), "there are 3 boxes, more than max_boxes (2)")
	out = run(t, `ops: [{blur: {regions: `+three+`, sigma: 1, max_boxes: 2}}]`, ev)
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())

	out = run(t, `ops: [{crop: {boxes: "lists.range(1025).map(i, [0, 0, 1, 1])"}}]`, ev)
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), "more than max_boxes (1024)")
	out = run(t, `ops: [{crop: {boxes: "lists.range(1024).map(i, [0, 0, 1, 1])"}}]`, ev)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.Equal(t, 1024, streams.MainPart(out).(*payload.List).Len())

	err := (&Processor{}).Validate(&model.NodeConfig{Kind: Kind, Spec: map[string]any{
		"ops": []any{map[string]any{"crop": map[string]any{"boxes": []any{}, "max_boxes": -1}}},
	}})
	require.ErrorContains(t, err, "max_boxes must not be negative")
}

// Operations without per-event boxes map over a list; with them they refuse
// a list that arrives with the event, whose images have coordinates of their
// own.
func TestPerEventBoxesOnAList(t *testing.T) {
	out := run(t, `ops: [{crop: {boxes: [[0, 0, 4, 4], [2, 2, 6, 6]]}}, {blur: {sigma: 1}}, {pixelate: {block: 2}}]`, pictureEvent(t, 8, 6))
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.Equal(t, 2, streams.MainPart(out).(*payload.List).Len())

	list := payload.NewList([]streams.Part{payload.ImageOf(pictureEvent(t, 4, 4)), payload.ImageOf(pictureEvent(t, 4, 4))})
	ev, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(list).Build()
	require.NoError(t, err)
	for _, ops := range []string{
		`ops: [{blur: {regions: [[0, 0, 1, 1]], sigma: 1}}]`,
		`ops: [{pixelate: {regions: [[0, 0, 1, 1]]}}]`,
		`ops: [{draw_boxes: {boxes: [[0, 0, 1, 1]]}}]`,
	} {
		out := run(t, ops, ev)
		assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus(), ops)
		assert.Contains(t, string(out.GetBody()), "are given for the event, not for each image of a list (of 2)", ops)
	}
	out = run(t, `ops: [{blur: {sigma: 1}}]`, ev)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
}

// A node keeps working after an operation panics, and reports the event.
func TestPanicIsAnErrorEvent(t *testing.T) {
	register("test_panic", opSpec{accepts: []kind{unknownKind}, produces: imageKind, build: func(map[string]any) (operation, error) {
		return func(*call, streams.Part) (streams.Part, error) { panic("boom") }, nil
	}})
	defer delete(catalog, "test_panic")
	out := run(t, `ops: [test_panic]`, pictureEvent(t, 2, 2))
	assert.Equal(t, http.StatusInternalServerError, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), "failed unexpectedly")
}

// The filter of a resampler is built once per ratio of rates, not for every
// event, and the cached one gives the same samples.
func TestResamplerIsCached(t *testing.T) {
	first := resamplerFor(8000, 16000)
	assert.Same(t, first, resamplerFor(8000, 16000))
	assert.Same(t, first, resamplerFor(22050, 44100), "the same ratio, 1:2")
	assert.Equal(t, newResampler(8000, 16000).taps, first.taps)

	ev := audioEvent(t, tone(8000, 0.5, 0.5))
	a := run(t, `ops: [{resample: {rate: 16000}}]`, ev)
	b := run(t, `ops: [{resample: {rate: 16000}}]`, ev)
	assert.Equal(t, a.GetBody(), b.GetBody())
}

// With kernel 3, 5 or 7 and no sigma, blur uses OpenCV's fixed binomial
// kernels, as cv2.GaussianBlur(img, (k, k), 0) does: one white pixel spreads
// as [1, 2, 1] x [1, 2, 1] / 16 with kernel 3.
func TestBlurSmallKernelsMatchOpenCV(t *testing.T) {
	dot := image.NewGray(image.Rect(0, 0, 5, 5))
	dot.SetGray(2, 2, color.Gray{Y: 255})
	out := run(t, `ops: [{blur: {kernel: 3}}]`, eventOf(t, pngOf(t, dot), "image/png"))
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	_, decoded := mustImage(t, streams.MainPart(out))
	level := func(x, y int) float64 {
		r, _, _, _ := decoded.At(x, y).RGBA()
		return float64(r >> 8)
	}
	assert.InDelta(t, 255*0.25, level(2, 2), 1)
	assert.InDelta(t, 255*0.125, level(1, 2), 1)
	assert.InDelta(t, 255*0.0625, level(1, 1), 1)
}

// A WAV file (an upload, the answer of a speech service) is audio for the
// audio operations: it is read, not sent to a decoder first.
func TestAudioOperationsTakeAWAVFile(t *testing.T) {
	pcm := payload.NewPCM(make([]byte, 2*800), 8000, 16, 1, "lpcm") // 0.1 s at 8 kHz
	out := run(t, `ops: [{resample: {rate: 16000}}]`, eventOf(t, payload.WAV(pcm), "audio/wav"))
	require.Less(t, out.GetStatus(), 400, string(out.GetBody()))
	audio, ok := streams.MainPart(out).(*payload.Audio)
	require.True(t, ok, "the result is audio")
	assert.Equal(t, 16000, audio.SampleRate())
	assert.Equal(t, 1600, audio.Frames())
	assert.Equal(t, "16000", out.GetHeader("X-Audio-Sample-Rate"))

	// Without a content type, the file is recognised by its header.
	out = run(t, `ops: [{pcm: {format: f32}}]`, eventOf(t, payload.WAV(pcm), ""))
	require.Less(t, out.GetStatus(), 400, string(out.GetBody()))
	assert.True(t, streams.MainPart(out).(*payload.Audio).IsFloat())

	out = run(t, `ops: [{resample: {rate: 16000}}]`, eventOf(t, []byte("RIFF\x00\x00\x00\x00WAVEjunk"), "audio/wav"))
	assert.Equal(t, 422, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), "WAV")

	// A WAV file that says 0 bits per sample is refused (422), not a crash
	// of the node (500).
	zero := payload.WAV(pcm)
	binary.LittleEndian.PutUint16(zero[34:36], 0)
	out = run(t, `ops: [{resample: {rate: 16000}}]`, eventOf(t, zero, "audio/wav"))
	assert.Equal(t, 422, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), "0 bits per sample is not supported")
}
