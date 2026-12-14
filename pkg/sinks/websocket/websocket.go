// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package websocket

import (
	"fmt"
	"log/slog"

	ws "github.com/gorilla/websocket"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// Sink represents a WebSocket sink connector.
type WebSocketSink struct {
	conf       Configuration
	connection *ws.Conn
	in         chan any

	done   chan struct{}
	logger *slog.Logger
}

var _ streams.Sink = (*WebSocketSink)(nil)

// NewWebSocketSink creates and returns a new [WebSocketSink] using the default dialer.
func NewWebSocketSink(conf Configuration) (*WebSocketSink, error) {
	return NewWebSocketSinkWithDialer(conf, ws.DefaultDialer)
}

// NewWebSocketSinkWithDialer returns a new [WebSocketSink] using the provided dialer.
func NewWebSocketSinkWithDialer(conf Configuration, dialer *ws.Dialer) (*WebSocketSink, error) {
	// create a new client connection
	target, err := conf.dialURL()
	if err != nil {
		return nil, fmt.Errorf("invalid url: %w", err)
	}
	conn, _, err := dialer.Dial(target, conf.dialHeader())
	if err != nil {
		return nil, fmt.Errorf("failed to dial: %w", err)
	}

	logger := slog.Default()
	logger = logger.With(slog.Group("connector",
		slog.String("name", "websocket"),
		slog.String("type", "sink")))

	sink := &WebSocketSink{
		conf:       conf,
		connection: conn,
		in:         make(chan any),
		done:       make(chan struct{}),
		logger:     logger,
	}

	// begin processing upstream data
	go sink.process()

	return sink, nil
}

func (s *WebSocketSink) process() {
	defer close(s.done) // signal data processing completion

	for msg := range s.in {
		var err error
		switch message := msg.(type) {
		case streams.Event:
			err = s.connection.WriteMessage(s.conf.MsgType, message.GetBody())
		case string:
			err = s.connection.WriteMessage(s.conf.MsgType, []byte(message))
		case []byte:
			err = s.connection.WriteMessage(s.conf.MsgType, message)
		default:
			s.logger.Error("Unsupported message type",
				slog.String("type", fmt.Sprintf("%T", message)))
		}

		if err != nil {
			s.logger.Error("Error processing message", slog.Any("error", err))
		}
	}

	s.logger.Info("Closing connector")
	if err := s.connection.Close(); err != nil {
		s.logger.Warn("Error in connection.Close", slog.Any("error", err))
	}
}

// In returns the input channel of the Sink connector.
func (s *WebSocketSink) In() chan<- any {
	return s.in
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
	conf = NewConfiguration(conf.URL, conf.Params, conf.Headers, conf.MsgType)
	if _, err := conf.dialURL(); err != nil {
		return nil, fmt.Errorf("invalid url for websocket sink: %w", err)
	}
	return conf, nil
}
