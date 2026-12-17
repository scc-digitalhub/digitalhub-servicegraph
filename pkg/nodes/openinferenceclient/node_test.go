// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package openinferenceclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
)

// restModel answers every inference request with a two-element FP32 output
// named "probabilities".
func restModel(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model_name": "m",
			"outputs": []any{map[string]any{
				"name": "probabilities", "datatype": "FP32", "shape": []int64{2}, "data": []float64{0.25, 0.75},
			}},
		})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// processOne sends one JSON event through a node named "classifier" with the
// given output_expr, and returns what comes out.
func processOne(t *testing.T, outputExpr string) streams.Event {
	t.Helper()
	spec := map[string]any{
		"address": restModel(t), "protocol": "rest", "model_name": "m", "timeout": 5, "num_instances": 1,
		"input_tensor_spec":  []any{map[string]any{"name": "x", "datatype": "FP32", "shape": []any{-1}}},
		"input_exprs":        []any{map[string]any{"name": "x", "expr": "body.v"}},
		"output_tensor_spec": []any{map[string]any{"name": "probabilities", "datatype": "FP32", "shape": []any{2}}},
		"output_expr":        outputExpr,
	}
	factory, err := (&OpenInferenceProcessor{}).NewFactory(&model.NodeConfig{Kind: "openinference", Spec: spec, NodeName: "classifier"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = factory.Close() })
	node, err := factory.NewFlow(context.Background())
	require.NoError(t, err)

	in, err := streams.NewGenericEvent(context.Background(), []byte(`{"v": [1.0, 2.0]}`), "", "",
		map[string]string{"Content-Type": "application/json"}, nil, 200)
	require.NoError(t, err)
	go func() {
		node.In() <- in
		close(node.In())
	}()
	select {
	case out := <-node.Out():
		return out.(streams.Event)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for the node")
		return nil
	}
}

// A part that is the whole result of output_expr is passed on as it is, not
// serialized: the output tensor stays a tensor.
func TestOutputExprPartIsPassedOn(t *testing.T) {
	out := processOne(t, "parts.probabilities")
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	tensor, ok := streams.MainPart(out).(*payload.Tensor)
	require.True(t, ok, "expected the tensor itself, got %T", streams.MainPart(out))
	assert.Equal(t, []int64{2}, tensor.Shape())
	assert.Equal(t, "application/json", out.GetContentType())
}

// The errors of the node name it.
func TestErrorsNameTheNode(t *testing.T) {
	out := processOne(t, "body.missing")
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), `node \"classifier\": failed to process response: output_expr`)
}
