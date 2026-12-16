// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package media

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"

	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
)

func init() {
	// The image operations work on one image or on each image of a list,
	// except crop, which cuts boxes out of one image.
	imageKinds := []kind{unknownKind, bytesKind, imageKind, imageListKind}
	mapped := func(build func(map[string]any) (operation, error)) opSpec {
		return opSpec{accepts: imageKinds, produces: imageKind, mapsLists: true, build: build}
	}
	register("decode", mapped(buildDecode))
	register("encode", mapped(buildEncode))
	register("color", mapped(buildColor))
	register("resize", mapped(buildResize))
	// The regions and boxes of these operations are given for the event:
	// they do not map over a list when they are set.
	withParam := func(spec opSpec, names ...string) opSpec {
		spec.perEvent = func(params map[string]any) string {
			for _, name := range names {
				if _, set := params[name]; set {
					return name
				}
			}
			return ""
		}
		return spec
	}
	register("blur", withParam(mapped(buildBlur), "regions"))
	register("pixelate", withParam(mapped(buildPixelate), "regions"))
	register("draw_boxes", withParam(mapped(buildDrawBoxes), "boxes", "labels"))
	register("crop", opSpec{
		accepts: []kind{unknownKind, bytesKind, imageKind},
		producesFor: func(params map[string]any) kind {
			if _, many := params["boxes"]; many {
				return imageListKind
			}
			return imageKind
		},
		build: buildCrop,
	})
}

// asImage returns a value as an image: an image part, or bytes that encode
// an image.
func asImage(value streams.Part) (*payload.Image, error) {
	switch v := value.(type) {
	case *payload.Image:
		return v, nil
	case *payload.Raw:
		data, _ := v.Bytes()
		if len(data) == 0 {
			return nil, errors.New("expected an image, got an empty value")
		}
		return payload.NewEncodedImage(data, v.ContentType()), nil
	case nil:
		return nil, errors.New("expected an image, got nothing")
	}
	return nil, fmt.Errorf("expected an image, got %s", describe(value))
}

// describe names what a value is, for error messages.
func describe(value streams.Part) string {
	switch v := value.(type) {
	case *payload.Image:
		return "an image"
	case *payload.Audio:
		return "audio"
	case *payload.Tensor:
		return "a tensor"
	case *payload.List:
		return fmt.Sprintf("a list of %d", v.Len())
	case nil:
		return "nothing"
	}
	return "a value of type " + value.ContentType()
}

// refuseList returns an error when value is a list of images: the parameter
// is given for the event, in the coordinates of one picture, and cannot apply
// to each image of a list. Start-up refuses the case when the list is known
// then; this is for a list that arrives with the event.
func refuseList(value streams.Part, param string) error {
	if list, ok := value.(*payload.List); ok {
		return fmt.Errorf("%s are given for the event, not for each image of a list (of %d): "+
			"a foreach node processes the images of a list one by one", param, list.Len())
	}
	return nil
}

// eachImage applies fn to an image, or to every image of a list, and returns
// the result in the same form.
func eachImage(value streams.Part, fn func(img *payload.Image) (*payload.Image, error)) (streams.Part, error) {
	if list, ok := value.(*payload.List); ok {
		items := make([]streams.Part, list.Len())
		for i, item := range list.Items() {
			img, err := asImage(item)
			if err != nil {
				return nil, fmt.Errorf("element %d: %w", i, err)
			}
			result, err := fn(img)
			if err != nil {
				return nil, fmt.Errorf("element %d: %w", i, err)
			}
			items[i] = result
		}
		return payload.NewList(items), nil
	}
	img, err := asImage(value)
	if err != nil {
		return nil, err
	}
	return fn(img)
}

// toRGBA returns a copy of src as an RGBA image whose origin is (0, 0).
func toRGBA(src image.Image) *image.RGBA {
	bounds := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	draw.Draw(dst, dst.Bounds(), src, bounds.Min, draw.Src)
	return dst
}

// ---- decode

func buildDecode(params map[string]any) (operation, error) {
	if err := decode(params, &struct{}{}); err != nil {
		return nil, err
	}
	return func(_ *call, value streams.Part) (streams.Part, error) {
		return eachImage(value, func(img *payload.Image) (*payload.Image, error) {
			// Decoding here reports bytes that are not an image at this
			// operation instead of at the first one that needs the pixels.
			if _, err := img.Decode(); err != nil {
				return nil, err
			}
			return img, nil
		})
	}, nil
}

// ---- encode

func buildEncode(params map[string]any) (operation, error) {
	conf := struct {
		// Format is "jpeg" (default) or "png".
		Format string `json:"format,omitempty"`
		// Quality is the JPEG quality, 1 to 100 (default 80).
		Quality int `json:"quality,omitempty"`
	}{}
	if err := decode(params, &conf); err != nil {
		return nil, err
	}
	switch conf.Format {
	case "", "jpeg", "jpg":
		conf.Format = "jpeg"
	case "png":
		if conf.Quality != 0 {
			return nil, errors.New("quality applies to the jpeg format only")
		}
	default:
		return nil, errors.New(`format must be "jpeg" or "png"`)
	}
	if conf.Quality < 0 || conf.Quality > 100 {
		return nil, errors.New("quality must be between 1 and 100")
	}
	return func(_ *call, value streams.Part) (streams.Part, error) {
		return eachImage(value, func(img *payload.Image) (*payload.Image, error) {
			decoded, err := img.Decode()
			if err != nil {
				return nil, err
			}
			if conf.Format == "png" {
				var buf bytes.Buffer
				if err := png.Encode(&buf, decoded); err != nil {
					return nil, fmt.Errorf("encoding the image as PNG: %w", err)
				}
				return payload.NewEncodedImage(buf.Bytes(), "image/png"), nil
			}
			// The JPEG is produced when the bytes of the image are read.
			return payload.NewImage(decoded, conf.Quality), nil
		})
	}, nil
}

// ---- color

func buildColor(params map[string]any) (operation, error) {
	conf := struct {
		// To is "gray" or "rgb".
		To string `json:"to"`
	}{}
	if err := decode(params, &conf); err != nil {
		return nil, err
	}
	if conf.To != "gray" && conf.To != "rgb" {
		return nil, errors.New(`to must be "gray" or "rgb" (the order of the channels of a tensor is set by to_tensor)`)
	}
	return func(_ *call, value streams.Part) (streams.Part, error) {
		return eachImage(value, func(img *payload.Image) (*payload.Image, error) {
			decoded, err := img.Decode()
			if err != nil {
				return nil, err
			}
			if conf.To == "rgb" {
				return payload.NewImage(toRGBA(decoded), 0), nil
			}
			bounds := decoded.Bounds()
			gray := image.NewGray(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
			draw.Draw(gray, gray.Bounds(), decoded, bounds.Min, draw.Src)
			return payload.NewImage(gray, 0), nil
		})
	}, nil
}

// ---- crop

func buildCrop(params map[string]any) (operation, error) {
	conf := struct {
		// Box is the rectangle to cut out; the result is one image.
		Box any `json:"box,omitempty"`
		// Boxes are the rectangles to cut out; the result is a list of
		// images, one per box.
		Boxes any `json:"boxes,omitempty"`
		boxOptions
	}{}
	if err := decode(params, &conf); err != nil {
		return nil, err
	}
	if err := conf.validate(); err != nil {
		return nil, err
	}
	if (conf.Box == nil) == (conf.Boxes == nil) {
		return nil, errors.New("crop requires a box or boxes")
	}
	one, err := newDynamic("box", conf.Box)
	if err != nil {
		return nil, err
	}
	many, err := newDynamic("boxes", conf.Boxes)
	if err != nil {
		return nil, err
	}
	return func(c *call, value streams.Part) (streams.Part, error) {
		img, err := asImage(value)
		if err != nil {
			return nil, err
		}
		decoded, err := img.Decode()
		if err != nil {
			return nil, err
		}
		if one.set {
			raw, err := one.value(c)
			if err != nil {
				return nil, fmt.Errorf("box: %w", err)
			}
			b, err := parseBox(raw, conf.Format)
			if err != nil {
				return nil, fmt.Errorf("box: %w", err)
			}
			return cropImage(decoded, b, conf.Normalized)
		}
		raw, err := many.value(c)
		if err != nil {
			return nil, fmt.Errorf("boxes: %w", err)
		}
		boxes, err := parseBoxes(raw, conf.boxOptions)
		if err != nil {
			return nil, fmt.Errorf("boxes: %w", err)
		}
		crops := make([]streams.Part, len(boxes))
		for i, b := range boxes {
			crop, err := cropImage(decoded, b, conf.Normalized)
			if err != nil {
				return nil, fmt.Errorf("box %d: %w", i, err)
			}
			crops[i] = crop
		}
		return payload.NewList(crops), nil
	}, nil
}

// subImager is implemented by the image types of the standard library.
type subImager interface {
	SubImage(r image.Rectangle) image.Image
}

// cropImage cuts a box out of an image. The pixels are shared with the image
// where its type allows it, so cropping copies nothing.
func cropImage(src image.Image, b box, normalized bool) (*payload.Image, error) {
	rect, err := b.rect(src.Bounds(), normalized)
	if err != nil {
		return nil, err
	}
	if sub, ok := src.(subImager); ok {
		return payload.NewImage(sub.SubImage(rect), 0), nil
	}
	dst := image.NewRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	draw.Draw(dst, dst.Bounds(), src, rect.Min, draw.Src)
	return payload.NewImage(dst, 0), nil
}

// ---- resize

func buildResize(params map[string]any) (operation, error) {
	conf := struct {
		// Width and Height are the size to produce. When one is omitted it
		// follows from the other and the shape of the image.
		Width  int `json:"width,omitempty"`
		Height int `json:"height,omitempty"`
		// Mode says what happens when the image has another shape than
		// width x height: "stretch" (default) distorts it, "fit" makes it
		// as large as fits inside, "fill" makes it cover the size and cuts
		// what sticks out, "letterbox" fits it and pads to the size.
		Mode string `json:"mode,omitempty"`
		// Interpolation is "bilinear" (default), "nearest" or "bicubic".
		Interpolation string `json:"interpolation,omitempty"`
		// PadColor is the colour of the padding of "letterbox": [r, g, b]
		// (default black).
		PadColor []int `json:"pad_color,omitempty"`
	}{}
	if err := decode(params, &conf); err != nil {
		return nil, err
	}
	if conf.Width < 0 || conf.Height < 0 || (conf.Width == 0 && conf.Height == 0) {
		return nil, errors.New("resize requires a positive width or height")
	}
	switch conf.Mode {
	case "":
		conf.Mode = "stretch"
	case "stretch", "fit", "fill", "letterbox":
	default:
		return nil, errors.New(`mode must be "stretch", "fit", "fill" or "letterbox"`)
	}
	if conf.Mode != "stretch" && (conf.Width == 0 || conf.Height == 0) {
		return nil, fmt.Errorf("mode %q requires both width and height", conf.Mode)
	}
	var scaler draw.Interpolator
	switch conf.Interpolation {
	case "", "bilinear":
		scaler = draw.BiLinear
	case "nearest":
		scaler = draw.NearestNeighbor
	case "bicubic":
		scaler = draw.CatmullRom
	default:
		return nil, errors.New(`interpolation must be "bilinear", "nearest" or "bicubic"`)
	}
	pad, err := rgbColor("pad_color", conf.PadColor, color.RGBA{A: 255})
	if err != nil {
		return nil, err
	}
	if conf.PadColor != nil && conf.Mode != "letterbox" {
		return nil, errors.New(`pad_color applies to the "letterbox" mode only`)
	}
	return func(_ *call, value streams.Part) (streams.Part, error) {
		return eachImage(value, func(img *payload.Image) (*payload.Image, error) {
			src, err := img.Decode()
			if err != nil {
				return nil, err
			}
			bounds := src.Bounds()
			sw, sh := bounds.Dx(), bounds.Dy()
			if sw == 0 || sh == 0 {
				return nil, errors.New("the image is empty")
			}
			width, height := conf.Width, conf.Height
			if width == 0 {
				width = max(1, int(math.Round(float64(sw)*float64(height)/float64(sh))))
			}
			if height == 0 {
				height = max(1, int(math.Round(float64(sh)*float64(width)/float64(sw))))
			}
			dst := image.NewRGBA(image.Rect(0, 0, width, height))
			switch conf.Mode {
			case "stretch":
				scaler.Scale(dst, dst.Bounds(), src, bounds, draw.Src, nil)
			case "fill":
				// The largest part of the image with the shape of the result,
				// around its centre.
				cw, ch := sw, int(math.Round(float64(sw)*float64(height)/float64(width)))
				if ch > sh {
					cw, ch = int(math.Round(float64(sh)*float64(width)/float64(height))), sh
				}
				cw, ch = max(1, cw), max(1, ch)
				x0, y0 := bounds.Min.X+(sw-cw)/2, bounds.Min.Y+(sh-ch)/2
				scaler.Scale(dst, dst.Bounds(), src, image.Rect(x0, y0, x0+cw, y0+ch), draw.Src, nil)
			default: // fit, letterbox
				scale := math.Min(float64(width)/float64(sw), float64(height)/float64(sh))
				fw, fh := max(1, int(math.Round(float64(sw)*scale))), max(1, int(math.Round(float64(sh)*scale)))
				if conf.Mode == "fit" {
					dst = image.NewRGBA(image.Rect(0, 0, fw, fh))
					scaler.Scale(dst, dst.Bounds(), src, bounds, draw.Src, nil)
					break
				}
				draw.Draw(dst, dst.Bounds(), image.NewUniform(pad), image.Point{}, draw.Src)
				x0, y0 := (width-fw)/2, (height-fh)/2
				scaler.Scale(dst, image.Rect(x0, y0, x0+fw, y0+fh), src, bounds, draw.Src, nil)
			}
			return payload.NewImage(dst, 0), nil
		})
	}, nil
}

// rgbColor reads a colour given as [r, g, b].
func rgbColor(name string, value []int, fallback color.RGBA) (color.RGBA, error) {
	if value == nil {
		return fallback, nil
	}
	if len(value) != 3 {
		return color.RGBA{}, fmt.Errorf("%s must be [r, g, b]", name)
	}
	for _, v := range value {
		if v < 0 || v > 255 {
			return color.RGBA{}, fmt.Errorf("%s must be [r, g, b] with values from 0 to 255", name)
		}
	}
	return color.RGBA{R: uint8(value[0]), G: uint8(value[1]), B: uint8(value[2]), A: 255}, nil
}

// regions returns the rectangles of an image an operation applies to: those
// of the dynamic parameter, or the whole image when it is not set. A region
// that covers no pixel of the image is left out.
func regions(c *call, param dynamic, options boxOptions, bounds image.Rectangle) ([]image.Rectangle, error) {
	if !param.set {
		return []image.Rectangle{bounds}, nil
	}
	raw, err := param.value(c)
	if err != nil {
		return nil, fmt.Errorf("regions: %w", err)
	}
	boxes, err := parseBoxes(raw, options)
	if err != nil {
		return nil, fmt.Errorf("regions: %w", err)
	}
	rects := make([]image.Rectangle, 0, len(boxes))
	for _, b := range boxes {
		if rect, err := b.rect(bounds, options.Normalized); err == nil {
			rects = append(rects, rect)
		}
	}
	return rects, nil
}

// ---- blur

func buildBlur(params map[string]any) (operation, error) {
	conf := struct {
		// Sigma is the standard deviation of the Gaussian, in pixels.
		Sigma float64 `json:"sigma,omitempty"`
		// Kernel is the size of the Gaussian kernel, an odd number of
		// pixels. With a kernel and no sigma the sigma is the one OpenCV
		// derives from the kernel size.
		Kernel int `json:"kernel,omitempty"`
		// Regions are the rectangles to blur (default: the whole image).
		Regions any `json:"regions,omitempty"`
		boxOptions
	}{}
	if err := decode(params, &conf); err != nil {
		return nil, err
	}
	if err := conf.validate(); err != nil {
		return nil, err
	}
	if conf.Sigma < 0 || conf.Kernel < 0 || (conf.Sigma == 0 && conf.Kernel == 0) {
		return nil, errors.New("blur requires a positive sigma or kernel")
	}
	if conf.Kernel != 0 && conf.Kernel%2 == 0 {
		return nil, errors.New("kernel must be an odd number")
	}
	sigma, radius := conf.Sigma, (conf.Kernel-1)/2
	if sigma == 0 {
		sigma = 0.3*(float64(conf.Kernel-1)*0.5-1) + 0.8
	}
	if conf.Kernel == 0 {
		radius = int(math.Ceil(3 * sigma))
	}
	kernel := gaussianKernel(sigma, radius)
	if fixed, ok := openCVSmallKernels[conf.Kernel]; ok && conf.Sigma == 0 {
		// OpenCV does not compute these from the sigma: it uses fixed
		// binomial kernels, which this matches exactly.
		kernel = fixed
	}
	where, err := newDynamic("regions", conf.Regions)
	if err != nil {
		return nil, err
	}
	return func(c *call, value streams.Part) (streams.Part, error) {
		if where.set {
			if err := refuseList(value, "regions"); err != nil {
				return nil, err
			}
		}
		return eachImage(value, func(img *payload.Image) (*payload.Image, error) {
			decoded, err := img.Decode()
			if err != nil {
				return nil, err
			}
			dst := toRGBA(decoded)
			rects, err := regions(c, where, conf.boxOptions, dst.Bounds())
			if err != nil {
				return nil, err
			}
			for _, rect := range rects {
				blurRegion(dst, rect, kernel)
			}
			return payload.NewImage(dst, 0), nil
		})
	}, nil
}

// gaussianKernel returns the weights of a Gaussian of the given standard
// deviation from -radius to radius, summing to 1.
// openCVSmallKernels are the kernels OpenCV's getGaussianKernel uses, by
// size, when the size is at most 7 and no sigma is given
// (cv2.GaussianBlur(img, (k, k), 0)), instead of computing them from the
// sigma it derives from the size.
var openCVSmallKernels = map[int][]float32{
	1: {1},
	3: {0.25, 0.5, 0.25},
	5: {0.0625, 0.25, 0.375, 0.25, 0.0625},
	7: {0.03125, 0.109375, 0.21875, 0.28125, 0.21875, 0.109375, 0.03125},
}

func gaussianKernel(sigma float64, radius int) []float32 {
	kernel := make([]float32, 2*radius+1)
	sum := 0.0
	for i := range kernel {
		d := float64(i - radius)
		w := math.Exp(-d * d / (2 * sigma * sigma))
		kernel[i] = float32(w)
		sum += w
	}
	for i := range kernel {
		kernel[i] = float32(float64(kernel[i]) / sum)
	}
	return kernel
}

// reflect maps an index outside [0, n) back inside by mirroring it at the
// edges without repeating the edge pixel, as OpenCV does by default.
func reflect(i, n int) int {
	if n == 1 {
		return 0
	}
	for i < 0 || i >= n {
		if i < 0 {
			i = -i
		} else {
			i = 2*(n-1) - i
		}
	}
	return i
}

// blurRegion blurs a rectangle of an image in place with a separable
// Gaussian. The rectangle is blurred on its own: pixels outside it do not
// bleed in, so a blurred face stays inside its box.
func blurRegion(img *image.RGBA, rect image.Rectangle, kernel []float32) {
	w, h := rect.Dx(), rect.Dy()
	if w == 0 || h == 0 {
		return
	}
	radius := len(kernel) / 2
	const channels = 3
	src := make([]float32, w*h*channels)
	for y := 0; y < h; y++ {
		row := img.Pix[img.PixOffset(rect.Min.X, rect.Min.Y+y):]
		for x := 0; x < w; x++ {
			src[(y*w+x)*channels], src[(y*w+x)*channels+1], src[(y*w+x)*channels+2] = float32(row[x*4]), float32(row[x*4+1]), float32(row[x*4+2])
		}
	}
	// Horizontal pass, then vertical. index[i] is the column (or row) read
	// for offset i - radius at each position; it is precomputed per axis.
	tmp := make([]float32, len(src))
	columns := make([]int, w+2*radius)
	for i := range columns {
		columns[i] = reflect(i-radius, w)
	}
	for y := 0; y < h; y++ {
		line := src[y*w*channels : (y+1)*w*channels]
		out := tmp[y*w*channels : (y+1)*w*channels]
		for x := 0; x < w; x++ {
			var r, g, b float32
			for k, weight := range kernel {
				p := columns[x+k] * channels
				r += weight * line[p]
				g += weight * line[p+1]
				b += weight * line[p+2]
			}
			out[x*channels], out[x*channels+1], out[x*channels+2] = r, g, b
		}
	}
	rows := make([]int, h+2*radius)
	for i := range rows {
		rows[i] = reflect(i-radius, h)
	}
	sums := make([]float32, w*channels)
	for y := 0; y < h; y++ {
		clear(sums)
		for k, weight := range kernel {
			line := tmp[rows[y+k]*w*channels : (rows[y+k]+1)*w*channels]
			for i, v := range line {
				sums[i] += weight * v
			}
		}
		row := img.Pix[img.PixOffset(rect.Min.X, rect.Min.Y+y):]
		for x := 0; x < w; x++ {
			row[x*4], row[x*4+1], row[x*4+2] = roundByte(sums[x*channels]), roundByte(sums[x*channels+1]), roundByte(sums[x*channels+2])
		}
	}
}

func roundByte(v float32) byte {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return byte(v + 0.5)
}

// ---- pixelate

func buildPixelate(params map[string]any) (operation, error) {
	conf := struct {
		// Block is the size of the blocks, in pixels (default 16).
		Block int `json:"block,omitempty"`
		// Regions are the rectangles to pixelate (default: the whole image).
		Regions any `json:"regions,omitempty"`
		boxOptions
	}{}
	if err := decode(params, &conf); err != nil {
		return nil, err
	}
	if err := conf.validate(); err != nil {
		return nil, err
	}
	if conf.Block == 0 {
		conf.Block = 16
	}
	if conf.Block < 2 {
		return nil, errors.New("block must be at least 2")
	}
	where, err := newDynamic("regions", conf.Regions)
	if err != nil {
		return nil, err
	}
	return func(c *call, value streams.Part) (streams.Part, error) {
		if where.set {
			if err := refuseList(value, "regions"); err != nil {
				return nil, err
			}
		}
		return eachImage(value, func(img *payload.Image) (*payload.Image, error) {
			decoded, err := img.Decode()
			if err != nil {
				return nil, err
			}
			dst := toRGBA(decoded)
			rects, err := regions(c, where, conf.boxOptions, dst.Bounds())
			if err != nil {
				return nil, err
			}
			for _, rect := range rects {
				pixelateRegion(dst, rect, conf.Block)
			}
			return payload.NewImage(dst, 0), nil
		})
	}, nil
}

// pixelateRegion replaces every block of a rectangle by its mean colour.
func pixelateRegion(img *image.RGBA, rect image.Rectangle, block int) {
	for by := rect.Min.Y; by < rect.Max.Y; by += block {
		for bx := rect.Min.X; bx < rect.Max.X; bx += block {
			cell := image.Rect(bx, by, bx+block, by+block).Intersect(rect)
			var r, g, b, n int
			for y := cell.Min.Y; y < cell.Max.Y; y++ {
				row := img.Pix[img.PixOffset(cell.Min.X, y):]
				for x := 0; x < cell.Dx(); x++ {
					r, g, b, n = r+int(row[x*4]), g+int(row[x*4+1]), b+int(row[x*4+2]), n+1
				}
			}
			mean := color.RGBA{R: uint8((r + n/2) / n), G: uint8((g + n/2) / n), B: uint8((b + n/2) / n), A: 255}
			for y := cell.Min.Y; y < cell.Max.Y; y++ {
				row := img.Pix[img.PixOffset(cell.Min.X, y):]
				for x := 0; x < cell.Dx(); x++ {
					row[x*4], row[x*4+1], row[x*4+2] = mean.R, mean.G, mean.B
				}
			}
		}
	}
}

// ---- draw_boxes

func buildDrawBoxes(params map[string]any) (operation, error) {
	conf := struct {
		// Boxes are the rectangles to outline.
		Boxes any `json:"boxes"`
		// Labels are the texts written at the boxes, one per box.
		Labels any `json:"labels,omitempty"`
		// Color is the colour of the outlines and labels: [r, g, b]
		// (default green).
		Color []int `json:"color,omitempty"`
		// Thickness is the width of the outlines, in pixels (default 2).
		Thickness int `json:"thickness,omitempty"`
		boxOptions
	}{}
	if err := decode(params, &conf); err != nil {
		return nil, err
	}
	if err := conf.validate(); err != nil {
		return nil, err
	}
	if conf.Boxes == nil {
		return nil, errors.New("draw_boxes requires boxes")
	}
	if conf.Thickness == 0 {
		conf.Thickness = 2
	}
	if conf.Thickness < 1 {
		return nil, errors.New("thickness must be at least 1")
	}
	line, err := rgbColor("color", conf.Color, color.RGBA{G: 255, A: 255})
	if err != nil {
		return nil, err
	}
	boxesParam, err := newDynamic("boxes", conf.Boxes)
	if err != nil {
		return nil, err
	}
	labelsParam, err := newDynamic("labels", conf.Labels)
	if err != nil {
		return nil, err
	}
	return func(c *call, value streams.Part) (streams.Part, error) {
		if err := refuseList(value, "boxes"); err != nil {
			return nil, err
		}
		raw, err := boxesParam.value(c)
		if err != nil {
			return nil, fmt.Errorf("boxes: %w", err)
		}
		boxes, err := parseBoxes(raw, conf.boxOptions)
		if err != nil {
			return nil, fmt.Errorf("boxes: %w", err)
		}
		var labels []string
		if labelsParam.set {
			raw, err := labelsParam.value(c)
			if err != nil {
				return nil, fmt.Errorf("labels: %w", err)
			}
			list, ok := raw.([]any)
			if !ok || len(list) != len(boxes) {
				return nil, fmt.Errorf("labels must be a list with one element per box (%d)", len(boxes))
			}
			for _, element := range list {
				labels = append(labels, fmt.Sprint(element))
			}
		}
		return eachImage(value, func(img *payload.Image) (*payload.Image, error) {
			decoded, err := img.Decode()
			if err != nil {
				return nil, err
			}
			dst := toRGBA(decoded)
			for i, b := range boxes {
				rect, err := b.rect(dst.Bounds(), conf.Normalized)
				if err != nil {
					continue // a box outside the image has nothing to draw
				}
				outline(dst, rect, conf.Thickness, line)
				if labels != nil {
					drawLabel(dst, rect, labels[i], line)
				}
			}
			return payload.NewImage(dst, 0), nil
		})
	}, nil
}

// outline draws the border of a rectangle, inside it.
func outline(img *image.RGBA, rect image.Rectangle, thickness int, c color.RGBA) {
	fill := image.NewUniform(c)
	t := min(thickness, (rect.Dx()+1)/2, (rect.Dy()+1)/2)
	for _, side := range []image.Rectangle{
		image.Rect(rect.Min.X, rect.Min.Y, rect.Max.X, rect.Min.Y+t),
		image.Rect(rect.Min.X, rect.Max.Y-t, rect.Max.X, rect.Max.Y),
		image.Rect(rect.Min.X, rect.Min.Y, rect.Min.X+t, rect.Max.Y),
		image.Rect(rect.Max.X-t, rect.Min.Y, rect.Max.X, rect.Max.Y),
	} {
		draw.Draw(img, side.Intersect(img.Bounds()), fill, image.Point{}, draw.Src)
	}
}

// drawLabel writes a text on a filled strip above a rectangle (inside it
// when there is no room above), in a fixed 7x13 font.
func drawLabel(img *image.RGBA, rect image.Rectangle, text string, background color.RGBA) {
	if text == "" {
		return
	}
	face := basicfont.Face7x13
	width, height := font.MeasureString(face, text).Ceil()+4, face.Metrics().Height.Ceil()+2
	top := rect.Min.Y - height
	if top < img.Bounds().Min.Y {
		top = rect.Min.Y
	}
	strip := image.Rect(rect.Min.X, top, rect.Min.X+width, top+height).Intersect(img.Bounds())
	draw.Draw(img, strip, image.NewUniform(background), image.Point{}, draw.Src)
	// Black text on a light strip, white on a dark one.
	ink := color.RGBA{A: 255}
	if int(background.R)*299+int(background.G)*587+int(background.B)*114 < 128000 {
		ink = color.RGBA{R: 255, G: 255, B: 255, A: 255}
	}
	drawer := font.Drawer{Dst: img, Src: image.NewUniform(ink), Face: face,
		Dot: fixed.P(rect.Min.X+2, top+face.Metrics().Ascent.Ceil()+1)}
	drawer.DrawString(text)
}
