// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package media

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math"
	"strings"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

func init() {
	register("to_tensor", opSpec{accepts: []kind{unknownKind, bytesKind, imageKind, imageListKind, audioKind}, produces: tensorKind, build: buildToTensor})
	register("from_tensor", opSpec{accepts: []kind{unknownKind, tensorKind}, produces: imageKind, build: buildFromTensor})
}

// toTensorConf holds the parameters of to_tensor.
type toTensorConf struct {
	// Name is the name of the tensor: the name of the model input it is for.
	Name string `json:"name,omitempty"`
	// DType is the data type: "FP32" (default), "FP16" or "UINT8" for an
	// image; "FP32" (default) or "INT16" for audio.
	DType string `json:"dtype,omitempty"`
	// Layout is the order of the dimensions of an image tensor: "NCHW"
	// (default), "NHWC", "CHW" or "HWC". With N the tensor is a batch: of
	// one image, or of the images of a list, which must have the same size.
	Layout string `json:"layout,omitempty"`
	// Order is the order of the channels: "rgb" (default), "bgr" or "gray"
	// (one channel).
	Order string `json:"order,omitempty"`
	// Scale multiplies every pixel value (0 to 255) first: 1/255 gives
	// values from 0 to 1. Default 1.
	Scale *float64 `json:"scale,omitempty"`
	// Mean is subtracted, and the result divided by Std, per channel, after
	// scaling: one value for all channels or one per channel.
	Mean []float64 `json:"mean,omitempty"`
	Std  []float64 `json:"std,omitempty"`
}

func buildToTensor(params map[string]any) (operation, error) {
	conf := toTensorConf{}
	if err := decode(params, &conf); err != nil {
		return nil, err
	}
	conf.DType = strings.ToUpper(conf.DType)
	conf.Layout = strings.ToUpper(conf.Layout)
	conf.Order = strings.ToLower(conf.Order)
	switch conf.DType {
	case "", "FP32", "FP16", "UINT8", "INT16":
	default:
		return nil, errors.New(`dtype must be "FP32", "FP16" or "UINT8" (for audio, "FP32" or "INT16")`)
	}
	switch conf.Layout {
	case "", "NCHW", "NHWC", "CHW", "HWC":
	default:
		return nil, errors.New(`layout must be "NCHW", "NHWC", "CHW" or "HWC"`)
	}
	switch conf.Order {
	case "", payload.RGB, payload.BGR, payload.Gray:
	default:
		return nil, errors.New(`order must be "rgb", "bgr" or "gray"`)
	}
	channels := 3
	if conf.Order == payload.Gray {
		channels = 1
	}
	for name, values := range map[string][]float64{"mean": conf.Mean, "std": conf.Std} {
		if len(values) != 0 && len(values) != 1 && len(values) != channels {
			return nil, fmt.Errorf("%s must have one value, or one per channel (%d)", name, channels)
		}
	}
	for _, v := range conf.Std {
		if v == 0 {
			return nil, errors.New("std must not be 0")
		}
	}
	if conf.DType == "UINT8" && (conf.Scale != nil || conf.Mean != nil || conf.Std != nil) {
		return nil, errors.New("scale, mean and std do not apply to a UINT8 tensor, which holds the pixel values as they are")
	}
	return func(_ *call, value streams.Part) (streams.Part, error) {
		if audio, ok := value.(*payload.Audio); ok {
			return audioTensor(audio, conf)
		}
		if conf.DType == "INT16" {
			return nil, errors.New("dtype INT16 is for audio; an image tensor is FP32, FP16 or UINT8")
		}
		var images []*payload.Image
		if list, ok := value.(*payload.List); ok {
			for i, item := range list.Items() {
				img, err := asImage(item)
				if err != nil {
					return nil, fmt.Errorf("element %d: %w", i, err)
				}
				images = append(images, img)
			}
		} else {
			img, err := asImage(value)
			if err != nil {
				return nil, err
			}
			images = []*payload.Image{img}
		}
		return imageTensor(images, conf)
	}, nil
}

// imageTensor turns images of one size into one tensor.
func imageTensor(images []*payload.Image, conf toTensorConf) (*payload.Tensor, error) {
	if len(images) == 0 {
		// A batch of none is refused: most inference servers refuse it too.
		// The graph routes such events elsewhere (see the README).
		return nil, errors.New("the list of images is empty (a crop with no boxes, say), so there is nothing to turn into a tensor; " +
			"a switch in front of the node can route events without boxes elsewhere")
	}
	dtype := conf.DType
	if dtype == "" {
		dtype = "FP32"
	}
	layout := conf.Layout
	if layout == "" {
		layout = "NCHW"
	}
	batched := strings.HasPrefix(layout, "N")
	if !batched && len(images) > 1 {
		return nil, fmt.Errorf("layout %s holds one image, there are %d: use NCHW or NHWC", layout, len(images))
	}
	channelsFirst := strings.HasSuffix(layout, "CHW")

	var width, height, channels int
	var data []byte
	elementSize, _ := payload.ElementSize(dtype)
	for i, img := range images {
		pixels, err := img.Pixels(conf.Order)
		if err != nil {
			return nil, err
		}
		shape := pixels.Shape() // height, width, channels
		h, w, c := int(shape[0]), int(shape[1]), int(shape[2])
		if i == 0 {
			height, width, channels = h, w, c
			data = make([]byte, 0, len(images)*h*w*c*elementSize)
		} else if h != height || w != width {
			return nil, fmt.Errorf("the images of a batch must have the same size: image 0 is %dx%d, image %d is %dx%d (resize them first)", width, height, i, w, h)
		}
		data = appendPixels(data, pixels.Data(), h, w, c, dtype, channelsFirst, conf)
	}
	var shape []int64
	if channelsFirst {
		shape = []int64{int64(channels), int64(height), int64(width)}
	} else {
		shape = []int64{int64(height), int64(width), int64(channels)}
	}
	if batched {
		shape = append([]int64{int64(len(images))}, shape...)
	}
	return payload.NewTensor(conf.Name, dtype, shape, data)
}

// appendPixels appends the pixels of one image (height x width x channels
// bytes, row by row) to data as tensor elements.
func appendPixels(data, pixels []byte, h, w, c int, dtype string, channelsFirst bool, conf toTensorConf) []byte {
	if dtype == "UINT8" {
		if !channelsFirst {
			return append(data, pixels...)
		}
		for ch := 0; ch < c; ch++ {
			for i := ch; i < len(pixels); i += c {
				data = append(data, pixels[i])
			}
		}
		return data
	}
	// value = (pixel * scale - mean) / std, as multiply and add per channel.
	scale := 1.0
	if conf.Scale != nil {
		scale = *conf.Scale
	}
	multiply, add := make([]float32, c), make([]float32, c)
	for ch := 0; ch < c; ch++ {
		mean, std := 0.0, 1.0
		if len(conf.Mean) == 1 {
			mean = conf.Mean[0]
		} else if len(conf.Mean) > 1 {
			mean = conf.Mean[ch]
		}
		if len(conf.Std) == 1 {
			std = conf.Std[0]
		} else if len(conf.Std) > 1 {
			std = conf.Std[ch]
		}
		multiply[ch], add[ch] = float32(scale/std), float32(-mean/std)
	}
	put := func(v float32) {
		if dtype == "FP16" {
			data = binary.LittleEndian.AppendUint16(data, util.Float16Bits(v))
		} else {
			data = binary.LittleEndian.AppendUint32(data, math.Float32bits(v))
		}
	}
	if channelsFirst {
		for ch := 0; ch < c; ch++ {
			m, a := multiply[ch], add[ch]
			for i := ch; i < len(pixels); i += c {
				put(float32(pixels[i])*m + a)
			}
		}
		return data
	}
	for i := 0; i < len(pixels); i += c {
		for ch := 0; ch < c; ch++ {
			put(float32(pixels[i+ch])*multiply[ch] + add[ch])
		}
	}
	_, _ = h, w
	return data
}

// ---- from_tensor

func buildFromTensor(params map[string]any) (operation, error) {
	conf := struct {
		// Layout is the order of the dimensions of the tensor: "HWC", "CHW",
		// "NHWC" or "NCHW" (a batch of one). Default: "NCHW" or "CHW",
		// according to the number of dimensions.
		Layout string `json:"layout,omitempty"`
		// Order is the order of the channels: "rgb" (default) or "bgr". A
		// tensor with one channel is a gray image.
		Order string `json:"order,omitempty"`
		// Scale multiplies every value before it becomes a pixel value (0 to
		// 255): 255 for a tensor of values from 0 to 1. Default 1.
		Scale float64 `json:"scale,omitempty"`
	}{}
	if err := decode(params, &conf); err != nil {
		return nil, err
	}
	conf.Layout = strings.ToUpper(conf.Layout)
	conf.Order = strings.ToLower(conf.Order)
	switch conf.Layout {
	case "", "NCHW", "NHWC", "CHW", "HWC":
	default:
		return nil, errors.New(`layout must be "NCHW", "NHWC", "CHW" or "HWC"`)
	}
	switch conf.Order {
	case "", payload.RGB, payload.BGR:
	default:
		return nil, errors.New(`order must be "rgb" or "bgr"`)
	}
	if conf.Scale == 0 {
		conf.Scale = 1
	}
	return func(_ *call, value streams.Part) (streams.Part, error) {
		tensor, ok := value.(*payload.Tensor)
		if !ok {
			return nil, fmt.Errorf("expected a tensor, got %s", describe(value))
		}
		shape := tensor.Shape()
		layout := conf.Layout
		if layout == "" {
			layout = map[int]string{3: "CHW", 4: "NCHW"}[len(shape)]
		}
		if len(layout) != len(shape) {
			return nil, fmt.Errorf("a tensor of shape %v is not an image in layout %q", shape, conf.Layout)
		}
		if strings.HasPrefix(layout, "N") {
			if shape[0] != 1 {
				return nil, fmt.Errorf("the tensor is a batch of %d; one image is expected", shape[0])
			}
			shape, layout = shape[1:], layout[1:]
		}
		var h, w, c int
		if layout == "CHW" {
			c, h, w = int(shape[0]), int(shape[1]), int(shape[2])
		} else {
			h, w, c = int(shape[0]), int(shape[1]), int(shape[2])
		}
		if c != 1 && c != 3 {
			return nil, fmt.Errorf("an image tensor has 1 or 3 channels, this one has %d (shape %v)", c, tensor.Shape())
		}
		// The pixel limit applies to an image built from a tensor as to one
		// decoded from bytes.
		if err := payload.CheckImageSize(w, h); err != nil {
			return nil, err
		}
		read, err := elementReader(tensor)
		if err != nil {
			return nil, err
		}
		// at returns the element of channel ch at pixel (x, y) as a byte.
		at := func(x, y, ch int) byte {
			index := (y*w+x)*c + ch
			if layout == "CHW" {
				index = (ch*h+y)*w + x
			}
			v := read(index) * conf.Scale
			if !(v > 0) {
				return 0
			}
			if v >= 255 {
				return 255
			}
			return byte(v + 0.5)
		}
		if c == 1 {
			img := image.NewGray(image.Rect(0, 0, w, h))
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					img.Pix[y*img.Stride+x] = at(x, y, 0)
				}
			}
			return payload.NewImage(img, 0), nil
		}
		r, b := 0, 2
		if conf.Order == payload.BGR {
			r, b = 2, 0
		}
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			row := img.Pix[y*img.Stride:]
			for x := 0; x < w; x++ {
				row[x*4], row[x*4+1], row[x*4+2], row[x*4+3] = at(x, y, r), at(x, y, 1), at(x, y, b), 255
			}
		}
		return payload.NewImage(img, 0), nil
	}, nil
}

// elementReader returns a function that reads the elements of a numeric
// tensor as float64.
func elementReader(tensor *payload.Tensor) (func(i int) float64, error) {
	data := tensor.Data()
	switch tensor.DataType() {
	case "UINT8":
		return func(i int) float64 { return float64(data[i]) }, nil
	case "FP32":
		return func(i int) float64 { return float64(math.Float32frombits(binary.LittleEndian.Uint32(data[4*i:]))) }, nil
	case "FP16":
		return func(i int) float64 { return float64(util.Float16FromBits(binary.LittleEndian.Uint16(data[2*i:]))) }, nil
	case "FP64":
		return func(i int) float64 { return math.Float64frombits(binary.LittleEndian.Uint64(data[8*i:])) }, nil
	}
	return nil, fmt.Errorf("a %s tensor cannot be turned into an image (UINT8, FP16, FP32 or FP64 can)", tensor.DataType())
}
