// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package openinferenceclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/metrics"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/resilience"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
	"go.opentelemetry.io/otel"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	pb "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/proto/inference/v2"
)

// OpenInferenceClient is a gRPC client for Open Inference Protocol v2
type OpenInferenceClient struct {
	conf   Configuration
	in     chan any
	out    chan any
	client pb.GRPCInferenceServiceClient
	conn   *grpc.ClientConn
	logger *slog.Logger
	// name identifies the node in errors and logs; breaker and metrics are
	// shared by all the flows of the node (nil when the flow was created
	// outside a graph).
	name    string
	breaker *resilience.Breaker
	metrics *metrics.Node
	// ownsConn is set when the flow opened conn itself and must close it when
	// it ends; flows created by a Factory share the node's connection.
	ownsConn bool
	// shapeWarn makes the "data does not fit the configured shape" warning
	// fire once per client instead of once per event.
	shapeWarn sync.Once
}

// Verify OpenInferenceClient satisfies the Flow interface
var _ streams.Flow = (*OpenInferenceClient)(nil)

// NewOpenInferenceClient creates a new OpenInferenceClient operator with a
// connection of its own, closed when the flow ends. Inside a graph, flows are
// created through the node's Factory instead, so that all flows of a node
// share one gRPC connection.
func NewOpenInferenceClient(conf Configuration) (*OpenInferenceClient, error) {
	shared, err := newConnection(&conf)
	if err != nil {
		return nil, err
	}
	oic := newFlow(conf, shared)
	oic.ownsConn = true
	oic.name = conf.ModelName
	// Start processing stream elements
	go oic.stream()
	return oic, nil
}

// connection is what the flows of one node share: the gRPC connection and
// its client stub (nil for the REST protocol, which uses the process-wide
// HTTP connection pool).
type connection struct {
	conn   *grpc.ClientConn
	client pb.GRPCInferenceServiceClient
	logger *slog.Logger
}

// newConnection applies the configuration defaults and opens the node's
// connection. gRPC connections are established lazily, so this does not fail
// when the inference server is not reachable yet.
func newConnection(conf *Configuration) (*connection, error) {
	// Ensure defaults (num_instances, timeout, protocol) also for
	// configurations built without parseConfiguration.
	conf.applyDefaults()

	logger := slog.Default().With(
		slog.Group("node",
			slog.String("type", "openinference"),
			slog.String("protocol", conf.Protocol),
			slog.String("model_name", conf.ModelName),
			slog.String("address", conf.Address),
		))

	logger.Debug("Creating OpenInferenceClient",
		slog.Int("num_instances", conf.NumInstances),
		slog.Int("timeout", conf.Timeout),
	)

	switch strings.ToLower(conf.Protocol) {
	case "grpc":
		conn, err := createGRPCConnection(*conf, logger)
		if err != nil {
			return nil, fmt.Errorf("failed to create gRPC connection: %w", err)
		}
		logger.Debug("gRPC connection established")
		return &connection{conn: conn, client: pb.NewGRPCInferenceServiceClient(conn), logger: logger}, nil
	case "rest":
		logger.Debug("REST client initialized")
		return &connection{logger: logger}, nil
	}
	return nil, fmt.Errorf("unsupported protocol: %s", conf.Protocol)
}

func (c *connection) Close() error {
	if c.conn != nil {
		return c.conn.Close()
	}
	return nil
}

// newFlow returns a flow that uses the given connection. The caller starts it
// (go oic.stream()) once it has finished setting it up.
func newFlow(conf Configuration, shared *connection) *OpenInferenceClient {
	oic := &OpenInferenceClient{
		conf:   conf,
		in:     make(chan any),
		out:    make(chan any),
		client: shared.client,
		conn:   shared.conn,
		logger: shared.logger,
	}
	return oic
}

// factory creates the flows of one OpenInference node; they all share the
// node's connection.
type factory struct {
	conf    *Configuration
	shared  *connection
	name    string
	breaker *resilience.Breaker
	metrics *metrics.Node
}

func (f *factory) NewFlow(ctx context.Context) (streams.Flow, error) {
	oic := newFlow(*f.conf, f.shared)
	oic.name, oic.breaker, oic.metrics = f.name, f.breaker, f.metrics
	// Start processing stream elements
	go oic.stream()
	return oic, nil
}

func (f *factory) Close() error {
	return f.shared.Close()
}

// Via asynchronously streams data to the given Flow and returns it
func (oic *OpenInferenceClient) Via(flow streams.Flow) streams.Flow {
	go oic.transmit(flow)
	return flow
}

// To streams data to the given Sink and blocks until completion
func (oic *OpenInferenceClient) To(sink streams.Sink) {
	oic.transmit(sink)
	sink.AwaitCompletion()
}

// Out returns the output channel
func (oic *OpenInferenceClient) Out() <-chan any {
	return oic.out
}

// In returns the input channel
func (oic *OpenInferenceClient) In() chan<- any {
	return oic.in
}

// getLogger returns the instance logger, falling back to slog.Default() if not initialised.
// This allows struct literals created in tests to work without setting the logger field.
func (oic *OpenInferenceClient) getLogger() *slog.Logger {
	if oic.logger == nil {
		return slog.Default()
	}
	return oic.logger
}

// Close closes the gRPC connection
func (oic *OpenInferenceClient) Close() error {
	if oic.conn != nil {
		return oic.conn.Close()
	}
	return nil
}

func (oic *OpenInferenceClient) transmit(inlet streams.Inlet) {
	for element := range oic.Out() {
		inlet.In() <- element
	}
	close(inlet.In())
}

// stream processes elements from input channel
func (oic *OpenInferenceClient) stream() {
	var wg sync.WaitGroup
	oic.getLogger().Debug("Starting stream workers", slog.Int("num_instances", oic.conf.NumInstances))
	// Create a pool of worker goroutines
	for i := 0; i < oic.conf.NumInstances; i++ {
		wg.Add(1)
		workerID := i
		go func() {
			defer wg.Done()
			oic.getLogger().Debug("Worker started", slog.Int("worker_id", workerID))
			for element := range oic.in {
				// Pass error events through without calling the model.
				if streams.IsError(element) {
					oic.out <- element
					continue
				}
				oic.getLogger().Debug("Received element for inference", slog.String("model_name", oic.conf.ModelName), slog.Int("worker_id", workerID))
				ctx := streams.ExtractContext(element)
				oic.out <- oic.process(streams.NewEventFrom(ctx, element))
			}
			oic.getLogger().Debug("Worker stopped", slog.Int("worker_id", workerID))
		}()
	}

	// Wait for worker goroutines to finish
	wg.Wait()
	oic.getLogger().Debug("All workers finished, closing output channel")
	// Close the output channel
	close(oic.out)
	// Close the gRPC connection, unless it is shared with other flows.
	if oic.ownsConn {
		_ = oic.Close()
	}
}

// process handles one event: it consults the circuit breaker, calls the
// inference server, and records the outcome in the breaker and the metrics.
// It always returns an event - an unexpected panic becomes an error event for
// this event, and the worker carries on with the next one.
func (oic *OpenInferenceClient) process(msg streams.Event) (result streams.Event) {
	// An event whose deadline has already passed (it waited too long
	// upstream) is not sent: the answer could not be used, and the failure
	// would be blamed on the server.
	if ctx := msg.GetContext(); ctx != nil && ctx.Err() != nil {
		return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: %w", oic.name, ctx.Err()), transportErrorStatus(ctx.Err()))
	}
	ticket, allowed := oic.breaker.Allow()
	if !allowed {
		oic.metrics.BreakerRejected()
		return streams.NewErrorEventFrom(msg,
			fmt.Errorf("node %q: %w", oic.name, resilience.ErrOpen), http.StatusServiceUnavailable)
	}
	end := oic.metrics.Begin()
	started := time.Now()
	serviceFailed := false
	defer func() {
		if r := recover(); r != nil {
			oic.getLogger().Error("Panic while processing an event", slog.Any("panic", r))
			result = streams.NewErrorEventFrom(msg, fmt.Errorf("node %q failed unexpectedly: %v", oic.name, r),
				http.StatusInternalServerError)
			oic.breaker.Abandon(ticket)
			end(false)
			return
		}
		oic.breaker.RecordOutcome(resilience.Call{
			Ticket:         ticket,
			Ctx:            msg.GetContext(),
			Started:        started,
			BudgetStart:    streams.BudgetStart(msg.GetContext(), msg),
			AttemptTimeout: time.Duration(oic.conf.Timeout) * time.Second,
		}, serviceFailed)
		end(!streams.IsError(result))
	}()
	result, serviceFailed = oic.inferCall(msg)
	return result
}

// postREST sends one REST inference request bound to the event's context.
func (oic *OpenInferenceClient) postREST(ctx context.Context, client *http.Client, url string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return client.Do(req)
}

// waitBackoff waits before a retry. It returns false, at once, when ctx ends
// first: the caller has gone or its deadline has passed, so retrying is
// pointless.
func waitBackoff(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// transportErrorStatus maps a failed round trip (no response received) to the
// status a gateway reports: 504 for timeouts, 502 for everything else.
func transportErrorStatus(err error) int {
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return http.StatusGatewayTimeout
	}
	return http.StatusBadGateway
}

// grpcErrorStatus maps a failed gRPC inference call to the HTTP status
// reported for it, and says whether the failure is the server's.
func grpcErrorStatus(err error) (httpStatus int, serviceFailed bool) {
	switch status.Code(err) {
	case codes.DeadlineExceeded:
		return http.StatusGatewayTimeout, true
	case codes.Unavailable:
		return http.StatusBadGateway, true
	case codes.ResourceExhausted:
		return http.StatusTooManyRequests, true
	case codes.InvalidArgument, codes.OutOfRange, codes.FailedPrecondition:
		return http.StatusBadRequest, false
	case codes.NotFound:
		return http.StatusNotFound, false
	case codes.Unauthenticated:
		return http.StatusUnauthorized, false
	case codes.PermissionDenied:
		return http.StatusForbidden, false
	case codes.Unimplemented:
		return http.StatusNotImplemented, false
	case codes.Canceled:
		return 499, false // the caller went away
	default:
		return http.StatusInternalServerError, true
	}
}

// infer performs inference for one event and returns the resulting event.
func (oic *OpenInferenceClient) infer(msg streams.Event) streams.Event {
	result, _ := oic.inferCall(msg)
	return result
}

// inferCall performs inference for one event. serviceFailed reports whether
// the failure, if any, is the inference server's (unreachable, timed out,
// overloaded, internal error) rather than the request's.
func (oic *OpenInferenceClient) inferCall(msg streams.Event) (result streams.Event, serviceFailed bool) {
	rootContext := msg.GetContext()
	if rootContext == nil {
		rootContext = context.Background()
	}

	tr := otel.Tracer("openinference/client")
	proto := strings.ToLower(oic.conf.Protocol)

	if proto == "rest" {
		_, span := tr.Start(rootContext, "OpenInference REST Client Node")
		defer span.End()

		// Build inference request from input
		request, err := oic.buildInferRequest(msg)
		if err != nil {
			return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: failed to build request: %w", oic.name, err), mappingErrorStatus(err)), false
		}

		// Build REST JSON request according to Open Inference REST spec
		restReq := buildRESTRequestFromProto(request)
		reqJSON, err := json.Marshal(restReq)
		if err != nil {
			return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: failed to marshal rest request: %w", oic.name, err), 500), false
		}

		// Prepare URL
		address := oic.conf.Address
		if !strings.HasPrefix(address, "http://") && !strings.HasPrefix(address, "https://") {
			address = "http://" + address
		}
		url := strings.TrimRight(address, "/") + fmt.Sprintf("/v2/models/%s/infer", oic.conf.ModelName)

		oic.getLogger().Debug("Sending REST inference request",
			slog.String("url", url),
			slog.Int("request_body_bytes", len(reqJSON)),
		)

		// HTTP POST with retry for transient/server errors.
		restBackoff := time.Duration(oic.conf.RetryBackoffMs) * time.Millisecond
		if restBackoff <= 0 {
			restBackoff = 100 * time.Millisecond
		}
		httpClient := &http.Client{Timeout: time.Duration(oic.conf.Timeout) * time.Second}
		var body []byte
		var restErr error
		restStatusCode := 0
		lastServerStatus := 0 // status of the last 5xx answer, if any
		for attempt := 1; attempt <= oic.conf.MaxRetries+1; attempt++ {
			var resp *http.Response
			resp, restErr = oic.postREST(rootContext, httpClient, url, reqJSON)
			if restErr != nil {
				lastServerStatus = 0
				if attempt <= oic.conf.MaxRetries {
					oic.getLogger().Warn("REST inference request failed, retrying",
						slog.Int("attempt", attempt),
						slog.Duration("backoff", restBackoff),
						slog.Any("error", restErr))
					if !waitBackoff(rootContext, restBackoff) {
						break
					}
					restBackoff = min(restBackoff*2, 5*time.Second)
				}
				continue
			}
			oic.getLogger().Debug("Received REST inference response", slog.Int("status_code", resp.StatusCode))
			if resp.StatusCode >= 500 {
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				restErr = fmt.Errorf("rest inference returned status %d: %s", resp.StatusCode, string(b))
				lastServerStatus = resp.StatusCode
				if attempt <= oic.conf.MaxRetries {
					oic.getLogger().Warn("REST inference server error, retrying",
						slog.Int("attempt", attempt),
						slog.Duration("backoff", restBackoff),
						slog.Any("error", restErr))
					if !waitBackoff(rootContext, restBackoff) {
						break
					}
					restBackoff = min(restBackoff*2, 5*time.Second)
				}
				continue
			}
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				// The server refused the request: report its status.
				status := resp.StatusCode
				if status < 400 {
					status = http.StatusBadGateway
				}
				return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: rest inference returned status %d: %s", oic.name, resp.StatusCode, string(b)), status), false
			}
			body, restErr = io.ReadAll(resp.Body)
			resp.Body.Close()
			if restErr != nil {
				return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: failed to read rest response: %w", oic.name, restErr), http.StatusBadGateway), true
			}
			restStatusCode = resp.StatusCode
			restErr = nil
			break
		}
		if restErr != nil {
			// The server could not be reached, timed out, or kept answering
			// with a server error: report its status, or 502/504.
			status := lastServerStatus
			if status == 0 {
				status = transportErrorStatus(restErr)
			}
			return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: %w", oic.name, restErr), status), true
		}

		oic.getLogger().Debug("Read REST response body", slog.Int("body_bytes", len(body)))

		// Unmarshal into REST response model
		var restResp RESTInferResponse
		if err := json.Unmarshal(body, &restResp); err != nil {
			return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: failed to unmarshal rest response: %w", oic.name, err), 500), false
		}

		oic.getLogger().Debug("Unmarshalled REST response",
			slog.String("model_name", restResp.ModelName),
			slog.Int("output_count", len(restResp.Outputs)),
		)

		// Convert REST response to protobuf ModelInferResponse
		response := convertRESTResponseToProto(&restResp)

		// Process response, forwarding the actual HTTP status code.
		result, err := oic.processResponseFor(msg, rootContext, response, restStatusCode)
		if err != nil {
			return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: failed to process response: %w", oic.name, err), mappingErrorStatus(err)), false
		}
		// The result continues the processing of msg: same ID and origin.
		return streams.Inherit(result, msg), false
	}

	// Default: gRPC
	_, span := tr.Start(rootContext, "OpenInference gRPC Client Node")
	defer span.End()

	// Build inference request from input
	request, err := oic.buildInferRequest(msg)
	if err != nil {
		return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: failed to build request: %w", oic.name, err), mappingErrorStatus(err)), false
	}

	oic.getLogger().Debug("Sending gRPC inference request",
		slog.String("model_name", request.ModelName),
		slog.String("model_version", request.ModelVersion),
		slog.Int("input_count", len(request.Inputs)),
	)

	// gRPC inference with retry on transient errors.
	timeout := time.Duration(oic.conf.Timeout) * time.Second
	grpcBackoff := time.Duration(oic.conf.RetryBackoffMs) * time.Millisecond
	if grpcBackoff <= 0 {
		grpcBackoff = 100 * time.Millisecond
	}
	var response *pb.ModelInferResponse
	var lastErr error
	for attempt := 1; attempt <= oic.conf.MaxRetries+1; attempt++ {
		// Derived from the event's context: a caller that went away stops
		// the call.
		ctx, cancel := context.WithTimeout(rootContext, timeout)
		response, lastErr = oic.client.ModelInfer(ctx, request)
		cancel()
		if lastErr == nil {
			break
		}
		if !isRetryableGRPCError(lastErr) {
			break
		}
		if attempt <= oic.conf.MaxRetries {
			oic.getLogger().Warn("gRPC inference failed, retrying",
				slog.Int("attempt", attempt),
				slog.Duration("backoff", grpcBackoff),
				slog.Any("error", lastErr))
			if !waitBackoff(rootContext, grpcBackoff) {
				break
			}
			grpcBackoff = min(grpcBackoff*2, 5*time.Second)
		}
	}
	if lastErr != nil {
		status, serviceFailed := grpcErrorStatus(lastErr)
		return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: inference failed: %w", oic.name, lastErr), status), serviceFailed
	}

	oic.getLogger().Debug("Received gRPC inference response",
		slog.String("model_name", response.ModelName),
		slog.Int("output_count", len(response.Outputs)),
	)

	// Process response
	result, err = oic.processResponseFor(msg, rootContext, response, 200)
	if err != nil {
		return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: failed to process response: %w", oic.name, err), mappingErrorStatus(err)), false
	}

	// The result continues the processing of msg: same ID and origin.
	return streams.Inherit(result, msg), false
}

// mappingErrorStatus returns the status of the error event for a request that
// could not be built, or a response that could not be processed: the status
// of a failed expression (see expr.Status), and 500 for anything else.
func mappingErrorStatus(err error) int {
	var exprErr *expr.Error
	if errors.As(err, &exprErr) {
		return expr.Status(err)
	}
	return http.StatusInternalServerError
}

// tensorFromExpr evaluates the expression of an input tensor over msg. The
// result is either a tensor (pixels(body), parts.features), returned as
// such, or the raw contents of the tensor with its number of elements: bytes
// are the contents as they are; a flat list of values, or a single value, is
// converted according to the data type of the tensor.
//
// A result that is not tensor data is an error of the expression (422), as an
// expression that fails is: the event does not hold what the expression
// expects.
func tensorFromExpr(program *expr.Program, msg streams.Event, spec TensorSpec) (*payload.Tensor, []byte, int64, error) {
	value, err := program.Eval(msg.GetContext(), expr.EventVars(msg))
	if err != nil {
		return nil, nil, 0, err
	}
	wrong := func(err error) error {
		return &expr.Error{Source: program.Source(), Err: err}
	}
	switch v := value.(type) {
	case *payload.Tensor:
		return v, nil, 0, nil
	case *payload.Image:
		return nil, nil, 0, wrong(errors.New("the result is an image; pixels(...) turns an image into a tensor"))
	case streams.Part:
		return nil, nil, 0, wrong(fmt.Errorf("the result is a part of type %q, not a tensor", v.ContentType()))
	case []byte:
		return nil, v, computeElementCount(spec.DataType, len(v)), nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, nil, 0, wrong(fmt.Errorf("the result cannot be encoded: %w", err))
	}
	data, length, err := util.ConvertTensorData(encoded, spec.DataType)
	if err != nil {
		return nil, nil, 0, wrong(fmt.Errorf("failed to convert tensor data: %w", err))
	}
	return nil, data, length, nil
}

// carriedTensors returns, by input name, the tensors msg carries for the
// inputs of the model: a named part with the name of an input and, when the
// content of the event is itself a tensor, that tensor for the input of the
// same name (or for the only input of the model).
func carriedTensors(msg streams.Event, specs []TensorSpec) map[string]*payload.Tensor {
	var carried map[string]*payload.Tensor
	use := func(name string, tensor *payload.Tensor) {
		if carried == nil {
			carried = make(map[string]*payload.Tensor)
		}
		carried[name] = tensor
	}
	named := streams.NamedParts(msg)
	for _, spec := range specs {
		if tensor, ok := named[spec.Name].(*payload.Tensor); ok {
			use(spec.Name, tensor)
		}
	}
	if main, ok := streams.MainPart(msg).(*payload.Tensor); ok {
		for _, spec := range specs {
			if main.Name() == spec.Name || len(specs) == 1 {
				use(spec.Name, main)
				break
			}
		}
	}
	return carried
}

// tensorShape returns the shape to send for a tensor of shape actual given
// the configured shape of the input:
//
//   - actual, when it agrees with the configured shape (same number of
//     dimensions, equal where the configuration is not -1);
//   - actual with a leading 1, when the configured shape has one dimension
//     more in front, 1 or -1: a batch of one;
//   - the configured shape, when it has no -1 and holds exactly the elements
//     of the tensor (a reshape). A configured shape with -1 that disagrees
//     with the tensor is not used to reshape it: a gray image must not
//     become a colour image a third as wide.
//
// Otherwise it returns actual and false: the tensor knows its shape better
// than the configuration does.
func tensorShape(configured, actual []int64) (shape []int64, fits bool) {
	agrees := func(configured, actual []int64) bool {
		if len(configured) != len(actual) {
			return false
		}
		for i, dim := range configured {
			if dim != -1 && dim != actual[i] {
				return false
			}
		}
		return true
	}
	if agrees(configured, actual) {
		return actual, true
	}
	if len(configured) == len(actual)+1 && (configured[0] == 1 || configured[0] == -1) && agrees(configured[1:], actual) {
		return append([]int64{1}, actual...), true
	}
	elements, capacity := int64(1), int64(1)
	for _, dim := range actual {
		elements *= dim
	}
	for _, dim := range configured {
		if dim <= 0 {
			return actual, false
		}
		capacity *= dim
	}
	if len(configured) > 0 && capacity == elements {
		return slices.Clone(configured), true
	}
	return actual, false
}

// outputTensors returns the output tensors of a response as named parts, by
// output name. An output that cannot be represented as a tensor part is left
// out; it is still in the response document.
func outputTensors(response *pb.ModelInferResponse) map[string]streams.Part {
	var parts map[string]streams.Part
	for i, output := range response.Outputs {
		if output.Name == "" {
			continue
		}
		var raw []byte
		switch {
		case output.Contents != nil:
			var ok bool
			if raw, ok = rawContents(output.Datatype, output.Contents); !ok {
				continue
			}
		case i < len(response.RawOutputContents):
			raw = response.RawOutputContents[i]
		default:
			continue
		}
		tensor, err := payload.NewTensor(output.Name, output.Datatype, output.Shape, raw)
		if err != nil {
			continue
		}
		if parts == nil {
			parts = make(map[string]streams.Part)
		}
		parts[output.Name] = tensor
	}
	return parts
}

// rawContents returns the typed contents of a tensor in the protocol's raw
// form: elements of the size of the data type, in little-endian byte order.
func rawContents(datatype string, contents *pb.InferTensorContents) ([]byte, bool) {
	switch strings.ToUpper(datatype) {
	case "BOOL":
		raw := make([]byte, len(contents.BoolContents))
		for i, v := range contents.BoolContents {
			if v {
				raw[i] = 1
			}
		}
		return raw, true
	case "INT8":
		raw := make([]byte, len(contents.IntContents))
		for i, v := range contents.IntContents {
			raw[i] = byte(int8(v))
		}
		return raw, true
	case "INT16":
		raw := make([]byte, 0, 2*len(contents.IntContents))
		for _, v := range contents.IntContents {
			raw = binary.LittleEndian.AppendUint16(raw, uint16(int16(v)))
		}
		return raw, true
	case "INT32":
		raw := make([]byte, 0, 4*len(contents.IntContents))
		for _, v := range contents.IntContents {
			raw = binary.LittleEndian.AppendUint32(raw, uint32(v))
		}
		return raw, true
	case "INT64":
		raw := make([]byte, 0, 8*len(contents.Int64Contents))
		for _, v := range contents.Int64Contents {
			raw = binary.LittleEndian.AppendUint64(raw, uint64(v))
		}
		return raw, true
	case "UINT8":
		raw := make([]byte, len(contents.UintContents))
		for i, v := range contents.UintContents {
			raw[i] = byte(v)
		}
		return raw, true
	case "UINT16":
		raw := make([]byte, 0, 2*len(contents.UintContents))
		for _, v := range contents.UintContents {
			raw = binary.LittleEndian.AppendUint16(raw, uint16(v))
		}
		return raw, true
	case "UINT32":
		raw := make([]byte, 0, 4*len(contents.UintContents))
		for _, v := range contents.UintContents {
			raw = binary.LittleEndian.AppendUint32(raw, v)
		}
		return raw, true
	case "UINT64":
		raw := make([]byte, 0, 8*len(contents.Uint64Contents))
		for _, v := range contents.Uint64Contents {
			raw = binary.LittleEndian.AppendUint64(raw, v)
		}
		return raw, true
	case "FP32":
		raw := make([]byte, 0, 4*len(contents.Fp32Contents))
		for _, v := range contents.Fp32Contents {
			raw = binary.LittleEndian.AppendUint32(raw, math.Float32bits(v))
		}
		return raw, true
	case "FP64":
		raw := make([]byte, 0, 8*len(contents.Fp64Contents))
		for _, v := range contents.Fp64Contents {
			raw = binary.LittleEndian.AppendUint64(raw, math.Float64bits(v))
		}
		return raw, true
	case "BYTES":
		var raw []byte
		for _, element := range contents.BytesContents {
			raw = binary.LittleEndian.AppendUint32(raw, uint32(len(element)))
			raw = append(raw, element...)
		}
		return raw, true
	}
	return nil, false
}

// buildInferRequest builds a ModelInferRequest from the input event
func (oic *OpenInferenceClient) buildInferRequest(msg streams.Event) (*pb.ModelInferRequest, error) {
	oic.getLogger().Debug("Building inference request",
		slog.Int("input_tensor_count", len(oic.conf.InputTensorSpec)),
		slog.Bool("has_templates", len(oic.conf.inputTemplateObjMap) > 0),
		slog.Bool("has_expressions", len(oic.conf.inputExprMap) > 0),
	)
	// Process input through expressions or templates if specified
	mapData := make(map[string][]byte)
	mapLen := make(map[string]int64)
	// mapShape holds the shape of the inputs that come as tensors, which
	// know their own.
	mapShape := make(map[string][]int64)
	useTensor := func(tensorSpec TensorSpec, tensor *payload.Tensor) error {
		if !strings.EqualFold(tensor.DataType(), tensorSpec.DataType) {
			return fmt.Errorf("input tensor '%s' is declared %s, the tensor to send is %s",
				tensorSpec.Name, strings.ToUpper(tensorSpec.DataType), tensor.DataType())
		}
		shape, fits := tensorShape(tensorSpec.Shape, tensor.Shape())
		if !fits {
			oic.shapeWarn.Do(func() {
				oic.getLogger().Warn("A tensor does not fit the configured shape of the input; sending the shape of the tensor",
					slog.String("tensor_name", tensorSpec.Name),
					slog.Any("configured_shape", tensorSpec.Shape),
					slog.Any("tensor_shape", tensor.Shape()))
			})
		}
		mapData[tensorSpec.Name] = tensor.Data()
		mapLen[tensorSpec.Name] = tensor.Elements()
		mapShape[tensorSpec.Name] = shape
		return nil
	}
	// The tensors the event carries for the inputs of the model: a named
	// part with the name of an input, or the content of the event itself.
	carried := carriedTensors(msg, oic.conf.InputTensorSpec)
	// convert each single tensor
	if len(oic.conf.inputTemplateObjMap) > 0 || len(oic.conf.inputExprMap) > 0 || len(carried) > 0 {
		for _, tensorSpec := range oic.conf.InputTensorSpec {
			if program := oic.conf.inputExprMap[tensorSpec.Name]; program != nil {
				tensor, data, length, err := tensorFromExpr(program, msg, tensorSpec)
				if err != nil {
					return nil, fmt.Errorf("input expression '%s': %w", tensorSpec.Name, err)
				}
				if tensor != nil {
					if err := useTensor(tensorSpec, tensor); err != nil {
						return nil, err
					}
					continue
				}
				oic.getLogger().Debug("Processed tensor via expression",
					slog.String("tensor_name", tensorSpec.Name),
					slog.String("datatype", tensorSpec.DataType),
					slog.Int64("element_count", length),
				)
				mapData[tensorSpec.Name] = data
				mapLen[tensorSpec.Name] = length
				continue
			}
			if tensor := carried[tensorSpec.Name]; tensor != nil && oic.conf.inputTemplateObjMap[tensorSpec.Name] == nil {
				if err := useTensor(tensorSpec, tensor); err != nil {
					return nil, err
				}
				continue
			}
			if oic.conf.inputTemplateObjMap[tensorSpec.Name] != nil {
				// data is a json representation of the input tensors, generated by applying the template to the input event
				strBody := string(msg.GetBody())
				oic.getLogger().Debug("Applying input template",
					slog.String("tensor_name", tensorSpec.Name),
					slog.String("input_body", strBody),
				)
				data, err := util.ConvertBody(msg.GetBody(), oic.conf.inputTemplateObjMap[tensorSpec.Name])
				strData := string(data)
				oic.getLogger().Debug("Processed input template",
					slog.String("tensor_name", tensorSpec.Name),
					slog.String("processed_data", strData),
				)
				if err != nil {
					return nil, fmt.Errorf("failed to process input template '%s': %w", tensorSpec.Name, err)
				}
				data, length, err := util.ConvertTensorData(data, tensorSpec.DataType)
				if err != nil {
					return nil, fmt.Errorf("failed to convert tensor data for '%s': %w", tensorSpec.Name, err)
				}
				oic.getLogger().Debug("Processed tensor via template",
					slog.String("tensor_name", tensorSpec.Name),
					slog.String("datatype", tensorSpec.DataType),
					slog.Int64("element_count", length),
				)
				mapData[tensorSpec.Name] = data
				mapLen[tensorSpec.Name] = length
			}
		}
		// no templates or expressions: consider a single tensor using raw body as input
	} else {
		// No templates: use raw body. Determine element count based on datatype
		if len(oic.conf.InputTensorSpec) == 0 {
			return nil, errors.New("no input tensor configured")
		}
		raw := msg.GetBody()
		name := oic.conf.InputTensorSpec[0].Name
		mapData[name] = raw
		// compute element count
		elemCount := computeElementCount(oic.conf.InputTensorSpec[0].DataType, len(raw))
		mapLen[name] = elemCount
		oic.getLogger().Debug("Using raw body as tensor input",
			slog.String("tensor_name", name),
			slog.String("datatype", oic.conf.InputTensorSpec[0].DataType),
			slog.Int("raw_bytes", len(raw)),
			slog.Int64("element_count", elemCount),
		)
	}

	// Build the inference request
	request := &pb.ModelInferRequest{
		ModelName:    oic.conf.ModelName,
		ModelVersion: oic.conf.ModelVersion,
		// The protocol's request id carries the event ID, so the inference
		// server's logs can be matched with servicegraph's.
		Id: string(msg.GetID()),
	}

	// Add parameters if specified. Their values were checked when the
	// configuration was parsed (see inferParameter).
	if len(oic.conf.Params) > 0 {
		request.Parameters = make(map[string]*pb.InferParameter, len(oic.conf.Params))
		for key, value := range oic.conf.Params {
			param, err := inferParameter(value)
			if err != nil {
				return nil, fmt.Errorf("parameter %q: %w", key, err)
			}
			request.Parameters[key] = param
		}
	}

	// Extract inputs from the tensor request
	for _, inputSpec := range oic.conf.InputTensorSpec {
		if shape := mapShape[inputSpec.Name]; shape != nil {
			request.Inputs = append(request.Inputs, &pb.ModelInferRequest_InferInputTensor{
				Name: inputSpec.Name, Datatype: inputSpec.DataType, Shape: shape,
			})
			continue
		}
		tensorInput, err := oic.buildInferInputTensor(mapLen[inputSpec.Name], inputSpec)
		if err != nil {
			return nil, err
		}
		request.Inputs = append(request.Inputs, tensorInput)
	}
	rawData := make([][]byte, len(oic.conf.InputTensorSpec))
	for i, inputSpec := range oic.conf.InputTensorSpec {
		rawData[i] = mapData[inputSpec.Name]
	}
	request.RawInputContents = rawData

	return request, nil
}

// buildInferInputTensor builds an InferInputTensor from a map
func (oic *OpenInferenceClient) buildInferInputTensor(length int64, inputSpec TensorSpec) (*pb.ModelInferRequest_InferInputTensor, error) {
	shape, ok := resolveShape(inputSpec.Shape, length)
	if !ok {
		// The data does not fit the configured shape: keep the historical
		// flat shape so existing pipelines continue to work, and say so.
		shape = []int64{1, length}
		oic.shapeWarn.Do(func() {
			oic.getLogger().Warn("Input data does not fit the configured tensor shape; sending a flat [1, N] shape",
				slog.String("tensor_name", inputSpec.Name),
				slog.Any("configured_shape", inputSpec.Shape),
				slog.Int64("element_count", length))
		})
	}
	tensor := &pb.ModelInferRequest_InferInputTensor{
		Name:     inputSpec.Name,
		Datatype: inputSpec.DataType,
		Shape:    shape,
	}
	return tensor, nil
}

// computeElementCount returns number of elements for the given dataType and raw byte length.
func computeElementCount(dataType string, byteLen int) int64 {
	switch strings.ToUpper(dataType) {
	case "BOOL", "INT8", "UINT8":
		return int64(byteLen)
	case "INT16", "UINT16", "FP16":
		if byteLen%2 != 0 {
			return int64(byteLen) // fallback to bytes
		}
		return int64(byteLen / 2)
	case "INT32", "UINT32", "FP32":
		if byteLen%4 != 0 {
			return int64(byteLen)
		}
		return int64(byteLen / 4)
	case "INT64", "UINT64", "FP64":
		if byteLen%8 != 0 {
			return int64(byteLen)
		}
		return int64(byteLen / 8)
	case "BYTES":
		// BYTES is treated as raw bytes length
		return int64(byteLen)
	default:
		return int64(byteLen)
	}
}

// REST request/response models (simplified per Open Inference REST spec)
type RESTInferInput struct {
	Name     string  `json:"name"`
	Datatype string  `json:"datatype"`
	Shape    []int64 `json:"shape,omitempty"`
	// Data contains the typed values for the input (arrays or base64 strings for BYTES)
	Data []interface{} `json:"data,omitempty"`
}

type RESTInferRequest struct {
	ModelName    string           `json:"model_name"`
	ModelVersion string           `json:"model_version,omitempty"`
	Parameters   map[string]any   `json:"parameters,omitempty"`
	Inputs       []RESTInferInput `json:"inputs,omitempty"`
}

type RESTInferOutput struct {
	Name              string        `json:"name"`
	Datatype          string        `json:"datatype,omitempty"`
	Shape             []int64       `json:"shape,omitempty"`
	Data              []interface{} `json:"data,omitempty"`
	RawOutputContents []string      `json:"raw_output_contents,omitempty"`
}

type RESTInferResponse struct {
	ModelName    string            `json:"model_name,omitempty"`
	ModelVersion string            `json:"model_version,omitempty"`
	Id           string            `json:"id,omitempty"`
	Outputs      []RESTInferOutput `json:"outputs,omitempty"`
}

// inferParameter converts a configured parameter value to an inference
// parameter. The protocol version used here has three parameter types:
// string, boolean and 64-bit integer. Whole numbers (however they were
// decoded: YAML and JSON give floating-point values) are sent as integers;
// other numbers, which the protocol cannot carry as such, are sent as their
// text form ("0.75"), which is how servers that accept fractional values
// expect them. Lists, maps and null are rejected.
func inferParameter(value any) (*pb.InferParameter, error) {
	str := func(s string) *pb.InferParameter {
		return &pb.InferParameter{ParameterChoice: &pb.InferParameter_StringParam{StringParam: s}}
	}
	integer := func(i int64) *pb.InferParameter {
		return &pb.InferParameter{ParameterChoice: &pb.InferParameter_Int64Param{Int64Param: i}}
	}
	number := func(f float64) (*pb.InferParameter, error) {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("value %v is not a finite number", f)
		}
		if f == math.Trunc(f) && math.Abs(f) < 1<<63 {
			return integer(int64(f)), nil
		}
		return str(strconv.FormatFloat(f, 'f', -1, 64)), nil
	}
	switch v := value.(type) {
	case string:
		return str(v), nil
	case bool:
		return &pb.InferParameter{ParameterChoice: &pb.InferParameter_BoolParam{BoolParam: v}}, nil
	case int:
		return integer(int64(v)), nil
	case int32:
		return integer(int64(v)), nil
	case int64:
		return integer(v), nil
	case float32:
		return number(float64(v))
	case float64:
		return number(v)
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return integer(i), nil
		}
		f, err := v.Float64()
		if err != nil {
			return nil, err
		}
		return number(f)
	}
	return nil, fmt.Errorf("unsupported value %v (%T): parameters must be strings, booleans or numbers", value, value)
}

// buildRESTRequestFromProto builds a REST request using the proto request as a source.
func buildRESTRequestFromProto(req *pb.ModelInferRequest) *RESTInferRequest {
	r := &RESTInferRequest{
		ModelName:    req.ModelName,
		ModelVersion: req.ModelVersion,
	}
	// The REST protocol carries parameters as JSON values of the same types
	// as the gRPC ones: string, boolean or integer.
	for k, v := range req.Parameters {
		if v == nil {
			continue
		}
		if r.Parameters == nil {
			r.Parameters = make(map[string]any, len(req.Parameters))
		}
		switch choice := v.GetParameterChoice().(type) {
		case *pb.InferParameter_StringParam:
			r.Parameters[k] = choice.StringParam
		case *pb.InferParameter_BoolParam:
			r.Parameters[k] = choice.BoolParam
		case *pb.InferParameter_Int64Param:
			r.Parameters[k] = choice.Int64Param
		}
	}

	// Inputs: include name/datatype/shape and populate Data from RawInputContents when available
	for i, in := range req.Inputs {
		input := RESTInferInput{
			Name:     in.Name,
			Datatype: in.Datatype,
			Shape:    in.Shape,
		}

		// If raw input bytes were provided, try to convert them to typed arrays
		if i < len(req.RawInputContents) {
			raw := req.RawInputContents[i]
			// For BYTES, send base64 string in data array
			if strings.ToUpper(in.Datatype) == "BYTES" {
				input.Data = []any{base64.StdEncoding.EncodeToString(raw)}
			} else {
				// Convert bytes to typed tensor values
				if v, err := util.BytesToTensor(in.Datatype, raw); err == nil {
					input.Data = convertToInterfaceSlice(v)
				} else {
					// fallback: send base64
					input.Data = []any{base64.StdEncoding.EncodeToString(raw)}
				}
			}
		}

		r.Inputs = append(r.Inputs, input)
	}

	return r
}

// convertRESTResponseToProto converts REST response into a protobuf ModelInferResponse
func convertRESTResponseToProto(rest *RESTInferResponse) *pb.ModelInferResponse {
	resp := &pb.ModelInferResponse{
		ModelName:    rest.ModelName,
		ModelVersion: rest.ModelVersion,
		Id:           rest.Id,
	}

	for _, out := range rest.Outputs {
		o := &pb.ModelInferResponse_InferOutputTensor{
			Name:     out.Name,
			Datatype: out.Datatype,
			Shape:    out.Shape,
		}

		// Prefer typed Data if present
		if len(out.Data) > 0 {
			// Convert interface slice to appropriate typed contents based on datatype
			contents := &pb.InferTensorContents{}
			switch strings.ToUpper(o.Datatype) {
			case "FP32":
				fp := make([]float32, len(out.Data))
				for i, v := range out.Data {
					// JSON numbers are float64 by default
					if num, ok := v.(float64); ok {
						fp[i] = float32(num)
					}
				}
				contents.Fp32Contents = fp
			case "FP64":
				fp := make([]float64, len(out.Data))
				for i, v := range out.Data {
					if num, ok := v.(float64); ok {
						fp[i] = num
					}
				}
				contents.Fp64Contents = fp
			case "INT32", "INT16", "INT8":
				ints := make([]int32, len(out.Data))
				for i, v := range out.Data {
					if num, ok := v.(float64); ok {
						ints[i] = int32(num)
					}
				}
				contents.IntContents = ints
			case "INT64":
				l := make([]int64, len(out.Data))
				for i, v := range out.Data {
					if num, ok := v.(float64); ok {
						l[i] = int64(num)
					}
				}
				contents.Int64Contents = l
			case "BYTES":
				b := make([][]byte, len(out.Data))
				for i, v := range out.Data {
					if s, ok := v.(string); ok {
						b[i] = []byte(s)
					}
				}
				contents.BytesContents = b
			default:
				// fallback: try to decode as floats
				fp := make([]float32, len(out.Data))
				for i, v := range out.Data {
					if num, ok := v.(float64); ok {
						fp[i] = float32(num)
					}
				}
				contents.Fp32Contents = fp
			}
			o.Contents = contents
		} else if len(out.RawOutputContents) > 0 {
			// Decode base64 raw outputs
			raw := make([][]byte, len(out.RawOutputContents))
			for i, s := range out.RawOutputContents {
				if b, err := base64.StdEncoding.DecodeString(s); err == nil {
					raw[i] = b
				}
			}
			resp.RawOutputContents = append(resp.RawOutputContents, raw...)
		}

		resp.Outputs = append(resp.Outputs, o)
	}

	return resp
}

// convertToInterfaceSlice converts supported slice types to []interface{} for JSON marshalling
func convertToInterfaceSlice(v any) []interface{} {
	switch s := v.(type) {
	case []bool:
		out := make([]interface{}, len(s))
		for i, v := range s {
			out[i] = v
		}
		return out
	case []int:
		out := make([]interface{}, len(s))
		for i, v := range s {
			out[i] = v
		}
		return out
	case []int16:
		out := make([]interface{}, len(s))
		for i, v := range s {
			out[i] = v
		}
		return out
	case []int32:
		out := make([]interface{}, len(s))
		for i, v := range s {
			out[i] = v
		}
		return out
	case []int64:
		out := make([]interface{}, len(s))
		for i, v := range s {
			out[i] = v
		}
		return out
	case []uint16:
		out := make([]interface{}, len(s))
		for i, v := range s {
			out[i] = v
		}
		return out
	case []uint32:
		out := make([]interface{}, len(s))
		for i, v := range s {
			out[i] = v
		}
		return out
	case []uint64:
		out := make([]interface{}, len(s))
		for i, v := range s {
			out[i] = v
		}
		return out
	case []float32:
		out := make([]interface{}, len(s))
		for i, v := range s {
			out[i] = float64(v)
		}
		return out
	case []float64:
		out := make([]interface{}, len(s))
		for i, v := range s {
			out[i] = v
		}
		return out
	case []string:
		out := make([]interface{}, len(s))
		for i, v := range s {
			out[i] = v
		}
		return out
	default:
		return nil
	}
}

// processResponse processes the inference response
func (oic *OpenInferenceClient) processResponse(ctx context.Context, response *pb.ModelInferResponse, statusCode int) (streams.Event, error) {
	return oic.processResponseFor(nil, ctx, response, statusCode)
}

// processResponseFor processes the inference response to the request made
// for msg (nil when the response is processed on its own). msg gives the
// output expression the origin of the event.
func (oic *OpenInferenceClient) processResponseFor(msg streams.Event, ctx context.Context, response *pb.ModelInferResponse, statusCode int) (streams.Event, error) {
	oic.getLogger().Debug("Processing inference response",
		slog.String("model_name", response.ModelName),
		slog.String("model_version", response.ModelVersion),
		slog.Int("output_count", len(response.Outputs)),
		slog.Bool("has_output_template", oic.conf.outputTemplateObj != nil),
	)
	// Convert response to JSON
	responseData := map[string]any{
		"model_name":    response.ModelName,
		"model_version": response.ModelVersion,
		"id":            response.Id,
		"outputs":       make([]map[string]any, 0),
	}

	// Process output tensors
	for i, output := range response.Outputs {
		outputMap := map[string]any{
			"name":     output.Name,
			"datatype": output.Datatype,
			"shape":    output.Shape,
		}

		// Extract data from contents or raw_output_contents
		if output.Contents != nil {
			outputMap["data"] = oic.extractTensorData(output.Datatype, output.Contents)
		} else if i < len(response.RawOutputContents) {
			// Use raw output contents
			raw := response.RawOutputContents[i]
			if elements, ok := decodeRawBytesTensor(output.Datatype, raw); ok {
				outputMap["data"] = elements
			} else {
				d, err := util.BytesToTensor(output.Datatype, raw)
				if err != nil {
					return nil, fmt.Errorf("failed to convert raw output contents: %w", err)
				}
				outputMap["data"] = d
			}
		}

		responseData["outputs"] = append(responseData["outputs"].([]map[string]any), outputMap)
	}

	// Marshal to JSON
	responseJSON, err := json.Marshal(responseData)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal response: %w", err)
	}

	// The output tensors also travel with the result as named parts, in
	// their raw form: a later node can use them without going through the
	// JSON document.
	tensors := outputTensors(response)
	withTensors := func(builder *streams.GenericEventBuilder) *streams.GenericEventBuilder {
		for name, tensor := range tensors {
			builder.AddPart(name, tensor)
		}
		return builder
	}

	// Apply the output expression or template if specified
	var finalData []byte
	if oic.conf.outputExpr != nil {
		// The expression sees the response document as the JSON body of an
		// event of this flow, and the output tensors as its parts.
		document, err := withTensors(streams.NewGenericEventBuilder(ctx)).
			WithBody(responseJSON).
			AddHeader("Content-Type", expr.ContentTypeJSON).
			WithStatus(statusCode).
			Build()
		if err != nil {
			return nil, err
		}
		var responseEvent streams.Event = document
		if msg != nil {
			responseEvent = streams.Inherit(document, msg)
		}
		result, err := oic.conf.outputExpr.EvalResult(responseEvent.GetContext(), expr.EventVars(responseEvent))
		if err != nil {
			return nil, fmt.Errorf("output_expr: %w", err)
		}
		// A typed part (an output tensor, say) is passed on as it is, not
		// serialized.
		builder := withTensors(streams.NewGenericEventBuilder(ctx)).WithStatus(statusCode)
		contentType := result.ContentType
		if result.Part != nil {
			builder.WithMainPart(result.Part)
			contentType = result.Part.ContentType()
		} else {
			builder.WithBody(result.Body)
		}
		if contentType != "" {
			builder.AddHeader("Content-Type", contentType)
		}
		return builder.Build()
	}
	if oic.conf.outputTemplateObj != nil {
		oic.getLogger().Debug("Applying output template", slog.Int("response_json_bytes", len(responseJSON)))
		finalData, err = util.ConvertBody(responseJSON, oic.conf.outputTemplateObj)
		if err != nil {
			return nil, fmt.Errorf("failed to process output template: %w", err)
		}
		oic.getLogger().Debug("Output template applied", slog.Int("final_data_bytes", len(finalData)))
	} else {
		finalData = responseJSON
	}
	// Create result event
	result, err := withTensors(streams.NewGenericEventBuilder(ctx)).
		WithBody(finalData).
		WithStatus(statusCode).
		Build()
	if err != nil {
		return nil, err
	}

	return result, nil
}

// decodeRawBytesTensor decodes a BYTES tensor from its raw representation.
// In raw_output_contents every element of a BYTES tensor is serialized as a
// 4-byte little-endian length followed by that many bytes (this is what
// Triton returns). ok is false when the datatype is not BYTES or the data is
// not framed that way; the caller then treats it as one opaque string, as
// before.
func decodeRawBytesTensor(datatype string, raw []byte) (elements []string, ok bool) {
	if !strings.EqualFold(datatype, "BYTES") || len(raw) < 4 {
		return nil, false
	}
	elements = []string{}
	for offset := 0; offset < len(raw); {
		if len(raw)-offset < 4 {
			return nil, false
		}
		length := int(binary.LittleEndian.Uint32(raw[offset : offset+4]))
		offset += 4
		if length > len(raw)-offset {
			return nil, false
		}
		elements = append(elements, string(raw[offset:offset+length]))
		offset += length
	}
	return elements, true
}

// extractTensorData extracts data from InferTensorContents based on datatype
func (oic *OpenInferenceClient) extractTensorData(datatype string, contents *pb.InferTensorContents) any {
	switch datatype {
	case "BOOL":
		return contents.BoolContents
	case "INT8", "INT16", "INT32":
		return contents.IntContents
	case "INT64":
		return contents.Int64Contents
	case "UINT8", "UINT16", "UINT32":
		return contents.UintContents
	case "UINT64":
		return contents.Uint64Contents
	case "FP32":
		return contents.Fp32Contents
	case "FP64":
		return contents.Fp64Contents
	case "BYTES":
		// convert [][]byte to []string
		strContents := make([]string, len(contents.BytesContents))
		for i, b := range contents.BytesContents {
			strContents[i] = string(b)
		}
		return strContents
	default:
		return nil
	}
}

// isRetryableGRPCError returns true for transient gRPC error codes that are
// safe to retry (Unavailable, DeadlineExceeded, ResourceExhausted).
func isRetryableGRPCError(err error) bool {
	if err == nil {
		return false
	}
	code := status.Code(err)
	return code == codes.Unavailable ||
		code == codes.DeadlineExceeded ||
		code == codes.ResourceExhausted
}

// createGRPCConnection creates a gRPC connection with the specified configuration.
// grpc.NewClient creates a lazily-connected client; the first RPC will trigger
// the actual TCP dial (controlled by the per-call timeout set in infer()).
func createGRPCConnection(conf Configuration, logger *slog.Logger) (*grpc.ClientConn, error) {
	logger.Debug("Creating gRPC client",
		slog.String("address", conf.Address),
		slog.String("model_name", conf.ModelName),
	)

	conn, err := grpc.NewClient(
		conf.Address,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create gRPC client: %w", err)
	}

	logger.Debug("gRPC client created", slog.String("address", conf.Address))
	return conn, nil
}

// init registers the OpenInference node processor
func init() {
	nodes.RegistrySingleton.Register("openinference", &OpenInferenceProcessor{})
}

// OpenInferenceProcessor handles node conversion and validation
type OpenInferenceProcessor struct {
	nodes.Converter
	nodes.Validator
}

// Convert creates an OpenInferenceClient from the node configuration
func (p *OpenInferenceProcessor) Convert(spec *model.NodeConfig) (streams.Flow, error) {
	var conf *Configuration
	if cached := spec.ConfigCache(); cached != nil {
		conf = (*cached).(*Configuration)
	} else {
		parsed, err := parseConfiguration(spec.Spec)
		if err != nil {
			return nil, err
		}
		conf = parsed
		spec.SetConfigCache(conf)
	}
	return NewOpenInferenceClient(*conf)
}

// NewFactory implements nodes.FactoryProvider: the node's configuration is
// parsed and its connection opened once, at start-up.
func (p *OpenInferenceProcessor) NewFactory(spec *model.NodeConfig) (nodes.Factory, error) {
	conf, err := parseConfiguration(spec.Spec)
	if err != nil {
		return nil, err
	}
	shared, err := newConnection(conf)
	if err != nil {
		return nil, err
	}
	name := spec.NodeName
	if name == "" {
		name = conf.ModelName
	}
	m := metrics.ForNode(name, "openinference")
	breaker := resilience.NewBreaker(conf.CircuitBreaker, func(state resilience.State) {
		m.BreakerState(int(state))
		shared.logger.Warn("Circuit breaker changed state", slog.String("state", state.String()))
	})
	if breaker != nil {
		// A new breaker is closed. The metric is process-wide, and would
		// otherwise keep the state of an earlier run of the same node.
		m.BreakerState(int(resilience.Closed))
	}
	return &factory{conf: conf, shared: shared, name: name, breaker: breaker, metrics: m}, nil
}

// Validate validates the node configuration
func (p *OpenInferenceProcessor) Validate(spec *model.NodeConfig) error {
	_, err := parseConfiguration(spec.Spec)
	return err
}
