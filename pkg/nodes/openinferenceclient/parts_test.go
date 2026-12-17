// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package openinferenceclient

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"math"
	"net/http"
	"sync"
	"testing"
	"time"

	pb "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/proto/inference/v2"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fp32(values ...float32) []byte {
	raw := make([]byte, 0, 4*len(values))
	for _, v := range values {
		raw = binary.LittleEndian.AppendUint32(raw, math.Float32bits(v))
	}
	return raw
}

func clientFor(t *testing.T, inputs []any, extra map[string]any) *OpenInferenceClient {
	t.Helper()
	spec := map[string]any{"address": "localhost:8001", "model_name": "m", "input_tensor_spec": inputs, "output_tensor_spec": []any{}}
	for k, v := range extra {
		spec[k] = v
	}
	conf, err := parseConfiguration(spec)
	require.NoError(t, err)
	return &OpenInferenceClient{conf: *conf}
}

// A named part that is a tensor with the name of an input of the model is
// sent as that input, in its raw form and with its own shape.
func TestCarriedTensors_NamedParts(t *testing.T) {
	oic := clientFor(t, []any{
		map[string]any{"name": "features", "datatype": "FP32", "shape": []any{-1, 3}},
		map[string]any{"name": "mask", "datatype": "UINT8", "shape": []any{1, -1, -1}},
	}, nil)
	features, err := payload.NewTensor("features", "FP32", []int64{2, 3}, fp32(1, 2, 3, 4, 5, 6))
	require.NoError(t, err)
	mask, err := payload.NewTensor("anything", "UINT8", []int64{2, 2}, []byte{0, 1, 1, 0})
	require.NoError(t, err)
	ev, err := streams.NewGenericEventBuilder(context.Background()).WithBody([]byte(`{"ignored": true}`)).
		AddPart("features", features).AddPart("mask", mask).AddPart("unrelated", payload.NewRaw([]byte("x"), "text/plain")).Build()
	require.NoError(t, err)

	request, err := oic.buildInferRequest(ev)
	require.NoError(t, err)
	require.Len(t, request.Inputs, 2)
	assert.Equal(t, []int64{2, 3}, request.Inputs[0].Shape)
	assert.Same(t, &features.Data()[0], &request.RawInputContents[0][0], "the data is sent as it is, not copied or converted")
	assert.Equal(t, "mask", request.Inputs[1].Name, "the input keeps the name the model knows")
	assert.Equal(t, []int64{1, 2, 2}, request.Inputs[1].Shape, "a batch dimension is added in front")
	assert.Equal(t, []byte{0, 1, 1, 0}, request.RawInputContents[1])
}

// A tensor that is the content of the event is the input of a model with one
// input.
func TestCarriedTensors_Content(t *testing.T) {
	oic := clientFor(t, []any{map[string]any{"name": "input__0", "datatype": "FP32", "shape": []any{1, 4}}}, nil)
	tensor, err := payload.NewTensor("", "FP32", []int64{2, 2}, fp32(1, 2, 3, 4))
	require.NoError(t, err)
	ev, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(tensor).Build()
	require.NoError(t, err)

	request, err := oic.buildInferRequest(ev)
	require.NoError(t, err)
	assert.Equal(t, []int64{1, 4}, request.Inputs[0].Shape, "a fully configured shape holding the same elements reshapes the tensor")
	assert.Equal(t, fp32(1, 2, 3, 4), request.RawInputContents[0])

	// With several inputs the content is used for the input of its name.
	oic = clientFor(t, []any{
		map[string]any{"name": "a", "datatype": "FP32", "shape": []any{-1}},
		map[string]any{"name": "b", "datatype": "FP32", "shape": []any{-1, -1}},
	}, map[string]any{"input_templates": []any{map[string]any{"name": "a", "template": `[9]`}}})
	named, _ := streams.NewGenericEventBuilder(context.Background()).WithMainPart(tensor.WithName("b")).Build()
	request, err = oic.buildInferRequest(named)
	require.NoError(t, err)
	assert.Equal(t, fp32(9), request.RawInputContents[0], "a template still feeds its own input")
	assert.Equal(t, []int64{2, 2}, request.Inputs[1].Shape)
}

func TestCarriedTensors_Mismatch(t *testing.T) {
	oic := clientFor(t, []any{map[string]any{"name": "x", "datatype": "FP32", "shape": []any{1, 3, 224, 224}}}, nil)
	wrongType, _ := payload.NewTensor("x", "UINT8", []int64{4}, []byte{1, 2, 3, 4})
	ev, _ := streams.NewGenericEventBuilder(context.Background()).AddPart("x", wrongType).Build()
	_, err := oic.buildInferRequest(ev)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is declared FP32, the tensor to send is UINT8")

	// A tensor that does not fit the configured shape is sent with its own.
	other, _ := payload.NewTensor("x", "FP32", []int64{2, 2}, fp32(1, 2, 3, 4))
	ev, _ = streams.NewGenericEventBuilder(context.Background()).AddPart("x", other).Build()
	request, err := oic.buildInferRequest(ev)
	require.NoError(t, err)
	assert.Equal(t, []int64{2, 2}, request.Inputs[0].Shape)
}

func TestTensorShape(t *testing.T) {
	tests := []struct {
		name               string
		configured, actual []int64
		want               []int64
		fits               bool
	}{
		{"equal", []int64{480, 640, 3}, []int64{480, 640, 3}, []int64{480, 640, 3}, true},
		{"wildcards", []int64{-1, -1, 3}, []int64{480, 640, 3}, []int64{480, 640, 3}, true},
		{"batch of one", []int64{1, -1, -1, 3}, []int64{480, 640, 3}, []int64{1, 480, 640, 3}, true},
		{"dynamic batch", []int64{-1, 480, 640, 3}, []int64{480, 640, 3}, []int64{1, 480, 640, 3}, true},
		{"reshape", []int64{1, 3, 2, 2}, []int64{12}, []int64{1, 3, 2, 2}, true},
		{"no reshape with a wildcard", []int64{-1, 4}, []int64{2, 2, 3}, []int64{2, 2, 3}, false},
		{"wrong channel count", []int64{-1, -1, 3}, []int64{480, 640, 1}, []int64{480, 640, 1}, false},
		{"larger batch", []int64{2, -1, -1, 3}, []int64{480, 640, 3}, []int64{480, 640, 3}, false},
		{"other size", []int64{1, 3, 224, 224}, []int64{480, 640, 3}, []int64{480, 640, 3}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, fits := tensorShape(tt.configured, tt.actual)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.fits, fits)
		})
	}
}

// An input expression can produce a tensor: the pixels of the image the
// event carries, or a part.
func TestInputExprs_Tensors(t *testing.T) {
	oic := clientFor(t, []any{
		map[string]any{"name": "image", "datatype": "UINT8", "shape": []any{1, -1, -1, 3}},
		map[string]any{"name": "scores", "datatype": "FP32", "shape": []any{-1}},
	}, map[string]any{"input_exprs": []any{
		map[string]any{"name": "image", "expr": `pixels(body)`},
		map[string]any{"name": "scores", "expr": `parts.previous`},
	}})
	frame, err := payload.NewI420Image(make([]byte, 6*4*3/2), 6, 4, 80)
	require.NoError(t, err)
	previous, _ := payload.NewTensor("out", "FP32", []int64{2}, fp32(0.5, 0.25))
	ev, _ := streams.NewGenericEventBuilder(context.Background()).WithMainPart(frame).AddPart("previous", previous).Build()

	request, err := oic.buildInferRequest(ev)
	require.NoError(t, err)
	assert.Equal(t, []int64{1, 4, 6, 3}, request.Inputs[0].Shape)
	assert.Len(t, request.RawInputContents[0], 4*6*3)
	assert.Equal(t, []int64{2}, request.Inputs[1].Shape)
	assert.Equal(t, fp32(0.5, 0.25), request.RawInputContents[1])
	assert.False(t, frame.IsEncoded())

	// An image is not a tensor by itself.
	oic = clientFor(t, []any{map[string]any{"name": "image", "datatype": "UINT8", "shape": []any{-1}}},
		map[string]any{"input_exprs": []any{map[string]any{"name": "image", "expr": `body`}}})
	_, err = oic.buildInferRequest(ev)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pixels(...) turns an image into a tensor")
	assert.Equal(t, http.StatusUnprocessableEntity, mappingErrorStatus(err))
}

// The output tensors of a response travel with the result as named parts,
// whichever way the server returned them.
func TestOutputTensorsAreParts(t *testing.T) {
	oic := clientFor(t, []any{map[string]any{"name": "x", "datatype": "FP32", "shape": []any{-1}}}, nil)
	response := &pb.ModelInferResponse{
		ModelName: "m",
		Outputs: []*pb.ModelInferResponse_InferOutputTensor{
			{Name: "probabilities", Datatype: "FP32", Shape: []int64{1, 3}},
			{Name: "labels", Datatype: "INT64", Shape: []int64{2}},
		},
		RawOutputContents: [][]byte{fp32(0.1, 0.7, 0.2), binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint64(nil, 4), 7)},
	}
	out, err := oic.processResponse(context.Background(), response, 200)
	require.NoError(t, err)
	parts := streams.NamedParts(out)
	require.Len(t, parts, 2)
	probabilities, ok := parts["probabilities"].(*payload.Tensor)
	require.True(t, ok)
	assert.Equal(t, []int64{1, 3}, probabilities.Shape())
	assert.Equal(t, fp32(0.1, 0.7, 0.2), probabilities.Data())
	labels, err := parts["labels"].Bytes()
	require.NoError(t, err)
	assert.JSONEq(t, `{"name": "labels", "datatype": "INT64", "shape": [2], "data": [4, 7]}`, string(labels))
	assert.Contains(t, string(out.GetBody()), `"outputs"`, "the body is still the response document")

	// Typed contents (as REST responses and some servers give them).
	typed := &pb.ModelInferResponse{
		ModelName: "m",
		Outputs: []*pb.ModelInferResponse_InferOutputTensor{
			{Name: "probabilities", Datatype: "FP32", Shape: []int64{3}, Contents: &pb.InferTensorContents{Fp32Contents: []float32{0.1, 0.7, 0.2}}},
			{Name: "count", Datatype: "INT16", Shape: []int64{2}, Contents: &pb.InferTensorContents{IntContents: []int32{-2, 300}}},
			{Name: "flags", Datatype: "BOOL", Shape: []int64{2}, Contents: &pb.InferTensorContents{BoolContents: []bool{true, false}}},
			{Name: "caption", Datatype: "BYTES", Shape: []int64{2}, Contents: &pb.InferTensorContents{BytesContents: [][]byte{[]byte("a dog"), []byte("")}}},
			{Name: "broken", Datatype: "FP32", Shape: []int64{5}, Contents: &pb.InferTensorContents{Fp32Contents: []float32{1}}},
		},
	}
	out, err = oic.processResponse(context.Background(), typed, 200)
	require.NoError(t, err)
	parts = streams.NamedParts(out)
	require.Len(t, parts, 4, "an output whose data does not fit its shape is left to the document")
	assert.Equal(t, fp32(0.1, 0.7, 0.2), parts["probabilities"].(*payload.Tensor).Data())
	count, _ := parts["count"].Bytes()
	assert.JSONEq(t, `{"name": "count", "datatype": "INT16", "shape": [2], "data": [-2, 300]}`, string(count))
	flags, _ := parts["flags"].Bytes()
	assert.JSONEq(t, `{"name": "flags", "datatype": "BOOL", "shape": [2], "data": [true, false]}`, string(flags))
	caption, _ := parts["caption"].Bytes()
	assert.JSONEq(t, `{"name": "caption", "datatype": "BYTES", "shape": [2], "data": ["a dog", ""]}`, string(caption))
}

// The output expression sees the output tensors as parts.
func TestOutputExpr_SeesTheOutputTensors(t *testing.T) {
	oic := clientFor(t, []any{map[string]any{"name": "x", "datatype": "FP32", "shape": []any{-1}}},
		map[string]any{"output_expr": `{"shape": parts.probabilities.shape, "raw": size(bytes(parts.probabilities)), "best": body.outputs[0].data[1]}`})
	response := &pb.ModelInferResponse{
		ModelName:         "m",
		Outputs:           []*pb.ModelInferResponse_InferOutputTensor{{Name: "probabilities", Datatype: "FP32", Shape: []int64{1, 3}}},
		RawOutputContents: [][]byte{fp32(0.125, 0.75, 0.125)},
	}
	out, err := oic.processResponse(context.Background(), response, 200)
	require.NoError(t, err)
	assert.JSONEq(t, `{"shape": [1, 3], "raw": 12, "best": 0.75}`, string(out.GetBody()))
	assert.Len(t, streams.NamedParts(out), 1, "the result carries the tensors too")
}

// A decoded video frame reaches the model as a tensor, and the tensors of
// the model reach the next one, without a JPEG or a JSON document being
// produced for it on the way.
func TestIntegration_FrameToTensorWithoutJPEG(t *testing.T) {
	const width, height = 64, 48
	var mu sync.Mutex
	var received []*pb.ModelInferRequest
	server := &mockInferenceServer{
		modelInferFunc: func(ctx context.Context, req *pb.ModelInferRequest) (*pb.ModelInferResponse, error) {
			mu.Lock()
			received = append(received, req)
			mu.Unlock()
			// The first model answers with a mask of the frame's size.
			return &pb.ModelInferResponse{
				ModelName:         req.ModelName,
				Outputs:           []*pb.ModelInferResponse_InferOutputTensor{{Name: "mask", Datatype: "UINT8", Shape: []int64{1, height, width}}},
				RawOutputContents: [][]byte{make([]byte, width*height)},
			}, nil
		},
	}
	srv, lis := setupMockServer(t, server)
	defer srv.Stop()

	segmenter, err := parseConfiguration(map[string]any{
		"address": "bufnet", "model_name": "segmenter",
		"input_tensor_spec":  []any{map[string]any{"name": "image", "datatype": "UINT8", "shape": []any{1, -1, -1, 3}}},
		"output_tensor_spec": []any{},
		"input_exprs":        []any{map[string]any{"name": "image", "expr": `pixels(body)`}},
	})
	require.NoError(t, err)
	refiner, err := parseConfiguration(map[string]any{
		"address": "bufnet", "model_name": "refiner",
		"input_tensor_spec":  []any{map[string]any{"name": "mask", "datatype": "UINT8", "shape": []any{1, -1, -1}}},
		"output_tensor_spec": []any{},
	})
	require.NoError(t, err)
	first := createMockClient(t, lis, *segmenter)
	defer first.Close()
	second := createMockClient(t, lis, *refiner)
	defer second.Close()

	// The frame, as the RTSP source emits it for an H.264 stream: decoded,
	// with a distinct colour so the pixels can be checked on the other side.
	decoded := image.NewYCbCr(image.Rect(0, 0, width, height), image.YCbCrSubsampleRatio420)
	yuv := make([]byte, len(decoded.Y)+2*len(decoded.Cb))
	for i := range decoded.Y {
		yuv[i] = 81 // red in YCbCr: Y 81, Cb 90, Cr 240
	}
	for i := range decoded.Cb {
		yuv[len(decoded.Y)+i] = 90
		yuv[len(decoded.Y)+len(decoded.Cb)+i] = 240
	}
	frame, err := payload.NewI420Image(yuv, width, height, 80)
	require.NoError(t, err)
	ev, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(frame).Build()
	require.NoError(t, err)

	run := func(client *OpenInferenceClient, in any) streams.Event {
		client.In() <- in
		select {
		case out := <-client.Out():
			return out.(streams.Event)
		case <-time.After(5 * time.Second):
			t.Fatal("timeout waiting for the node")
			return nil
		}
	}
	segmented := run(first, streams.Admit(ev))
	require.Equal(t, 200, segmented.GetStatus(), string(segmented.GetBody()))
	refined := run(second, segmented)
	require.Equal(t, 200, refined.GetStatus(), string(refined.GetBody()))

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, received, 2)
	image := received[0]
	assert.Equal(t, "segmenter", image.ModelName)
	assert.Equal(t, "UINT8", image.Inputs[0].Datatype)
	assert.Equal(t, []int64{1, height, width, 3}, image.Inputs[0].Shape)
	require.Len(t, image.RawInputContents[0], width*height*3)
	red, green, blue := image.RawInputContents[0][0], image.RawInputContents[0][1], image.RawInputContents[0][2]
	assert.Greater(t, int(red), 200, "the model receives the pixels of the frame")
	assert.Less(t, int(green), 40)
	assert.Less(t, int(blue), 40)

	mask := received[1]
	assert.Equal(t, "refiner", mask.ModelName)
	assert.Equal(t, "mask", mask.Inputs[0].Name)
	assert.Equal(t, []int64{1, height, width}, mask.Inputs[0].Shape, "the output of one model is the input of the next, by name")
	assert.Len(t, mask.RawInputContents[0], width*height)

	assert.False(t, frame.IsEncoded(), "the frame was never encoded as a JPEG")
}

// BenchmarkFrameToRequest measures what it costs to turn a 1080p video frame
// into the request for a model: as a JPEG in a UINT8 tensor, which is what a
// graph did when the source encoded every frame (the model then decodes it
// again), and as a tensor of its pixels.
func BenchmarkFrameToRequest(b *testing.B) {
	const width, height = 1920, 1080
	yuv := make([]byte, width*height*3/2)
	for i := range yuv {
		yuv[i] = byte(i * 31)
	}
	build := func(b *testing.B, extra map[string]any, shape []any) *OpenInferenceClient {
		spec := map[string]any{"address": "localhost:8001", "model_name": "m", "output_tensor_spec": []any{},
			"input_tensor_spec": []any{map[string]any{"name": "image", "datatype": "UINT8", "shape": shape}}}
		for k, v := range extra {
			spec[k] = v
		}
		conf, err := parseConfiguration(spec)
		if err != nil {
			b.Fatal(err)
		}
		return &OpenInferenceClient{conf: *conf}
	}
	run := func(b *testing.B, oic *OpenInferenceClient) {
		b.ReportAllocs()
		for b.Loop() {
			// What the source does for every frame, then the node.
			frame, err := payload.NewI420Image(yuv, width, height, 80)
			if err != nil {
				b.Fatal(err)
			}
			ev, _ := streams.NewGenericEventBuilder(context.Background()).WithMainPart(frame).Build()
			request, err := oic.buildInferRequest(ev)
			if err != nil || len(request.RawInputContents[0]) == 0 {
				b.Fatal(err)
			}
		}
	}
	b.Run("jpeg", func(b *testing.B) { run(b, build(b, nil, []any{-1})) })
	b.Run("pixels", func(b *testing.B) {
		run(b, build(b, map[string]any{"input_exprs": []any{map[string]any{"name": "image", "expr": `pixels(body)`}}}, []any{1, -1, -1, 3}))
	})
}

// With the REST protocol a carried tensor is sent as the typed values of the
// request, with the same name, data type and shape.
func TestCarriedTensors_REST(t *testing.T) {
	oic := clientFor(t, []any{map[string]any{"name": "features", "datatype": "FP32", "shape": []any{-1, 2}}},
		map[string]any{"protocol": "rest"})
	features, err := payload.NewTensor("features", "FP32", []int64{2, 2}, fp32(1, 2.5, -3, 4))
	require.NoError(t, err)
	ev, _ := streams.NewGenericEventBuilder(context.Background()).AddPart("features", features).Build()

	request, err := oic.buildInferRequest(ev)
	require.NoError(t, err)
	rest := buildRESTRequestFromProto(request)
	require.Len(t, rest.Inputs, 1)
	assert.Equal(t, "features", rest.Inputs[0].Name)
	assert.Equal(t, "FP32", rest.Inputs[0].Datatype)
	assert.Equal(t, []int64{2, 2}, rest.Inputs[0].Shape)
	encoded, err := json.Marshal(rest.Inputs[0].Data)
	require.NoError(t, err)
	assert.JSONEq(t, `[1, 2.5, -3, 4]`, string(encoded))
}
