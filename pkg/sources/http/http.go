// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/extension"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

type HTTPSource struct {
	Conf    *Configuration
	factory sources.FlowFactory
	logger  *slog.Logger
	input   chan any

	// listenAddr is populated once the underlying TCP listener is bound.
	// Tests that use port 0 read this to discover the OS-assigned port.
	mu         sync.RWMutex
	listenAddr string
	ready      atomic.Bool
}

// serve runs the HTTP server until ctx is cancelled or the server fails.
//
// On cancellation the server stops accepting connections and waits, for at
// most the drain timeout, for the requests in progress. drained reports
// whether every request handler had returned when serve returned.
func (s *HTTPSource) serve(ctx context.Context, factory sources.FlowFactory, handleHttp func(w http.ResponseWriter, r *http.Request)) (drained bool, err error) {
	s.factory = factory

	// Create server with timeouts
	serverPort := net.JoinHostPort(s.Conf.Host, strconv.Itoa(s.Conf.Port))

	mux := http.NewServeMux()
	// The tracing SDK is set up by the application; the source only
	// instruments its handler when tracing is on.
	if util.IsOTelTracingEnabled() {
		mux.Handle("/", otelhttp.NewHandler(http.HandlerFunc(handleHttp), "HTTPSource"))
		s.logger.Info("OpenTelemetry instrumentation enabled for HTTP source")
	} else {
		mux.HandleFunc("/", handleHttp)
		s.logger.Debug("OpenTelemetry instrumentation disabled for HTTP source")
	}

	server := &http.Server{
		Addr:         serverPort,
		ReadTimeout:  time.Duration(s.Conf.ReadTimeout) * time.Second,
		WriteTimeout: time.Duration(s.Conf.WriteTimeout) * time.Second,
		Handler:      mux,
	}

	// Bind the listener up front so a bind failure is returned synchronously
	// (avoids log.Fatalf from a goroutine and lets tests use port 0).
	ln, err := net.Listen("tcp", serverPort)
	if err != nil {
		return true, fmt.Errorf("http source: failed to listen on %s: %w", serverPort, err)
	}
	s.mu.Lock()
	s.listenAddr = ln.Addr().String()
	s.mu.Unlock()
	s.ready.Store(true)
	defer s.ready.Store(false)
	s.logger.Info("Server is starting", slog.String("addr", s.ListenAddr()))

	// Channel to listen for errors coming from the server
	serverErrors := make(chan error, 1)

	// Start server
	go func() {
		serverErrors <- server.Serve(ln)
	}()

	// Block until the context is cancelled or the server fails
	select {
	case err := <-serverErrors:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return true, fmt.Errorf("http source: server error: %w", err)
		}
		return true, nil

	case <-ctx.Done():
		s.ready.Store(false)
		s.logger.Info("Stopping: no new requests are accepted, waiting for the requests in progress")

		shutCtx, cancel := context.WithDeadline(context.Background(), sources.DrainDeadline(ctx))
		defer cancel()

		// Gracefully shutdown the server
		if err := server.Shutdown(shutCtx); err != nil {
			s.logger.Warn("Requests still in progress were interrupted", slog.Any("error", err))
			server.Close()
			return false, nil
		}
		return true, nil
	}
}

// Ready implements sources.ReadinessReporter: the source is ready while its
// listener is bound and it has not been asked to stop.
func (s *HTTPSource) Ready() bool {
	return s.ready.Load()
}

// ListenAddr returns the address the underlying listener is bound to.
// It is populated once init() begins serving; it is empty before then.
// Useful for tests that bind to port 0.
func (s *HTTPSource) ListenAddr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.listenAddr
}

// Port returns the TCP port the source is listening on, parsed from ListenAddr.
func (s *HTTPSource) Port() int {
	addr := s.ListenAddr()
	if addr == "" {
		return 0
	}
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(p)
	return n
}

func NewHTTPSource(conf *Configuration) *HTTPSource {
	source := &HTTPSource{}
	source.Conf = conf
	source.logger = slog.Default()
	source.logger = source.logger.With(slog.Group("source",
		slog.String("name", "http"),
		slog.String("type", "source")))

	return source
}

// Start serves requests in request/reply mode: every request gets a flow of
// its own (flows are cheap; the nodes' connections are shared), so requests
// are processed concurrently. Stopping waits for the requests in progress.
func (s *HTTPSource) Start(ctx context.Context, factory sources.FlowFactory) error {
	_, err := s.serve(ctx, factory, s.handleHttp)
	return err
}

func (s *HTTPSource) handleHttp(w http.ResponseWriter, r *http.Request) {
	// Validate method
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "Only POST method is allowed")
		return
	}

	// The event's time budget starts now, before the body is read: a slow
	// upload uses part of it (see streams.BudgetStart).
	ctx, cancel := streams.WithTimeBudget(r.Context(), time.Duration(s.Conf.ProcessTimeout)*time.Second)
	defer cancel()

	// Create channels for processing. The output channel is buffered so a
	// result that arrives after the handler gave up (timeout, client gone)
	// does not block the flow, which can then terminate when the input closes.
	inputChan := make(chan any)
	outputChan := make(chan any, 1)

	// Read request event. Its context carries the processing deadline, so
	// the services called for it are given up on when process_timeout
	// expires, and a node's circuit breaker counts that as the service's
	// failure.
	event, err := NewHTTPEventAsync(ctx, r, s.Conf.MaxInputSize)
	if err != nil {
		writeReadError(w, err, s.Conf.MaxInputSize)
		return
	}

	// Build the flow for this request. A ReplySink also receives error
	// events, so a failure is reported to the caller.
	if _, err := s.factory.GenerateFlow(ctx,
		extension.NewChanSource(inputChan),
		extension.NewReplySink(outputChan),
	); err != nil {
		s.logger.Error("Could not build the processing flow", slog.Any("error", err))
		status := http.StatusBadGateway
		if ctx.Err() != nil {
			// A node could not open its session within process_timeout.
			status = http.StatusGatewayTimeout
		}
		writeError(w, status, "The pipeline could not be started: "+err.Error())
		return
	}
	// When the handler returns the request is over: closing the input lets
	// the per-request flow finish, and whatever it still produces (results
	// after the first, a result that arrives after a timeout) is discarded,
	// so the flow is never left blocked on a reply nobody reads.
	defer func() {
		close(inputChan)
		go discardReplies(outputChan)
	}()
	// Give the event its ID now (rather than when it enters the flow) so every
	// reply, including a timeout, can tell the caller which event it was.
	streams.Admit(event)
	w.Header().Set(streams.EventIDHeader, string(event.GetID()))
	util.AddRequestToSpan(r.Context(), event.GetBody(), event.GetContentType())

	// Send data for processing
	select {
	case inputChan <- event:
	case <-ctx.Done():
		writeError(w, http.StatusGatewayTimeout, "Processing timeout")
		return
	}

	// Wait for the processing result. Failures arrive on the same channel as
	// error events (see extension.ReplySink) and are reported to the caller
	// with their status instead of leaving it waiting for the timeout.
	select {
	case result, ok := <-outputChan:
		if !ok {
			writeError(w, http.StatusBadGateway, "The pipeline completed without producing a response")
			return
		}
		s.writeMessage(r.Context(), w, result)
	case <-ctx.Done():
		writeError(w, http.StatusGatewayTimeout, "Processing timeout")
	}
}

// discardReplies consumes a request's remaining results until its flow closes
// the channel. Only the first result of a request is returned to the caller.
func discardReplies(replies <-chan any) {
	for range replies {
	}
}

// writeReadError answers a request whose body could not be read.
func writeReadError(w http.ResponseWriter, err error, limit int64) {
	if errors.Is(err, ErrBodyTooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("Request body is larger than the limit of %d bytes", limit))
		return
	}
	writeError(w, http.StatusBadRequest, "Failed to read request body")
}

// writeError replies with the given status and a JSON body {"error": "<msg>"},
// the same shape used for pipeline failures.
func writeError(w http.ResponseWriter, status int, msg string) {
	body, _ := json.Marshal(map[string]string{"error": msg})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// writeMessage writes the pipeline result as the HTTP response.
//
// A successful event is returned with status 200. An error event (status >=
// 400) is returned with its own status - the status of the upstream service
// that failed, or 502/504 when the service could not be reached - and a JSON
// body (see streams.ErrorBody).
//
// Only allow-listed event headers are copied to the response (see
// Configuration.ResponseHeaders); Content-Length is always computed from the
// body actually written.
func (s *HTTPSource) writeMessage(ctx context.Context, w http.ResponseWriter, msg any) {
	status := http.StatusOK
	contentType := "application/json"
	var body []byte

	switch v := msg.(type) {
	case streams.Event:
		for k, val := range v.GetHeaders() {
			if s.Conf.forwardsResponseHeader(k) {
				w.Header().Set(k, val)
			}
		}
		if streams.IsError(v) {
			status = streams.ErrorStatus(v)
			body = streams.ErrorBody(v)
		} else {
			body = v.GetBody()
			contentType = v.GetContentType()
		}
	case []byte:
		contentType = "application/octet-stream"
		body = v
	case string:
		contentType = "text/plain"
		body = []byte(v)
	default:
		s.logger.Warn("Received unsupported message type", slog.String("type", fmt.Sprintf("%T", v)))
		writeError(w, http.StatusBadGateway, "The pipeline produced an unsupported response type")
		return
	}

	util.AddResponseToSpan(ctx, body, contentType)

	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// StartAsync serves requests in asynchronous mode: every request is
// acknowledged as soon as its event has entered the single flow that feeds
// sink. Stopping waits for the requests in progress, then closes the flow's
// input and waits for the acknowledged events to reach the sink.
func (s *HTTPSource) StartAsync(ctx context.Context, factory sources.FlowFactory, sink streams.Sink) error {
	// The flow is built before the server starts: a failure is returned
	// instead of surfacing at the first request.
	input := make(chan any)
	s.input = input
	flowDone, err := factory.GenerateFlow(ctx, extension.NewChanSource(input), sink)
	if err != nil {
		return fmt.Errorf("http source: %w", err)
	}

	drained, err := s.serve(ctx, factory, s.handleHttpAsync)
	if !drained {
		// A handler may still be handing its event to the flow: the input
		// cannot be closed safely, so the flow is abandoned.
		s.logger.Warn("Not draining the flow: requests were still in progress")
		return err
	}
	close(input)
	sources.WaitDrained(flowDone, sources.DrainRemaining(ctx), s.logger)
	return err
}

func (s *HTTPSource) handleHttpAsync(w http.ResponseWriter, r *http.Request) {
	// Validate method
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "Only POST method is allowed")
		return
	}

	// The event's time budget starts now, before the body is read: a slow
	// upload uses part of it (see streams.BudgetStart).
	ctx, cancel := streams.WithTimeBudget(r.Context(), time.Duration(s.Conf.ProcessTimeout)*time.Second)
	defer cancel()

	// The event outlives the request, so its span is not a child of the
	// request's context; it continues the caller's trace (if the request
	// carries one) and is ended when the event leaves the flow.
	parent := otel.GetTextMapPropagator().Extract(context.Background(), propagation.HeaderCarrier(r.Header))
	tracer := otel.GetTracerProvider().Tracer("servicegraph/source/http")
	spanCtx, span := tracer.Start(parent, "HTTPSourceAsync")

	// Read request event
	event, err := NewHTTPEventAsync(spanCtx, r, s.Conf.MaxInputSize)
	if err != nil {
		span.End() // the event never enters the flow, which would end it
		writeReadError(w, err, s.Conf.MaxInputSize)
		return
	}

	// The acknowledgement tells the caller the ID under which the event is
	// processed (and under which a failure would appear in the error log).
	streams.Admit(event)
	w.Header().Set(streams.EventIDHeader, string(event.GetID()))
	util.AddRequestToSpan(spanCtx, event.GetBody(), event.GetContentType())

	// Send data for processing
	select {
	case s.input <- event:
	case <-ctx.Done():
		span.End() // the event never enters the flow, which would end it
		writeError(w, http.StatusGatewayTimeout, "Processing timeout")
		return
	}

	// Acknowledge receipt
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ack"))
}

func init() {
	sources.RegistrySingleton.Register("http", &HTTPSourceProcessor{})
}

type HTTPSourceProcessor struct {
	sources.Converter
	sources.Validator
}

func (c *HTTPSourceProcessor) Convert(input model.InputSpec) (sources.Source, error) {
	conf, err := parseConfiguration(input.Spec)
	if err != nil {
		return nil, err
	}
	return NewHTTPSource(conf), nil
}

func (c *HTTPSourceProcessor) Validate(input model.InputSpec) error {
	_, err := parseConfiguration(input.Spec)
	return err
}
