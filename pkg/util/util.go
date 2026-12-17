// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"text/template"

	"github.com/ohler55/ojg/jp"
	"github.com/ohler55/ojg/oj"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
)

var funcMap = template.FuncMap{
	// "jp" function allows evaluating a JSONPath expression on the input  data treated as JSON. It returns the result of the JSONPath query, which can be used in templates to extract specific fields from JSON data.
	"jp": jpFunc,
	// "json" function converts a Go value to its JSON string representation
	"json": jsonFunc,
	// "tensor" function converts byte data to numerical array based on Inference Protocol v2 data type
	"tensor": tensorFunc,
	// "string" function converts byte data to string, or formats other types as string
	"string": func(v any) string {
		s := ""
		switch val := v.(type) {
		case []byte:
			s = string(val)
		default:
			s = fmt.Sprintf("%v", val)
		}
		return "\"" + s + "\""
	},
	// "base64" function converts byte data to base64 string
	"base64encode": func(v any) string {
		s := ""
		switch val := v.(type) {
		case []byte:
			s = base64Encode(val)
		default:
			s = base64Encode([]byte(fmt.Sprintf("%v", val)))
		}
		return "\"" + s + "\""
	},
	// "base64decode" function converts base64 string to byte data
	"base64decode": func(v any) string {
		s := ""
		switch val := v.(type) {
		case string:
			s = base64Decode(val)
		default:
			s = base64Decode(fmt.Sprintf("%v", val))
		}
		return "\"" + s + "\""
	},
	// "raw" function hints to ConvertBody that the supplied value must be
	// emitted as a raw array of bytes rather than its string representation.
	// The bytes are base64-encoded and wrapped with sentinel markers that
	// ConvertBody recognises and replaces with the decoded raw bytes.
	"raw": rawFunc,
}

// Sentinel markers used by the "raw" template function to delimit a
// base64-encoded payload that ConvertBody must replace with the decoded
// raw bytes. The markers contain NUL bytes so they are extremely unlikely
// to appear in normal template output.
const (
	rawBytesMarkerStart = "\x00__RAW_BYTES_BEGIN__\x00"
	rawBytesMarkerEnd   = "\x00__RAW_BYTES_END__\x00"
)

// rawFunc encodes the supplied value as a base64 payload wrapped with the
// raw-bytes sentinel markers so ConvertBody can substitute the decoded
// bytes verbatim into the output. When the input is an array/slice of
// positive numeric values (e.g. produced by `tensor "UINT8" ...`), each
// element is converted to its corresponding byte value (0-255) before the
// payload is encoded.
func rawFunc(v any) (string, error) {
	data, err := toRawBytes(v)
	if err != nil {
		return "", err
	}
	return rawBytesMarkerStart + base64.StdEncoding.EncodeToString(data) + rawBytesMarkerEnd, nil
}

// toRawBytes coerces the supplied value into a []byte. Byte slices, strings
// and streams.Event are passed through directly. Numeric slices are
// converted element-wise, requiring each value to be a non-negative integer
// in the [0, 255] range.
func toRawBytes(v any) ([]byte, error) {
	switch val := v.(type) {
	case nil:
		return nil, nil
	case []byte:
		return val, nil
	case string:
		// If the string looks like a JSON array of numbers (e.g. from
		// tensor), decode it element-wise into bytes.
		if len(val) > 1 && val[0] == '[' {
			var arr []float64
			if err := json.Unmarshal([]byte(val), &arr); err == nil {
				out := make([]byte, len(arr))
				for i, n := range arr {
					b, err := numericToByte(n, i)
					if err != nil {
						return nil, err
					}
					out[i] = b
				}
				return out, nil
			}
		}
		return []byte(val), nil
	case streams.Event:
		return val.GetBody(), nil
	case []any:
		out := make([]byte, len(val))
		for i, elem := range val {
			n, ok := toFloat64(elem)
			if !ok {
				return nil, fmt.Errorf("raw: element at index %d has unsupported type %T", i, elem)
			}
			b, err := numericToByte(n, i)
			if err != nil {
				return nil, err
			}
			out[i] = b
		}
		return out, nil
	default:
		return []byte(fmt.Sprintf("%v", val)), nil
	}
}

func numericToByte(n float64, idx int) (byte, error) {
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, fmt.Errorf("raw: value %v at index %d is not a finite number", n, idx)
	}
	if n != math.Trunc(n) {
		return 0, fmt.Errorf("raw: value %v at index %d is not an integer", n, idx)
	}
	if n < 0 || n > 255 {
		return 0, fmt.Errorf("raw: value %v at index %d is out of byte range [0,255]", n, idx)
	}
	return byte(n), nil
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int8:
		return float64(n), true
	case int16:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint8:
		return float64(n), true
	case uint16:
		return float64(n), true
	case uint32:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float32:
		return float64(n), true
	case float64:
		return n, true
	default:
		return 0, false
	}
}

func base64Encode(data []byte) string {
	return strings.TrimRight(base64.StdEncoding.EncodeToString(data), "=")
}

func base64Decode(s string) string {
	// Add padding if necessary
	padding := len(s) % 4
	if padding > 0 {
		s += strings.Repeat("=", 4-padding)
	}
	data, _ := base64.StdEncoding.DecodeString(s)
	return string(data)
}

func jpFunc(jsonPath string, jsonData any) (any, error) {
	res, err := EvaluateJSONPath(jsonData, jsonPath)
	if err != nil {
		return nil, err
	}
	if len(res) == 1 {
		return res[0], nil
	}
	return res, nil
}

func jsonFunc(v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v), err
	}
	return string(data), nil
}

// tensorFunc converts byte data to a numerical array based on Inference Protocol v2 data type
func tensorFunc(dataType string, v any) (string, error) {
	var data []byte
	switch val := v.(type) {
	case []byte:
		data = val
	case string:
		data = []byte(val)
	case streams.Event:
		data = val.GetBody()
	default:
		return "", fmt.Errorf("tensor: unsupported input type %T, expected []byte, string, or streams.Event", v)
	}

	result, err := BytesToTensor(dataType, data)
	if err != nil {
		return "", err
	}

	jsonData, err := json.Marshal(result)
	if err != nil {
		return "", fmt.Errorf("tensor: failed to marshal result: %w", err)
	}
	return string(jsonData), nil
}

// BytesToTensor converts a byte array to a numerical array based on Inference Protocol v2 data type
func BytesToTensor(dataType string, data []byte) (any, error) {
	// Normalize data type to uppercase
	dataType = strings.ToUpper(dataType)

	switch dataType {
	case "BOOL":
		result := make([]bool, len(data))
		for i, b := range data {
			result[i] = b != 0
		}
		return result, nil
	case "BYTES":
		return string(data), nil

	case "UINT8":
		// Convert to []int to avoid base64 encoding in JSON
		result := make([]int, len(data))
		for i, b := range data {
			result[i] = int(b)
		}
		return result, nil

	case "INT8":
		result := make([]int, len(data))
		for i, b := range data {
			result[i] = int(int8(b))
		}
		return result, nil

	case "UINT16":
		if len(data)%2 != 0 {
			return nil, fmt.Errorf("tensor: data length %d is not a multiple of 2 for UINT16", len(data))
		}
		result := make([]uint16, len(data)/2)
		for i := range result {
			result[i] = binary.LittleEndian.Uint16(data[i*2 : i*2+2])
		}
		return result, nil

	case "INT16":
		if len(data)%2 != 0 {
			return nil, fmt.Errorf("tensor: data length %d is not a multiple of 2 for INT16", len(data))
		}
		result := make([]int16, len(data)/2)
		for i := range result {
			result[i] = int16(binary.LittleEndian.Uint16(data[i*2 : i*2+2]))
		}
		return result, nil

	case "UINT32":
		if len(data)%4 != 0 {
			return nil, fmt.Errorf("tensor: data length %d is not a multiple of 4 for UINT32", len(data))
		}
		result := make([]uint32, len(data)/4)
		for i := range result {
			result[i] = binary.LittleEndian.Uint32(data[i*4 : i*4+4])
		}
		return result, nil

	case "INT32":
		if len(data)%4 != 0 {
			return nil, fmt.Errorf("tensor: data length %d is not a multiple of 4 for INT32", len(data))
		}
		result := make([]int32, len(data)/4)
		for i := range result {
			result[i] = int32(binary.LittleEndian.Uint32(data[i*4 : i*4+4]))
		}
		return result, nil

	case "UINT64":
		if len(data)%8 != 0 {
			return nil, fmt.Errorf("tensor: data length %d is not a multiple of 8 for UINT64", len(data))
		}
		result := make([]uint64, len(data)/8)
		for i := range result {
			result[i] = binary.LittleEndian.Uint64(data[i*8 : i*8+8])
		}
		return result, nil

	case "INT64":
		if len(data)%8 != 0 {
			return nil, fmt.Errorf("tensor: data length %d is not a multiple of 8 for INT64", len(data))
		}
		result := make([]int64, len(data)/8)
		for i := range result {
			result[i] = int64(binary.LittleEndian.Uint64(data[i*8 : i*8+8]))
		}
		return result, nil

	case "FP16":
		// FP16 (half precision) - convert to float32 for JSON representation
		if len(data)%2 != 0 {
			return nil, fmt.Errorf("tensor: data length %d is not a multiple of 2 for FP16", len(data))
		}
		result := make([]float32, len(data)/2)
		for i := range result {
			bits := binary.LittleEndian.Uint16(data[i*2 : i*2+2])
			result[i] = float16ToFloat32(bits)
		}
		return result, nil

	case "FP32":
		if len(data)%4 != 0 {
			return nil, fmt.Errorf("tensor: data length %d is not a multiple of 4 for FP32", len(data))
		}
		result := make([]float32, len(data)/4)
		for i := range result {
			bits := binary.LittleEndian.Uint32(data[i*4 : i*4+4])
			result[i] = math.Float32frombits(bits)
		}
		return result, nil

	case "FP64":
		if len(data)%8 != 0 {
			return nil, fmt.Errorf("tensor: data length %d is not a multiple of 8 for FP64", len(data))
		}
		result := make([]float64, len(data)/8)
		for i := range result {
			bits := binary.LittleEndian.Uint64(data[i*8 : i*8+8])
			result[i] = math.Float64frombits(bits)
		}
		return result, nil

	default:
		return nil, fmt.Errorf("tensor: unsupported data type '%s'. Supported types: BOOL, UINT8, INT8, UINT16, INT16, UINT32, INT32, UINT64, INT64, FP16, FP32, FP64, BYTES", dataType)
	}
}

// float16ToFloat32 converts IEEE 754 half-precision (16-bit) float to float32
func float16ToFloat32(bits uint16) float32 {
	// Extract sign, exponent, and mantissa
	sign := uint32(bits&0x8000) << 16
	exponent := uint32(bits&0x7C00) >> 10
	mantissa := uint32(bits & 0x03FF)

	var result uint32
	if exponent == 0 {
		if mantissa == 0 {
			// Zero
			result = sign
		} else {
			// Denormalized number
			exponent = 1
			for (mantissa & 0x400) == 0 {
				mantissa <<= 1
				exponent--
			}
			mantissa &= 0x3FF
			result = sign | ((exponent + 112) << 23) | (mantissa << 13)
		}
	} else if exponent == 0x1F {
		// Infinity or NaN
		result = sign | 0x7F800000 | (mantissa << 13)
	} else {
		// Normalized number
		result = sign | ((exponent + 112) << 23) | (mantissa << 13)
	}

	return math.Float32frombits(result)
}

// Convert serialises in to JSON and decodes it into out. Decoding rejects
// unknown fields so that misspelled or unsupported configuration keys are
// surfaced to the caller instead of being silently ignored.
//
// Numbers and booleans given for a field of string type are converted to
// their text form (0.8 becomes "0.8", true becomes "true"), including inside
// maps and lists of strings. Configuration values can come from YAML written
// without quotes or from key=value command-line overrides, which are typed by
// their appearance; a query parameter such as threshold: 0.8 must still reach
// a map[string]string. Other mismatches (text for a number, for instance)
// remain errors.
func Convert(in, out any) error {
	if t := reflect.TypeOf(out); t != nil {
		in = coerceToStrings(in, t)
	}
	data, err := json.Marshal(in)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	return nil
}

var jsonUnmarshalerType = reflect.TypeFor[json.Unmarshaler]()

// coerceToStrings returns value with every number or boolean that the target
// type t expects as a string replaced by its text form. value is the generic
// form of a configuration (maps, slices and scalars, as decoded from YAML or
// JSON); it is not modified. Parts of value that t does not describe are
// returned unchanged, so decoding still reports them.
func coerceToStrings(value any, t reflect.Type) any {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	// A type that decodes itself decides what it accepts.
	if t.Implements(jsonUnmarshalerType) || reflect.PointerTo(t).Implements(jsonUnmarshalerType) {
		return value
	}
	switch t.Kind() {
	case reflect.String:
		return scalarText(value)
	case reflect.Map:
		m, ok := value.(map[string]any)
		if !ok || t.Key().Kind() != reflect.String {
			return value
		}
		out := make(map[string]any, len(m))
		for k, v := range m {
			out[k] = coerceToStrings(v, t.Elem())
		}
		return out
	case reflect.Slice, reflect.Array:
		list, ok := value.([]any)
		if !ok {
			return value
		}
		out := make([]any, len(list))
		for i, v := range list {
			out[i] = coerceToStrings(v, t.Elem())
		}
		return out
	case reflect.Struct:
		m, ok := value.(map[string]any)
		if !ok {
			return value
		}
		fields := jsonFields(t)
		out := make(map[string]any, len(m))
		for k, v := range m {
			if field, ok := lookupJSONField(fields, k); ok {
				v = coerceToStrings(v, field)
			}
			out[k] = v
		}
		return out
	}
	return value
}

// scalarText returns the text form of a number or boolean, and any other
// value unchanged.
func scalarText(value any) any {
	switch v := value.(type) {
	case bool:
		return strconv.FormatBool(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(v), 'f', -1, 32)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case int32:
		return strconv.FormatInt(int64(v), 10)
	case uint64:
		return strconv.FormatUint(v, 10)
	case json.Number:
		return v.String()
	}
	return value
}

// jsonFields maps the JSON names of the exported fields of struct type t,
// including those promoted from embedded structs, to their types.
func jsonFields(t reflect.Type) map[string]reflect.Type {
	fields := map[string]reflect.Type{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" {
			embedded := f.Type
			for embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct {
				for k, v := range jsonFields(embedded) {
					if _, taken := fields[k]; !taken {
						fields[k] = v
					}
				}
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		fields[name] = f.Type
	}
	return fields
}

// lookupJSONField finds a field by JSON name the way encoding/json does: an
// exact match first, then a case-insensitive one.
func lookupJSONField(fields map[string]reflect.Type, name string) (reflect.Type, bool) {
	if t, ok := fields[name]; ok {
		return t, true
	}
	for k, t := range fields {
		if strings.EqualFold(k, name) {
			return t, true
		}
	}
	return nil, false
}

func ValidateJSONPath(jsonPath string) error {
	_, err := jp.ParseString(jsonPath)
	if err != nil {
		return fmt.Errorf("invalid json path: %s", err.Error())
	}
	return nil
}

func NormalizeJSONPath(jsonPath string) string {
	// expect json path to be a simple filter expression starting with $[?...]
	// if it does not start with $, add it
	if strings.HasPrefix(jsonPath, "$[?") {
		return jsonPath
	}
	return "$[?" + jsonPath + "]"
}

func EvaluateJSONPath(jsonData any, jsonPath string) ([]any, error) {
	// use jsonpath to evaluate the json path
	x, err := BuildJSONPathExpression(jsonPath)
	if err != nil {
		return nil, err
	}
	return EvaluateJSONPathOnExpr(jsonData, x)
}

func BuildJSONPathExpression(jsonPath string) (jp.Expr, error) {
	if jsonPath == "" {
		jsonPath = "$"
	}
	expr, err := jp.ParseString(jsonPath)
	if err != nil {
		return nil, fmt.Errorf("invalid json path: %s", err.Error())
	}
	return expr, nil
}

func EvaluateJSONPathOnExpr(jsonData any, x jp.Expr) ([]any, error) {
	var data []byte
	switch v := jsonData.(type) {
	case streams.Event:
		data = v.GetBody()
	case []byte:
		data = v
	case string:
		data = []byte(v)
	default:
		return nil, fmt.Errorf("unsupported type for jsonData: %T", v)
	}

	obj, err := oj.Parse(data)
	if err != nil {
		return nil, err
	}
	res := x.Get(obj)
	return res, nil
}

func BuildTemplate(templateStr, templateName string) (*template.Template, error) {
	tmpl, err := template.New(templateName).Funcs(funcMap).Parse(templateStr)
	if err != nil {
		return nil, fmt.Errorf("invalid template: %s", err.Error())
	}
	return tmpl, nil
}

// ConvertBody applies a template to the body of an event treating the body as
// a string. in may be an event, a string or a byte slice. If t is nil, it
// returns the body unchanged.
func ConvertBody(in any, t *template.Template) ([]byte, error) {
	var body []byte
	switch bodyType := in.(type) {
	case streams.Event:
		body = bodyType.GetBody()
	case string:
		body = []byte(bodyType)
	case []byte:
		body = bodyType
	default:
		body = []byte(fmt.Sprintf("%v", bodyType))
	}
	if t == nil {
		return body, nil
	}

	var sb strings.Builder
	err := t.Execute(&sb, string(body))
	if err != nil {
		return nil, err
	}
	return decodeRawBytesMarkers(sb.String())
}

// decodeRawBytesMarkers scans the rendered template output for raw-bytes
// sentinel markers emitted by the "raw" template function and replaces
// each marked span with the corresponding decoded byte payload. Content
// outside the markers is preserved verbatim, so mixed textual and binary
// output is supported.
func decodeRawBytesMarkers(s string) ([]byte, error) {
	if !strings.Contains(s, rawBytesMarkerStart) {
		return []byte(s), nil
	}
	var out bytes.Buffer
	out.Grow(len(s))
	for {
		start := strings.Index(s, rawBytesMarkerStart)
		if start < 0 {
			out.WriteString(s)
			break
		}
		out.WriteString(s[:start])
		rest := s[start+len(rawBytesMarkerStart):]
		end := strings.Index(rest, rawBytesMarkerEnd)
		if end < 0 {
			return nil, fmt.Errorf("raw: unterminated raw-bytes marker in template output")
		}
		encoded := rest[:end]
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("raw: failed to decode raw-bytes payload: %w", err)
		}
		out.Write(decoded)
		s = rest[end+len(rawBytesMarkerEnd):]
	}
	return out.Bytes(), nil
}

// ConvertTensorData converts the JSON representation of a tensor - a flat
// array of values, or a single value - into the raw little-endian bytes of
// the given Inference Protocol v2 data type. It returns the bytes and the
// number of elements.
//
// Every element must have the JSON type the data type calls for (a number, a
// boolean for BOOL, a string for BYTES); anything else is an error, so a
// malformed template result is reported instead of producing a tensor with
// missing elements.
func ConvertTensorData(data []byte, dataType string) ([]byte, int64, error) {
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return data, 0, err
	}
	elements, isArray := value.([]any)
	if !isArray {
		converted, err := ConvertElement(value, dataType)
		if err != nil {
			return nil, 0, err
		}
		return converted, 1, nil
	}
	res := make([]byte, 0, len(elements))
	for i, elem := range elements {
		converted, err := ConvertElement(elem, dataType)
		if err != nil {
			return nil, 0, fmt.Errorf("element %d: %w", i, err)
		}
		res = append(res, converted...)
	}
	return res, int64(len(elements)), nil
}

// ConvertElement converts one JSON value to the raw little-endian bytes of
// the given Inference Protocol v2 data type.
func ConvertElement(elem any, dataType string) ([]byte, error) {
	mismatch := func(expected string) error {
		if _, nested := elem.([]any); nested {
			return fmt.Errorf("tensor: nested arrays are not supported, the data must be a flat array of %s values", dataType)
		}
		return fmt.Errorf("tensor: expected %s for data type %s, got %T", expected, dataType, elem)
	}
	switch strings.ToUpper(dataType) {
	case "BOOL":
		b, ok := elem.(bool)
		if !ok {
			return nil, mismatch("a boolean")
		}
		if b {
			return []byte{1}, nil
		}
		return []byte{0}, nil
	case "BYTES":
		switch v := elem.(type) {
		case string:
			return []byte(v), nil
		case []byte:
			return v, nil
		}
		return nil, mismatch("a string")
	}

	f, ok := elem.(float64)
	if !ok {
		return nil, mismatch("a number")
	}
	// integer checks that f is a whole number in [lo, end); a value out of
	// range used to wrap silently (UINT8 300 became 44). The upper bound is
	// exclusive because it must be exact in float64: math.MaxInt64 is not,
	// it rounds to 2^63, which is out of range.
	integer := func(lo, end float64) error {
		if f != math.Trunc(f) || math.IsInf(f, 0) {
			return fmt.Errorf("tensor: %v is not an integer, as data type %s requires", f, dataType)
		}
		if f < lo || f >= end {
			return fmt.Errorf("tensor: %v is out of range for data type %s", f, dataType)
		}
		return nil
	}
	switch strings.ToUpper(dataType) {
	case "UINT8":
		if err := integer(0, 1<<8); err != nil {
			return nil, err
		}
		return []byte{byte(f)}, nil
	case "INT8":
		if err := integer(math.MinInt8, 1<<7); err != nil {
			return nil, err
		}
		return []byte{byte(int8(f))}, nil
	case "UINT16":
		if err := integer(0, 1<<16); err != nil {
			return nil, err
		}
		return binary.LittleEndian.AppendUint16(nil, uint16(f)), nil
	case "INT16":
		if err := integer(math.MinInt16, 1<<15); err != nil {
			return nil, err
		}
		return binary.LittleEndian.AppendUint16(nil, uint16(int16(f))), nil
	case "UINT32":
		if err := integer(0, 1<<32); err != nil {
			return nil, err
		}
		return binary.LittleEndian.AppendUint32(nil, uint32(f)), nil
	case "INT32":
		if err := integer(math.MinInt32, 1<<31); err != nil {
			return nil, err
		}
		return binary.LittleEndian.AppendUint32(nil, uint32(int32(f))), nil
	case "UINT64":
		// float64 holds integers exactly up to 2^53; larger JSON numbers
		// have already lost precision when they were decoded.
		if err := integer(0, 0x1p64); err != nil {
			return nil, err
		}
		return binary.LittleEndian.AppendUint64(nil, uint64(f)), nil
	case "INT64":
		if err := integer(-0x1p63, 0x1p63); err != nil {
			return nil, err
		}
		return binary.LittleEndian.AppendUint64(nil, uint64(int64(f))), nil
	case "FP16":
		return binary.LittleEndian.AppendUint16(nil, float64ToFloat16(f)), nil
	case "FP32":
		return binary.LittleEndian.AppendUint32(nil, math.Float32bits(float32(f))), nil
	case "FP64":
		return binary.LittleEndian.AppendUint64(nil, math.Float64bits(f)), nil
	}
	return nil, fmt.Errorf("tensor: unsupported data type %q", dataType)
}

// float32ToFloat16 converts a float32 to IEEE 754 half precision (binary16);
// see float64ToFloat16 (a float32 is exactly representable as a float64).
func float32ToFloat16(f float32) uint16 {
	return float64ToFloat16(float64(f))
}

// float64ToFloat16 converts a float64 to IEEE 754 half precision (binary16),
// rounding to nearest even once. (Going through float32 first rounds twice,
// which is off by one unit in the last place when the first rounding lands
// exactly half-way between two half-precision values.) Values beyond the
// half-precision range become infinity; values below the smallest subnormal
// become (signed) zero.
func float64ToFloat16(f float64) uint16 {
	const mantBits = 52
	bits := math.Float64bits(f)
	sign := uint16((bits >> 48) & 0x8000)
	exp := int((bits>>mantBits)&0x7FF) - 1023 // unbiased exponent
	mant := bits & (1<<mantBits - 1)

	// roundShift drops the low shift bits of m, rounding to nearest even.
	roundShift := func(m uint64, shift uint) uint64 {
		if shift >= 64 {
			return 0
		}
		kept := m >> shift
		rem := m & (1<<shift - 1)
		halfway := uint64(1) << (shift - 1)
		if rem > halfway || (rem == halfway && kept&1 == 1) {
			kept++
		}
		return kept
	}

	switch {
	case exp == 1024: // Inf or NaN
		if mant != 0 {
			return sign | 0x7E00 // quiet NaN
		}
		return sign | 0x7C00
	case exp > 15: // overflow -> Inf
		return sign | 0x7C00
	case exp >= -14: // normalized half
		// A carry out of the mantissa correctly rolls into the exponent (and
		// into Inf at the top of the range).
		half := uint64(exp+15)<<10 + roundShift(mant, mantBits-10)
		return sign | uint16(half)
	case exp >= -25: // subnormal half (exp == -25 can still round up to the smallest subnormal)
		// The value is mant * 2^(exp-52) with the implicit leading 1
		// restored; in units of the smallest subnormal (2^-24) that is
		// mant >> (28 - exp).
		return sign | uint16(roundShift(mant|1<<mantBits, uint(mantBits-24-exp)))
	default: // underflow -> signed zero
		return sign
	}
}

// Float16Bits returns the IEEE 754 half-precision (binary16) encoding of f,
// rounded to nearest even.
func Float16Bits(f float32) uint16 {
	return float32ToFloat16(f)
}

// Float16FromBits returns the value of an IEEE 754 half-precision number.
func Float16FromBits(bits uint16) float32 {
	return float16ToFloat32(bits)
}
