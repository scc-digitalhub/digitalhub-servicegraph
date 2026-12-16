// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package openinferenceclient

import (
	"context"
	"encoding/binary"
	"math"
	"net/http"
	"testing"

	pb "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/proto/inference/v2"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func exprSpec(extra map[string]any) map[string]any {
	spec := map[string]any{
		"address":    "localhost:8001",
		"model_name": "m",
		"input_tensor_spec": []any{
			map[string]any{"name": "scores", "datatype": "FP32", "shape": []any{1, -1}},
			map[string]any{"name": "image", "datatype": "UINT8", "shape": []any{-1}},
			map[string]any{"name": "top_k", "datatype": "INT32", "shape": []any{1}},
		},
		"output_tensor_spec": []any{},
	}
	for k, v := range extra {
		spec[k] = v
	}
	return spec
}

func floats(raw []byte) []float32 {
	out := make([]float32, len(raw)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[4*i:]))
	}
	return out
}

func TestInputExprs(t *testing.T) {
	conf, err := parseConfiguration(exprSpec(map[string]any{
		"input_exprs": []any{
			map[string]any{"name": "scores", "expr": `body.detections.map(d, d.score)`},
			map[string]any{"name": "image", "expr": `base64.decode(body.image_b64)`},
			map[string]any{"name": "top_k", "expr": `int(fields.top_k)`},
		},
	}))
	require.NoError(t, err)
	oic := &OpenInferenceClient{conf: *conf}

	ev, err := streams.NewGenericEvent(context.Background(),
		[]byte(`{"image_b64": "AQID", "detections": [{"score": 0.5}, {"score": 0.25}, {"score": 1}]}`), "", "",
		map[string]string{"Content-Type": "application/json"}, map[string]string{"top_k": "3"}, 200)
	require.NoError(t, err)
	request, err := oic.buildInferRequest(ev)
	require.NoError(t, err)

	require.Len(t, request.Inputs, 3)
	require.Len(t, request.RawInputContents, 3)
	assert.Equal(t, "scores", request.Inputs[0].Name)
	assert.Equal(t, []int64{1, 3}, request.Inputs[0].Shape)
	assert.Equal(t, []float32{0.5, 0.25, 1}, floats(request.RawInputContents[0]))
	assert.Equal(t, []int64{3}, request.Inputs[1].Shape)
	assert.Equal(t, []byte{1, 2, 3}, request.RawInputContents[1], "bytes are the contents of the tensor as they are")
	assert.Equal(t, []int64{1}, request.Inputs[2].Shape)
	assert.Equal(t, int32(3), int32(binary.LittleEndian.Uint32(request.RawInputContents[2])))
}

func TestInputExprs_FailureIsUnprocessable(t *testing.T) {
	conf, err := parseConfiguration(exprSpec(map[string]any{
		"input_exprs": []any{map[string]any{"name": "scores", "expr": `body.missing.map(d, d.score)`}},
	}))
	require.NoError(t, err)
	oic := &OpenInferenceClient{conf: *conf}
	ev, err := streams.NewGenericEvent(context.Background(), []byte(`{}`), "", "", map[string]string{"Content-Type": "application/json"}, nil, 200)
	require.NoError(t, err)

	_, err = oic.buildInferRequest(ev)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "input expression 'scores'")
	assert.Equal(t, http.StatusUnprocessableEntity, mappingErrorStatus(err))

	// A result that is not tensor data is an error of the expression, as an
	// expression that fails is: 422, and the message names the expression.
	conf, err = parseConfiguration(exprSpec(map[string]any{
		"input_exprs": []any{map[string]any{"name": "scores", "expr": `["a", "b"]`}},
	}))
	require.NoError(t, err)
	oic = &OpenInferenceClient{conf: *conf}
	_, err = oic.buildInferRequest(ev)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to convert tensor data")
	assert.Contains(t, err.Error(), `(expression: ["a", "b"])`)
	assert.Equal(t, http.StatusUnprocessableEntity, mappingErrorStatus(err))
}

func TestOutputExpr(t *testing.T) {
	conf, err := parseConfiguration(exprSpec(map[string]any{
		"output_expr": `{"model": body.model_name, "best": body.outputs[0].data.sortBy(v, v)[2], "count": size(body.outputs[0].data), "tenant": origin.headers["x-tenant"]}`,
	}))
	require.NoError(t, err)
	oic := &OpenInferenceClient{conf: *conf}

	raw := make([]byte, 12)
	for i, v := range []float32{0.25, 0.75, 0.5} {
		binary.LittleEndian.PutUint32(raw[4*i:], math.Float32bits(v))
	}
	response := &pb.ModelInferResponse{
		ModelName:         "m",
		Outputs:           []*pb.ModelInferResponse_InferOutputTensor{{Name: "probs", Datatype: "FP32", Shape: []int64{1, 3}}},
		RawOutputContents: [][]byte{raw},
	}
	request, err := streams.NewGenericEvent(context.Background(), nil, "", "", map[string]string{"X-Tenant": "acme"}, nil, 200)
	require.NoError(t, err)

	out, err := oic.processResponseFor(streams.Admit(request).(streams.Event), context.Background(), response, 200)
	require.NoError(t, err)
	assert.JSONEq(t, `{"model": "m", "best": 0.75, "count": 3, "tenant": "acme"}`, string(out.GetBody()))
	assert.Equal(t, "application/json", out.GetContentType())

	// Without the event of the request the expression still runs.
	conf, err = parseConfiguration(exprSpec(map[string]any{"output_expr": `body.outputs[0].name`}))
	require.NoError(t, err)
	oic = &OpenInferenceClient{conf: *conf}
	out, err = oic.processResponse(context.Background(), response, 200)
	require.NoError(t, err)
	assert.Equal(t, "probs", string(out.GetBody()))

	conf, err = parseConfiguration(exprSpec(map[string]any{"output_expr": `body.outputs[5].name`}))
	require.NoError(t, err)
	oic = &OpenInferenceClient{conf: *conf}
	_, err = oic.processResponse(context.Background(), response, 200)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "output_expr")
	assert.Equal(t, http.StatusUnprocessableEntity, mappingErrorStatus(err))
}

func TestExpr_Configuration(t *testing.T) {
	tests := []struct {
		name  string
		extra map[string]any
		want  string
	}{
		{"no name", map[string]any{"input_exprs": []any{map[string]any{"expr": `body`}}}, "requires a name"},
		{"unknown tensor", map[string]any{"input_exprs": []any{map[string]any{"name": "nope", "expr": `body`}}}, "does not name a tensor"},
		{"no expression", map[string]any{"input_exprs": []any{map[string]any{"name": "scores"}}}, "empty"},
		{"invalid expression", map[string]any{"input_exprs": []any{map[string]any{"name": "scores", "expr": `body.`}}}, `input expression "scores"`},
		{"two expressions for a tensor", map[string]any{"input_exprs": []any{
			map[string]any{"name": "scores", "expr": `body`}, map[string]any{"name": "scores", "expr": `body`}}}, "more than one expression"},
		{"template and expression for a tensor", map[string]any{
			"input_exprs":     []any{map[string]any{"name": "scores", "expr": `body`}},
			"input_templates": []any{map[string]any{"name": "scores", "template": `{{ . }}`}}}, "both a template and an expression"},
		{"invalid output", map[string]any{"output_expr": `nope(1)`}, "invalid output_expr"},
		{"output template and expression", map[string]any{"output_expr": `body`, "output_template": `{{ . }}`}, "both output_template and output_expr"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseConfiguration(exprSpec(tt.extra))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}

	// A template for one tensor and an expression for another are fine.
	_, err := parseConfiguration(exprSpec(map[string]any{
		"input_exprs":     []any{map[string]any{"name": "scores", "expr": `body.scores`}},
		"input_templates": []any{map[string]any{"name": "top_k", "template": `3`}},
	}))
	require.NoError(t, err)
}
