// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package dryrun

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	pb "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/proto/inference/v2"
)

// inferenceStandIn stands in for a model served over the Open Inference
// Protocol, on gRPC and on REST: a node uses the one its protocol setting
// says. It answers with the output tensors of the answer file, which is the
// JSON document of an answer of the protocol:
//
//	{"outputs": [{"name": "...", "datatype": "FP32", "shape": [1, 3], "data": [...]}]}
type inferenceStandIn struct {
	answering
	pb.UnimplementedGRPCInferenceServiceServer

	outputs  []tensor
	grpc     *grpc.Server
	grpcAddr string
	rest     *server
}

func newInferenceStandIn(answering answering) (standIn, error) {
	s := &inferenceStandIn{answering: answering}
	if s.file != "" {
		var document struct {
			Outputs []tensor `json:"outputs"`
		}
		if err := json.Unmarshal(s.body, &document); err != nil {
			return nil, fmt.Errorf("the answer of node %q (%s) is not the JSON document of an Open Inference answer: %w", s.node, s.file, err)
		}
		if len(document.Outputs) == 0 {
			return nil, fmt.Errorf("the answer of node %q (%s) has no outputs: it must be the JSON document of an Open Inference answer ({\"outputs\": [{\"name\", \"datatype\", \"shape\", \"data\"}]})", s.node, s.file)
		}
		for i := range document.Outputs {
			document.Outputs[i].Data = flatten(document.Outputs[i].Data)
		}
		s.outputs = document.Outputs
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("cannot start a stand-in: %w", err)
	}
	// A frame as a tensor is several megabytes: more than the default
	// limit of a gRPC server, and what an inference server accepts.
	s.grpc = grpc.NewServer(grpc.MaxRecvMsgSize(maxInput))
	pb.RegisterGRPCInferenceServiceServer(s.grpc, s)
	s.grpcAddr = listener.Addr().String()
	go func() { _ = s.grpc.Serve(listener) }()

	rest, err := serve(http.HandlerFunc(s.handleREST))
	if err != nil {
		s.grpc.Stop()
		return nil, err
	}
	s.rest = rest
	return s, nil
}

func (s *inferenceStandIn) close() {
	s.grpc.Stop()
	s.rest.close()
}

func (s *inferenceStandIn) redirect(node *model.Node) error {
	if strings.EqualFold(text(node.Config.Spec["protocol"]), "rest") {
		node.Config.Spec["address"] = "http://" + s.rest.host()
		return nil
	}
	node.Config.Spec["address"] = s.grpcAddr
	return nil
}

// tensor is a tensor of a request or of an answer, without its data unless
// it is an output.
type tensor struct {
	Name     string  `json:"name"`
	Datatype string  `json:"datatype"`
	Shape    []int64 `json:"shape"`
	Data     []any   `json:"data,omitempty"`
}

// describeInputs describes a request by its model and input tensors.
func describeInputs(modelName string, inputs []tensor) string {
	described := make([]string, len(inputs))
	for i, input := range inputs {
		described[i] = fmt.Sprintf("%s %s %v", input.Name, input.Datatype, input.Shape)
	}
	return fmt.Sprintf("model %q, inputs: %s", modelName, strings.Join(described, "; "))
}

func flatten(values []any) []any {
	flat := make([]any, 0, len(values))
	for _, value := range values {
		if nested, ok := value.([]any); ok {
			flat = append(flat, flatten(nested)...)
		} else {
			flat = append(flat, value)
		}
	}
	return flat
}

// ─── REST ────────────────────────────────────────────────────────────────────

func (s *inferenceStandIn) handleREST(w http.ResponseWriter, r *http.Request) {
	// POST /v2/models/<name>[/versions/<version>]/infer
	segments := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(segments) < 4 || segments[0] != "v2" || segments[1] != "models" || segments[len(segments)-1] != "infer" {
		refuse(w, http.StatusNotFound, fmt.Sprintf("dry run: %s is not the inference call of the Open Inference Protocol", r.URL.Path))
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		refuse(w, http.StatusBadRequest, err.Error())
		return
	}
	var request struct {
		ID     string   `json:"id"`
		Inputs []tensor `json:"inputs"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		refuse(w, http.StatusBadRequest, fmt.Sprintf("dry run: the request is not JSON: %v", err))
		return
	}
	for i := range request.Inputs {
		request.Inputs[i].Data = nil
	}
	if !s.received(describeInputs(segments[2], request.Inputs) + ", over REST") {
		refuse(w, http.StatusNotImplemented, s.noAnswer())
		return
	}
	answer, _ := json.Marshal(map[string]any{"model_name": segments[2], "id": request.ID, "outputs": s.outputs})
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(answer)
}

// ─── gRPC ────────────────────────────────────────────────────────────────────

// ModelInfer implements the inference call of the protocol.
func (s *inferenceStandIn) ModelInfer(_ context.Context, request *pb.ModelInferRequest) (*pb.ModelInferResponse, error) {
	inputs := make([]tensor, len(request.GetInputs()))
	for i, input := range request.GetInputs() {
		inputs[i] = tensor{Name: input.GetName(), Datatype: input.GetDatatype(), Shape: input.GetShape()}
	}
	if !s.received(describeInputs(request.GetModelName(), inputs) + ", over gRPC") {
		return nil, status.Error(codes.Unimplemented, s.noAnswer())
	}
	response := &pb.ModelInferResponse{ModelName: request.GetModelName(), ModelVersion: request.GetModelVersion(), Id: request.GetId()}
	for _, output := range s.outputs {
		contents, err := typedContents(output)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "dry run: output %q of the answer of node %q: %v", output.Name, s.node, err)
		}
		response.Outputs = append(response.Outputs, &pb.ModelInferResponse_InferOutputTensor{
			Name: output.Name, Datatype: output.Datatype, Shape: output.Shape, Contents: contents,
		})
	}
	return response, nil
}

// typedContents turns the data of a tensor, as a JSON document carries it,
// into the typed contents of the protocol.
func typedContents(t tensor) (*pb.InferTensorContents, error) {
	contents := &pb.InferTensorContents{}
	number := func(value any) (float64, error) {
		switch v := value.(type) {
		case float64:
			return v, nil
		case bool:
			if v {
				return 1, nil
			}
			return 0, nil
		}
		return 0, fmt.Errorf("%v is not a number", value)
	}
	for _, value := range t.Data {
		switch strings.ToUpper(t.Datatype) {
		case "BYTES":
			text, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("%v is not text", value)
			}
			contents.BytesContents = append(contents.BytesContents, []byte(text))
		case "BOOL":
			flag, ok := value.(bool)
			if !ok {
				return nil, fmt.Errorf("%v is not true or false", value)
			}
			contents.BoolContents = append(contents.BoolContents, flag)
		default:
			n, err := number(value)
			if err != nil {
				return nil, err
			}
			switch strings.ToUpper(t.Datatype) {
			case "FP32":
				contents.Fp32Contents = append(contents.Fp32Contents, float32(n))
			case "FP64":
				contents.Fp64Contents = append(contents.Fp64Contents, n)
			case "INT8", "INT16", "INT32":
				contents.IntContents = append(contents.IntContents, int32(n))
			case "INT64":
				contents.Int64Contents = append(contents.Int64Contents, int64(n))
			case "UINT8", "UINT16", "UINT32":
				contents.UintContents = append(contents.UintContents, uint32(n))
			case "UINT64":
				contents.Uint64Contents = append(contents.Uint64Contents, uint64(n))
			default:
				return nil, fmt.Errorf("a stand-in cannot answer with a tensor of type %s", t.Datatype)
			}
		}
	}
	return contents, nil
}
