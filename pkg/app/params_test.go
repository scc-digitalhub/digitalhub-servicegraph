// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

// Regression tests for two defects found while documenting the examples:
// numeric values for string fields (YAML without quotes, key=value
// overrides) were rejected, and numeric model parameters never reached
// OpenInference models.

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/openinferenceclient"
	pb "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/proto/inference/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

// startWithParams runs a graph with key=value overrides, as the command line does.
func startWithParams(t *testing.T, y string, params map[string]string) int {
	t.Helper()
	reader, err := model.NewReader()
	require.NoError(t, err)
	graph, err := reader.ReadYAMLWithParams(strings.NewReader(y), params)
	require.NoError(t, err)
	graph.Input.Spec["host"] = "127.0.0.1"
	a, err := NewApp(*graph)
	require.NoError(t, err, "the graph must be accepted")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = a.RunWithContext(ctx) }()
	port := waitForPort(a, 5*time.Second)
	require.NotZero(t, port)
	return port
}

// Query parameters written as numbers, in the YAML or as an override, reach
// the service; both used to fail with "cannot unmarshal number into ... of
// type string".
func TestParams_NumericQueryParameters(t *testing.T) {
	var query atomic.Value
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query.Store(r.URL.RawQuery)
		fmt.Fprint(w, "ok")
	}))
	defer service.Close()

	y := syncGraph(httpNode("  ", "object-detection", service.URL, "params:\n  top_k: 3\n  debug: true\n"))
	port := startWithParams(t, y, map[string]string{"object-detection.params.threshold": "0.8"})

	require.Equal(t, http.StatusOK, postTo(t, port, `{}`, nil).status)
	assert.Equal(t, "debug=true&threshold=0.8&top_k=3", query.Load())
}

// paramServer is an inference server that records the parameters it receives.
type paramServer struct {
	pb.UnimplementedGRPCInferenceServiceServer
	mu     sync.Mutex
	params map[string]*pb.InferParameter
}

func (s *paramServer) ModelInfer(_ context.Context, req *pb.ModelInferRequest) (*pb.ModelInferResponse, error) {
	s.mu.Lock()
	s.params = req.Parameters
	s.mu.Unlock()
	return &pb.ModelInferResponse{
		ModelName: req.ModelName,
		Outputs: []*pb.ModelInferResponse_InferOutputTensor{
			{Name: "out", Datatype: "INT64", Shape: []int64{1, 1}, Contents: &pb.InferTensorContents{Int64Contents: []int64{1}}},
		},
	}, nil
}

// Numeric parameters of an OpenInference node reach the model over gRPC; a
// YAML integer such as blur_factor: 75 used to be dropped without a word.
func TestParams_NumericModelParametersReachTheModel(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := grpc.NewServer()
	recorder := &paramServer{}
	pb.RegisterGRPCInferenceServiceServer(server, recorder)
	go func() { _ = server.Serve(ln) }()
	defer server.Stop()

	node := "  type: service\n  name: anon-service\n  config:\n    kind: openinference\n    spec:\n" +
		"      address: " + ln.Addr().String() + "\n      model_name: m\n" +
		"      input_tensor_spec: [{name: image, datatype: UINT8, shape: [-1, -1]}]\n" +
		"      output_tensor_spec: [{name: out, datatype: INT64, shape: [1, 1]}]\n" +
		"      params: {method: blur, blur_factor: 75, draw_boxes: true}\n"
	port := startWithParams(t, syncGraph(node), map[string]string{"anon-service.params.pixel_size": "15"})

	require.Equal(t, http.StatusOK, postTo(t, port, "jpeg", nil).status)
	recorder.mu.Lock()
	params := recorder.params
	recorder.mu.Unlock()
	require.NotNil(t, params, "the model received no parameters")
	assert.Equal(t, "blur", params["method"].GetStringParam())
	assert.Equal(t, int64(75), params["blur_factor"].GetInt64Param())
	assert.True(t, params["draw_boxes"].GetBoolParam())
	assert.Equal(t, int64(15), params["pixel_size"].GetInt64Param(), "a numeric override reaches the model too")
}
