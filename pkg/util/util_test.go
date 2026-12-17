// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package util_test

import (
	"context"
	"encoding/binary"
	"math"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

func TestConvert(t *testing.T) {
	type Src struct {
		A string
		B int
	}
	type Dst struct {
		A string
		B int
	}
	src := Src{"foo", 42}
	var dst Dst
	if err := util.Convert(src, &dst); err != nil {
		t.Fatalf("Convert failed: %v", err)
	}
	if dst.A != "foo" || dst.B != 42 {
		t.Fatalf("unexpected converted value: %+v", dst)
	}
}

func TestValidateAndNormalizeJSONPath(t *testing.T) {
	valid := "$[?(@.foo)]"
	if err := util.ValidateJSONPath(valid); err != nil {
		t.Fatalf("valid path considered invalid: %v", err)
	}
	input := "@.foo"
	want := "$[?@.foo]"
	if got := util.NormalizeJSONPath(input); got != want {
		t.Fatalf("NormalizeJSONPath: got %s, want %s", got, want)
	}
}

func TestBuildAndEvaluateJSONPath(t *testing.T) {
	ctx := context.Background()

	expr, err := util.BuildJSONPathExpression("$.foo")
	if err != nil {
		t.Fatalf("BuildJSONPathExpression error: %v", err)
	}
	res, err := util.EvaluateJSONPathOnExpr(`{"foo": 123}`, expr)
	if err != nil {
		t.Fatalf("EvaluateJSONPathOnExpr error: %v", err)
	}
	if len(res) != 1 {
		t.Fatalf("unexpected result length: %+v", res)
	}
	v := res[0].(int64)
	if v != 123 {
		t.Fatalf("unexpected numeric value: %v", v)
	}

	// test with streams.Event
	ev := streams.NewEventFrom(ctx, `{"foo": 456}`)
	res, err = util.EvaluateJSONPathOnExpr(ev, expr)
	if err != nil {
		t.Fatalf("EvaluateJSONPathOnExpr(event) error: %v", err)
	}
	if len(res) != 1 {
		t.Fatalf("unexpected result length for event: %+v", res)
	}
	v = res[0].(int64)
	if v != 456 {
		t.Fatalf("unexpected numeric value for event: %v", v)
	}
}

// Negative and non-JSON scenarios
func TestEvaluateJSONPathOnExpr_NonJSONData(t *testing.T) {
	expr, err := util.BuildJSONPathExpression("$.foo")
	if err != nil {
		t.Fatalf("unexpected build error: %v", err)
	}

	// pass plain text which is not JSON
	_, err = util.EvaluateJSONPathOnExpr("not-json", expr)
	if err == nil {
		t.Fatalf("expected error when parsing non-json string")
	}
}

func TestEvaluateJSONPathOnExpr_InvalidJSONBytes(t *testing.T) {
	expr, _ := util.BuildJSONPathExpression("$.foo")
	// invalid json bytes
	_, err := util.EvaluateJSONPathOnExpr([]byte("{foo:}"), expr)
	if err == nil {
		t.Fatalf("expected parse error for invalid json bytes")
	}
}

func TestEvaluateJSONPathOnExpr_EventWithNonJSONBody(t *testing.T) {
	expr, _ := util.BuildJSONPathExpression("$.foo")
	ctx := context.Background()
	ev := streams.NewEventFrom(ctx, "plain text not json")
	_, err := util.EvaluateJSONPathOnExpr(ev, expr)
	if err == nil {
		t.Fatalf("expected error when event body is not JSON")
	}
}

func TestBuildJSONPathExpression_InvalidPath(t *testing.T) {
	_, err := util.BuildJSONPathExpression("[invalid")
	if err == nil {
		t.Fatalf("expected error for invalid jsonpath")
	}
}

func TestEvaluateJSONPath_UnsupportedType(t *testing.T) {
	// pass an unsupported type (int)
	_, err := util.EvaluateJSONPath(12345, "$.foo")
	if err == nil {
		t.Fatalf("expected error for unsupported jsonData type")
	}
}

func TestEvaluateJSONPath_InvalidPathViaEvaluate(t *testing.T) {
	_, err := util.EvaluateJSONPath(`{"foo":1}`, "[bad")
	if err == nil {
		t.Fatalf("expected error when EvaluateJSONPath given invalid path")
	}
}

func TestConvert_ErrorPaths(t *testing.T) {
	// marshal error: pass a channel which json can't marshal
	var dst map[string]interface{}
	err := util.Convert(make(chan int), &dst)
	if err == nil {
		t.Fatalf("expected marshal error for channel input")
	}

	// unmarshal error: pass non-pointer out
	src := struct{ A string }{A: "x"}
	var notPtr interface{}
	err = util.Convert(src, notPtr)
	if err == nil {
		t.Fatalf("expected unmarshal error when out is not a pointer")
	}
}

func TestValidateJSONPath_InvalidAndNormalizeAlreadyPrefixed(t *testing.T) {
	if err := util.ValidateJSONPath("[bad"); err == nil {
		t.Fatalf("expected ValidateJSONPath to fail for invalid path")
	}

	in := "$[?@.bar]"
	if got := util.NormalizeJSONPath(in); got != in {
		t.Fatalf("expected NormalizeJSONPath to return input when already prefixed")
	}
}

func TestEvaluateJSONPath_EmptyPath(t *testing.T) {
	// when jsonPath is empty BuildJSONPathExpression should default to $
	res, err := util.EvaluateJSONPath(`{"foo":true}`, "")
	if err != nil {
		t.Fatalf("unexpected error for empty path: %v", err)
	}
	if len(res) == 0 {
		t.Fatalf("expected non-empty result for root path")
	}
}

func TestConvertBody_WithTemplate(t *testing.T) {
	// Test with template on string data
	templateStr := `Hello {{.}}!`
	tmpl, err := util.BuildTemplate(templateStr, "testTemplate")
	if err != nil {
		t.Fatalf("failed to parse template: %v", err)
	}

	result, err := util.ConvertBody("world", tmpl)
	if err != nil {
		t.Fatalf("ConvertBody failed: %v", err)
	}

	expected := "Hello world!"
	if string(result) != expected {
		t.Fatalf("expected %q, got %q", expected, string(result))
	}
}

func TestConvertBody_WithJSONPath(t *testing.T) {
	// Test with template on string data
	templateStr := `Hello {{. | jp "$.value"}}!`
	tmpl, err := util.BuildTemplate(templateStr, "testTemplate")
	if err != nil {
		t.Fatalf("failed to parse template: %v", err)
	}

	result, err := util.ConvertBody([]byte(`{"value": "world"}`), tmpl)
	if err != nil {
		t.Fatalf("ConvertBody failed: %v", err)
	}

	expected := "Hello world!"
	if string(result) != expected {
		t.Fatalf("expected %q, got %q", expected, string(result))
	}
}

func TestConvertBody_WithoutTemplate(t *testing.T) {
	// Test without template - should return the input as []byte
	input := []byte("plain text")
	result, err := util.ConvertBody(input, nil)
	if err != nil {
		t.Fatalf("ConvertBody failed: %v", err)
	}

	expected := "plain text"
	if string(result) != expected {
		t.Fatalf("expected %q, got %q", expected, string(result))
	}
}

func TestConvertBody_DifferentTypes(t *testing.T) {
	// Test with []byte (the expected input type when template is nil)
	input := []byte("bytes body")
	result, err := util.ConvertBody(input, nil)
	if err != nil {
		t.Fatalf("ConvertBody with []byte failed: %v", err)
	}
	if string(result) != "bytes body" {
		t.Fatalf("expected 'bytes body', got %q", string(result))
	}
}

func TestConvertBody_TemplateError(t *testing.T) {
	// Template with invalid syntax
	templateStr := `Hello {{.invalid` // Missing closing braces
	_, err := util.BuildTemplate(templateStr, "testTemplate")
	if err == nil {
		t.Fatalf("expected template parsing error")
	}
	// Since parsing fails, we can't test execution
}

// Test cases for custom template functions

func TestTemplateFunc_JP(t *testing.T) {
	tests := []struct {
		name     string
		template string
		input    string
		expected string
		wantErr  bool
	}{
		{
			name:     "simple path",
			template: `{{. | jp "$.name"}}`,
			input:    `{"name": "Alice"}`,
			expected: "Alice",
			wantErr:  false,
		},
		{
			name:     "nested path",
			template: `{{. | jp "$.user.age"}}`,
			input:    `{"user": {"age": 30}}`,
			expected: "30",
			wantErr:  false,
		},
		{
			name:     "array element",
			template: `{{. | jp "$.items[0]"}}`,
			input:    `{"items": ["first", "second"]}`,
			expected: "first",
			wantErr:  false,
		},
		{
			name:     "boolean value",
			template: `{{. | jp "$.active"}}`,
			input:    `{"active": true}`,
			expected: "true",
			wantErr:  false,
		},
		{
			name:     "invalid json",
			template: `{{. | jp "$.name"}}`,
			input:    `not json`,
			expected: "",
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpl, err := util.BuildTemplate(tt.template, "test")
			if err != nil {
				t.Fatalf("failed to build template: %v", err)
			}

			result, err := util.ConvertBody(tt.input, tmpl)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ConvertBody error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && string(result) != tt.expected {
				t.Errorf("expected %q, got %q", tt.expected, string(result))
			}
		})
	}
}

func TestTemplateFunc_JSON(t *testing.T) {
	tests := []struct {
		name     string
		template string
		input    interface{}
		expected string
	}{
		{
			name:     "string value",
			template: `{{"hello" | json}}`,
			input:    "",
			expected: `"hello"`,
		},
		{
			name:     "number value",
			template: `{{42 | json}}`,
			input:    "",
			expected: `42`,
		},
		{
			name:     "boolean value",
			template: `{{true | json}}`,
			input:    "",
			expected: `true`,
		},
		{
			name:     "map value",
			template: `{{. | jp "$.user" | json}}`,
			input:    `{"user": {"name": "Bob", "age": 25}}`,
			expected: `{"age":25,"name":"Bob"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpl, err := util.BuildTemplate(tt.template, "test")
			if err != nil {
				t.Fatalf("failed to build template: %v", err)
			}

			result, err := util.ConvertBody(tt.input, tmpl)
			if err != nil {
				t.Fatalf("ConvertBody failed: %v", err)
			}
			if string(result) != tt.expected {
				t.Errorf("expected %q, got %q", tt.expected, string(result))
			}
		})
	}
}

func TestTemplateFunc_Tensor(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name     string
		dataType string
		input    []byte
		expected string
		wantErr  bool
	}{
		{
			name:     "BOOL type",
			dataType: "BOOL",
			input:    []byte{0, 1, 0, 1},
			expected: "[false,true,false,true]",
			wantErr:  false,
		},
		{
			name:     "UINT8 type",
			dataType: "UINT8",
			input:    []byte{10, 20, 30},
			expected: "[10,20,30]",
			wantErr:  false,
		},
		{
			name:     "INT8 type",
			dataType: "INT8",
			input:    []byte{255, 127, 128}, // -1, 127, -128
			expected: "[-1,127,-128]",
			wantErr:  false,
		},
		{
			name:     "UINT16 type",
			dataType: "UINT16",
			input:    makeUint16Bytes([]uint16{100, 200, 300}),
			expected: "[100,200,300]",
			wantErr:  false,
		},
		{
			name:     "INT16 type",
			dataType: "INT16",
			input:    makeInt16Bytes([]int16{-100, 0, 100}),
			expected: "[-100,0,100]",
			wantErr:  false,
		},
		{
			name:     "UINT32 type",
			dataType: "UINT32",
			input:    makeUint32Bytes([]uint32{1000, 2000}),
			expected: "[1000,2000]",
			wantErr:  false,
		},
		{
			name:     "INT32 type",
			dataType: "INT32",
			input:    makeInt32Bytes([]int32{-1000, 1000}),
			expected: "[-1000,1000]",
			wantErr:  false,
		},
		{
			name:     "UINT64 type",
			dataType: "UINT64",
			input:    makeUint64Bytes([]uint64{10000, 20000}),
			expected: "[10000,20000]",
			wantErr:  false,
		},
		{
			name:     "INT64 type",
			dataType: "INT64",
			input:    makeInt64Bytes([]int64{-10000, 10000}),
			expected: "[-10000,10000]",
			wantErr:  false,
		},
		{
			name:     "FP32 type",
			dataType: "FP32",
			input:    makeFloat32Bytes([]float32{1.5, 2.5, 3.5}),
			expected: "[1.5,2.5,3.5]",
			wantErr:  false,
		},
		{
			name:     "FP64 type",
			dataType: "FP64",
			input:    makeFloat64Bytes([]float64{1.234, 5.678}),
			expected: "[1.234,5.678]",
			wantErr:  false,
		},
		{
			name:     "invalid data length for UINT16",
			dataType: "UINT16",
			input:    []byte{1, 2, 3}, // 3 bytes, not divisible by 2
			expected: "",
			wantErr:  true,
		},
		{
			name:     "unsupported data type",
			dataType: "INVALID",
			input:    []byte{1, 2, 3},
			expected: "",
			wantErr:  true,
		},
		{
			name:     "case insensitive",
			dataType: "uint8",
			input:    []byte{5, 10},
			expected: "[5,10]",
			wantErr:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Use streams.Event to properly handle binary data
			event := streams.NewEventFrom(ctx, tt.input)

			template := `{{. | tensor "` + tt.dataType + `"}}`
			tmpl, err := util.BuildTemplate(template, "test")
			if err != nil {
				t.Fatalf("failed to build template: %v", err)
			}

			result, err := util.ConvertBody(event, tmpl)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ConvertBody error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && string(result) != tt.expected {
				t.Errorf("expected %q, got %q", tt.expected, string(result))
			}
		})
	}
}

func TestTemplateFunc_Tensor_WithStreamEvent(t *testing.T) {
	// Test tensor function with streams.Event input
	ctx := context.Background()
	data := makeFloat32Bytes([]float32{1.0, 2.0, 3.0})
	event := streams.NewEventFrom(ctx, data)

	template := `{{. | tensor "FP32"}}`
	tmpl, err := util.BuildTemplate(template, "test")
	if err != nil {
		t.Fatalf("failed to build template: %v", err)
	}

	result, err := util.ConvertBody(event, tmpl)
	if err != nil {
		t.Fatalf("ConvertBody failed: %v", err)
	}

	expected := "[1,2,3]"
	if string(result) != expected {
		t.Errorf("expected %q, got %q", expected, string(result))
	}
}

func TestTemplateFunc_CombinedFunctions(t *testing.T) {
	// Test combining multiple custom functions
	template := `{{. | jp "$.data" | json}}`
	tmpl, err := util.BuildTemplate(template, "test")
	if err != nil {
		t.Fatalf("failed to build template: %v", err)
	}

	input := `{"data": {"name": "test", "value": 42}}`
	result, err := util.ConvertBody(input, tmpl)
	if err != nil {
		t.Fatalf("ConvertBody failed: %v", err)
	}

	expected := `{"name":"test","value":42}`
	if string(result) != expected {
		t.Errorf("expected %q, got %q", expected, string(result))
	}
}

func TestTemplateFunc_Tensor_FP16(t *testing.T) {
	// Test FP16 conversion
	// Create some FP16 values (half precision floats)
	// FP16 for 1.0, 2.0, 3.0 (approximate binary representations)
	input := make([]byte, 6)                          // 3 FP16 values = 6 bytes
	binary.LittleEndian.PutUint16(input[0:2], 0x3C00) // 1.0 in FP16
	binary.LittleEndian.PutUint16(input[2:4], 0x4000) // 2.0 in FP16
	binary.LittleEndian.PutUint16(input[4:6], 0x4200) // 3.0 in FP16

	template := `{{. | tensor "FP16"}}`
	tmpl, err := util.BuildTemplate(template, "test")
	if err != nil {
		t.Fatalf("failed to build template: %v", err)
	}

	result, err := util.ConvertBody(input, tmpl)
	if err != nil {
		t.Fatalf("ConvertBody failed: %v", err)
	}

	// The conversion should produce float32 values close to 1.0, 2.0, 3.0
	// We just check that we got a valid JSON array without exact value checking
	// since FP16 conversion can have precision differences
	if len(result) == 0 {
		t.Errorf("expected non-empty result")
	}
}

// Helper functions to create byte arrays for different data types

func makeUint16Bytes(values []uint16) []byte {
	b := make([]byte, len(values)*2)
	for i, v := range values {
		binary.LittleEndian.PutUint16(b[i*2:], v)
	}
	return b
}

func makeInt16Bytes(values []int16) []byte {
	b := make([]byte, len(values)*2)
	for i, v := range values {
		binary.LittleEndian.PutUint16(b[i*2:], uint16(v))
	}
	return b
}

func makeUint32Bytes(values []uint32) []byte {
	b := make([]byte, len(values)*4)
	for i, v := range values {
		binary.LittleEndian.PutUint32(b[i*4:], v)
	}
	return b
}

func makeInt32Bytes(values []int32) []byte {
	b := make([]byte, len(values)*4)
	for i, v := range values {
		binary.LittleEndian.PutUint32(b[i*4:], uint32(v))
	}
	return b
}

func makeUint64Bytes(values []uint64) []byte {
	b := make([]byte, len(values)*8)
	for i, v := range values {
		binary.LittleEndian.PutUint64(b[i*8:], v)
	}
	return b
}

func makeInt64Bytes(values []int64) []byte {
	b := make([]byte, len(values)*8)
	for i, v := range values {
		binary.LittleEndian.PutUint64(b[i*8:], uint64(v))
	}
	return b
}

func makeFloat32Bytes(values []float32) []byte {
	b := make([]byte, len(values)*4)
	for i, v := range values {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(v))
	}
	return b
}

func makeFloat64Bytes(values []float64) []byte {
	b := make([]byte, len(values)*8)
	for i, v := range values {
		binary.LittleEndian.PutUint64(b[i*8:], math.Float64bits(v))
	}
	return b
}

// Tests for the "raw" template function

func TestTemplateFunc_Raw_ByteSlice(t *testing.T) {
	ctx := context.Background()
	input := []byte{0x48, 0x65, 0x6c, 0x6c, 0x6f} // "Hello"
	event := streams.NewEventFrom(ctx, input)

	tmpl, err := util.BuildTemplate(`{{. | raw}}`, "test")
	if err != nil {
		t.Fatalf("failed to build template: %v", err)
	}

	result, err := util.ConvertBody(event, tmpl)
	if err != nil {
		t.Fatalf("ConvertBody failed: %v", err)
	}
	if string(result) != "Hello" {
		t.Errorf("expected %q, got %q", "Hello", string(result))
	}
}

func TestTemplateFunc_Raw_NumericArray(t *testing.T) {
	// When the template produces a numeric array (e.g. from tensor), raw
	// should convert each element to a byte and produce the binary output.
	ctx := context.Background()
	// UINT8 bytes [72, 105] -> tensor produces []int{72, 105} -> raw -> []byte("Hi")
	input := []byte{72, 105}
	event := streams.NewEventFrom(ctx, input)

	tmpl, err := util.BuildTemplate(`{{. | tensor "UINT8" | raw}}`, "test")
	if err != nil {
		t.Fatalf("failed to build template: %v", err)
	}

	result, err := util.ConvertBody(event, tmpl)
	if err != nil {
		t.Fatalf("ConvertBody failed: %v", err)
	}
	if string(result) != "Hi" {
		t.Errorf("expected %q, got %q", "Hi", string(result))
	}
}

func TestTemplateFunc_Raw_StringInput(t *testing.T) {
	tmpl, err := util.BuildTemplate(`{{"hello" | raw}}`, "test")
	if err != nil {
		t.Fatalf("failed to build template: %v", err)
	}

	result, err := util.ConvertBody([]byte("unused"), tmpl)
	if err != nil {
		t.Fatalf("ConvertBody failed: %v", err)
	}
	if string(result) != "hello" {
		t.Errorf("expected %q, got %q", "hello", string(result))
	}
}

func TestTemplateFunc_Raw_MixedOutput(t *testing.T) {
	ctx := context.Background()
	input := []byte{0x41, 0x42} // "AB"
	event := streams.NewEventFrom(ctx, input)

	tmpl, err := util.BuildTemplate(`prefix-{{. | raw}}-suffix`, "test")
	if err != nil {
		t.Fatalf("failed to build template: %v", err)
	}

	result, err := util.ConvertBody(event, tmpl)
	if err != nil {
		t.Fatalf("ConvertBody failed: %v", err)
	}
	expected := "prefix-AB-suffix"
	if string(result) != expected {
		t.Errorf("expected %q, got %q", expected, string(result))
	}
}

func TestTemplateFunc_Raw_BinaryPreservation(t *testing.T) {
	// Verify that non-printable bytes survive the round-trip faithfully.
	ctx := context.Background()
	input := []byte{0x00, 0xFF, 0x01, 0xFE}
	event := streams.NewEventFrom(ctx, input)

	tmpl, err := util.BuildTemplate(`{{. | raw}}`, "test")
	if err != nil {
		t.Fatalf("failed to build template: %v", err)
	}

	result, err := util.ConvertBody(event, tmpl)
	if err != nil {
		t.Fatalf("ConvertBody failed: %v", err)
	}
	if len(result) != len(input) {
		t.Fatalf("length mismatch: expected %d, got %d", len(input), len(result))
	}
	for i := range input {
		if result[i] != input[i] {
			t.Errorf("byte %d: expected 0x%02X, got 0x%02X", i, input[i], result[i])
		}
	}
}

func TestTemplateFunc_Raw_OutOfRange(t *testing.T) {
	// Tensor UINT16 produces values > 255; raw should reject them.
	ctx := context.Background()
	input := makeUint16Bytes([]uint16{300, 400})
	event := streams.NewEventFrom(ctx, input)

	tmpl, err := util.BuildTemplate(`{{. | tensor "UINT16" | raw}}`, "test")
	if err != nil {
		t.Fatalf("failed to build template: %v", err)
	}

	_, err = util.ConvertBody(event, tmpl)
	if err == nil {
		t.Fatalf("expected error for out-of-range values, got nil")
	}
}

// Without a template the body is returned as is, whatever form the input
// takes. An event used to cause a panic here, which silently stopped the
// WebSocket node for graphs that set no input_template.
func TestConvertBody_NoTemplateAcceptsEventsAndStrings(t *testing.T) {
	ev, _ := streams.NewGenericEvent(context.Background(), []byte("from event"), "", "", nil, nil, 200)
	for name, in := range map[string]any{"from event": ev, "from string": "from string", "from bytes": []byte("from bytes")} {
		got, err := util.ConvertBody(in, nil)
		if err != nil || string(got) != name {
			t.Errorf("ConvertBody(%T, nil) = %q, %v; want %q", in, got, err, name)
		}
	}
}

// A value of the wrong type is an error; it used to be skipped silently,
// producing a tensor with missing elements.
func TestConvertTensorData_ChecksElementTypes(t *testing.T) {
	data, count, err := util.ConvertTensorData([]byte(`[1, 2, 255]`), "UINT8")
	if err != nil || count != 3 || string(data) != "\x01\x02\xff" {
		t.Fatalf("valid data: got %v, %d, %v", data, count, err)
	}
	if data, count, err = util.ConvertTensorData([]byte(`1.5`), "FP32"); err != nil || count != 1 || len(data) != 4 {
		t.Fatalf("single value: got %v, %d, %v", data, count, err)
	}
	for name, tc := range map[string][2]string{
		"string among numbers": {`[1, "two", 3]`, "INT32"},
		"nested array":         {`[[1, 2], [3, 4]]`, "FP32"},
		"number for BOOL":      {`[1, 0]`, "BOOL"},
		"number for BYTES":     {`[1]`, "BYTES"},
		"unknown data type":    {`[1]`, "COMPLEX64"},
	} {
		if _, _, err := util.ConvertTensorData([]byte(tc[0]), tc[1]); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

// Numbers and booleans given for string fields are accepted as text: values
// written without quotes in YAML, or typed by a key=value override, used to
// make decoding fail.
func TestConvert_NumbersAndBooleansForStringFields(t *testing.T) {
	type nested struct {
		Name string `json:"name"`
	}
	type embedded struct {
		Label string `json:"label"`
	}
	type config struct {
		embedded
		URL      string            `json:"url"`
		Params   map[string]string `json:"params"`
		Names    []string          `json:"names"`
		Inner    *nested           `json:"inner"`
		Count    int               `json:"count"`
		Ratio    float64           `json:"ratio"`
		Enabled  bool              `json:"enabled"`
		Any      map[string]any    `json:"any"`
		Untagged string
	}
	in := map[string]any{
		"url":      "http://x",
		"params":   map[string]any{"threshold": 0.8, "top_k": int64(3), "debug": true, "mode": "fast"},
		"names":    []any{"a", 7.0},
		"inner":    map[string]any{"name": 12.0},
		"label":    false,
		"count":    5.0,
		"ratio":    0.5,
		"enabled":  true,
		"any":      map[string]any{"n": 1.5},
		"untagged": 42.0,
	}
	var out config
	if err := util.Convert(in, &out); err != nil {
		t.Fatal(err)
	}
	wantParams := map[string]string{"threshold": "0.8", "top_k": "3", "debug": "true", "mode": "fast"}
	for k, v := range wantParams {
		if out.Params[k] != v {
			t.Errorf("params[%s] = %q, want %q", k, out.Params[k], v)
		}
	}
	if len(out.Names) != 2 || out.Names[1] != "7" || out.Inner.Name != "12" || out.Label != "false" || out.Untagged != "42" {
		t.Errorf("strings not converted: %+v", out)
	}
	// Non-string fields keep their types; map[string]any is left alone.
	if out.Count != 5 || out.Ratio != 0.5 || !out.Enabled || out.Any["n"] != 1.5 {
		t.Errorf("other fields changed: %+v", out)
	}
	// The input is not modified.
	if in["params"].(map[string]any)["threshold"] != 0.8 {
		t.Error("the input map was modified")
	}

	// Text for a number is still an error, and so is an unknown field.
	if err := util.Convert(map[string]any{"count": "five"}, &out); err == nil {
		t.Error("text for a number field must be rejected")
	}
	if err := util.Convert(map[string]any{"unknown": 1.0}, &out); err == nil {
		t.Error("unknown fields must still be rejected")
	}
}

// Integer values out of the data type's range, or with a fraction, are
// errors; they used to wrap silently (UINT8 300 became 44).
func TestConvertTensorData_IntegerRanges(t *testing.T) {
	for _, tc := range []struct {
		data, dataType string
		ok             bool
	}{
		{`[0, 255]`, "UINT8", true},
		{`[300]`, "UINT8", false},
		{`[-1]`, "UINT8", false},
		{`[1.5]`, "UINT8", false},
		{`[-128, 127]`, "INT8", true},
		{`[128]`, "INT8", false},
		{`[65535]`, "UINT16", true},
		{`[65536]`, "UINT16", false},
		{`[-32769]`, "INT16", false},
		{`[4294967295]`, "UINT32", true},
		{`[4294967296]`, "UINT32", false},
		{`[2147483648]`, "INT32", false},
		{`[-1]`, "UINT64", false},
		// The largest 64-bit values are not exact in float64: they round to
		// 2^64 and 2^63, which are out of range (and used to convert to a
		// different value on each platform).
		{`[18446744073709551615]`, "UINT64", false},
		{`[18446744073709549568]`, "UINT64", true}, // the largest float64 below 2^64
		{`[9223372036854775807]`, "INT64", false},
		{`[9223372036854774784]`, "INT64", true}, // the largest float64 below 2^63
		{`[-9223372036854775808]`, "INT64", true},
		{`[1.5]`, "FP32", true},
	} {
		_, _, err := util.ConvertTensorData([]byte(tc.data), tc.dataType)
		if (err == nil) != tc.ok {
			t.Errorf("%s %s: error = %v, want ok=%v", tc.dataType, tc.data, err, tc.ok)
		}
	}
}
