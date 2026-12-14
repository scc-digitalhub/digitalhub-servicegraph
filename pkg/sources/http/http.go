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
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/extension"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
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
	server     *http.Server
}

func (s *HTTPSource) init(factory sources.FlowFactory, handleHttp func(w http.ResponseWriter, r *http.Request)) error {
	s.factory = factory

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	// Create server with timeouts
	serverPort := net.JoinHostPort(s.Conf.Host, strconv.Itoa(s.Conf.Port))

	mux := http.NewServeMux()
	withOtel := util.IsOTelTracingEnabled()
	if withOtel {
		// Set up OpenTelemetry.
		otelShutdown, err := util.SetupOTelSDK(ctx)
		if err != nil {
			return err
		}
		defer func() {
			err = errors.Join(err, otelShutdown(context.Background()))
		}()
		mux.Handle("/", otelhttp.NewHandler(http.HandlerFunc(handleHttp), "HTTPSource"))
		s.logger.Info("OpenTelemetry instrumentation enabled for HTTP source")
	} else {
		mux.HandleFunc("/", handleHttp)
		s.logger.Info("OpenTelemetry instrumentation disabled for HTTP source")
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
		return fmt.Errorf("http source: failed to listen on %s: %w", serverPort, err)
	}
	s.mu.Lock()
	s.listenAddr = ln.Addr().String()
	s.server = server
	s.mu.Unlock()
	s.logger.Info("Server is starting", slog.String("addr", s.listenAddr))

	// Channel to listen for errors coming from the server
	serverErrors := make(chan error, 1)

	// Start server
	go func() {
		serverErrors <- server.Serve(ln)
	}()

	// Channel to listen for interrupt signals
	shutdown := make(chan os.Signal, 1)
	signal.Notify(shutdown, os.Interrupt, syscall.SIGTERM)

	// Block until we receive a signal or server error
	select {
	case err := <-serverErrors:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("http source: server error: %w", err)
		}

	case sig := <-shutdown:
		s.logger.Info("Received signal, starting shutdown", slog.Any("signal", sig))

		// Create context with timeout for shutdown
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		// Gracefully shutdown the server
		if err := server.Shutdown(shutCtx); err != nil {
			s.logger.Warn("Error during server shutdown", slog.Any("error", err))
			server.Close()
		}
	}
	return nil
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

// Stop gracefully shuts down the underlying HTTP server. Safe to call before
// the server has started (it is a no-op in that case). Implements the
// sources.Stoppable interface.
func (s *HTTPSource) Stop(ctx context.Context) error {
	s.mu.RLock()
	srv := s.server
	s.mu.RUnlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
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

func (s *HTTPSource) Start(factory sources.FlowFactory) error {
	return s.init(factory, s.handleHttp)
}

func (s *HTTPSource) handleHttp(w http.ResponseWriter, r *http.Request) {
	// Validate method
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "Only POST method is allowed")
		return
	}

	// Create context with timeout
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(s.Conf.ProcessTimeout)*time.Second)
	defer cancel()

	// Create channels for processing. The output channel is buffered so a
	// result that arrives after the handler gave up (timeout, client gone)
	// does not block the flow, which can then terminate when the input closes.
	inputChan := make(chan any)
	outputChan := make(chan any, 1)

	// Ensure the per-request flow terminates
	defer close(inputChan)

	// Start the processor
	go chainProcessor(inputChan, outputChan, s.factory)

	// Read request event
	event, err := NewHTTPEvent(r, s.Conf.MaxInputSize)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Failed to read request body")
		return
	}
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

func (s *HTTPSource) StartAsync(factory sources.FlowFactory, sink streams.Sink) error {
	// Publish the input channel before the flow goroutine and the HTTP server
	// start, so neither can observe it unset.
	input := make(chan any)
	s.input = input
	go func() {
		factory.GenerateFlow(
			extension.NewChanSource(input),
			sink,
		)
	}()
	return s.init(factory, s.handleHttpAsync)
}

func (s *HTTPSource) handleHttpAsync(w http.ResponseWriter, r *http.Request) {
	// Validate method
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "Only POST method is allowed")
		return
	}

	// Create context with timeout
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(s.Conf.ProcessTimeout)*time.Second)
	defer cancel()

	newCtx := context.Background()
	tracer := otel.GetTracerProvider().Tracer("")
	spanCtx, _ := tracer.Start(newCtx, "HTTPSourceAsync")

	// Read request event
	event, err := NewHTTPEventAsync(spanCtx, r, s.Conf.MaxInputSize)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Failed to read request body")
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
		writeError(w, http.StatusGatewayTimeout, "Processing timeout")
		return
	}

	// Acknowledge receipt
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ack"))
}

func chainProcessor(input chan any, output chan any, factory sources.FlowFactory) {

	// A ReplySink also receives error events, so the waiting caller is told
	// about a failure.
	factory.GenerateFlow(
		extension.NewChanSource(input),
		extension.NewReplySink(output),
	)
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
