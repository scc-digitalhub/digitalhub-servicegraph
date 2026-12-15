// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package payload

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png" // PNG images can be decoded
	"sync"
	"sync/atomic"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
)

// DefaultJPEGQuality is the quality at which a decoded image is encoded when
// none was given.
const DefaultJPEGQuality = 80

// ContentTypeJPEG is the content type of the serialized form of an image
// that was built from pixels.
const ContentTypeJPEG = "image/jpeg"

// Image is an image part. It is built either from encoded bytes (a JPEG or a
// PNG), which are decoded when its pixels are first needed, or from decoded
// pixels (a video frame), which are encoded as JPEG when its bytes are first
// needed.
type Image struct {
	contentType string
	quality     int

	encodeOnce sync.Once
	encoded    []byte
	encodeErr  error
	// serialized reports whether the encoded form exists.
	serialized atomic.Bool

	decodeOnce sync.Once
	decoded    image.Image
	decodeErr  error
	// pixels reports whether the decoded form exists.
	pixels atomic.Bool

	sizeOnce      sync.Once
	width, height int
	sizeErr       error
}

var _ streams.Part = (*Image)(nil)

// NewEncodedImage returns an image for encoded bytes (JPEG or PNG), which
// must not be modified afterwards. contentType is the content type of data.
func NewEncodedImage(data []byte, contentType string) *Image {
	img := &Image{contentType: contentType, quality: DefaultJPEGQuality, encoded: data}
	img.encodeOnce.Do(func() {})
	img.serialized.Store(true)
	return img
}

// NewImage returns an image for decoded pixels, which must not be modified
// afterwards. Its serialized form is a JPEG of the given quality (1 to 100;
// anything else means DefaultJPEGQuality).
func NewImage(decoded image.Image, quality int) *Image {
	if quality < 1 || quality > 100 {
		quality = DefaultJPEGQuality
	}
	img := &Image{contentType: ContentTypeJPEG, quality: quality, decoded: decoded}
	img.decodeOnce.Do(func() {})
	img.pixels.Store(true)
	return img
}

// NewI420Image returns an image for a frame in planar YUV 4:2:0 layout (all
// of Y, then U, then V, without padding), as video decoders produce it. The
// frame is copied: decoders reuse their buffers.
func NewI420Image(yuv []byte, width, height, quality int) (*Image, error) {
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("invalid frame size %dx%d", width, height)
	}
	frame := image.NewYCbCr(image.Rect(0, 0, width, height), image.YCbCrSubsampleRatio420)
	luma, chroma := len(frame.Y), len(frame.Cb)
	if len(yuv) < luma+2*chroma {
		return nil, fmt.Errorf("a %dx%d frame needs %d bytes, got %d", width, height, luma+2*chroma, len(yuv))
	}
	copy(frame.Y, yuv[:luma])
	copy(frame.Cb, yuv[luma:luma+chroma])
	copy(frame.Cr, yuv[luma+chroma:luma+2*chroma])
	return NewImage(frame, quality), nil
}

// ContentType is the content type of Bytes: that of the encoded bytes the
// image was built from, or JPEG.
func (img *Image) ContentType() string {
	return img.contentType
}

// Bytes returns the image encoded: the bytes it was built from, or a JPEG of
// its pixels, produced on first use.
func (img *Image) Bytes() ([]byte, error) {
	img.encodeOnce.Do(func() {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img.decoded, &jpeg.Options{Quality: img.quality}); err != nil {
			img.encodeErr = fmt.Errorf("encoding the image as JPEG: %w", err)
			return
		}
		img.encoded = buf.Bytes()
		img.serialized.Store(true)
	})
	return img.encoded, img.encodeErr
}

// Decode returns the pixels of the image, decoding its bytes on first use.
// The result must not be modified.
func (img *Image) Decode() (image.Image, error) {
	img.decodeOnce.Do(func() {
		decoded, _, err := image.Decode(bytes.NewReader(img.encoded))
		if err != nil {
			img.decodeErr = fmt.Errorf("decoding the image: %w", err)
			return
		}
		img.decoded = decoded
		img.pixels.Store(true)
	})
	return img.decoded, img.decodeErr
}

// Size returns the width and height of the image. For an image that has not
// been decoded only its header is read.
func (img *Image) Size() (width, height int, err error) {
	img.sizeOnce.Do(func() {
		if img.pixels.Load() {
			bounds := img.decoded.Bounds()
			img.width, img.height = bounds.Dx(), bounds.Dy()
			return
		}
		config, _, err := image.DecodeConfig(bytes.NewReader(img.encoded))
		if err != nil {
			img.sizeErr = fmt.Errorf("reading the image header: %w", err)
			return
		}
		img.width, img.height = config.Width, config.Height
	})
	return img.width, img.height, img.sizeErr
}

// IsEncoded reports whether the encoded form of the image exists: it was
// built from bytes, or Bytes was called.
func (img *Image) IsEncoded() bool {
	return img.serialized.Load()
}

// IsDecoded reports whether the decoded form of the image exists: it was
// built from pixels, or Decode was called.
func (img *Image) IsDecoded() bool {
	return img.pixels.Load()
}

// Channel orders of Pixels.
const (
	RGB  = "rgb"
	BGR  = "bgr"
	Gray = "gray"
)

// Pixels returns the pixels of the image as a UINT8 tensor of shape
// [height, width, channels], row by row: three channels in the given order
// for RGB and BGR, one for Gray. Transparency is ignored.
func (img *Image) Pixels(order string) (*Tensor, error) {
	if order == "" {
		order = RGB
	}
	if order != RGB && order != BGR && order != Gray {
		return nil, fmt.Errorf("unknown channel order %q (expected %q, %q or %q)", order, RGB, BGR, Gray)
	}
	decoded, err := img.Decode()
	if err != nil {
		return nil, err
	}
	if decoded == nil {
		return nil, errors.New("the image has no pixels")
	}
	bounds := decoded.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	channels := 3
	if order == Gray {
		channels = 1
	}
	data := make([]byte, width*height*channels)
	if order == Gray {
		packGray(decoded, data)
	} else {
		packColor(decoded, data, order == BGR)
	}
	return newTensorUnchecked("", "UINT8", []int64{int64(height), int64(width), int64(channels)}, data), nil
}

// packColor writes the pixels of src to dst, three bytes each.
func packColor(src image.Image, dst []byte, bgr bool) {
	bounds := src.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	// r and b are the offsets of red and blue in a pixel.
	r, b := 0, 2
	if bgr {
		r, b = 2, 0
	}
	switch p := src.(type) {
	case *image.YCbCr:
		packYCbCr(p, dst, r, b)
	case *image.RGBA:
		packRGBA(p.Pix, p.Stride, width, height, dst, r, b)
	case *image.NRGBA:
		packRGBA(p.Pix, p.Stride, width, height, dst, r, b)
	case *image.Gray:
		for y := 0; y < height; y++ {
			row := p.Pix[y*p.Stride:]
			out := dst[y*width*3:]
			for x := 0; x < width; x++ {
				out[x*3], out[x*3+1], out[x*3+2] = row[x], row[x], row[x]
			}
		}
	default:
		for y := 0; y < height; y++ {
			out := dst[y*width*3:]
			for x := 0; x < width; x++ {
				red, green, blue, _ := src.At(bounds.Min.X+x, bounds.Min.Y+y).RGBA()
				out[x*3+r], out[x*3+1], out[x*3+b] = byte(red>>8), byte(green>>8), byte(blue>>8)
			}
		}
	}
}

// packYCbCr writes the pixels of a YCbCr image to dst as RGB, three bytes
// each, with red at offset r and blue at offset b of a pixel. The conversion
// is that of color.YCbCrToRGB, with the terms that depend only on the chroma
// computed once for the pixels that share a chroma sample.
func packYCbCr(src *image.YCbCr, dst []byte, r, b int) {
	bounds := src.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	// shift is how many luma columns share a chroma sample, as a power of 2.
	var shift uint
	switch src.SubsampleRatio {
	case image.YCbCrSubsampleRatio420, image.YCbCrSubsampleRatio422:
		shift = 1
	case image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio440:
		shift = 0
	default:
		// Uncommon ratios: one chroma lookup per pixel.
		for y := 0; y < height; y++ {
			yi := src.YOffset(bounds.Min.X, bounds.Min.Y+y)
			out := dst[y*width*3:]
			for x := 0; x < width; x++ {
				ci := src.COffset(bounds.Min.X+x, bounds.Min.Y+y)
				red, green, blue := color.YCbCrToRGB(src.Y[yi+x], src.Cb[ci], src.Cr[ci])
				out[x*3+r], out[x*3+1], out[x*3+b] = red, green, blue
			}
		}
		return
	}
	clamp := func(v int32) byte {
		if uint32(v)&0xff000000 == 0 {
			return byte(v >> 16)
		}
		return byte(^(v >> 31))
	}
	for y := 0; y < height; y++ {
		yi := src.YOffset(bounds.Min.X, bounds.Min.Y+y)
		ci := src.COffset(bounds.Min.X, bounds.Min.Y+y)
		luma := src.Y[yi : yi+width]
		out := dst[y*width*3 : (y+1)*width*3]
		// first is the column, relative to the row, of the first chroma
		// sample: the row may start in the middle of a chroma sample.
		first := bounds.Min.X >> shift
		for x := 0; x < width; {
			c := ci + ((bounds.Min.X + x) >> shift) - first
			cb := int32(src.Cb[c]) - 128
			cr := int32(src.Cr[c]) - 128
			redTerm := 91881 * cr
			greenTerm := -22554*cb - 46802*cr
			blueTerm := 116130 * cb
			// The columns up to the next chroma sample.
			end := (((bounds.Min.X + x) >> shift) + 1) << shift
			end -= bounds.Min.X
			if end > width {
				end = width
			}
			for ; x < end; x++ {
				yy := int32(luma[x]) * 0x10101
				o := out[x*3 : x*3+3 : x*3+3]
				o[r] = clamp(yy + redTerm)
				o[1] = clamp(yy + greenTerm)
				o[b] = clamp(yy + blueTerm)
			}
		}
	}
}

// packRGBA writes four-byte pixels to dst, dropping the fourth byte.
func packRGBA(pix []byte, stride, width, height int, dst []byte, r, b int) {
	for y := 0; y < height; y++ {
		row := pix[y*stride:]
		out := dst[y*width*3:]
		for x := 0; x < width; x++ {
			out[x*3+r], out[x*3+1], out[x*3+b] = row[x*4], row[x*4+1], row[x*4+2]
		}
	}
}

// packGray writes the luminance of the pixels of src to dst, one byte each.
func packGray(src image.Image, dst []byte) {
	bounds := src.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	switch p := src.(type) {
	case *image.YCbCr:
		// The Y plane is the luminance.
		for y := 0; y < height; y++ {
			yi := p.YOffset(bounds.Min.X, bounds.Min.Y+y)
			copy(dst[y*width:(y+1)*width], p.Y[yi:yi+width])
		}
	case *image.Gray:
		for y := 0; y < height; y++ {
			copy(dst[y*width:(y+1)*width], p.Pix[y*p.Stride:y*p.Stride+width])
		}
	default:
		for y := 0; y < height; y++ {
			for x := 0; x < width; x++ {
				dst[y*width+x] = color.GrayModel.Convert(src.At(bounds.Min.X+x, bounds.Min.Y+y)).(color.Gray).Y
			}
		}
	}
}
