// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package websocket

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
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/extension"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

type WSSource struct {
	factory     sources.FlowFactory
	Conf        *Configuration
	connections map[*websocket.Conn]bool
	active      int // connection slots in use (guarded by mutex)
	mutex       *sync.Mutex
	logger      *slog.Logger
	sink        *streams.Sink

	// listenAddr is populated once the underlying TCP listener is bound.
	addrMu     sync.RWMutex
	listenAddr string
	server     *http.Server
}

// Upgrader is used to upgrade HTTP connections to WebSocket connections.
var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool {
		return true
	},
}

func NewWSSource(conf *Configuration) *WSSource {
	source := &WSSource{}
	source.Conf = conf
	source.logger = slog.Default()
	source.logger = source.logger.With(slog.Group("source",
		slog.String("name", "websocket"),
		slog.String("type", "source")))

	return source
}

func (s *WSSource) init(factory sources.FlowFactory) error {
	s.factory = factory
	serverPort := net.JoinHostPort(s.Conf.Host, strconv.Itoa(s.Conf.Port))

	s.connections = make(map[*websocket.Conn]bool)
	s.mutex = &sync.Mutex{}

	// Per-instance mux and server (avoid http.DefaultServeMux which causes
	// duplicate-handler panics when WSSource is instantiated more than once).
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", s.wsHandler)
	server := &http.Server{
		Addr:    serverPort,
		Handler: mux,
	}

	// Bind the listener up front so a bind failure is returned synchronously
	// (lets tests use port 0 and discover the actual port via ListenAddr()).
	ln, err := net.Listen("tcp", serverPort)
	if err != nil {
		return fmt.Errorf("websocket source: failed to listen on %s: %w", serverPort, err)
	}
	s.addrMu.Lock()
	s.listenAddr = ln.Addr().String()
	s.server = server
	s.addrMu.Unlock()
	s.logger.Info("WebSocket server started", slog.String("addr", s.listenAddr))

	serverErrors := make(chan error, 1)
	go func() {
		serverErrors <- server.Serve(ln)
	}()

	shutdown := make(chan os.Signal, 1)
	signal.Notify(shutdown, os.Interrupt, syscall.SIGTERM)

	select {
	case err := <-serverErrors:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("websocket source: server error: %w", err)
		}
	case sig := <-shutdown:
		s.logger.Info("Received signal, starting shutdown", slog.Any("signal", sig))
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutCtx); err != nil {
			s.logger.Warn("Error during server shutdown", slog.Any("error", err))
			server.Close()
		}
	}
	return nil
}

// ListenAddr returns the address the underlying listener is bound to.
func (s *WSSource) ListenAddr() string {
	s.addrMu.RLock()
	defer s.addrMu.RUnlock()
	return s.listenAddr
}

// Port returns the TCP port the source is listening on.
func (s *WSSource) Port() int {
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

// Stop gracefully shuts down the underlying HTTP server. Implements
// sources.Stoppable.
func (s *WSSource) Stop(ctx context.Context) error {
	s.addrMu.RLock()
	srv := s.server
	s.addrMu.RUnlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

func (s *WSSource) Start(factory sources.FlowFactory) error {
	return s.init(factory)
}

func (s *WSSource) StartAsync(factory sources.FlowFactory, sink streams.Sink) error {
	s.sink = &sink
	return s.init(factory)
}

func (s *WSSource) wsHandler(w http.ResponseWriter, r *http.Request) {
	// Reserve a connection slot before upgrading so the capacity limit holds
	// under concurrent handshakes and a rejected client gets a proper reply.
	if !s.reserveSlot() {
		s.logger.Warn("Capacity limit reached, rejecting connection",
			slog.Int("capacity", s.Conf.Capacity),
			slog.String("remote", r.RemoteAddr))
		http.Error(w, "connection capacity reached", http.StatusServiceUnavailable)
		return
	}

	// Upgrade the HTTP connection to a WebSocket connection
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.releaseSlot(nil)
		s.logger.Error("Error upgrading:", slog.Any("error", err))
		return
	}

	s.mutex.Lock()
	s.connections[conn] = true
	s.mutex.Unlock()

	go s.handleConnection(conn)
}

// reserveSlot claims one of the Capacity connection slots.
func (s *WSSource) reserveSlot() bool {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if s.active >= s.Conf.Capacity {
		return false
	}
	s.active++
	return true
}

// releaseSlot frees a connection slot and forgets the connection (if any).
func (s *WSSource) releaseSlot(conn *websocket.Conn) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if conn != nil {
		delete(s.connections, conn)
	}
	if s.active > 0 {
		s.active--
	}
}

func (s *WSSource) handleConnection(conn *websocket.Conn) {
	input := make(chan any)
	var sink streams.Sink
	// outputDone is closed once everything the flow produced for this
	// connection has been written back (request/reply mode only).
	outputDone := make(chan struct{})
	if s.sink == nil {
		output := make(chan any)
		// A ReplySink also receives error events, so the client is told
		// about a failure instead of getting no answer.
		sink = extension.NewReplySink(output)
		go func() {
			defer close(outputDone)
			s.handleOutput(conn, output)
		}()
	} else {
		// The output sink is shared by all connections: the per-connection
		// flow must not close it when this connection goes away.
		sink = newSharedSinkRef(*s.sink)
		close(outputDone)
	}

	go func() {
		s.factory.GenerateFlow(
			extension.NewChanSource(input),
			sink,
		)
	}()

	s.logger.Info("Start processing input")
	for {
		messageType, message, err := conn.ReadMessage()
		if err != nil {
			s.logReadEnd(err)
			break
		}

		event, err := NewSocketEvent(context.Background(), message, messageType)
		if err != nil {
			s.logReadEnd(err)
			break
		}
		input <- event
	}
	s.logger.Info("Input processing closed")

	// Closing the input lets the per-connection flow drain and terminate.
	close(input)
	// Give in-flight results a bounded time to be written back, then close
	// the connection and free its slot.
	select {
	case <-outputDone:
	case <-time.After(connectionDrainTimeout):
	}
	_ = conn.Close()
	s.releaseSlot(conn)
}

// connectionDrainTimeout bounds how long a closing connection waits for the
// results of messages it already submitted.
const connectionDrainTimeout = 5 * time.Second

func (s *WSSource) logReadEnd(err error) {
	if websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway, websocket.CloseNoStatusReceived) {
		s.logger.Info("Connection closed by client", slog.Any("reason", err))
		return
	}
	s.logger.Error("Error reading message:", slog.Any("error", err))
}

func (s *WSSource) handleOutput(conn *websocket.Conn, output chan any) {
	s.logger.Info("Start processing output")

	failed := false
	for msg := range output {
		if failed {
			// The connection is gone; keep draining so the flow can finish.
			continue
		}
		var err error
		switch message := msg.(type) {
		case SocketEvent:
			err = conn.WriteMessage(message.messageType, message.body)
		case *SocketEvent:
			err = conn.WriteMessage(message.messageType, message.body)
		case streams.Event:
			if streams.IsError(message) {
				err = conn.WriteMessage(websocket.TextMessage, errorMessage(message))
			} else if strings.EqualFold("application/octet-stream", message.GetContentType()) {
				err = conn.WriteMessage(websocket.BinaryMessage, message.GetBody())
			} else {
				err = conn.WriteMessage(websocket.TextMessage, message.GetBody())
			}
		case string:
			err = conn.WriteMessage(websocket.TextMessage, []byte(message))
		case []byte:
			err = conn.WriteMessage(websocket.TextMessage, message)
		default:
			s.logger.Error("Unsuppported message type")
		}

		if err != nil {
			s.logger.Error("Error processing message:", slog.Any("error", err))
			failed = true
		}
	}
	s.logger.Info("Output processing closed")
}

// errorMessage renders an error event as the text message sent to the client:
//
//	{"status": <code>, "error": <message or upstream error object>}
//
// A WebSocket message has no status line, so the status travels in the body.
func errorMessage(ev streams.Event) []byte {
	var detail any
	if err := json.Unmarshal(streams.ErrorBody(ev), &detail); err != nil {
		detail = string(ev.GetBody())
	}
	// Unwrap {"error": X} so the envelope is not nested.
	if obj, ok := detail.(map[string]any); ok && len(obj) == 1 {
		if inner, has := obj["error"]; has {
			detail = inner
		}
	}
	out, _ := json.Marshal(map[string]any{
		"status": streams.ErrorStatus(ev),
		"error":  detail,
	})
	return out
}

// sharedSinkRef lets a per-connection flow write to a sink shared by all
// connections: closing the ref (which a flow does when its input ends) stops
// the forwarding but leaves the shared sink open for the other connections.
type sharedSinkRef struct {
	in   chan any
	done chan struct{}
}

func newSharedSinkRef(target streams.Sink) *sharedSinkRef {
	ref := &sharedSinkRef{in: make(chan any), done: make(chan struct{})}
	go func() {
		defer close(ref.done)
		for e := range ref.in {
			target.In() <- e
		}
	}()
	return ref
}

func (r *sharedSinkRef) In() chan<- any   { return r.in }
func (r *sharedSinkRef) AwaitCompletion() { <-r.done }

func init() {
	sources.RegistrySingleton.Register("websocket", &WebSocketProcessor{})
}

type WebSocketProcessor struct {
	sources.Converter
	sources.Validator
}

func (c *WebSocketProcessor) Convert(input model.InputSpec) (sources.Source, error) {
	conf, err := parseConfiguration(input.Spec)
	if err != nil {
		return nil, err
	}
	return NewWSSource(conf), nil
}

func (c *WebSocketProcessor) Validate(input model.InputSpec) error {
	_, err := parseConfiguration(input.Spec)
	return err
}

// parseConfiguration is the single entry point turning a source spec into a
// Configuration: decode (strict), validate, apply defaults. Both Validate and
// Convert use it so they always agree.
//
// An omitted port means the documented default (8080); an explicit "port: 0"
// asks the OS for a free port. An omitted capacity means the default (10).
func parseConfiguration(spec map[string]any) (*Configuration, error) {
	conf := &Configuration{}
	if err := util.Convert(spec, conf); err != nil {
		return nil, err
	}
	if conf.Port < 0 || conf.Port > 65535 {
		return nil, fmt.Errorf("invalid port number: %d", conf.Port)
	}
	if conf.Capacity < 0 {
		return nil, fmt.Errorf("invalid capacity: %d", conf.Capacity)
	}
	if _, set := spec["capacity"]; set && conf.Capacity == 0 {
		return nil, fmt.Errorf("invalid capacity: %d", conf.Capacity)
	}
	port := conf.Port
	if _, set := spec["port"]; !set {
		port = defaultServerPort
	}
	withDefaults := NewConfiguration(port, conf.Capacity)
	withDefaults.Host = strings.TrimSpace(conf.Host)
	return withDefaults, nil
}
