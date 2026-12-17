// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

//go:build libjpegturbo

package payload

/*
#cgo CFLAGS: -I/opt/homebrew/include -I/opt/homebrew/opt/jpeg-turbo/include -I/usr/local/include -I/usr/local/opt/jpeg-turbo/include
#cgo LDFLAGS: -L/opt/homebrew/lib -L/opt/homebrew/opt/jpeg-turbo/lib -L/usr/local/lib -L/usr/local/opt/jpeg-turbo/lib -lturbojpeg
#include <stdlib.h>
#include <turbojpeg.h>

// The TurboJPEG functions that work on planes take arrays of pointers. A Go
// program may not hand C an array of pointers to Go memory, so these
// wrappers take the pointers one by one and build the arrays on the C side.

static int sg_compress_planes(tjhandle handle, const unsigned char *y, const unsigned char *u, const unsigned char *v,
		int width, int yStride, int cStride, int height, int subsamp,
		unsigned char **jpegBuf, unsigned long *jpegSize, int quality) {
	const unsigned char *planes[3] = {y, u, v};
	int strides[3] = {yStride, cStride, cStride};
	return tjCompressFromYUVPlanes(handle, planes, width, strides, height, subsamp, jpegBuf, jpegSize, quality, 0);
}

static int sg_decompress_planes(tjhandle handle, const unsigned char *jpegBuf, unsigned long jpegSize,
		unsigned char *y, unsigned char *u, unsigned char *v, int width, int yStride, int cStride, int height) {
	unsigned char *planes[3] = {y, u, v};
	int strides[3] = {yStride, cStride, cStride};
	return tjDecompressToYUVPlanes(handle, jpegBuf, jpegSize, planes, width, strides, height, 0);
}
*/
import "C"

import (
	"errors"
	"fmt"
	"image"
	"image/draw"
	"runtime"
	"sync"
	"unsafe"
)

// JPEGCodec names the JPEG implementation this binary was built with: "go",
// the standard library, or "libjpeg-turbo" (build tag libjpegturbo).
const JPEGCodec = "libjpeg-turbo"

// turboHandle is a TurboJPEG compressor or decompressor. A handle serves one
// call at a time, so handles are pooled; one that the pool lets go of is
// destroyed when it is collected.
type turboHandle struct {
	handle C.tjhandle
}

func newTurboPool(create func() C.tjhandle) *sync.Pool {
	return &sync.Pool{New: func() any {
		handle := create()
		if handle == nil {
			return (*turboHandle)(nil)
		}
		h := &turboHandle{handle: handle}
		runtime.SetFinalizer(h, func(h *turboHandle) { C.tjDestroy(h.handle) })
		return h
	}}
}

var (
	compressors   = newTurboPool(func() C.tjhandle { return C.tjInitCompress() })
	decompressors = newTurboPool(func() C.tjhandle { return C.tjInitDecompress() })
)

// turboError returns the last error of a handle.
func turboError(h *turboHandle) error {
	return errors.New(C.GoString(C.tjGetErrorStr2(h.handle)))
}

// EncodeJPEG encodes an image as a JPEG of the given quality (1 to 100), with
// libjpeg-turbo. The colour planes are stored at half resolution (4:2:0), as
// the encoder of the standard library stores them.
//
// A decoded video frame (YCbCr 4:2:0) is compressed from its planes as they
// are, without conversion or copy. Other images are compressed from their
// RGB values.
func EncodeJPEG(img image.Image, quality int) ([]byte, error) {
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width <= 0 || height <= 0 {
		return nil, errors.New("jpeg: the image is empty")
	}
	if width > 65535 || height > 65535 {
		return nil, errors.New("jpeg: the image is too large to encode")
	}
	if quality < 1 || quality > 100 {
		quality = DefaultJPEGQuality
	}
	h, _ := compressors.Get().(*turboHandle)
	if h == nil {
		return nil, errors.New("jpeg: cannot create a libjpeg-turbo compressor")
	}
	defer compressors.Put(h)

	var out *C.uchar
	var size C.ulong
	var rc C.int
	switch p := img.(type) {
	case *image.YCbCr:
		// The planes can be used as they are only when the image starts at
		// a whole chroma sample: a crop that starts at an odd column or row
		// shares its first chroma sample with the pixel before it.
		if p.SubsampleRatio == image.YCbCrSubsampleRatio420 && bounds.Min.X%2 == 0 && bounds.Min.Y%2 == 0 {
			yi, ci := p.YOffset(bounds.Min.X, bounds.Min.Y), p.COffset(bounds.Min.X, bounds.Min.Y)
			rc = C.sg_compress_planes(h.handle,
				(*C.uchar)(unsafe.Pointer(&p.Y[yi])), (*C.uchar)(unsafe.Pointer(&p.Cb[ci])), (*C.uchar)(unsafe.Pointer(&p.Cr[ci])),
				C.int(width), C.int(p.YStride), C.int(p.CStride), C.int(height), C.TJSAMP_420,
				&out, &size, C.int(quality))
			break
		}
		rc = compressRGB(h, img, width, height, quality, &out, &size)
	case *image.Gray:
		rc = C.tjCompress2(h.handle, (*C.uchar)(unsafe.Pointer(&p.Pix[p.PixOffset(bounds.Min.X, bounds.Min.Y)])),
			C.int(width), C.int(p.Stride), C.int(height), C.TJPF_GRAY, &out, &size, C.TJSAMP_GRAY, C.int(quality), 0)
	case *image.RGBA:
		rc = C.tjCompress2(h.handle, (*C.uchar)(unsafe.Pointer(&p.Pix[p.PixOffset(bounds.Min.X, bounds.Min.Y)])),
			C.int(width), C.int(p.Stride), C.int(height), C.TJPF_RGBA, &out, &size, C.TJSAMP_420, C.int(quality), 0)
	case *image.NRGBA:
		if !p.Opaque() {
			// The standard library encodes the colour premultiplied by its
			// alpha (as if over black), as for an RGBA image: so must this
			// build, or the two builds encode a transparent PNG differently.
			premultiplied := image.NewRGBA(image.Rect(0, 0, width, height))
			draw.Draw(premultiplied, premultiplied.Bounds(), p, bounds.Min, draw.Src)
			rc = C.tjCompress2(h.handle, (*C.uchar)(unsafe.Pointer(&premultiplied.Pix[0])),
				C.int(width), C.int(premultiplied.Stride), C.int(height), C.TJPF_RGBA, &out, &size, C.TJSAMP_420, C.int(quality), 0)
			break
		}
		rc = C.tjCompress2(h.handle, (*C.uchar)(unsafe.Pointer(&p.Pix[p.PixOffset(bounds.Min.X, bounds.Min.Y)])),
			C.int(width), C.int(p.Stride), C.int(height), C.TJPF_RGBA, &out, &size, C.TJSAMP_420, C.int(quality), 0)
	default:
		rc = compressRGB(h, img, width, height, quality, &out, &size)
	}
	if out != nil {
		defer C.tjFree(out)
	}
	if rc != 0 {
		return nil, fmt.Errorf("jpeg: %w", turboError(h))
	}
	return C.GoBytes(unsafe.Pointer(out), C.int(size)), nil
}

// compressRGB compresses an image of any type from its RGB values.
func compressRGB(h *turboHandle, img image.Image, width, height, quality int, out **C.uchar, size *C.ulong) C.int {
	rgb := make([]byte, width*height*3)
	packColor(img, rgb, false)
	return C.tjCompress2(h.handle, (*C.uchar)(unsafe.Pointer(&rgb[0])),
		C.int(width), C.int(width*3), C.int(height), C.TJPF_RGB, out, size, C.TJSAMP_420, C.int(quality), 0)
}

// decodeImage decodes an encoded image. A JPEG is decoded with libjpeg-turbo
// into the same image types the standard library produces (YCbCr or gray);
// what libjpeg-turbo is not asked to handle here (other formats, and JPEGs
// that are not YCbCr or gray), and whatever it fails on, is left to the
// standard library, whose result or error is then the answer. An image whose
// header declares more pixels than the limit is refused before anything is
// allocated (see SetMaxImagePixels).
func decodeImage(data []byte) (image.Image, error) {
	if len(data) > 2 && data[0] == 0xFF && data[1] == 0xD8 {
		decoded, err := turboDecode(data)
		if err != nil {
			return nil, err
		}
		if decoded != nil {
			return decoded, nil
		}
	}
	return decodeStandard(data)
}

// turboDecode decodes a JPEG with libjpeg-turbo. It returns nil and no error
// when the JPEG is left to the standard library, and an error only when the
// header declares too many pixels.
func turboDecode(data []byte) (image.Image, error) {
	h, _ := decompressors.Get().(*turboHandle)
	if h == nil {
		return nil, nil
	}
	defer decompressors.Put(h)

	source := (*C.uchar)(unsafe.Pointer(&data[0]))
	var width, height, subsampling, colorspace C.int
	if C.tjDecompressHeader3(h.handle, source, C.ulong(len(data)), &width, &height, &subsampling, &colorspace) != 0 {
		return nil, nil
	}
	w, ht := int(width), int(height)
	if w <= 0 || ht <= 0 {
		return nil, nil
	}
	if err := checkPixels(w, ht); err != nil {
		return nil, err
	}
	// A decoder that reports only a warning (a truncated file, say) has
	// still produced a picture, as the standard library's would not: it is
	// left to the standard library, so that both builds accept the same
	// files.
	ok := func(rc C.int) bool { return rc == 0 }

	if colorspace == C.TJCS_GRAY {
		img := image.NewGray(image.Rect(0, 0, w, ht))
		if !ok(C.tjDecompress2(h.handle, source, C.ulong(len(data)), (*C.uchar)(unsafe.Pointer(&img.Pix[0])),
			width, C.int(img.Stride), height, C.TJPF_GRAY, 0)) {
			return nil, nil
		}
		return img, nil
	}
	if colorspace != C.TJCS_YCbCr {
		return nil, nil
	}
	var ratio image.YCbCrSubsampleRatio
	switch subsampling {
	case C.TJSAMP_444:
		ratio = image.YCbCrSubsampleRatio444
	case C.TJSAMP_422:
		ratio = image.YCbCrSubsampleRatio422
	case C.TJSAMP_420:
		ratio = image.YCbCrSubsampleRatio420
	case C.TJSAMP_440:
		ratio = image.YCbCrSubsampleRatio440
	case C.TJSAMP_411:
		ratio = image.YCbCrSubsampleRatio411
	default:
		return nil, nil
	}
	img := image.NewYCbCr(image.Rect(0, 0, w, ht), ratio)
	if !ok(C.sg_decompress_planes(h.handle, source, C.ulong(len(data)),
		(*C.uchar)(unsafe.Pointer(&img.Y[0])), (*C.uchar)(unsafe.Pointer(&img.Cb[0])), (*C.uchar)(unsafe.Pointer(&img.Cr[0])),
		width, C.int(img.YStride), C.int(img.CStride), height)) {
		return nil, nil
	}
	return img, nil
}
