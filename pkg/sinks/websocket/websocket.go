// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package websocket

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	ws "github.com/gorilla/websocket"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// Sink represents a WebSocket sink connector.
type WebSocketSink struct {
	conf   Configuration
	dialer *ws.Dialer
	// connection is replaced by process (connect); connMu guards it against
	// Abort, which closes it from another goroutine.
	connMu     sync.Mutex
	connection *ws.Conn
	// lost is closed by the connection's reader when the connection ends
	// (the peer closed it or it broke).
	lost chan struct{}
	in   chan any
	// ctx ends when the sink is aborted (Abort, called when the
	// application's stop budget is spent): from then on it does not wait to
	// reconnect (a dial, its handshake included, or a backoff in progress is
	// interrupted), so it finishes even when the peer is gone for good.
	ctx    context.Context
	cancel context.CancelFunc

	done   chan struct{}
	logger *slog.Logger
}

var (
	_ streams.Sink    = (*WebSocketSink)(nil)
	_ streams.Aborter = (*WebSocketSink)(nil)
)

// NewWebSocketSink creates and returns a new [WebSocketSink] using the default dialer.
func NewWebSocketSink(conf Configuration) (*WebSocketSink, error) {
	return NewWebSocketSinkWithDialer(conf, ws.DefaultDialer)
}

// NewWebSocketSinkWithDialer returns a new [WebSocketSink] using the provided dialer.
func NewWebSocketSinkWithDialer(conf Configuration, dialer *ws.Dialer) (*WebSocketSink, error) {
	logger := slog.Default()
	logger = logger.With(slog.Group("connector",
		slog.String("name", "websocket"),
		slog.String("type", "sink")))

	ctx, cancel := context.WithCancel(context.Background())
	sink := &WebSocketSink{
		conf:   conf,
		dialer: dialer,
		in:     make(chan any),
		ctx:    ctx,
		cancel: cancel,
		done:   make(chan struct{}),
		logger: logger,
	}
	// create a new client connection
	if err := sink.connect(); err != nil {
		cancel()
		return nil, fmt.Errorf("failed to dial: %w", err)
	}

	// begin processing upstream data
	go sink.process()

	return sink, nil
}

// connect dials the endpoint and starts reading from the new connection.
// Nothing the endpoint sends is used, but reading is what processes its
// control frames (ping, close) and notices that the connection has gone.
func (s *WebSocketSink) connect() error {
	target, err := s.conf.dialURL()
	if err != nil {
		return fmt.Errorf("invalid url: %w", err)
	}
	conn, err := util.DialWebSocket(s.ctx, s.dialer, target, s.conf.dialHeader())
	if err != nil {
		return err
	}
	lost := make(chan struct{})
	s.connMu.Lock()
	s.connection, s.lost = conn, lost
	s.connMu.Unlock()
	go func() {
		defer close(lost)
		for {
			if _, _, err := conn.NextReader(); err != nil {
				return
			}
		}
	}()
	return nil
}

// reconnect replaces a lost connection, retrying with exponential backoff as
// configured by MaxRetries and RetryBackoffMs.
func (s *WebSocketSink) reconnect() error {
	_ = s.connection.Close()
	backoff := time.Duration(s.conf.RetryBackoffMs) * time.Millisecond
	if backoff <= 0 {
		backoff = time.Second
	}
	var err error
	for attempt := 1; s.conf.MaxRetries < 0 || attempt <= s.conf.MaxRetries; attempt++ {
		if err = s.connect(); err == nil {
			s.logger.Info("WebSocket sink reconnected", slog.Int("attempt", attempt))
			return nil
		}
		if s.ctx.Err() != nil {
			return errors.New("gave up reconnecting: the sink was aborted")
		}
		s.logger.Warn("WebSocket sink reconnection failed",
			slog.Int("attempt", attempt), slog.Duration("backoff", backoff), slog.Any("error", err))
		select {
		case <-time.After(backoff):
		case <-s.ctx.Done():
			return errors.New("gave up reconnecting: the sink was aborted")
		}
		backoff = min(backoff*2, 30*time.Second)
	}
	return fmt.Errorf("gave up reconnecting: %w", err)
}

// write sends one message. When the connection is lost and reconnection is
// configured, it reconnects and sends the message again, once.
func (s *WebSocketSink) write(payload []byte) error {
	// A connection the peer has closed may still accept a write (the
	// operating system buffers it) and lose it without an error. When the
	// reader has already seen the connection end, reconnect first.
	select {
	case <-s.lost:
		if s.conf.MaxRetries == 0 {
			return errors.New("the connection was closed by the peer and reconnection is disabled (max_retries: 0)")
		}
		s.logger.Warn("WebSocket sink connection lost, reconnecting")
		if err := s.reconnect(); err != nil {
			return err
		}
	default:
	}
	err := s.writeMessage(payload)
	if err == nil || s.conf.MaxRetries == 0 {
		return err
	}
	s.logger.Warn("WebSocket sink write failed, reconnecting", slog.Any("error", err))
	if reconnectErr := s.reconnect(); reconnectErr != nil {
		return reconnectErr
	}
	return s.writeMessage(payload)
}

// writeTimeout bounds one write: a peer that stops reading cannot hold the
// sink for ever (the write fails, and the sink reconnects if configured).
const writeTimeout = 10 * time.Second

func (s *WebSocketSink) writeMessage(payload []byte) error {
	if s.ctx.Err() != nil {
		return errors.New("the sink was aborted")
	}
	_ = s.connection.SetWriteDeadline(time.Now().Add(writeTimeout))
	return s.connection.WriteMessage(s.conf.MsgType, payload)
}

func (s *WebSocketSink) process() {
	defer close(s.done) // signal data processing completion
	defer s.cancel()

	for msg := range s.in {
		var err error
		switch message := msg.(type) {
		case streams.Event:
			err = s.write(message.GetBody())
		case string:
			err = s.write([]byte(message))
		case []byte:
			err = s.write(message)
		default:
			s.logger.Error("Unsupported message type",
				slog.String("type", fmt.Sprintf("%T", message)))
		}

		if err != nil {
			s.logger.Error("Message not delivered", slog.Any("error", err))
		}
	}

	s.logger.Info("Closing connector")
	_ = s.connection.WriteControl(ws.CloseMessage,
		ws.FormatCloseMessage(ws.CloseNormalClosure, ""), time.Now().Add(time.Second))
	if err := s.connection.Close(); err != nil {
		s.logger.Warn("Error in connection.Close", slog.Any("error", err))
	}
}

// In returns the input channel of the Sink connector.
func (s *WebSocketSink) In() chan<- any {
	return s.in
}

// Abort makes the sink give up: reconnection stops, the connection is closed
// (which also releases a write blocked on a peer that does not read), and
// the message being delivered and those still to come are discarded and
// logged. With max_retries: -1 reconnection otherwise goes on until Abort.
func (s *WebSocketSink) Abort() {
	s.cancel()
	s.connMu.Lock()
	conn := s.connection
	s.connMu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

// AwaitCompletion blocks until the Sink connector has completed
// processing all the received data.
func (s *WebSocketSink) AwaitCompletion() {
	<-s.done
}

func init() {
	sinks.RegistrySingleton.Register("websocket", &WebSocketProcessor{})
}

type WebSocketProcessor struct {
	sinks.Converter
	sinks.Validator
}

func (c *WebSocketProcessor) Convert(output model.OutputSpec) (streams.Sink, error) {
	conf, err := parseConfiguration(output.Spec)
	if err != nil {
		return nil, err
	}
	return NewWebSocketSink(*conf)
}

func (c *WebSocketProcessor) Validate(spec model.OutputSpec) error {
	_, err := parseConfiguration(spec.Spec)
	return err
}

// parseConfiguration is the single entry point turning a sink spec into a
// Configuration: decode (strict), validate, apply defaults. Both Validate and
// Convert use it so they always agree. An omitted msg_type means text (1).
func parseConfiguration(spec map[string]any) (*Configuration, error) {
	conf := &Configuration{}
	if err := util.Convert(spec, conf); err != nil {
		return nil, err
	}
	if conf.URL == "" {
		return nil, fmt.Errorf("url is required for websocket sink")
	}
	if conf.MsgType == 0 {
		conf.MsgType = ws.TextMessage
	}
	if conf.MsgType != ws.TextMessage && conf.MsgType != ws.BinaryMessage {
		return nil, fmt.Errorf("msg_type must be 1 (text) or 2 (binary) for websocket sink")
	}
	if conf.MaxRetries < -1 {
		return nil, fmt.Errorf("max_retries must be -1 (unlimited), 0 or positive for websocket sink")
	}
	if conf.RetryBackoffMs < 0 {
		return nil, fmt.Errorf("retry_backoff_ms must be non-negative for websocket sink")
	}
	parsed := conf
	conf = NewConfiguration(parsed.URL, parsed.Params, parsed.Headers, parsed.MsgType)
	conf.MaxRetries = parsed.MaxRetries
	conf.RetryBackoffMs = parsed.RetryBackoffMs
	if _, err := conf.dialURL(); err != nil {
		return nil, fmt.Errorf("invalid url for websocket sink: %w", err)
	}
	return conf, nil
}
