// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package expr

import (
	"encoding/base64"
	"math"
	"strings"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/cost"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
)

// Overload IDs of the functions for media and vectors.
const (
	overloadDataURL     = "servicegraph_data_url_dyn"
	overloadDataURLType = "servicegraph_data_url_dyn_string"
	overloadWAV         = "servicegraph_wav_dyn"
	overloadCosine      = "servicegraph_cosine_list_list"
)

// mediaFunctions declares the functions that prepare media for services
// that take it inside JSON, and compare vectors.
//
//	data_url(value)               "data:<type>;base64,<data>" of an image, of
//	                              an audio buffer (as a WAV file) or of bytes
//	                              whose type is recognised from their header
//	data_url(value, content_type) the same with the content type given
//	wav(audio)                    the bytes of the WAV file of an audio buffer
//	cosine(a, b)                  the cosine similarity of two vectors
func mediaFunctions() []cel.EnvOption {
	dynList := cel.ListType(cel.DynType)
	return []cel.EnvOption{
		cel.Function("data_url",
			cel.Overload(overloadDataURL, []*cel.Type{cel.DynType}, cel.StringType,
				cel.UnaryBinding(func(value ref.Val) ref.Val { return dataURL(value, "") })),
			cel.Overload(overloadDataURLType, []*cel.Type{cel.DynType, cel.StringType}, cel.StringType,
				cel.BinaryBinding(func(value, contentType ref.Val) ref.Val {
					text, ok := contentType.(types.String)
					if !ok || strings.TrimSpace(string(text)) == "" {
						return types.NewErr("data_url: the content type must be a non-empty string")
					}
					return dataURL(value, string(text))
				}))),
		cel.Function("wav", cel.Overload(overloadWAV, []*cel.Type{cel.DynType}, cel.BytesType,
			cel.UnaryBinding(wavOf))),
		cel.Function("cosine", cel.Overload(overloadCosine, []*cel.Type{dynList, dynList}, cel.DoubleType,
			cel.BinaryBinding(cosine))),
	}
}

// mediaFunctionCosts charges the functions by the size of what they produce
// or read: one unit per 100 bytes of a data URL or a WAV file, as parts are
// charged in a result, and one per element of the vectors of cosine.
func mediaFunctionCosts() []cost.TrackerOption {
	resultBytes := func(_ []ref.Val, result ref.Val) *uint64 {
		total := uint64(1)
		switch v := result.(type) {
		case types.String:
			total += uint64(len(v)) / bytesPerUnit
		case types.Bytes:
			total += uint64(len(v)) / bytesPerUnit
		}
		return &total
	}
	return []cost.TrackerOption{
		cost.OverloadTracker(overloadDataURL, resultBytes),
		cost.OverloadTracker(overloadDataURLType, resultBytes),
		cost.OverloadTracker(overloadWAV, resultBytes),
		cost.OverloadTracker(overloadCosine, func(args []ref.Val, _ ref.Val) *uint64 {
			total := uint64(1)
			for _, arg := range args {
				total += size(arg)
			}
			return &total
		}),
	}
}

// MediaBytes returns the encoded form of a value that stands for media, with
// its content type: an image as its bytes (a decoded frame is encoded as a
// JPEG), an audio buffer as a WAV file, a raw part as its bytes, and bytes as
// they are, their content type recognised from their header (see
// payload.SniffMedia; "" when it is not recognised). ok is false for a value
// that is none of these.
func MediaBytes(value any) (data []byte, contentType string, ok bool, err error) {
	switch v := value.(type) {
	case *payload.Image:
		data, err = v.Bytes()
		return data, v.ContentType(), true, err
	case *payload.Audio:
		return payload.WAV(v), payload.ContentTypeWAV, true, nil
	case *payload.Raw:
		data, _ = v.Bytes()
		contentType = v.ContentType()
		if sniffed := payload.SniffMedia(data); sniffed != "" &&
			(contentType == "" || payload.MediaType(contentType) == payload.ContentTypeOctetStream) {
			contentType = sniffed
		}
		return data, contentType, true, nil
	case []byte:
		return v, payload.SniffMedia(v), true, nil
	}
	return nil, "", false, nil
}

// dataURL implements data_url.
func dataURL(value ref.Val, contentType string) ref.Val {
	var native any
	switch v := value.(type) {
	case partValue:
		native = v.part
	case types.Bytes:
		native = []byte(v)
	default:
		return types.NewErr("data_url: the argument must be an image, an audio buffer or bytes, got %s", value.Type().TypeName())
	}
	data, sniffed, ok, err := MediaBytes(native)
	if err != nil {
		return types.NewErr("data_url: %v", err)
	}
	if !ok {
		return types.NewErr("data_url: a value of type %s has no encoded form", value.Type().TypeName())
	}
	if contentType == "" {
		contentType = sniffed
	}
	if contentType == "" {
		return types.NewErr("data_url: the type of the bytes is not recognised (JPEG, PNG, WAV, MP3, FLAC, Ogg, MP4, WebM): give it, as in data_url(bytes, \"image/webp\")")
	}
	return types.String("data:" + contentType + ";base64," + base64.StdEncoding.EncodeToString(data))
}

// wavOf implements wav.
func wavOf(value ref.Val) ref.Val {
	if v, ok := value.(partValue); ok {
		if audio, ok := v.part.(*payload.Audio); ok {
			return types.Bytes(payload.WAV(audio))
		}
	}
	return types.NewErr("wav: the argument must be an audio buffer, got %s", value.Type().TypeName())
}

// cosine implements cosine(a, b): the cosine similarity of two vectors of the
// same length, neither of them all zeros.
func cosine(a, b ref.Val) ref.Val {
	first, problem := vector("cosine", "first", a)
	if problem != nil {
		return problem
	}
	second, problem := vector("cosine", "second", b)
	if problem != nil {
		return problem
	}
	if len(first) != len(second) {
		return types.NewErr("cosine: the vectors have different lengths (%d and %d)", len(first), len(second))
	}
	if len(first) == 0 {
		return types.NewErr("cosine: the vectors are empty")
	}
	var dot, normA, normB float64
	for i := range first {
		dot += first[i] * second[i]
		normA += first[i] * first[i]
		normB += second[i] * second[i]
	}
	if normA == 0 || normB == 0 {
		return types.NewErr("cosine: a vector is all zeros")
	}
	return types.Double(dot / (math.Sqrt(normA) * math.Sqrt(normB)))
}

// vector reads a list of numbers.
func vector(function, which string, value ref.Val) ([]float64, ref.Val) {
	list, ok := value.(traits.Lister)
	if !ok {
		return nil, types.NewErr("%s: the %s argument must be a list of numbers, got %s", function, which, value.Type().TypeName())
	}
	out := make([]float64, 0, int(size(list)))
	it := list.Iterator()
	for i := 0; it.HasNext() == types.True; i++ {
		switch n := it.Next().(type) {
		case types.Double:
			out = append(out, float64(n))
		case types.Int:
			out = append(out, float64(n))
		case types.Uint:
			out = append(out, float64(n))
		default:
			return nil, types.NewErr("%s: element %d of the %s argument is not a number", function, i, which)
		}
	}
	return out, nil
}
