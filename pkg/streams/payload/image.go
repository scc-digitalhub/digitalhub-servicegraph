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
	_ "image/jpeg" // JPEG and PNG images can be decoded
	_ "image/png"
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

// DefaultMaxImagePixels is the number of pixels (width times height) above
// which an encoded image is not decoded: 25 megapixels, which admits a 6K
// frame. A decoded image takes from 1 byte per pixel (gray) to 8 (a 16-bit
// PNG), so up to 200 MB at this limit, and operations that copy it up to 4
// bytes per pixel more.
const DefaultMaxImagePixels int64 = 25_000_000

// ErrImageTooLarge is the error of decoding an image whose header declares
// more pixels than the limit (see SetMaxImagePixels).
var ErrImageTooLarge = errors.New("the image is too large")

// maxImagePixels is the limit applied to the images decoded from now on.
var maxImagePixels atomic.Int64

func init() {
	maxImagePixels.Store(DefaultMaxImagePixels)
}

// SetMaxImagePixels sets the number of pixels above which an encoded image
// is refused instead of decoded; 0 or less restores the default. Decoding
// allocates the memory the header of an image declares, so without a limit a
// few bytes that declare a huge image would exhaust the memory. The limit is
// process-wide: the application sets it from the graph.
func SetMaxImagePixels(limit int64) {
	if limit <= 0 {
		limit = DefaultMaxImagePixels
	}
	maxImagePixels.Store(limit)
}

// MaxImagePixels returns the number of pixels above which an encoded image is
// not decoded.
func MaxImagePixels() int64 {
	return maxImagePixels.Load()
}

// CheckImageSize returns ErrImageTooLarge when an image of the given size has
// more pixels than the limit (see SetMaxImagePixels). Code that builds an
// image from other data (a tensor, say) checks it before allocating.
func CheckImageSize(width, height int) error {
	return checkPixels(width, height)
}

// checkPixels returns ErrImageTooLarge when an image of the given size has
// more pixels than the limit.
func checkPixels(width, height int) error {
	limit := MaxImagePixels()
	if pixels := int64(width) * int64(height); pixels > limit {
		return fmt.Errorf("%w: %dx%d is %d pixels, more than the limit of %d", ErrImageTooLarge, width, height, pixels, limit)
	}
	return nil
}

// decodeStandard decodes an encoded image with the standard library, after
// checking, from its header alone, that its size is within the limit.
func decodeStandard(data []byte) (image.Image, error) {
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if err := checkPixels(config.Width, config.Height); err != nil {
		return nil, err
	}
	decoded, _, err := image.Decode(bytes.NewReader(data))
	return decoded, err
}

// ImageContentType returns the content type of encoded image bytes, read
// from their header: "image/jpeg" or "image/png". It fails when the bytes are
// not an image of a supported format.
func ImageContentType(data []byte) (string, error) {
	_, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", fmt.Errorf("the bytes are not a supported image (JPEG or PNG): %w", err)
	}
	return "image/" + format, nil
}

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
// frame is copied, for a caller that reuses its buffer; one that hands the
// buffer over uses WrapI420Image.
func NewI420Image(yuv []byte, width, height, quality int) (*Image, error) {
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("invalid frame size %dx%d", width, height)
	}
	size := i420Size(width, height)
	if len(yuv) < size {
		return nil, fmt.Errorf("a %dx%d frame needs %d bytes, got %d", width, height, size, len(yuv))
	}
	return WrapI420Image(append([]byte(nil), yuv[:size]...), width, height, quality)
}

// WrapI420Image is NewI420Image without the copy: the image uses yuv as its
// pixels, so the caller hands the buffer over and must not modify it
// afterwards. A decoder that returns a new buffer for every frame (the
// OpenH264 wrapper of the RTSP source) saves a copy of the frame this way,
// about 3 MB for a 1080p frame.
func WrapI420Image(yuv []byte, width, height, quality int) (*Image, error) {
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("invalid frame size %dx%d", width, height)
	}
	if size := i420Size(width, height); len(yuv) < size {
		return nil, fmt.Errorf("a %dx%d frame needs %d bytes, got %d", width, height, size, len(yuv))
	}
	cw, ch := (width+1)/2, (height+1)/2
	luma, chroma := width*height, cw*ch
	frame := &image.YCbCr{
		// Full slice expressions: no plane can grow into the next one.
		Y:              yuv[:luma:luma],
		Cb:             yuv[luma : luma+chroma : luma+chroma],
		Cr:             yuv[luma+chroma : luma+2*chroma : luma+2*chroma],
		YStride:        width,
		CStride:        cw,
		SubsampleRatio: image.YCbCrSubsampleRatio420,
		Rect:           image.Rect(0, 0, width, height),
	}
	return NewImage(frame, quality), nil
}

// i420Size is the number of bytes of a width x height frame in planar YUV
// 4:2:0 layout.
func i420Size(width, height int) int {
	cw, ch := (width+1)/2, (height+1)/2
	return width*height + 2*cw*ch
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
		encoded, err := EncodeJPEG(img.decoded, img.quality)
		if err != nil {
			img.encodeErr = fmt.Errorf("encoding the image as JPEG: %w", err)
			return
		}
		img.encoded = encoded
		img.serialized.Store(true)
	})
	return img.encoded, img.encodeErr
}

// Decode returns the pixels of the image, decoding its bytes on first use.
// The result must not be modified.
func (img *Image) Decode() (image.Image, error) {
	img.decodeOnce.Do(func() {
		decoded, err := decodeImage(img.encoded)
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
