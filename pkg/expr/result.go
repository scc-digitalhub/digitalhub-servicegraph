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

// toNative converts a CEL value to a Go value: nil, bool, int64, uint64,
// float64, string, []byte, []any or map[string]any. Map keys become strings
// (JSON has no other kind), timestamps RFC 3339 text and durations text such
// as "1.5s"; an optional becomes its value, or nil when it has none.
func toNative(value ref.Val) (any, error) {
	switch v := value.(type) {
	case nil:
		return nil, nil
	case types.Null:
		return nil, nil
	case types.Bool:
		return bool(v), nil
	case types.Int:
		return int64(v), nil
	case types.Uint:
		return uint64(v), nil
	case types.Double:
		return float64(v), nil
	case types.String:
		return string(v), nil
	case types.Bytes:
		return []byte(v), nil
	case types.Timestamp:
		return v.Time.UTC().Format(time.RFC3339Nano), nil
	case types.Duration:
		return v.Duration.String(), nil
	case *types.Optional:
		if !v.HasValue() {
			return nil, nil
		}
		return toNative(v.GetValue())
	case *types.Err:
		return nil, v
	case partValue:
		return v.embedded()
	case traits.Mapper:
		out := make(map[string]any, sizeOf(v))
		it := v.Iterator()
		for it.HasNext() == types.True {
			key := it.Next()
			name, err := keyText(key)
			if err != nil {
				return nil, err
			}
			element, err := toNative(v.Get(key))
			if err != nil {
				return nil, err
			}
			out[name] = element
		}
		return out, nil
	case traits.Lister:
		out := make([]any, 0, sizeOf(v))
		it := v.Iterator()
		for it.HasNext() == types.True {
			element, err := toNative(it.Next())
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

// resultPart returns the typed part a result is, if it is one.
func resultPart(value ref.Val) (streams.Part, bool) {
	if optional, ok := value.(*types.Optional); ok && optional.HasValue() {
		value = optional.GetValue()
	}
	if part, ok := value.(partValue); ok {
		return part.part, true
	}
	// A list made only of parts is a list part: it stays typed, so that a
	// later node can still work on its elements.
	if list, ok := value.(traits.Lister); ok {
		if _, isString := value.(types.String); isString {
			return nil, false
		}
		var items []streams.Part
		it := list.Iterator()
		for it.HasNext() == types.True {
			element, isPart := it.Next().(partValue)
			if !isPart {
				return nil, false
			}
			items = append(items, element.part)
		}
		if len(items) > 0 {
			return payload.NewList(items), true
		}
	}
	return nil, false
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
// content type (see Program.EvalBody).
func toBody(value ref.Val) ([]byte, string, error) {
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
	native, err := toNative(value)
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
