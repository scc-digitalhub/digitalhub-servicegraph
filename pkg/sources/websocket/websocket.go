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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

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
	ready      atomic.Bool

	// conns counts the connection handlers still running; undrained is set
	// when one of them gave up waiting for its flow.
	conns     sync.WaitGroup
	undrained atomic.Bool
	// stopping is set when the source is shutting down and its connections
	// are being closed.
	stopping atomic.Bool
	// forced is closed when the stop budget has run out: connection handlers
	// stop waiting for their flows and finish at once, so none outlives the
	// source (and keeps using node resources the application then releases).
	forced chan struct{}
	// runCtx is the context the source runs with: building a connection's
	// flow gives up when it ends (see sources.FlowFactory).
	runCtx context.Context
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

// serve runs the WebSocket server until ctx is cancelled or the server fails.
//
// On cancellation it stops accepting connections and messages, waits - for at
// most the drain timeout - for every connection to deliver the results of the
// messages it already received, and closes it (close frame "going away").
// Connections still open after that are closed forcibly.
func (s *WSSource) serve(ctx context.Context, factory sources.FlowFactory) error {
	s.factory = factory
	serverPort := net.JoinHostPort(s.Conf.Host, strconv.Itoa(s.Conf.Port))

	s.connections = make(map[*websocket.Conn]bool)
	s.mutex = &sync.Mutex{}
	s.forced = make(chan struct{})
	s.runCtx = ctx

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
	s.addrMu.Unlock()
	s.ready.Store(true)
	defer s.ready.Store(false)
	s.logger.Info("WebSocket server started", slog.String("addr", s.ListenAddr()))

	serverErrors := make(chan error, 1)
	go func() {
		serverErrors <- server.Serve(ln)
	}()

	var serveErr error
	select {
	case err := <-serverErrors:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr = fmt.Errorf("websocket source: server error: %w", err)
		}
	case <-ctx.Done():
		s.ready.Store(false)
		s.logger.Info("Stopping: no new connections are accepted, closing the open ones")
		shutCtx, cancel := context.WithDeadline(context.Background(), sources.DrainDeadline(ctx))
		if err := server.Shutdown(shutCtx); err != nil {
			server.Close()
		}
		cancel()
	}

	s.closeConnections(sources.DrainRemaining(ctx))
	return serveErr
}

// closeConnections ends every client connection in order: no further message
// is read from it, the results of the messages it already sent are written
// back, then it is closed with a "going away" close frame (see
// handleConnection). Connections that have not finished after timeout are
// closed forcibly.
func (s *WSSource) closeConnections(timeout time.Duration) {
	s.mutex.Lock()
	// Set under the lock: reserveSlot checks it under the same lock, so no
	// connection is counted in s.conns after this point.
	s.stopping.Store(true)
	for conn := range s.connections {
		// Interrupts the pending read: the connection handler stops accepting
		// input and starts draining.
		_ = conn.SetReadDeadline(time.Now())
	}
	s.mutex.Unlock()

	finished := make(chan struct{})
	go func() {
		s.conns.Wait()
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(timeout):
		s.logger.Warn("Connections did not finish in time; closing them", slog.Duration("timeout", timeout))
		s.mutex.Lock()
		for conn := range s.connections {
			_ = conn.Close()
		}
		s.mutex.Unlock()
		// The handlers stop waiting for their flows, and writing to a closed
		// connection fails at once, so they end now; what they could not
		// deliver is lost.
		close(s.forced)
		s.undrained.Store(true)
		select {
		case <-finished:
		case <-time.After(time.Second):
			s.logger.Warn("Connection handlers did not finish after their connections were closed")
		}
	}
}

// Ready implements sources.ReadinessReporter: the source is ready while its
// listener is bound and it has not been asked to stop.
func (s *WSSource) Ready() bool {
	return s.ready.Load()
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

// Start serves connections in request/reply mode: every connection has a flow
// of its own, whose results are written back on that connection.
func (s *WSSource) Start(ctx context.Context, factory sources.FlowFactory) error {
	return s.serve(ctx, factory)
}

// StartAsync serves connections in asynchronous mode: every connection has a
// flow of its own, and all of them write to sink. The sink is closed, and its
// completion awaited (within the stop budget), once the source has stopped
// and every connection has drained.
func (s *WSSource) StartAsync(ctx context.Context, factory sources.FlowFactory, sink streams.Sink) error {
	s.sink = &sink
	err := s.serve(ctx, factory)
	if s.undrained.Load() {
		// A connection's flow may still be writing to the sink: closing it
		// now would break that flow.
		s.logger.Warn("Not closing the output sink: some connections did not drain")
		return err
	}
	// Bounded by the stop budget: a sink still trying to deliver (a
	// WebSocket sink reconnecting) is aborted when it is spent.
	sources.AwaitSink(ctx, sink, s.logger)
	return err
}

func (s *WSSource) wsHandler(w http.ResponseWriter, r *http.Request) {
	// Reserve a connection slot before upgrading so the capacity limit holds
	// under concurrent handshakes and a rejected client gets a proper reply.
	// The slot also counts the connection in s.conns, before the upgrade:
	// once the source is stopping no connection can be added, so the
	// shutdown cannot miss one that is still completing its handshake.
	if !s.reserveSlot() {
		if s.stopping.Load() {
			http.Error(w, "server shutting down", http.StatusServiceUnavailable)
			return
		}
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
		s.conns.Done()
		s.logger.Error("Error upgrading:", slog.Any("error", err))
		return
	}
	if s.Conf.MaxMessageSize > 0 {
		conn.SetReadLimit(s.Conf.MaxMessageSize)
	}

	s.mutex.Lock()
	s.connections[conn] = true
	if s.stopping.Load() {
		// The shutdown started during the handshake: like the other
		// connections, this one takes no more input.
		_ = conn.SetReadDeadline(time.Now())
	}
	s.mutex.Unlock()

	go func() {
		defer s.conns.Done()
		s.handleConnection(conn)
	}()
}

// reserveSlot claims a connection slot and counts the connection in s.conns;
// it fails when the capacity is reached or the source is stopping.
func (s *WSSource) reserveSlot() bool {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if s.stopping.Load() || s.active >= s.Conf.Capacity {
		return false
	}
	s.active++
	s.conns.Add(1)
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

	flowDone, err := s.factory.GenerateFlow(s.runCtx, extension.NewChanSource(input), sink)
	if err != nil {
		// The flow could not be built (for example a node could not reach
		// its service): tell the client and close the connection.
		s.logger.Error("Could not build the processing flow", slog.Any("error", err))
		_ = conn.WriteMessage(websocket.TextMessage,
			errorMessage(streams.NewErrorEventWithMessage(context.Background(),
				"The pipeline could not be started: "+err.Error(), http.StatusBadGateway)))
		_ = conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseInternalServerErr, "pipeline could not be started"),
			time.Now().Add(time.Second))
		// Nothing reads this connection's output channel any more.
		if reply, ok := sink.(*extension.ReplySink); ok {
			close(reply.Out)
		} else {
			close(sink.In())
		}
		<-outputDone
		_ = conn.Close()
		s.releaseSlot(conn)
		return
	}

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
		select {
		case input <- event:
		case <-s.forced: // the flow does not take input and the stop budget is spent
		}
	}
	s.logger.Info("Input processing closed")

	// Closing the input lets the per-connection flow drain and terminate.
	close(input)
	// Give in-flight results a bounded time to be written back, then close
	// the connection and free its slot.
	drained := false
	timer := time.NewTimer(connectionDrainTimeout)
	select {
	case <-flowDone:
		drained = true
	case <-timer.C:
		s.logger.Warn("The connection's flow did not finish in time; its results are lost",
			slog.Duration("timeout", connectionDrainTimeout))
	case <-s.forced:
	}
	timer.Stop()
	if drained {
		select {
		case <-outputDone:
		case <-s.forced:
		}
	} else {
		s.undrained.Store(true)
	}
	if s.stopping.Load() {
		// Everything owed to the client has been written: tell it why the
		// connection ends.
		_ = conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseGoingAway, "server shutting down"),
			time.Now().Add(time.Second))
	}
	_ = conn.Close()
	s.releaseSlot(conn)
}

// connectionDrainTimeout bounds how long a closing connection waits for the
// results of messages it already submitted.
const connectionDrainTimeout = 5 * time.Second

func (s *WSSource) logReadEnd(err error) {
	if s.stopping.Load() {
		s.logger.Info("Connection no longer read: the source is stopping")
		return
	}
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
			} else {
				body := message.GetBody()
				err = conn.WriteMessage(frameType(message.GetContentType(), body), body)
			}
		case string:
			err = conn.WriteMessage(websocket.TextMessage, []byte(message))
		case []byte:
			err = conn.WriteMessage(frameType("", message), message)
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

// frameType gives the kind of WebSocket message a result is sent as. A text
// message must hold UTF-8, and clients close the connection on one that does
// not (browsers do), so only textual content (text, JSON, XML, or no content
// type) that is valid UTF-8 is sent as text. Everything else, such as a
// picture, audio or a tensor, is sent as a binary message.
func frameType(contentType string, body []byte) int {
	mediaType, _, _ := strings.Cut(contentType, ";")
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	textual := mediaType == "" ||
		strings.HasPrefix(mediaType, "text/") ||
		mediaType == "application/json" || strings.HasSuffix(mediaType, "+json") ||
		mediaType == "application/xml" || strings.HasSuffix(mediaType, "+xml")
	if textual && utf8.Valid(body) {
		return websocket.TextMessage
	}
	return websocket.BinaryMessage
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
	if conf.MaxMessageSize < 0 {
		return nil, fmt.Errorf("invalid max_message_size: %d", conf.MaxMessageSize)
	}
	withDefaults := NewConfiguration(port, conf.Capacity)
	withDefaults.Host = strings.TrimSpace(conf.Host)
	if conf.MaxMessageSize > 0 {
		withDefaults.MaxMessageSize = conf.MaxMessageSize
	}
	return withDefaults, nil
}
