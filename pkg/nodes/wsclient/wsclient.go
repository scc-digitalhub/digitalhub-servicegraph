// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package wsclient

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	ws "github.com/gorilla/websocket"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// Verify WebSocketClient satisfies the Flow interface.
var _ streams.Flow = (*WebSocketClient)(nil)

// Message represents a WebSocket message container.
// Message types are defined in [RFC 6455], section 11.8.
//
// [RFC 6455]: https://www.rfc-editor.org/rfc/rfc6455.html#section-11.8
type Message struct {
	MsgType int
	Payload []byte
}

type WebSocketClient struct {
	conf       Configuration
	in         chan any
	out        chan any
	connection *ws.Conn
	mu         sync.RWMutex // protects connection during reconnect
	// reconnMu lets one goroutine at a time replace the connection: the read
	// loop and the writer can both see it fail, and must not each dial a new
	// one (each closing the other's).
	reconnMu sync.Mutex
	closing  atomic.Bool // set when the input has ended and the session is being closed
	logger   *slog.Logger
	// ctx bounds dialling and tells forward that the session is over; it is
	// cancelled when the input ends or the read loop stops.
	ctx    context.Context
	cancel context.CancelFunc
	// sinkDone is closed when the read loop (sink) has finished and the
	// output is closed.
	sinkDone chan struct{}
}

// NewWebSocketClient creates a new WebSocketClient, dialling with exponential
// backoff according to conf.MaxRetries / conf.RetryBackoffMs.
// Returns an error if the initial connection cannot be established.
func NewWebSocketClient(conf Configuration) (*WebSocketClient, error) {
	return newWebSocketClient(context.Background(), context.Background(), conf)
}

// newWebSocketClient creates a session that lasts until the node's input
// ends or life ends (the node's factory aborts it). The first connection
// attempt also gives up when create ends: the request the flow is built for
// has timed out, or the application is stopping.
func newWebSocketClient(life, create context.Context, conf Configuration) (*WebSocketClient, error) {
	ctx, cancel := context.WithCancel(life)

	logger := slog.Default().With(slog.Group("connector",
		slog.String("name", "websocket"),
		slog.String("type", "node"),
		slog.String("url", conf.URL)))

	initialBackoff := time.Duration(conf.RetryBackoffMs) * time.Millisecond
	dialCtx, dialCancel := context.WithCancel(ctx)
	stopWatching := context.AfterFunc(create, dialCancel)
	conn, err := dialWithBackoff(dialCtx, logger, &conf, conf.MaxRetries, initialBackoff)
	stopWatching()
	dialCancel()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("websocket: failed to connect to %s: %w", conf.URL, err)
	}

	wsClient := &WebSocketClient{
		conf:       conf,
		in:         make(chan any),
		out:        make(chan any),
		logger:     logger,
		ctx:        ctx,
		cancel:     cancel,
		connection: conn,
		sinkDone:   make(chan struct{}),
	}

	go wsClient.stream()
	go wsClient.sink()

	return wsClient, nil
}

// dialWithBackoff attempts to connect to url, retrying up to maxRetries times
// (0 = no retry, -1 = unlimited) with doubling backoff starting at initialBackoff.
func dialWithBackoff(ctx context.Context, logger *slog.Logger, conf *Configuration, maxRetries int, initialBackoff time.Duration) (*ws.Conn, error) {
	if initialBackoff <= 0 {
		initialBackoff = time.Second
	}
	backoff := initialBackoff
	url, err := conf.dialURL()
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}
	header := conf.dialHeader()

	for attempt := 1; ; attempt++ {
		conn, err := util.DialWebSocket(ctx, nil, url, header)
		if err == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Check retry limit: 0 = single attempt only (no retry).
		if maxRetries == 0 || (maxRetries > 0 && attempt > maxRetries) {
			return nil, fmt.Errorf("failed to connect after %d attempt(s): %w", attempt, err)
		}
		logger.Warn("WebSocket dial failed, retrying",
			slog.Int("attempt", attempt),
			slog.Duration("backoff", backoff),
			slog.Any("error", err))
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// reconnect replaces failed, the connection the caller saw fail, with a fresh
// dial, using the same backoff policy as the initial connection. If failed
// has already been replaced (the other goroutine reconnected first), the
// current connection is kept.
func (wsc *WebSocketClient) reconnect(failed *ws.Conn) error {
	wsc.reconnMu.Lock()
	defer wsc.reconnMu.Unlock()
	wsc.mu.RLock()
	current := wsc.connection
	wsc.mu.RUnlock()
	if current != failed {
		return nil
	}
	initialBackoff := time.Duration(wsc.conf.RetryBackoffMs) * time.Millisecond
	conn, err := dialWithBackoff(wsc.ctx, wsc.logger, &wsc.conf, wsc.conf.MaxRetries, initialBackoff)
	if err != nil {
		return err
	}
	wsc.mu.Lock()
	if wsc.closing.Load() || wsc.ctx.Err() != nil {
		// The input ended, or the session was aborted, while dialling: the
		// session is over, and nothing else will close this connection.
		wsc.mu.Unlock()
		_ = conn.Close()
		return errors.New("the session is over")
	}
	old := wsc.connection
	wsc.connection = conn
	wsc.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	wsc.logger.Info("WebSocket reconnected successfully")
	return nil
}

// abort ends the session at once: dialling and reconnection stop, and the
// connection is closed. Inputs still to come become error events.
func (wsc *WebSocketClient) abort() {
	wsc.cancel()
	wsc.mu.RLock()
	conn := wsc.connection
	wsc.mu.RUnlock()
	if conn != nil {
		_ = conn.Close()
	}
}

// Via asynchronously streams data to the given Flow and returns it.
func (wsc *WebSocketClient) Via(flow streams.Flow) streams.Flow {
	go wsc.transmit(flow)
	return flow
}

// To streams data to the given Sink and blocks until the Sink has completed
// processing all data.
func (wsc *WebSocketClient) To(sink streams.Sink) {
	wsc.transmit(sink)
	sink.AwaitCompletion()
}

// Out returns the output channel of the WebSocketClient operator.
func (wsc *WebSocketClient) Out() <-chan any {
	return wsc.out
}

// In returns the input channel of the WebSocketClient operator.
func (wsc *WebSocketClient) In() chan<- any {
	return wsc.in
}

func (wsc *WebSocketClient) transmit(inlet streams.Inlet) {
	for element := range wsc.Out() {
		inlet.In() <- element
	}
	close(inlet.In())
}

// closeGrace is how long the remote endpoint has, after the node's input
// closed, to deliver what it still owes and acknowledge the close.
const closeGrace = 5 * time.Second

// stream reads from the input channel and forwards each element over the
// WebSocket connection. Error events are passed through without sending.
//
// When the input closes the session is over: the node tells the remote
// endpoint (normal closure) and closes the connection once the endpoint has
// answered or closeGrace has passed. That ends sink; stream then closes the
// output, so the flow the node belongs to can complete. stream is the only
// goroutine that closes the output, after both writers to it (itself and
// sink) are done.
func (wsc *WebSocketClient) stream() {
	for element := range wsc.in {
		wsc.forward(element)
	}

	// Mark the session as closing under the lock, so that a reconnection in
	// progress either has already installed its connection (closed below) or
	// sees the flag and gives up; cancelling ctx stops any dialling.
	wsc.mu.Lock()
	wsc.closing.Store(true)
	conn := wsc.connection
	wsc.mu.Unlock()
	wsc.cancel()

	if conn != nil {
		_ = conn.WriteControl(ws.CloseMessage,
			ws.FormatCloseMessage(ws.CloseNormalClosure, ""), time.Now().Add(time.Second))
	}
	// A well-behaved endpoint answers the close and sink returns at once; this
	// bounds the wait for one that does not.
	timer := time.AfterFunc(closeGrace, func() {
		wsc.mu.RLock()
		current := wsc.connection
		wsc.mu.RUnlock()
		if current != nil {
			_ = current.Close()
		}
	})
	<-wsc.sinkDone
	timer.Stop()
	close(wsc.out)
}

// forward handles one input element. A panic costs that element, not the
// worker.
func (wsc *WebSocketClient) forward(element any) {
	defer func() {
		if r := recover(); r != nil {
			wsc.logger.Error("Element dropped after a panic", slog.Any("panic", r))
		}
	}()
	// Pass error events downstream without forwarding over the wire.
	if ev, ok := element.(streams.Event); ok && ev.GetStatus() >= 400 {
		wsc.logger.Debug("Passing through error event",
			slog.Int("status", ev.GetStatus()))
		wsc.out <- element
		return
	}
	if wsc.ctx.Err() != nil {
		// The session is over (the remote endpoint is gone, or the node was
		// aborted): the element cannot be sent, which is reported like any
		// failed send. The output stays open until the input ends.
		wsc.out <- streams.NewErrorEventFrom(streams.NewEventFrom(streams.ExtractContext(element), element),
			wsc.conf.failure(errors.New("the session with the service is closed")), http.StatusBadGateway)
		return
	}
	// An element that cannot be sent becomes an error event for it: the
	// failure is reported like any node's, and an ensemble joining this
	// node's results by arrival order learns that no reply will come for it.
	var body []byte
	if wsc.conf.inExpr != nil {
		in := streams.NewEventFrom(streams.ExtractContext(element), element)
		var err error
		body, _, err = wsc.conf.inExpr.EvalEvent(in)
		if err != nil {
			wsc.logger.Error("error evaluating input expression", slog.Any("error", err))
			wsc.out <- streams.NewErrorEventFrom(in, wsc.conf.failure(fmt.Errorf("input_expr: %w", err)), expr.Status(err))
			return
		}
	} else {
		var err error
		body, err = util.ConvertBody(element, wsc.conf.inTemplateObj)
		if err != nil {
			wsc.logger.Error("error processing input template", slog.Any("error", err))
			wsc.out <- streams.NewErrorEventFrom(streams.NewEventFrom(streams.ExtractContext(element), element),
				wsc.conf.failure(fmt.Errorf("input template: %w", err)), http.StatusInternalServerError)
			return
		}
	}
	if err := wsc.forwardMessage(streams.NewEventFrom(wsc.ctx, body)); err != nil {
		wsc.logger.Error("Failed to forward message", slog.Any("error", err))
		wsc.out <- streams.NewErrorEventFrom(streams.NewEventFrom(streams.ExtractContext(element), element),
			wsc.conf.failure(err), http.StatusBadGateway)
	}
}

// sink reads messages arriving from the remote WebSocket endpoint and pushes
// them to the output channel. It reconnects automatically on unexpected errors
// when MaxRetries != 0.
func (wsc *WebSocketClient) sink() {
	defer func() {
		wsc.cancel()
		wsc.mu.RLock()
		conn := wsc.connection
		wsc.mu.RUnlock()
		if conn != nil {
			_ = conn.Close()
		}
		wsc.logger.Info("WebSocket sink closed")
		close(wsc.sinkDone)
	}()

	for {
		wsc.mu.RLock()
		conn := wsc.connection
		wsc.mu.RUnlock()

		messageType, payload, err := conn.ReadMessage()
		if err != nil {
			// Normal / expected close — exit cleanly.
			if ws.IsCloseError(err, ws.CloseNormalClosure, ws.CloseGoingAway) {
				wsc.logger.Info("WebSocket connection closed normally")
				return
			}
			// The node itself is closing the session (its input ended).
			if wsc.closing.Load() {
				wsc.logger.Debug("WebSocket session closed after the input ended")
				return
			}
			wsc.logger.Warn("WebSocket read error", slog.Any("error", err))
			// Attempt reconnect if configured.
			if wsc.conf.MaxRetries == 0 {
				wsc.logger.Error("Reconnects disabled (max_retries=0), closing sink")
				return
			}
			if reconErr := wsc.reconnect(conn); reconErr != nil {
				wsc.logger.Error("Reconnect failed, closing sink", slog.Any("error", reconErr))
				return
			}
			continue
		}
		if messageType == ws.CloseMessage {
			wsc.logger.Info("Received WebSocket CloseMessage")
			return
		}
		// The message is a new event with a context of its own: wsc.ctx ends
		// with the session, and the event must outlive it downstream.
		if wsc.conf.outExpr != nil {
			// A message has no content type: the expression sees JSON when
			// the message is a JSON object or array, and text or bytes
			// otherwise (see expr.DecodeBody).
			message := streams.NewEventFrom(context.Background(), payload)
			result, err := wsc.conf.outExpr.EvalResult(message.GetContext(), expr.EventVars(message))
			if err != nil {
				// The message is not dropped silently: it becomes an error
				// event, as a failed expression does in any node.
				wsc.logger.Warn("error evaluating output expression", slog.Any("error", err))
				wsc.out <- streams.NewErrorEventFrom(message, wsc.conf.failure(fmt.Errorf("output_expr: %w", err)), expr.Status(err))
				continue
			}
			// A typed part (an image, say) is passed on as it is, not
			// serialized.
			builder := streams.NewGenericEventBuilder(context.Background()).WithStatus(http.StatusOK)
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
			event, err := builder.Build()
			if err != nil {
				wsc.logger.Error("error creating the event of a message", slog.Any("error", err))
				wsc.out <- streams.NewErrorEventFrom(message, wsc.conf.failure(err), http.StatusInternalServerError)
				continue
			}
			wsc.out <- event
			continue
		}
		message := streams.NewEventFrom(context.Background(), payload)
		payloadObj, err := util.ConvertBody(payload, wsc.conf.outTemplateObj)
		if err != nil {
			// As for an output expression, the message becomes an error
			// event; the status is that of a failed input template.
			wsc.logger.Warn("error processing output template", slog.Any("error", err))
			wsc.out <- streams.NewErrorEventFrom(message, wsc.conf.failure(fmt.Errorf("output template: %w", err)), http.StatusInternalServerError)
			continue
		}
		wsc.out <- streams.NewEventFrom(context.Background(), payloadObj)
	}
}

// forwardMessage writes event body over the WebSocket connection.
// On write failure it triggers one reconnect attempt and retries the write once.
func (wsc *WebSocketClient) forwardMessage(event streams.Event) error {
	body := event.GetBody()

	wsc.mu.RLock()
	conn := wsc.connection
	wsc.mu.RUnlock()

	err := conn.WriteMessage(wsc.conf.MsgType, body)
	if err == nil {
		return nil
	}
	wsc.logger.Warn("WebSocket write failed, attempting reconnect before retry", slog.Any("error", err))

	if wsc.conf.MaxRetries == 0 {
		return fmt.Errorf("write failed and reconnects disabled: %w", err)
	}
	if reconErr := wsc.reconnect(conn); reconErr != nil {
		return fmt.Errorf("write failed and reconnect unsuccessful: %w", reconErr)
	}
	// One retry after successful reconnect.
	wsc.mu.RLock()
	conn = wsc.connection
	wsc.mu.RUnlock()
	if retryErr := conn.WriteMessage(wsc.conf.MsgType, body); retryErr != nil {
		return fmt.Errorf("write failed after reconnect: %w", retryErr)
	}
	return nil
}

func init() {
	nodes.RegistrySingleton.Register("websocket", &WSProcessor{})
}

type WSProcessor struct {
	nodes.Converter
	nodes.Validator
}

// NewFactory implements nodes.FactoryProvider. The factory keeps track of
// the node's live sessions, so that Close (called when the application's run
// ends, after its flows have drained or its stop budget is spent) can abort
// them: a session still reconnecting, with max_retries: -1, gives up.
func (c *WSProcessor) NewFactory(spec *model.NodeConfig) (nodes.Factory, error) {
	conf, err := parseConfiguration(spec.Spec)
	if err != nil {
		return nil, err
	}
	conf.name = spec.NodeName
	ctx, cancel := context.WithCancel(context.Background())
	return &wsFactory{conf: conf, ctx: ctx, cancel: cancel, live: map[*WebSocketClient]struct{}{}}, nil
}

// wsFactory creates the sessions (flows) of one WebSocket node. Every
// session lives under ctx, so that Abort also stops a session still making
// its first connection.
type wsFactory struct {
	conf   *Configuration
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	live   map[*WebSocketClient]struct{}
	closed bool
}

var _ nodes.Aborter = (*wsFactory)(nil)

func (f *wsFactory) NewFlow(ctx context.Context) (streams.Flow, error) {
	f.mu.Lock()
	closed := f.closed
	f.mu.Unlock()
	if closed {
		return nil, f.conf.failure(errors.New("the application has stopped"))
	}
	client, err := newWebSocketClient(f.ctx, ctx, *f.conf)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		client.abort()
		return client, nil
	}
	f.live[client] = struct{}{}
	f.mu.Unlock()
	go func() {
		<-client.sinkDone
		f.mu.Lock()
		delete(f.live, client)
		f.mu.Unlock()
	}()
	return client, nil
}

// Abort ends the sessions still open, including those still making their
// first connection, and refuses new ones.
func (f *wsFactory) Abort() {
	f.mu.Lock()
	f.closed = true
	live := make([]*WebSocketClient, 0, len(f.live))
	for client := range f.live {
		live = append(live, client)
	}
	f.mu.Unlock()
	f.cancel()
	for _, client := range live {
		client.abort()
	}
}

// Close aborts the sessions still open (see Abort).
func (f *wsFactory) Close() error {
	f.Abort()
	return nil
}

func (c *WSProcessor) Convert(spec *model.NodeConfig) (streams.Flow, error) {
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
	named := *conf
	named.name = spec.NodeName
	return NewWebSocketClient(named)
}

func (c *WSProcessor) Validate(spec *model.NodeConfig) error {
	_, err := parseConfiguration(spec.Spec)
	return err
}
