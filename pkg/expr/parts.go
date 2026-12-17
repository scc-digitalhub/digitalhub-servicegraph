// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package expr

import (
	"encoding/json"
	"fmt"
	"reflect"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/cost"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
)

// The CEL types of the typed parts of an event (see streams.Part). An
// expression does not see inside such a value: it reads its properties
// (body.width), passes it to a function (pixels(body)), converts it to its
// serialized form (bytes(body)) or puts it in its result.
var (
	imageType  = types.NewOpaqueType("image")
	audioType  = types.NewOpaqueType("audio")
	tensorType = types.NewOpaqueType("tensor")
	partType   = types.NewOpaqueType("part")
)

// Overload IDs of the functions on parts.
const (
	overloadPixels      = "servicegraph_pixels_dyn"
	overloadPixelsOrder = "servicegraph_pixels_dyn_string"
	overloadImage       = "servicegraph_image_dyn"
	overloadAudio       = "servicegraph_audio_dyn"
)

// partValue is a typed part as a CEL value.
type partValue struct {
	part streams.Part
}

var (
	_ ref.Val            = partValue{}
	_ traits.Indexer     = partValue{}
	_ traits.FieldTester = partValue{}
)

// newPartValue returns part as a CEL value. A list of parts (the crops of
// an image, say) is a CEL list of its elements.
func newPartValue(part streams.Part) ref.Val {
	if list, ok := part.(*payload.List); ok {
		items := list.Items()
		values := make([]ref.Val, len(items))
		for i, item := range items {
			if raw, isRaw := item.(*payload.Raw); isRaw {
				// A plain value (a JSON result, a text): decoded like a body.
				data, _ := raw.Bytes()
				values[i] = decodedValue(DecodeBody(data, raw.ContentType()))
				continue
			}
			values[i] = newPartValue(item)
		}
		return types.NewRefValList(types.DefaultTypeAdapter, values)
	}
	return partValue{part: part}
}

func (v partValue) Type() ref.Type {
	switch v.part.(type) {
	case *payload.Image:
		return imageType
	case *payload.Audio:
		return audioType
	case *payload.Tensor:
		return tensorType
	}
	return partType
}

func (v partValue) Value() any {
	return v.part
}

func (v partValue) Equal(other ref.Val) ref.Val {
	o, ok := other.(partValue)
	return types.Bool(ok && o.part == v.part)
}

var bytesReflectType = reflect.TypeOf([]byte(nil))

func (v partValue) ConvertToNative(typeDesc reflect.Type) (any, error) {
	if reflect.TypeOf(v.part).AssignableTo(typeDesc) {
		return v.part, nil
	}
	if typeDesc == bytesReflectType {
		return v.serialized()
	}
	return nil, fmt.Errorf("a value of type %s cannot be converted to %v", v.Type().TypeName(), typeDesc)
}

// ConvertToType implements the conversion functions on a part: bytes(part)
// is its serialized form (for a tensor, its raw elements), string(part) a
// short description.
func (v partValue) ConvertToType(typeVal ref.Type) ref.Val {
	switch typeVal {
	case types.BytesType:
		data, err := v.serialized()
		if err != nil {
			return types.NewErr("%v", err)
		}
		return types.Bytes(data)
	case types.StringType:
		return types.String(v.describe())
	case types.TypeType:
		return v.Type().(ref.Val)
	}
	if typeVal == v.Type() {
		return v
	}
	return types.NewErr("type conversion error from '%s' to '%s'", v.Type().TypeName(), typeVal.TypeName())
}

// serialized returns what bytes(part) is: the raw elements of a tensor, the
// serialized form of anything else.
func (v partValue) serialized() ([]byte, error) {
	if tensor, ok := v.part.(*payload.Tensor); ok {
		return tensor.Data(), nil
	}
	return v.part.Bytes()
}

func (v partValue) describe() string {
	switch part := v.part.(type) {
	case *payload.Image:
		if width, height, err := part.Size(); err == nil {
			return fmt.Sprintf("image(%dx%d)", width, height)
		}
		return "image"
	case *payload.Audio:
		return fmt.Sprintf("audio(%d Hz, %d bit, %d ch, %d frames)", part.SampleRate(), part.BitDepth(), part.Channels(), part.Frames())
	case *payload.Tensor:
		return fmt.Sprintf("tensor(%s %s %v)", part.Name(), part.DataType(), part.Shape())
	}
	return "part(" + v.part.ContentType() + ")"
}

// properties returns the properties an expression can read from the part.
// They are computed on demand: reading the size of an image that was never
// decoded reads its header.
func (v partValue) property(name string) (value any, known bool, err error) {
	if name == "content_type" {
		return v.part.ContentType(), true, nil
	}
	switch part := v.part.(type) {
	case *payload.Image:
		switch name {
		case "width", "height":
			width, height, err := part.Size()
			if err != nil {
				return nil, true, err
			}
			if name == "width" {
				return int64(width), true, nil
			}
			return int64(height), true, nil
		}
	case *payload.Audio:
		switch name {
		case "sample_rate":
			return int64(part.SampleRate()), true, nil
		case "bit_depth":
			return int64(part.BitDepth()), true, nil
		case "channels":
			return int64(part.Channels()), true, nil
		case "codec":
			return part.Codec(), true, nil
		case "frames":
			return int64(part.Frames()), true, nil
		case "duration":
			return part.Duration().Seconds(), true, nil
		}
	case *payload.Tensor:
		switch name {
		case "name":
			return part.Name(), true, nil
		case "datatype":
			return part.DataType(), true, nil
		case "shape":
			return part.Shape(), true, nil
		case "elements":
			return part.Elements(), true, nil
		}
	}
	return nil, false, nil
}

// Get implements traits.Indexer: body.width.
func (v partValue) Get(index ref.Val) ref.Val {
	name, ok := index.(types.String)
	if !ok {
		return types.NewErr("a value of type %s has named properties only", v.Type().TypeName())
	}
	value, known, err := v.property(string(name))
	if err != nil {
		return types.NewErr("%v", err)
	}
	if !known {
		return types.NewErr("no such property: %s (of a value of type %s)", string(name), v.Type().TypeName())
	}
	return types.DefaultTypeAdapter.NativeToValue(value)
}

// IsSet implements traits.FieldTester: has(body.width).
func (v partValue) IsSet(field ref.Val) ref.Val {
	name, ok := field.(types.String)
	if !ok {
		return types.False
	}
	_, known, _ := v.property(string(name))
	return types.Bool(known)
}

// embedded returns the part as it appears inside a JSON result: a tensor as
// its JSON object, anything else as its serialized bytes (which JSON encodes
// as a base64 string).
func (v partValue) embedded() (any, error) {
	data, err := v.part.Bytes()
	if err != nil {
		return nil, err
	}
	if _, ok := v.part.(*payload.Tensor); ok {
		return json.RawMessage(data), nil
	}
	return data, nil
}

// partFunctions declares the functions on parts.
//
//	pixels(image)         the pixels as a UINT8 tensor [height, width, 3], RGB
//	pixels(image, order)  the same in the given order: "rgb", "bgr" or "gray"
//	image(bytes)          the image the bytes encode (JPEG or PNG)
//	audio(bytes)          the audio buffer of a WAV file
//
// Both accept bytes in place of an image. Their arguments and results are
// dynamically typed, like the body they are applied to.
func partFunctions() []cel.EnvOption {
	// bytes(part) and string(part): the standard conversion functions are
	// extended to the types of parts (see partValue.ConvertToType).
	conversions := make([]cel.EnvOption, 0, 8)
	for _, partType := range []*types.Type{imageType, audioType, tensorType, partType} {
		name := partType.TypeName()
		conversions = append(conversions,
			cel.Function("bytes", cel.Overload("servicegraph_"+name+"_to_bytes", []*cel.Type{partType}, cel.BytesType,
				cel.UnaryBinding(func(value ref.Val) ref.Val { return value.ConvertToType(types.BytesType) }))),
			cel.Function("string", cel.Overload("servicegraph_"+name+"_to_string", []*cel.Type{partType}, cel.StringType,
				cel.UnaryBinding(func(value ref.Val) ref.Val { return value.ConvertToType(types.StringType) }))),
		)
	}
	return append(conversions, []cel.EnvOption{
		cel.Function("pixels",
			cel.Overload(overloadPixels, []*cel.Type{cel.DynType}, cel.DynType,
				cel.UnaryBinding(func(value ref.Val) ref.Val { return pixelsOf(value, payload.RGB) })),
			cel.Overload(overloadPixelsOrder, []*cel.Type{cel.DynType, cel.StringType}, cel.DynType,
				cel.BinaryBinding(func(value, order ref.Val) ref.Val {
					name, ok := order.(types.String)
					if !ok {
						return types.NewErr("pixels: the channel order must be a string")
					}
					return pixelsOf(value, string(name))
				}))),
		cel.Function("audio", cel.Overload(overloadAudio, []*cel.Type{cel.DynType}, cel.DynType,
			cel.UnaryBinding(audioOf))),
		cel.Function("image", cel.Overload(overloadImage, []*cel.Type{cel.DynType}, cel.DynType,
			cel.UnaryBinding(func(value ref.Val) ref.Val {
				img, problem := imageOf("image", value)
				if problem != nil {
					return problem
				}
				return newPartValue(img)
			}))),
	}...)
}

// partFunctionCosts makes pixels cost in proportion to the pixels it
// converts: one unit per hundred tensor elements.
func partFunctionCosts() []cost.TrackerOption {
	perElement := func(_ []ref.Val, result ref.Val) *uint64 {
		total := uint64(1)
		if value, ok := result.(partValue); ok {
			if tensor, ok := value.part.(*payload.Tensor); ok {
				total += uint64(tensor.Elements()) / 100
			}
		}
		return &total
	}
	return []cost.TrackerOption{
		cost.OverloadTracker(overloadPixels, perElement),
		cost.OverloadTracker(overloadPixelsOrder, perElement),
	}
}

// imageOf returns the image an argument of function name stands for: an
// image, or bytes that encode one.
func imageOf(name string, value ref.Val) (*payload.Image, ref.Val) {
	switch v := value.(type) {
	case partValue:
		if img, ok := v.part.(*payload.Image); ok {
			return img, nil
		}
	case types.Bytes:
		if len(v) == 0 {
			return nil, types.NewErr("%s: the bytes are empty", name)
		}
		// The bytes say what they are in their header: the image gets that
		// content type, which the event it becomes the content of then has.
		contentType, err := payload.ImageContentType([]byte(v))
		if err != nil {
			return nil, types.NewErr("%s: %v", name, err)
		}
		return payload.NewEncodedImage([]byte(v), contentType), nil
	}
	return nil, types.NewErr("%s: the argument must be an image or bytes, got %s", name, value.Type().TypeName())
}

func pixelsOf(value ref.Val, order string) ref.Val {
	img, problem := imageOf("pixels", value)
	if problem != nil {
		return problem
	}
	tensor, err := img.Pixels(order)
	if err != nil {
		return types.NewErr("pixels: %v", err)
	}
	return newPartValue(tensor)
}

// audioOf implements audio(value): an audio buffer as it is, or the bytes of
// a WAV file read into one.
func audioOf(value ref.Val) ref.Val {
	switch v := value.(type) {
	case partValue:
		if _, ok := v.part.(*payload.Audio); ok {
			return v
		}
		if raw, ok := v.part.(*payload.Raw); ok {
			data, _ := raw.Bytes()
			return audioOf(types.Bytes(data))
		}
	case types.Bytes:
		audio, err := payload.DecodeWAV([]byte(v))
		if err != nil {
			return types.NewErr("audio: %v", err)
		}
		return newPartValue(audio)
	}
	return types.NewErr("audio: the argument must be an audio buffer or the bytes of a WAV file, got %s", value.Type().TypeName())
}
