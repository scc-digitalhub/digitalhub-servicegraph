// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package expr

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
)

// Content types of the bodies expressions produce.
const (
	ContentTypeJSON = "application/json"
	ContentTypeText = "text/plain"
)

// bytesPerUnit is how many bytes of text, bytes or parts in a result cost one
// unit of the cost limit when the result is converted.
const bytesPerUnit = 100

// budget is what remains of the cost limit of an evaluation for converting
// its result. During evaluation CEL shares values by reference: a list of a
// thousand references to the body costs a thousand units, but converting it
// copies the body a thousand times. The conversion is therefore charged too,
// against the same limit: one unit per value (a scalar, a list element, a
// map entry), and one per bytesPerUnit bytes of a string, of bytes and of a
// part. A nil budget is unlimited.
type budget struct {
	remaining uint64
	limit     uint64
}

// charge spends units of the budget, and fails once it is spent.
func (b *budget) charge(units uint64) error {
	if b == nil {
		return nil
	}
	if units > b.remaining {
		b.remaining = 0
		return fmt.Errorf("the cost limit of %d was exceeded: the result is too large", b.limit)
	}
	b.remaining -= units
	return nil
}

// chargeBytes spends the units of a value of n bytes.
func (b *budget) chargeBytes(n int) error {
	return b.charge(1 + uint64(n)/bytesPerUnit)
}

// chargePart spends the units of a part in a result, from the size of its
// serialized form: an image that has no serialized form yet counts one byte
// per pixel, and a tensor the size of its raw elements, not to encode either
// only to know its size.
func (b *budget) chargePart(part streams.Part) error {
	switch p := part.(type) {
	case *payload.List:
		if err := b.charge(1); err != nil {
			return err
		}
		for _, item := range p.Items() {
			if err := b.chargePart(item); err != nil {
				return err
			}
		}
		return nil
	case *payload.Image:
		if !p.IsEncoded() {
			width, height, err := p.Size()
			if err != nil {
				return b.charge(1)
			}
			return b.chargeBytes(width * height)
		}
	case *payload.Tensor:
		return b.chargeBytes(len(p.Data()))
	}
	data, err := part.Bytes()
	if err != nil {
		// The failure is reported when the part is serialized.
		return b.charge(1)
	}
	return b.chargeBytes(len(data))
}

// toNative converts a CEL value to a Go value: nil, bool, int64, uint64,
// float64, string, []byte, []any or map[string]any. Map keys become strings
// (JSON has no other kind), timestamps RFC 3339 text and durations text such
// as "1.5s"; an optional becomes its value, or nil when it has none. A typed
// part is what it is in a JSON result (see partValue.embedded). The
// conversion is charged to b.
func toNative(value ref.Val, b *budget) (any, error) {
	return convertNative(value, b, false)
}

// convertNative is toNative; with keepParts, a typed part is returned as the
// streams.Part it is, instead of its JSON form.
func convertNative(value ref.Val, b *budget, keepParts bool) (any, error) {
	switch v := value.(type) {
	case nil:
		return nil, b.charge(1)
	case types.Null:
		return nil, b.charge(1)
	case types.Bool:
		return bool(v), b.charge(1)
	case types.Int:
		return int64(v), b.charge(1)
	case types.Uint:
		return uint64(v), b.charge(1)
	case types.Double:
		return float64(v), b.charge(1)
	case types.String:
		return string(v), b.chargeBytes(len(v))
	case types.Bytes:
		return []byte(v), b.chargeBytes(len(v))
	case types.Timestamp:
		return v.Time.UTC().Format(time.RFC3339Nano), b.charge(1)
	case types.Duration:
		return v.Duration.String(), b.charge(1)
	case *types.Optional:
		if !v.HasValue() {
			return nil, b.charge(1)
		}
		return convertNative(v.GetValue(), b, keepParts)
	case *types.Err:
		return nil, v
	case partValue:
		if err := b.chargePart(v.part); err != nil {
			return nil, err
		}
		if keepParts {
			return v.part, nil
		}
		return v.embedded()
	case traits.Mapper:
		if err := b.charge(1); err != nil {
			return nil, err
		}
		out := make(map[string]any, sizeOf(v))
		it := v.Iterator()
		for it.HasNext() == types.True {
			key := it.Next()
			name, err := keyText(key)
			if err != nil {
				return nil, err
			}
			if err := b.chargeBytes(len(name)); err != nil {
				return nil, err
			}
			element, err := convertNative(v.Get(key), b, keepParts)
			if err != nil {
				return nil, err
			}
			out[name] = element
		}
		return out, nil
	case traits.Lister:
		if err := b.charge(1); err != nil {
			return nil, err
		}
		out := make([]any, 0, sizeOf(v))
		it := v.Iterator()
		for it.HasNext() == types.True {
			element, err := convertNative(it.Next(), b, keepParts)
			if err != nil {
				return nil, err
			}
			out = append(out, element)
		}
		return out, nil
	}
	if types.IsUnknown(value) {
		return nil, errors.New("the result is unknown")
	}
	return nil, fmt.Errorf("a value of type %s cannot be part of a result", value.Type().TypeName())
}

// resultPart returns the typed part a result is, if it is one. A list of
// parts is charged to b: it is serialized, element by element, when a later
// node needs its bytes.
func resultPart(value ref.Val, b *budget) (streams.Part, bool, error) {
	if optional, ok := value.(*types.Optional); ok && optional.HasValue() {
		value = optional.GetValue()
	}
	if part, ok := value.(partValue); ok {
		return part.part, true, nil
	}
	// A list made of parts is a list part: it stays typed, so that a later
	// node can still work on its elements. It may also hold nulls, as the
	// list a foreach gathers holds for its failed elements: a null is the
	// JSON part the gather uses for them.
	if list, ok := value.(traits.Lister); ok {
		if _, isString := value.(types.String); isString {
			return nil, false, nil
		}
		var items []streams.Part
		parts := 0
		it := list.Iterator()
		for it.HasNext() == types.True {
			switch element := it.Next().(type) {
			case partValue:
				items = append(items, element.part)
				parts++
			case types.Null:
				items = append(items, payload.NewRaw([]byte("null"), payload.ContentTypeJSON))
			default:
				return nil, false, nil
			}
		}
		if parts > 0 {
			part := payload.NewList(items)
			if err := b.chargePart(part); err != nil {
				return nil, false, err
			}
			return part, true, nil
		}
	}
	return nil, false, nil
}

// sizeOf returns the number of elements of a list or map.
func sizeOf(value traits.Sizer) int {
	if size, ok := value.Size().(types.Int); ok && size > 0 {
		return int(size)
	}
	return 0
}

// keyText returns a map key as the string it has in JSON.
func keyText(key ref.Val) (string, error) {
	switch k := key.(type) {
	case types.String:
		return string(k), nil
	case types.Int:
		return strconv.FormatInt(int64(k), 10), nil
	case types.Uint:
		return strconv.FormatUint(uint64(k), 10), nil
	case types.Bool:
		return strconv.FormatBool(bool(k)), nil
	}
	return "", fmt.Errorf("a map key of type %s cannot be part of a result", key.Type().TypeName())
}

// toBody converts the result of an expression to the body of an event and its
// content type (see Program.EvalBody). A result that is converted to JSON is
// charged to b.
func toBody(value ref.Val, b *budget) ([]byte, string, error) {
	if optional, ok := value.(*types.Optional); ok {
		if !optional.HasValue() {
			return []byte("null"), ContentTypeJSON, nil
		}
		value = optional.GetValue()
	}
	switch v := value.(type) {
	case types.Bytes:
		return []byte(v), "", nil
	case types.String:
		return []byte(v), ContentTypeText, nil
	case partValue:
		body, err := v.part.Bytes()
		if err != nil {
			return nil, "", err
		}
		return body, v.part.ContentType(), nil
	}
	native, err := toNative(value, b)
	if err != nil {
		return nil, "", err
	}
	body, err := json.Marshal(native)
	if err != nil {
		return nil, "", fmt.Errorf("the result cannot be encoded as JSON: %w", err)
	}
	return body, ContentTypeJSON, nil
}

// toText converts a scalar result to text (see Program.EvalString).
func toText(value ref.Val) (string, error) {
	if optional, ok := value.(*types.Optional); ok && optional.HasValue() {
		value = optional.GetValue()
	}
	switch v := value.(type) {
	case types.String:
		return string(v), nil
	case types.Bytes:
		return string(v), nil
	case types.Bool:
		return strconv.FormatBool(bool(v)), nil
	case types.Int:
		return strconv.FormatInt(int64(v), 10), nil
	case types.Uint:
		return strconv.FormatUint(uint64(v), 10), nil
	case types.Double:
		return strconv.FormatFloat(float64(v), 'g', -1, 64), nil
	}
	return "", fmt.Errorf("the result must be a string or a number, got %s", value.Type().TypeName())
}
