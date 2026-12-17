// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package payload

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// ContentTypeJSON is the content type of the serialized form of a tensor.
const ContentTypeJSON = "application/json"

// Tensor is a tensor part, as the Open Inference Protocol v2 defines
// tensors: a data type, a shape, and the elements in row-major order.
//
// Its data is in the protocol's raw form: fixed-size elements in
// little-endian byte order; for BYTES, each element as a 4-byte little-endian
// length followed by that many bytes.
type Tensor struct {
	name     string
	datatype string
	shape    []int64
	data     []byte

	jsonOnce sync.Once
	json     []byte
	jsonErr  error
}

var _ streams.Part = (*Tensor)(nil)

// elementSizes gives the size in bytes of an element of each fixed-size data
// type.
var elementSizes = map[string]int{
	"BOOL": 1, "INT8": 1, "UINT8": 1,
	"INT16": 2, "UINT16": 2, "FP16": 2,
	"INT32": 4, "UINT32": 4, "FP32": 4,
	"INT64": 8, "UINT64": 8, "FP64": 8,
}

// ElementSize returns the size in bytes of an element of a fixed-size data
// type; ok is false for BYTES and for unknown data types.
func ElementSize(datatype string) (size int, ok bool) {
	size, ok = elementSizes[strings.ToUpper(datatype)]
	return size, ok
}

// NewTensor returns a tensor for raw data, which must not be modified
// afterwards. The shape must hold exactly the elements of data.
func NewTensor(name, datatype string, shape []int64, data []byte) (*Tensor, error) {
	datatype = strings.ToUpper(datatype)
	elements := int64(1)
	for _, dim := range shape {
		if dim < 0 {
			return nil, fmt.Errorf("tensor %q: invalid shape %v", name, shape)
		}
		// A shape whose element count overflows would wrap around and could
		// match the size of the data by accident.
		if dim > 0 && elements > math.MaxInt64/dim {
			return nil, fmt.Errorf("tensor %q: shape %v has too many elements", name, shape)
		}
		elements *= dim
	}
	if size, fixed := elementSizes[datatype]; fixed {
		if elements > math.MaxInt64/int64(size) {
			return nil, fmt.Errorf("tensor %q: shape %v of %s has too many elements", name, shape, datatype)
		}
		if int64(len(data)) != elements*int64(size) {
			return nil, fmt.Errorf("tensor %q: shape %v of %s needs %d bytes, got %d", name, shape, datatype, elements*int64(size), len(data))
		}
	} else if datatype != "BYTES" {
		return nil, fmt.Errorf("tensor %q: unknown data type %q", name, datatype)
	} else if count := bytesElementCount(data); count != elements {
		return nil, fmt.Errorf("tensor %q: shape %v of BYTES needs %d elements, got %d", name, shape, elements, count)
	}
	return newTensorUnchecked(name, datatype, slices.Clone(shape), data), nil
}

func newTensorUnchecked(name, datatype string, shape []int64, data []byte) *Tensor {
	return &Tensor{name: name, datatype: datatype, shape: shape, data: data}
}

// Name is the name of the tensor ("" when it has none).
func (t *Tensor) Name() string { return t.name }

// DataType is the Open Inference data type of the elements.
func (t *Tensor) DataType() string { return t.datatype }

// Shape returns a copy of the shape.
func (t *Tensor) Shape() []int64 { return slices.Clone(t.shape) }

// Data returns the raw elements. The result must not be modified.
func (t *Tensor) Data() []byte { return t.data }

// Elements is the number of elements the shape holds.
func (t *Tensor) Elements() int64 {
	elements := int64(1)
	for _, dim := range t.shape {
		elements *= dim
	}
	return elements
}

// WithName returns the same tensor under another name. The data is shared.
func (t *Tensor) WithName(name string) *Tensor {
	return newTensorUnchecked(name, t.datatype, t.shape, t.data)
}

func (t *Tensor) ContentType() string { return ContentTypeJSON }

// Bytes returns the tensor as the JSON object the Open Inference REST
// protocol uses: {"name", "datatype", "shape", "data"}, with the elements as
// a flat list. It is produced on first use.
func (t *Tensor) Bytes() ([]byte, error) {
	t.jsonOnce.Do(func() {
		values, err := t.Values()
		if err != nil {
			t.jsonErr = err
			return
		}
		// The name is always written: Open Inference requires it, even
		// empty.
		document := struct {
			Name     string  `json:"name"`
			DataType string  `json:"datatype"`
			Shape    []int64 `json:"shape"`
			Data     any     `json:"data"`
		}{t.name, t.datatype, t.shape, values}
		t.json, t.jsonErr = json.Marshal(document)
		if t.jsonErr != nil {
			t.jsonErr = fmt.Errorf("tensor %q cannot be encoded as JSON: %w", t.name, t.jsonErr)
		}
	})
	return t.json, t.jsonErr
}

// Values returns the elements as a flat list of Go values: a slice of
// numbers or booleans, or of strings for BYTES.
func (t *Tensor) Values() (any, error) {
	if t.datatype == "BYTES" {
		if len(t.data) == 0 {
			return []string{}, nil
		}
		if elements, ok := DecodeBytesElements(t.data); ok {
			return elements, nil
		}
		return []string{string(t.data)}, nil
	}
	values, err := util.BytesToTensor(t.datatype, t.data)
	if err != nil {
		return nil, fmt.Errorf("tensor %q: %w", t.name, err)
	}
	return values, nil
}

// bytesElementCount is the number of elements the raw data of a BYTES tensor
// holds, as Values reads them: none when it is empty, the framed elements
// when it is framed (see DecodeBytesElements), and otherwise one opaque
// element.
func bytesElementCount(data []byte) int64 {
	if len(data) == 0 {
		return 0
	}
	if elements, ok := DecodeBytesElements(data); ok {
		return int64(len(elements))
	}
	return 1
}

// DecodeBytesElements decodes the raw form of a BYTES tensor: every element
// is a 4-byte little-endian length followed by that many bytes. ok is false
// when the data is not framed that way.
func DecodeBytesElements(raw []byte) (elements []string, ok bool) {
	if len(raw) < 4 {
		return nil, false
	}
	elements = []string{}
	for len(raw) > 0 {
		if len(raw) < 4 {
			return nil, false
		}
		length := int(binary.LittleEndian.Uint32(raw))
		raw = raw[4:]
		if length < 0 || length > len(raw) {
			return nil, false
		}
		elements = append(elements, string(raw[:length]))
		raw = raw[length:]
	}
	return elements, true
}
