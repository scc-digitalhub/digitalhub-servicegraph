// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package payload

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testFrame returns a planar YUV 4:2:0 frame with a gradient.
func testFrame(width, height int) []byte {
	cw, ch := (width+1)/2, (height+1)/2
	yuv := make([]byte, width*height+2*cw*ch)
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			yuv[y*width+x] = byte(16 + (x*200)/width)
		}
	}
	for i := 0; i < cw*ch; i++ {
		yuv[width*height+i] = byte(100 + i%50)
		yuv[width*height+cw*ch+i] = byte(140 + i%40)
	}
	return yuv
}

func testJPEG(t testing.TB, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{byte(x * 255 / width), byte(y * 255 / height), 128, 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}))
	return buf.Bytes()
}

func TestRaw(t *testing.T) {
	part := NewRaw([]byte(`{"a": 1}`), "application/json")
	body, err := part.Bytes()
	require.NoError(t, err)
	assert.Equal(t, `{"a": 1}`, string(body))
	assert.Equal(t, "application/json", part.ContentType())
}

// A frame is encoded only when its bytes are asked for, and once.
func TestImage_FrameIsEncodedOnDemand(t *testing.T) {
	img, err := NewI420Image(testFrame(64, 48), 64, 48, 85)
	require.NoError(t, err)
	assert.True(t, img.IsDecoded())
	assert.False(t, img.IsEncoded())
	assert.Equal(t, ContentTypeJPEG, img.ContentType())

	width, height, err := img.Size()
	require.NoError(t, err)
	assert.Equal(t, 64, width)
	assert.Equal(t, 48, height)
	_, err = img.Pixels(RGB)
	require.NoError(t, err)
	assert.False(t, img.IsEncoded(), "reading the size and the pixels must not encode the frame")

	encoded, err := img.Bytes()
	require.NoError(t, err)
	assert.True(t, img.IsEncoded())
	decoded, err := jpeg.Decode(bytes.NewReader(encoded))
	require.NoError(t, err)
	assert.Equal(t, image.Rect(0, 0, 64, 48), decoded.Bounds())

	again, err := img.Bytes()
	require.NoError(t, err)
	assert.Same(t, &encoded[0], &again[0], "the frame is encoded once")
}

// The frame is copied: video decoders reuse their buffers.
func TestImage_FrameIsCopied(t *testing.T) {
	yuv := testFrame(8, 8)
	img, err := NewI420Image(yuv, 8, 8, 0)
	require.NoError(t, err)
	before, err := img.Pixels(Gray)
	require.NoError(t, err)
	for i := range yuv {
		yuv[i] = 0
	}
	after, err := img.Pixels(Gray)
	require.NoError(t, err)
	assert.Equal(t, before.Data(), after.Data())
}

func TestImage_FrameErrors(t *testing.T) {
	_, err := NewI420Image(make([]byte, 10), 8, 8, 80)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "needs 96 bytes")
	_, err = NewI420Image(nil, 0, 8, 80)
	require.Error(t, err)

	// Odd sizes have chroma planes rounded up.
	img, err := NewI420Image(testFrame(7, 5), 7, 5, 80)
	require.NoError(t, err)
	width, height, err := img.Size()
	require.NoError(t, err)
	assert.Equal(t, [2]int{7, 5}, [2]int{width, height})
	_, err = img.Bytes()
	require.NoError(t, err)
}

// Encoded bytes are decoded only when the pixels are asked for, and once;
// they are returned as they are.
func TestImage_BytesAreDecodedOnDemand(t *testing.T) {
	data := testJPEG(t, 40, 30)
	img := NewEncodedImage(data, "image/jpeg")
	assert.True(t, img.IsEncoded())
	assert.False(t, img.IsDecoded())

	encoded, err := img.Bytes()
	require.NoError(t, err)
	assert.Same(t, &data[0], &encoded[0], "the bytes are not re-encoded")

	width, height, err := img.Size()
	require.NoError(t, err)
	assert.Equal(t, [2]int{40, 30}, [2]int{width, height})
	assert.False(t, img.IsDecoded(), "the size is read from the header")

	first, err := img.Decode()
	require.NoError(t, err)
	assert.True(t, img.IsDecoded())
	second, err := img.Decode()
	require.NoError(t, err)
	assert.Same(t, first, second, "the bytes are decoded once")
}

func TestImage_PNG(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	src.Set(0, 0, color.NRGBA{10, 20, 30, 255})
	src.Set(2, 1, color.NRGBA{200, 100, 50, 255})
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, src))

	img := NewEncodedImage(buf.Bytes(), "image/png")
	assert.Equal(t, "image/png", img.ContentType())
	pixels, err := img.Pixels(RGB)
	require.NoError(t, err)
	assert.Equal(t, []int64{2, 3, 3}, pixels.Shape())
	assert.Equal(t, []byte{10, 20, 30}, pixels.Data()[0:3])
	assert.Equal(t, []byte{200, 100, 50}, pixels.Data()[15:18])

	pixels, err = img.Pixels(BGR)
	require.NoError(t, err)
	assert.Equal(t, []byte{30, 20, 10}, pixels.Data()[0:3])
}

func TestImage_InvalidBytes(t *testing.T) {
	img := NewEncodedImage([]byte("not an image"), "image/jpeg")
	_, err := img.Decode()
	require.Error(t, err)
	_, _, err = img.Size()
	require.Error(t, err)
	_, err = img.Pixels(RGB)
	require.Error(t, err)
	// The bytes are still what they are.
	body, err := img.Bytes()
	require.NoError(t, err)
	assert.Equal(t, "not an image", string(body))
}

// The pixels of a frame are converted like the standard library converts
// them.
func TestImage_PixelsOfAFrame(t *testing.T) {
	const width, height = 16, 10
	yuv := testFrame(width, height)
	img, err := NewI420Image(yuv, width, height, 80)
	require.NoError(t, err)
	decoded, err := img.Decode()
	require.NoError(t, err)

	rgb, err := img.Pixels(RGB)
	require.NoError(t, err)
	assert.Equal(t, "UINT8", rgb.DataType())
	assert.Equal(t, []int64{height, width, 3}, rgb.Shape())
	bgr, err := img.Pixels(BGR)
	require.NoError(t, err)
	gray, err := img.Pixels(Gray)
	require.NoError(t, err)
	assert.Equal(t, []int64{height, width, 1}, gray.Shape())

	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			r, g, b, _ := decoded.At(x, y).RGBA()
			want := []byte{byte(r >> 8), byte(g >> 8), byte(b >> 8)}
			i := (y*width + x) * 3
			require.Equal(t, want, rgb.Data()[i:i+3], "pixel %d,%d", x, y)
			require.Equal(t, []byte{want[2], want[1], want[0]}, bgr.Data()[i:i+3], "pixel %d,%d", x, y)
			require.Equal(t, yuv[y*width+x], gray.Data()[y*width+x], "pixel %d,%d", x, y)
		}
	}

	_, err = img.Pixels("hsv")
	require.Error(t, err)
	def, err := img.Pixels("")
	require.NoError(t, err)
	assert.Equal(t, rgb.Data(), def.Data(), "RGB is the default order")
}

// Sub-images (a crop that starts at any column) and every chroma layout are
// converted like the standard library converts them.
func TestImage_PixelsOfCroppedAndSubsampledFrames(t *testing.T) {
	for _, ratio := range []image.YCbCrSubsampleRatio{
		image.YCbCrSubsampleRatio420, image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio444,
		image.YCbCrSubsampleRatio440, image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410,
	} {
		full := image.NewYCbCr(image.Rect(0, 0, 17, 9), ratio)
		for i := range full.Y {
			full.Y[i] = byte(i * 7)
		}
		for i := range full.Cb {
			full.Cb[i], full.Cr[i] = byte(40+i*11), byte(250-i*13)
		}
		for _, rect := range []image.Rectangle{full.Bounds(), image.Rect(3, 1, 12, 8), image.Rect(4, 2, 5, 3), image.Rect(1, 0, 17, 9)} {
			crop := full.SubImage(rect)
			pixels, err := NewImage(crop, 0).Pixels(RGB)
			require.NoError(t, err)
			require.Equal(t, []int64{int64(rect.Dy()), int64(rect.Dx()), 3}, pixels.Shape())
			for y := 0; y < rect.Dy(); y++ {
				for x := 0; x < rect.Dx(); x++ {
					r, g, b, _ := crop.At(rect.Min.X+x, rect.Min.Y+y).RGBA()
					i := (y*rect.Dx() + x) * 3
					require.Equal(t, []byte{byte(r >> 8), byte(g >> 8), byte(b >> 8)}, pixels.Data()[i:i+3],
						"ratio %v, crop %v, pixel %d,%d", ratio, rect, x, y)
				}
			}
		}
	}
}

func TestImage_PixelsOfOtherImages(t *testing.T) {
	gray := image.NewGray(image.Rect(0, 0, 2, 1))
	gray.Pix[0], gray.Pix[1] = 7, 9
	pixels, err := NewImage(gray, 0).Pixels(RGB)
	require.NoError(t, err)
	assert.Equal(t, []byte{7, 7, 7, 9, 9, 9}, pixels.Data())
	pixels, err = NewImage(gray, 0).Pixels(Gray)
	require.NoError(t, err)
	assert.Equal(t, []byte{7, 9}, pixels.Data())

	// An image type without a fast path, here with a non-zero origin.
	paletted := image.NewPaletted(image.Rect(5, 5, 7, 6), color.Palette{color.RGBA{1, 2, 3, 255}, color.RGBA{250, 0, 0, 255}})
	paletted.SetColorIndex(6, 5, 1)
	pixels, err = NewImage(paletted, 0).Pixels(RGB)
	require.NoError(t, err)
	assert.Equal(t, []byte{1, 2, 3, 250, 0, 0}, pixels.Data())
	pixels, err = NewImage(paletted, 0).Pixels(Gray)
	require.NoError(t, err)
	assert.Len(t, pixels.Data(), 2)
}

// Conversions are safe to ask for from several goroutines and happen once.
func TestImage_ConcurrentUse(t *testing.T) {
	frame, err := NewI420Image(testFrame(320, 240), 320, 240, 80)
	require.NoError(t, err)
	encoded := NewEncodedImage(testJPEG(t, 320, 240), "image/jpeg")

	var wg sync.WaitGroup
	bodies := make([][]byte, 16)
	images := make([]image.Image, 16)
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bodies[i], _ = frame.Bytes()
			images[i], _ = encoded.Decode()
			_, _, _ = encoded.Size()
			_, _ = frame.Pixels(RGB)
		}()
	}
	wg.Wait()
	for i := range 16 {
		require.NotEmpty(t, bodies[i])
		assert.Same(t, &bodies[0][0], &bodies[i][0])
		assert.Same(t, images[0], images[i])
	}
}

func TestAudio(t *testing.T) {
	data := make([]byte, 16000*2*2) // one second of 16-bit stereo
	audio := NewPCM(data, 16000, 16, 2, "lpcm")
	body, err := audio.Bytes()
	require.NoError(t, err)
	assert.Len(t, body, len(data))
	assert.Equal(t, ContentTypePCM, audio.ContentType())
	assert.Equal(t, 16000, audio.SampleRate())
	assert.Equal(t, 16, audio.BitDepth())
	assert.Equal(t, 2, audio.Channels())
	assert.Equal(t, "lpcm", audio.Codec())
	assert.Equal(t, 16000, audio.Frames())
	assert.Equal(t, time.Second, audio.Duration())

	assert.Zero(t, NewPCM(data, 0, 16, 1, "").Duration())
	assert.Zero(t, NewPCM(data, 8000, 16, 0, "").Frames())
}

func TestTensor(t *testing.T) {
	raw := make([]byte, 12)
	for i, v := range []float32{0.5, -1, 2.25} {
		binary.LittleEndian.PutUint32(raw[4*i:], math.Float32bits(v))
	}
	shape := []int64{1, 3}
	tensor, err := NewTensor("scores", "fp32", shape, raw)
	require.NoError(t, err)
	assert.Equal(t, "scores", tensor.Name())
	assert.Equal(t, "FP32", tensor.DataType())
	assert.Equal(t, int64(3), tensor.Elements())
	assert.Equal(t, ContentTypeJSON, tensor.ContentType())

	shape[1] = 99
	assert.Equal(t, []int64{1, 3}, tensor.Shape(), "the shape is copied")
	tensor.Shape()[0] = 99
	assert.Equal(t, []int64{1, 3}, tensor.Shape())

	body, err := tensor.Bytes()
	require.NoError(t, err)
	assert.JSONEq(t, `{"name": "scores", "datatype": "FP32", "shape": [1, 3], "data": [0.5, -1, 2.25]}`, string(body))

	renamed := tensor.WithName("input__0")
	assert.Equal(t, "input__0", renamed.Name())
	assert.Equal(t, "scores", tensor.Name())
	assert.Same(t, &tensor.Data()[0], &renamed.Data()[0], "the data is shared")
	body, err = renamed.Bytes()
	require.NoError(t, err)
	assert.Contains(t, string(body), `"name":"input__0"`)

	pixels, err := NewTensor("", "UINT8", []int64{2, 2}, []byte{1, 2, 3, 250})
	require.NoError(t, err)
	body, err = pixels.Bytes()
	require.NoError(t, err)
	// The name is always written, as Open Inference requires, even empty.
	assert.JSONEq(t, `{"name": "", "datatype": "UINT8", "shape": [2, 2], "data": [1, 2, 3, 250]}`, string(body))
}

func TestTensor_Bytes(t *testing.T) {
	framed := func(elements ...string) []byte {
		var out []byte
		for _, e := range elements {
			out = binary.LittleEndian.AppendUint32(out, uint32(len(e)))
			out = append(out, e...)
		}
		return out
	}
	tensor, err := NewTensor("caption", "BYTES", []int64{2}, framed("a dog", ""))
	require.NoError(t, err)
	body, err := tensor.Bytes()
	require.NoError(t, err)
	assert.JSONEq(t, `{"name": "caption", "datatype": "BYTES", "shape": [2], "data": ["a dog", ""]}`, string(body))

	// Data that is not framed is one string.
	tensor, err = NewTensor("caption", "BYTES", []int64{1}, []byte("plain text"))
	require.NoError(t, err)
	body, err = tensor.Bytes()
	require.NoError(t, err)
	assert.JSONEq(t, `{"name": "caption", "datatype": "BYTES", "shape": [1], "data": ["plain text"]}`, string(body))

	// An empty BYTES tensor has no element, not one empty string.
	tensor, err = NewTensor("caption", "BYTES", []int64{0}, nil)
	require.NoError(t, err)
	body, err = tensor.Bytes()
	require.NoError(t, err)
	assert.JSONEq(t, `{"name": "caption", "datatype": "BYTES", "shape": [0], "data": []}`, string(body))

	// The number of elements must be the one the shape says.
	_, err = NewTensor("caption", "BYTES", []int64{3}, framed("a", "b"))
	assert.ErrorContains(t, err, "shape [3] of BYTES needs 3 elements, got 2")
	_, err = NewTensor("caption", "BYTES", []int64{2}, []byte("plain text"))
	assert.ErrorContains(t, err, "needs 2 elements, got 1")
	_, err = NewTensor("caption", "BYTES", []int64{1}, nil)
	assert.ErrorContains(t, err, "needs 1 elements, got 0")
}

func TestTensor_Validation(t *testing.T) {
	_, err := NewTensor("x", "FP32", []int64{2, 2}, make([]byte, 12))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "needs 16 bytes, got 12")
	_, err = NewTensor("x", "FLOAT", []int64{1}, make([]byte, 4))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown data type")
	_, err = NewTensor("x", "FP32", []int64{-1, 4}, make([]byte, 16))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid shape")

	// A shape whose element count overflows wraps around to a small number:
	// 3 x 2^31 x 2^33 is 3 x 2^64, which is 0 modulo 2^64.
	_, err = NewTensor("x", "UINT8", []int64{1, 3, 1 << 31, 1 << 33}, nil)
	require.ErrorContains(t, err, "too many elements")
	_, err = NewTensor("x", "FP64", []int64{1 << 61}, nil)
	require.ErrorContains(t, err, "too many elements")

	empty, err := NewTensor("x", "INT64", []int64{0}, nil)
	require.NoError(t, err)
	assert.Zero(t, empty.Elements())

	size, ok := ElementSize("fp16")
	assert.True(t, ok)
	assert.Equal(t, 2, size)
	_, ok = ElementSize("BYTES")
	assert.False(t, ok)

	// A value JSON cannot express is an error of the serialization, not a
	// silent loss.
	raw := make([]byte, 4)
	binary.LittleEndian.PutUint32(raw, math.Float32bits(float32(math.NaN())))
	nan, err := NewTensor("x", "FP32", []int64{1}, raw)
	require.NoError(t, err)
	_, err = nan.Bytes()
	require.Error(t, err)
}

func TestImageOf(t *testing.T) {
	data := testJPEG(t, 20, 10)
	ev, err := streams.NewGenericEvent(context.Background(), data, "", "", map[string]string{"Content-Type": "image/jpeg; q=1"}, nil, 200)
	require.NoError(t, err)
	img := ImageOf(ev)
	require.NotNil(t, img)
	assert.Same(t, img, ImageOf(ev), "the image of a body is built once per event")
	width, _, err := img.Size()
	require.NoError(t, err)
	assert.Equal(t, 20, width)

	frame, err := NewI420Image(testFrame(8, 8), 8, 8, 80)
	require.NoError(t, err)
	withPart, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(frame).Build()
	require.NoError(t, err)
	assert.Same(t, frame, ImageOf(withPart))
	assert.Equal(t, ContentTypeJPEG, withPart.GetContentType())
	assert.False(t, frame.IsEncoded())
	assert.NotEmpty(t, withPart.GetBody(), "the body of the event is the encoded frame")
	assert.True(t, frame.IsEncoded())

	text, err := streams.NewGenericEvent(context.Background(), []byte(`{}`), "", "", map[string]string{"Content-Type": "application/json"}, nil, 200)
	require.NoError(t, err)
	assert.Nil(t, ImageOf(text))
	empty, err := streams.NewGenericEvent(context.Background(), nil, "", "", map[string]string{"Content-Type": "image/jpeg"}, nil, 200)
	require.NoError(t, err)
	assert.Nil(t, ImageOf(empty))
	// A main part of bytes of an image content type is an image too, built
	// once per event; one of another content type is not.
	rawImage, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(NewRaw(data, "image/jpeg")).Build()
	require.NoError(t, err)
	fromRaw := ImageOf(rawImage)
	require.NotNil(t, fromRaw)
	assert.Same(t, fromRaw, ImageOf(rawImage))
	assert.Equal(t, "image/jpeg", fromRaw.ContentType())
	width, _, err = fromRaw.Size()
	require.NoError(t, err)
	assert.Equal(t, 20, width)
	rawJSON, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(NewRaw([]byte(`{}`), ContentTypeJSON)).Build()
	require.NoError(t, err)
	assert.Nil(t, ImageOf(rawJSON))
	rawEmpty, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(NewRaw(nil, "image/png")).Build()
	require.NoError(t, err)
	assert.Nil(t, ImageOf(rawEmpty))
	tensor, err := NewTensor("t", "UINT8", []int64{1}, []byte{1})
	require.NoError(t, err)
	tensorEvent, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(tensor).Build()
	require.NoError(t, err)
	assert.Nil(t, ImageOf(tensorEvent))
	assert.Nil(t, ImageOf(nil))

	assert.Same(t, frame, AsImage(frame))
	assert.NotNil(t, AsImage(NewRaw(data, "Image/JPEG; q=1")))
	assert.Nil(t, AsImage(NewRaw(data, "application/octet-stream")))
}

// pngBomb returns a small PNG whose header declares a width x height image:
// decoding it would allocate memory for all those pixels before finding that
// the data is missing.
func pngBomb(width, height uint32) []byte {
	chunk := func(kind string, data []byte) []byte {
		var out bytes.Buffer
		_ = binary.Write(&out, binary.BigEndian, uint32(len(data)))
		out.WriteString(kind)
		out.Write(data)
		_ = binary.Write(&out, binary.BigEndian, crc32.ChecksumIEEE(append([]byte(kind), data...)))
		return out.Bytes()
	}
	header := make([]byte, 13)
	binary.BigEndian.PutUint32(header[0:], width)
	binary.BigEndian.PutUint32(header[4:], height)
	header[8], header[9] = 8, 2 // 8 bits per sample, RGB
	var out bytes.Buffer
	out.WriteString("\x89PNG\r\n\x1a\n")
	out.Write(chunk("IHDR", header))
	out.Write(chunk("IDAT", []byte{0x78, 0x9c, 0x03, 0x00, 0x00, 0x00, 0x00, 0x01}))
	out.Write(chunk("IEND", nil))
	return out.Bytes()
}

// An image whose header declares more pixels than the limit is refused
// before its pixels are allocated.
func TestImage_DecompressionBombIsRefused(t *testing.T) {
	bomb := pngBomb(8000, 8000)
	require.Less(t, len(bomb), 100)

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	img := NewEncodedImage(bomb, "image/png")
	_, err := img.Decode()
	runtime.ReadMemStats(&after)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrImageTooLarge)
	assert.Contains(t, err.Error(), "8000x8000 is 64000000 pixels, more than the limit of 25000000")
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(1<<20), "nothing the size of the image is allocated")
	_, err = img.Pixels(RGB)
	assert.ErrorIs(t, err, ErrImageTooLarge)

	// Reading its size needs the header only, and is allowed.
	width, height, err := NewEncodedImage(bomb, "image/png").Size()
	require.NoError(t, err)
	assert.Equal(t, []int{8000, 8000}, []int{width, height})
}

// The limit is a setting; it applies to JPEG and PNG alike.
func TestImage_MaxPixelsSetting(t *testing.T) {
	t.Cleanup(func() { SetMaxImagePixels(0) })
	assert.Equal(t, DefaultMaxImagePixels, MaxImagePixels())

	SetMaxImagePixels(20 * 10)
	_, err := NewEncodedImage(testJPEG(t, 20, 10), ContentTypeJPEG).Decode()
	require.NoError(t, err, "exactly at the limit")
	_, err = NewEncodedImage(testJPEG(t, 21, 10), ContentTypeJPEG).Decode()
	assert.ErrorIs(t, err, ErrImageTooLarge)
	var pngData bytes.Buffer
	require.NoError(t, png.Encode(&pngData, image.NewGray(image.Rect(0, 0, 30, 10))))
	_, err = NewEncodedImage(pngData.Bytes(), "image/png").Decode()
	assert.ErrorIs(t, err, ErrImageTooLarge)

	SetMaxImagePixels(0)
	assert.Equal(t, DefaultMaxImagePixels, MaxImagePixels())
	_, err = NewEncodedImage(pngData.Bytes(), "image/png").Decode()
	require.NoError(t, err)
}

func TestImageContentType(t *testing.T) {
	contentType, err := ImageContentType(testJPEG(t, 4, 4))
	require.NoError(t, err)
	assert.Equal(t, "image/jpeg", contentType)
	contentType, err = ImageContentType(pngBomb(4, 4))
	require.NoError(t, err)
	assert.Equal(t, "image/png", contentType)
	_, err = ImageContentType([]byte("not an image"))
	assert.ErrorContains(t, err, "not a supported image")
}

func TestMediaType(t *testing.T) {
	assert.Equal(t, "image/jpeg", MediaType("Image/JPEG; q=0.9"))
	assert.Equal(t, "", MediaType(""))
	assert.Equal(t, "weird type", MediaType(" Weird Type "))
}

// Benchmarks on a 1080p frame: what an event costs when a frame is
// serialized as JPEG, decoded back, or turned into a tensor directly.
func benchmarkFrame(b *testing.B) []byte {
	b.Helper()
	return testFrame(1920, 1080)
}

func BenchmarkFrame_EncodeJPEG(b *testing.B) {
	yuv := benchmarkFrame(b)
	b.ReportAllocs()
	for b.Loop() {
		img, _ := NewI420Image(yuv, 1920, 1080, 80)
		if _, err := img.Bytes(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkFrame_DecodeJPEG(b *testing.B) {
	img, _ := NewI420Image(benchmarkFrame(b), 1920, 1080, 80)
	encoded, err := img.Bytes()
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(encoded)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := NewEncodedImage(encoded, ContentTypeJPEG).Decode(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkFrame_CopyOnly(b *testing.B) {
	yuv := benchmarkFrame(b)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := NewI420Image(yuv, 1920, 1080, 80); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkFrame_PixelsRGB(b *testing.B) {
	img, _ := NewI420Image(benchmarkFrame(b), 1920, 1080, 80)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := img.Pixels(RGB); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkFrame_PixelsGray(b *testing.B) {
	img, _ := NewI420Image(benchmarkFrame(b), 1920, 1080, 80)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := img.Pixels(Gray); err != nil {
			b.Fatal(err)
		}
	}
}

// The elements of a list that hold bytes of an image content type are images,
// built once with the list: every reader shares one image and its decoded
// form. The serialized list is the same.
func TestList_RawImagesAreImages(t *testing.T) {
	data := testJPEG(t, 6, 4)
	items := []streams.Part{NewRaw(data, "image/jpeg"), NewRaw([]byte(`{"a": 1}`), ContentTypeJSON)}
	list := NewList(items)
	img, ok := list.Items()[0].(*Image)
	require.True(t, ok, "got %T", list.Items()[0])
	assert.Same(t, img, list.Items()[0].(*Image))
	assert.Equal(t, "image/jpeg", img.ContentType())
	_, isRaw := list.Items()[1].(*Raw)
	assert.True(t, isRaw)
	_, stillRaw := items[0].(*Raw)
	assert.True(t, stillRaw, "the slice of the caller is not changed")

	serialized, err := list.Bytes()
	require.NoError(t, err)
	expected, err := NewList([]streams.Part{NewEncodedImage(data, "image/jpeg"), items[1]}).Bytes()
	require.NoError(t, err)
	assert.Equal(t, string(expected), string(serialized))
}

// WrapI420Image uses the buffer it is given, without a copy, and gives the
// same image as NewI420Image, which copies it.
func TestImage_WrapI420ImageSharesTheBuffer(t *testing.T) {
	for _, size := range [][2]int{{8, 6}, {7, 5}} {
		w, h := size[0], size[1]
		yuv := testFrame(w, h)
		copied, err := NewI420Image(yuv, w, h, 90)
		require.NoError(t, err)
		wrapped, err := WrapI420Image(yuv, w, h, 90)
		require.NoError(t, err)
		a, err := copied.Pixels(RGB)
		require.NoError(t, err)
		b, err := wrapped.Pixels(RGB)
		require.NoError(t, err)
		assert.Equal(t, a.Data(), b.Data(), "%dx%d", w, h)

		decoded, err := wrapped.Decode()
		require.NoError(t, err)
		frame := decoded.(*image.YCbCr)
		assert.Same(t, &yuv[0], &frame.Y[0], "no copy")
		assert.Equal(t, len(frame.Y), cap(frame.Y), "a plane cannot grow into the next")
	}
	_, err := WrapI420Image(make([]byte, 10), 8, 6, 90)
	assert.ErrorContains(t, err, "needs 72 bytes")
}
