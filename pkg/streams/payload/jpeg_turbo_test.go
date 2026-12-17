// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

//go:build libjpegturbo

package payload

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tests in this file run only in a build with libjpeg-turbo. They check
// it against the standard library: what one encodes the other decodes, to
// nearly the same pixels.

// photo returns a picture with smooth areas, edges and some texture.
func photo(width, height int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, color.RGBA{uint8(40 + 150*x/width), uint8(60 + 120*y/height), uint8(90 + (x*7+y*3)%40), 255})
		}
	}
	draw.Draw(img, image.Rect(width/4, height/4, width/2, height/2), image.NewUniform(color.RGBA{220, 60, 40, 255}), image.Point{}, draw.Src)
	return img
}

// as converts a picture to another image type.
func as(dst draw.Image, src image.Image) image.Image {
	draw.Draw(dst, dst.Bounds(), src, src.Bounds().Min, draw.Src)
	return dst
}

// frameOf converts a picture to a YCbCr image of the given chroma layout:
// the luminance of every pixel, and the colour of every pixel written to the
// chroma sample it belongs to (the last one written stays).
func frameOf(src image.Image, ratio image.YCbCrSubsampleRatio) *image.YCbCr {
	bounds := src.Bounds()
	dst := image.NewYCbCr(image.Rect(0, 0, bounds.Dx(), bounds.Dy()), ratio)
	for y := 0; y < bounds.Dy(); y++ {
		for x := 0; x < bounds.Dx(); x++ {
			r, g, b, _ := src.At(bounds.Min.X+x, bounds.Min.Y+y).RGBA()
			yy, cb, cr := color.RGBToYCbCr(uint8(r>>8), uint8(g>>8), uint8(b>>8))
			dst.Y[dst.YOffset(x, y)] = yy
			dst.Cb[dst.COffset(x, y)], dst.Cr[dst.COffset(x, y)] = cb, cr
		}
	}
	return dst
}

// meanDifference returns the mean absolute difference of the RGB values of
// two images of one size.
func meanDifference(t *testing.T, a, b image.Image) float64 {
	t.Helper()
	require.Equal(t, a.Bounds().Size(), b.Bounds().Size())
	pa, pb := make([]byte, a.Bounds().Dx()*a.Bounds().Dy()*3), make([]byte, a.Bounds().Dx()*a.Bounds().Dy()*3)
	packColor(a, pa, false)
	packColor(b, pb, false)
	sum := 0
	for i := range pa {
		d := int(pa[i]) - int(pb[i])
		if d < 0 {
			d = -d
		}
		sum += d
	}
	return float64(sum) / float64(len(pa))
}

func TestTurbo_IsTheCodec(t *testing.T) {
	assert.Equal(t, "libjpeg-turbo", JPEGCodec)
}

// Every kind of image is encoded to a JPEG the standard library reads back
// as nearly the same picture.
func TestTurbo_Encode(t *testing.T) {
	src := photo(64, 48)
	bounds := src.Bounds()
	frame := frameOf(src, image.YCbCrSubsampleRatio420)
	images := map[string]image.Image{
		"RGBA":           src,
		"NRGBA":          as(image.NewNRGBA(bounds), src),
		"frame (4:2:0)":  frame,
		"YCbCr 4:4:4":    frameOf(src, image.YCbCrSubsampleRatio444),
		"YCbCr 4:2:2":    frameOf(src, image.YCbCrSubsampleRatio422),
		"gray":           as(image.NewGray(bounds), src),
		"paletted":       as(image.NewPaletted(bounds, color.Palette{color.Black, color.White, color.RGBA{200, 50, 50, 255}, color.RGBA{50, 100, 200, 255}}), src),
		"crop, aligned":  frame.SubImage(image.Rect(8, 6, 40, 30)),
		"crop, odd":      frame.SubImage(image.Rect(7, 5, 40, 30)),
		"RGBA crop":      src.SubImage(image.Rect(5, 3, 33, 21)),
		"gray crop":      as(image.NewGray(bounds), src).(*image.Gray).SubImage(image.Rect(3, 3, 20, 20)),
		"one pixel":      src.SubImage(image.Rect(10, 10, 11, 11)),
		"odd size frame": frameOf(photo(33, 17), image.YCbCrSubsampleRatio420),
	}
	for name, img := range images {
		t.Run(name, func(t *testing.T) {
			encoded, err := EncodeJPEG(img, 95)
			require.NoError(t, err)
			decoded, err := jpeg.Decode(bytes.NewReader(encoded))
			require.NoError(t, err, "the standard library must read what libjpeg-turbo wrote")
			// The reference: the same image encoded by the standard library.
			var reference bytes.Buffer
			require.NoError(t, jpeg.Encode(&reference, img, &jpeg.Options{Quality: 95}))
			expected, err := jpeg.Decode(&reference)
			require.NoError(t, err)
			tolerance := 2.5
			if name == "paletted" || name == "one pixel" {
				tolerance = 6 // hard edges everywhere, or nothing to average over
			}
			difference := meanDifference(t, decoded, expected)
			t.Logf("encoded by libjpeg-turbo against encoded by the standard library: mean difference %.2f", difference)
			assert.LessOrEqual(t, difference, tolerance)
			_, isGray := img.(*image.Gray)
			_, decodedGray := decoded.(*image.Gray)
			assert.Equal(t, isGray, decodedGray, "a gray image stays gray")
		})
	}

	// A lower quality gives a smaller file; an invalid quality the default.
	low, err := EncodeJPEG(src, 20)
	require.NoError(t, err)
	high, err := EncodeJPEG(src, 95)
	require.NoError(t, err)
	assert.Less(t, len(low), len(high))
	fallback, err := EncodeJPEG(src, 0)
	require.NoError(t, err)
	usual, err := EncodeJPEG(src, DefaultJPEGQuality)
	require.NoError(t, err)
	assert.Equal(t, usual, fallback)

	_, err = EncodeJPEG(image.NewRGBA(image.Rect(0, 0, 0, 0)), 80)
	require.Error(t, err)
}

// JPEGs are decoded to the image types, and nearly the pixels, the standard
// library gives; what libjpeg-turbo is not used for is decoded by the
// standard library.
func TestTurbo_Decode(t *testing.T) {
	src := photo(61, 45)
	encode := func(img image.Image) []byte {
		var buf bytes.Buffer
		require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 92}))
		return buf.Bytes()
	}
	for name, data := range map[string][]byte{
		"colour": encode(src),
		"gray":   encode(as(image.NewGray(src.Bounds()), src)),
	} {
		t.Run(name, func(t *testing.T) {
			byTurbo, err := turboDecode(data)
			require.NoError(t, err)
			require.NotNil(t, byTurbo, "libjpeg-turbo must decode this itself")
			decoded, err := decodeImage(data)
			require.NoError(t, err)
			expected, err := jpeg.Decode(bytes.NewReader(data))
			require.NoError(t, err)
			assert.IsType(t, expected, decoded, "the same image type as the standard library")
			assert.Equal(t, expected.Bounds(), decoded.Bounds())
			difference := meanDifference(t, decoded, expected)
			t.Logf("decoded by libjpeg-turbo against decoded by the standard library: mean difference %.2f", difference)
			assert.LessOrEqual(t, difference, 1.5)
			if ycbcr, ok := decoded.(*image.YCbCr); ok {
				assert.Equal(t, expected.(*image.YCbCr).SubsampleRatio, ycbcr.SubsampleRatio)
			}
		})
	}

	// Through the part: size, pixels and tensor work as in the default build.
	img := NewEncodedImage(encode(src), "image/jpeg")
	pixels, err := img.Pixels(RGB)
	require.NoError(t, err)
	assert.Equal(t, []int64{45, 61, 3}, pixels.Shape())

	// A PNG, and data that is not an image, go the usual way.
	_, err = decodeImage([]byte("not an image"))
	require.Error(t, err)
	// A truncated JPEG is an error, as it is for the standard library.
	data := encode(src)
	_, err = decodeImage(data[:len(data)/2])
	require.Error(t, err)
	_, stdErr := jpeg.Decode(bytes.NewReader(data[:len(data)/2]))
	require.Error(t, stdErr)
}

// A frame goes through encoding and decoding and comes back nearly the same.
func TestTurbo_FrameRoundTrip(t *testing.T) {
	frame, err := NewI420Image(testFrame(320, 240), 320, 240, 90)
	require.NoError(t, err)
	encoded, err := frame.Bytes()
	require.NoError(t, err)
	back, err := NewEncodedImage(encoded, ContentTypeJPEG).Decode()
	require.NoError(t, err)
	original, _ := frame.Decode()
	assert.LessOrEqual(t, meanDifference(t, back, original), 2.0)
}

// Compressors and decompressors are pooled: many goroutines at once.
func TestTurbo_Concurrent(t *testing.T) {
	src := photo(96, 72)
	reference, err := EncodeJPEG(src, 85)
	require.NoError(t, err)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 40 {
				encoded, err := EncodeJPEG(src, 85)
				if err != nil || !bytes.Equal(encoded, reference) {
					t.Errorf("encoding is not repeatable: %v", err)
					return
				}
				if decoded, err := decodeImage(encoded); err != nil || decoded.Bounds().Dx() != 96 {
					t.Errorf("decoding failed: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// A transparent image is encoded the same way by both builds: its colour
// premultiplied by its alpha, as if over black.
func TestTurbo_TransparentImageAsTheStandardLibrary(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 240, G: 120, B: 60, A: uint8(x * 8)})
		}
	}
	encoded, err := EncodeJPEG(img, 95)
	require.NoError(t, err)
	turbo, err := jpeg.Decode(bytes.NewReader(encoded))
	require.NoError(t, err)

	var reference bytes.Buffer
	require.NoError(t, jpeg.Encode(&reference, img, &jpeg.Options{Quality: 95}))
	standard, err := jpeg.Decode(bytes.NewReader(reference.Bytes()))
	require.NoError(t, err)

	difference := meanDifference(t, turbo, standard)
	t.Logf("transparent image, libjpeg-turbo against the standard library: mean difference %.2f", difference)
	assert.LessOrEqual(t, difference, 1.5)
}
