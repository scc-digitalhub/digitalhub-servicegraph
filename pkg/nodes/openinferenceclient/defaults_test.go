// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package openinferenceclient

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	pb "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/proto/inference/v2"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"net"
)

func minimalSpec() map[string]any {
	return map[string]any{
		"address": "127.0.0.1:1", "model_name": "m", "protocol": "rest",
		"input_tensor_spec":  []any{map[string]any{"name": "i", "datatype": "FP32", "shape": []any{1, 4}}},
		"output_tensor_spec": []any{map[string]any{"name": "o", "datatype": "FP32", "shape": []any{1, 4}}},
	}
}

// num_instances and timeout used to stay at zero when omitted: a node with no
// workers (stalled pipeline) and an already-expired gRPC deadline.
func TestParseConfiguration_AppliesDocumentedDefaults(t *testing.T) {
	conf, err := parseConfiguration(minimalSpec())
	if err != nil {
		t.Fatal(err)
	}
	if conf.NumInstances != 1 || conf.Timeout != 30 {
		t.Errorf("expected num_instances=1 timeout=30, got %d and %d", conf.NumInstances, conf.Timeout)
	}

	spec := minimalSpec()
	spec["input_tensor_spec"] = []any{}
	if _, err := parseConfiguration(spec); err == nil {
		t.Error("an empty input_tensor_spec must be rejected")
	}

	// output_tensor_spec is optional: every output of the response is
	// returned whatever it says.
	spec = minimalSpec()
	delete(spec, "output_tensor_spec")
	if _, err := parseConfiguration(spec); err != nil {
		t.Errorf("output_tensor_spec must be optional: %v", err)
	}

	spec = minimalSpec()
	spec["retry_backoff_ms"] = -1
	if _, err := parseConfiguration(spec); err == nil {
		t.Error("a negative retry_backoff_ms must be rejected")
	}
}

func TestConvert_NodeWithDefaultsAcceptsEvents(t *testing.T) {
	flow, err := (&OpenInferenceProcessor{}).Convert(&model.NodeConfig{Kind: "openinference", Spec: minimalSpec()})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case flow.In() <- []byte{0, 0, 0, 0}:
	case <-time.After(2 * time.Second):
		t.Fatal("node did not accept an event: no workers running")
	}
	select {
	case out := <-flow.Out():
		if out == nil {
			t.Fatal("output closed without a result")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no result produced")
	}
	close(flow.In())
}

func TestResolveShape(t *testing.T) {
	cases := []struct {
		shape []int64
		count int64
		want  []int64
		ok    bool
	}{
		{[]int64{1, 3, 224, 224}, 150528, []int64{1, 3, 224, 224}, true},
		{[]int64{-1, 3, 224, 224}, 301056, []int64{2, 3, 224, 224}, true},
		{[]int64{-1, -1}, 10, []int64{1, 10}, true},
		{[]int64{1, 3, 224, 224}, 12, nil, false},
		{[]int64{-1, 3}, 10, nil, false},
		{[]int64{0, 3}, 3, nil, false},
	}
	for _, tc := range cases {
		got, ok := resolveShape(tc.shape, tc.count)
		if ok != tc.ok || (ok && !reflect.DeepEqual(got, tc.want)) {
			t.Errorf("resolveShape(%v, %d) = %v, %v; want %v, %v", tc.shape, tc.count, got, ok, tc.want, tc.ok)
		}
	}
}

// Triton returns BYTES tensors in raw_output_contents with a 4-byte
// little-endian length before each element; the prefix used to leak into the
// output (e.g. "\x1c\x00\x00\x00people walking in the street").
func TestDecodeRawBytesTensor(t *testing.T) {
	framed := func(elements ...string) []byte {
		var out []byte
		for _, e := range elements {
			out = append(out, byte(len(e)), 0, 0, 0)
			out = append(out, e...)
		}
		return out
	}
	got, ok := decodeRawBytesTensor("BYTES", framed("people walking in the street"))
	if !ok || !reflect.DeepEqual(got, []string{"people walking in the street"}) {
		t.Errorf("single element: got %q, ok=%v", got, ok)
	}
	got, ok = decodeRawBytesTensor("bytes", framed("a", "", "ccc"))
	if !ok || !reflect.DeepEqual(got, []string{"a", "", "ccc"}) {
		t.Errorf("several elements: got %q, ok=%v", got, ok)
	}
	// Not length-prefixed, or not a BYTES tensor: left to the caller.
	if _, ok := decodeRawBytesTensor("BYTES", []byte("plain text, no framing")); ok {
		t.Error("unframed data must not be decoded")
	}
	if _, ok := decodeRawBytesTensor("UINT8", framed("abc")); ok {
		t.Error("only BYTES tensors are length-prefixed")
	}
}

func TestProcessResponse_RawBytesOutput(t *testing.T) {
	oic := &OpenInferenceClient{conf: *NewConfiguration("localhost:8001", "m")}
	caption := "people walking in the street"
	raw := append([]byte{byte(len(caption)), 0, 0, 0}, caption...)
	ev, err := oic.processResponse(context.Background(), &pb.ModelInferResponse{
		ModelName:         "m",
		Outputs:           []*pb.ModelInferResponse_InferOutputTensor{{Name: "caption", Datatype: "BYTES", Shape: []int64{1, 1}}},
		RawOutputContents: [][]byte{raw},
	}, 200)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Outputs []struct {
			Data []string `json:"data"`
		} `json:"outputs"`
	}
	if err := json.Unmarshal(ev.GetBody(), &body); err != nil {
		t.Fatalf("%v: %s", err, ev.GetBody())
	}
	if len(body.Outputs) != 1 || !reflect.DeepEqual(body.Outputs[0].Data, []string{caption}) {
		t.Errorf("unexpected output data: %s", ev.GetBody())
	}
}

// Failures are reported with a status that says whose fault they are, and
// only the server's count towards the circuit breaker.
func TestGRPCErrorStatus(t *testing.T) {
	cases := []struct {
		code          codes.Code
		status        int
		serviceFailed bool
	}{
		{codes.DeadlineExceeded, 504, true},
		{codes.Unavailable, 502, true},
		{codes.ResourceExhausted, 429, true},
		{codes.Internal, 500, true},
		{codes.InvalidArgument, 400, false},
		{codes.NotFound, 404, false},
		{codes.PermissionDenied, 403, false},
	}
	for _, tc := range cases {
		status, serviceFailed := grpcErrorStatus(grpcstatus.Error(tc.code, "x"))
		if status != tc.status || serviceFailed != tc.serviceFailed {
			t.Errorf("%s: got (%d, %v), want (%d, %v)", tc.code, status, serviceFailed, tc.status, tc.serviceFailed)
		}
	}
}

// Numeric parameters reach the model. They used to be dropped silently,
// because YAML and JSON numbers are decoded as float64 and only int was
// handled: blur_factor: 75 had no effect.
func TestInferParameter(t *testing.T) {
	cases := []struct {
		value any
		want  any
	}{
		{"blur", "blur"},
		{true, true},
		{75.0, int64(75)},      // a YAML integer
		{int64(60), int64(60)}, // a key=value override
		{3, int64(3)},
		{0.75, "0.75"}, // the protocol has no floating-point parameter
		{-2.0, int64(-2)},
	}
	for _, tc := range cases {
		param, err := inferParameter(tc.value)
		if err != nil {
			t.Fatalf("%v: %v", tc.value, err)
		}
		var got any
		switch choice := param.GetParameterChoice().(type) {
		case *pb.InferParameter_StringParam:
			got = choice.StringParam
		case *pb.InferParameter_BoolParam:
			got = choice.BoolParam
		case *pb.InferParameter_Int64Param:
			got = choice.Int64Param
		}
		if got != tc.want {
			t.Errorf("inferParameter(%v) = %#v, want %#v", tc.value, got, tc.want)
		}
	}
	for _, bad := range []any{nil, []any{1.0}, map[string]any{"a": 1.0}} {
		if _, err := inferParameter(bad); err == nil {
			t.Errorf("inferParameter(%v) must fail", bad)
		}
	}
}

func TestParams_SentOverGRPCAndREST(t *testing.T) {
	spec := minimalSpec()
	spec["params"] = map[string]any{"method": "blur", "blur_factor": 75.0, "draw_boxes": true, "ratio": 0.5}
	conf, err := parseConfiguration(spec)
	if err != nil {
		t.Fatal(err)
	}
	oic := &OpenInferenceClient{conf: *conf}
	ev, _ := streams.NewGenericEvent(context.Background(), []byte{0, 0, 0, 0}, "", "", nil, nil, 200)
	request, err := oic.buildInferRequest(ev)
	if err != nil {
		t.Fatal(err)
	}
	if request.Parameters["blur_factor"].GetInt64Param() != 75 || request.Parameters["method"].GetStringParam() != "blur" ||
		!request.Parameters["draw_boxes"].GetBoolParam() || request.Parameters["ratio"].GetStringParam() != "0.5" {
		t.Errorf("gRPC parameters: %v", request.Parameters)
	}

	rest := buildRESTRequestFromProto(request)
	body, _ := json.Marshal(rest.Parameters)
	var decoded map[string]any
	_ = json.Unmarshal(body, &decoded)
	if decoded["blur_factor"] != 75.0 || decoded["method"] != "blur" || decoded["draw_boxes"] != true || decoded["ratio"] != "0.5" {
		t.Errorf("REST parameters: %s", body)
	}

	spec["params"] = map[string]any{"bad": []any{1.0}}
	if _, err := parseConfiguration(spec); err == nil {
		t.Error("a list parameter must be rejected at start-up")
	}
}

// unavailableServer fails every call with a retryable error.
type unavailableServer struct {
	pb.UnimplementedGRPCInferenceServiceServer
}

func (unavailableServer) ModelInfer(context.Context, *pb.ModelInferRequest) (*pb.ModelInferResponse, error) {
	return nil, grpcstatus.Error(codes.Unavailable, "warming up")
}

// The wait between retries ends when the event's context does; it used to
// sleep through it (a 7 s stall was measured after the caller had gone).
func TestRetryBackoffStopsWhenTheCallerGoes(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	pb.RegisterGRPCInferenceServiceServer(server, unavailableServer{})
	go func() { _ = server.Serve(ln) }()
	defer server.Stop()

	spec := minimalSpec()
	spec["protocol"] = "grpc"
	spec["address"] = ln.Addr().String()
	spec["max_retries"] = 5
	spec["retry_backoff_ms"] = 3000
	conf, err := parseConfiguration(spec)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := newConnection(conf)
	if err != nil {
		t.Fatal(err)
	}
	defer shared.Close()
	oic := newFlow(*conf, shared)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	ev, _ := streams.NewGenericEvent(ctx, []byte{0, 0, 0, 0}, "", "", nil, nil, 200)
	start := time.Now()
	result, _ := oic.inferCall(ev)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("the call took %s: the backoff ignored the cancelled context", elapsed)
	}
	if !streams.IsError(result) {
		t.Fatalf("expected an error event, got status %d", result.GetStatus())
	}
}
