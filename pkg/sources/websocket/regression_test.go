// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package websocket

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"fmt"
	"github.com/gorilla/websocket"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"time"
)

func TestParseConfiguration_Defaults(t *testing.T) {
	conf, err := parseConfiguration(map[string]any{})
	if err != nil {
		t.Fatalf("port and capacity are optional: %v", err)
	}
	if conf.Port != 8080 || conf.Capacity != 10 {
		t.Errorf("expected port 8080 and capacity 10, got %+v", conf)
	}
	if _, err := parseConfiguration(map[string]any{"capacity": 0}); err == nil {
		t.Error("an explicit capacity of 0 must be rejected")
	}
}

func TestCapacitySlots(t *testing.T) {
	s := NewWSSource(NewConfiguration(0, 2))
	s.mutex = &sync.Mutex{}
	if !s.reserveSlot() || !s.reserveSlot() {
		t.Fatal("expected two free slots")
	}
	if s.reserveSlot() {
		t.Fatal("capacity limit not enforced")
	}
	s.releaseSlot(nil)
	if !s.reserveSlot() {
		t.Fatal("released slot must be reusable")
	}
}

func TestErrorMessage(t *testing.T) {
	cases := map[string]streams.Event{
		`{"status":502,"error":"connection refused"}`: streams.NewErrorEventWithMessage(context.Background(), "connection refused", 502),
	}
	upstream, _ := streams.NewGenericEvent(context.Background(), []byte(`{"detail":"no such model"}`), "", "", nil, nil, 404)
	cases[`{"status":404,"error":{"detail":"no such model"}}`] = upstream
	for want, ev := range cases {
		var got, expected any
		if err := json.Unmarshal(errorMessage(ev), &got); err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal([]byte(want), &expected)
		gb, _ := json.Marshal(got)
		eb, _ := json.Marshal(expected)
		if string(gb) != string(eb) {
			t.Errorf("errorMessage = %s, want %s", gb, eb)
		}
	}
}

// A message larger than max_message_size closes the connection instead of
// being read into memory; there used to be no limit.
func TestMaxMessageSize(t *testing.T) {
	conf, err := parseConfiguration(map[string]any{"port": 0, "host": "127.0.0.1", "max_message_size": 1024})
	if err != nil || conf.MaxMessageSize != 1024 {
		t.Fatalf("configuration: %+v %v", conf, err)
	}
	if def, _ := parseConfiguration(map[string]any{}); def.MaxMessageSize != defaultMaxMessageSize {
		t.Errorf("default max_message_size: %d", def.MaxMessageSize)
	}

	src := NewWSSource(conf)
	factory := &echoFlow{}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	go func() { _ = src.Start(ctx, factory) }()
	deadline := time.Now().Add(2 * time.Second)
	for src.Port() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	conn, _, err := websocket.DefaultDialer.Dial(fmt.Sprintf("ws://127.0.0.1:%d/ws", src.Port()), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.WriteMessage(websocket.TextMessage, []byte("small")); err != nil {
		t.Fatal(err)
	}
	if _, msg, err := conn.ReadMessage(); err != nil || string(msg) != "small" {
		t.Fatalf("a message under the limit must be processed: %q %v", msg, err)
	}
	_ = conn.WriteMessage(websocket.TextMessage, make([]byte, 4096))
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, _, err = conn.ReadMessage()
	if !websocket.IsCloseError(err, websocket.CloseMessageTooBig) {
		t.Fatalf("expected the connection to be closed with 1009 (message too big), got %v", err)
	}
}

// echoFlow answers every message with its body.
type echoFlow struct{}

func (echoFlow) GenerateFlow(_ context.Context, source streams.Source, sink streams.Sink) (<-chan struct{}, error) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for v := range source.Out() {
			sink.In() <- v
		}
		close(sink.In())
	}()
	return done, nil
}

// Once the source is stopping no connection is admitted, so the shutdown's
// wait for the open connections cannot miss one that is still completing
// its handshake (which could then write to the closed output).
func TestNoConnectionAdmittedWhileStopping(t *testing.T) {
	s := NewWSSource(NewConfiguration(0, 5))
	s.mutex = &sync.Mutex{}
	s.connections = map[*websocket.Conn]bool{}
	if !s.reserveSlot() {
		t.Fatal("a slot must be available")
	}
	s.releaseSlot(nil)
	s.conns.Done() // the admitted connection has finished
	s.closeConnections(time.Second)
	if s.reserveSlot() {
		t.Fatal("a connection was admitted after the shutdown started")
	}
}

// stuckFlow takes one message and never finishes.
type stuckFlow struct{}

func (stuckFlow) GenerateFlow(_ context.Context, source streams.Source, sink streams.Sink) (<-chan struct{}, error) {
	go func() { <-source.Out() }()
	return make(chan struct{}), nil
}

// When the stop budget runs out, the connection handlers finish with the
// source. A handler waiting for a flow that does not finish used to outlive
// the source by up to five seconds, while the application released the node
// resources its flow was still using.
func TestStop_HandlersFinishWithTheSource(t *testing.T) {
	src := NewWSSource(NewConfiguration(0, 5))
	src.Conf.Host = "127.0.0.1"
	ctx, stop := context.WithCancel(context.Background())
	runCtx := sources.WithDrainTimeout(ctx, 300*time.Millisecond)
	result := make(chan error, 1)
	go func() { result <- src.Start(runCtx, stuckFlow{}) }()
	deadline := time.Now().Add(2 * time.Second)
	for src.Port() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	conn, _, err := websocket.DefaultDialer.Dial(fmt.Sprintf("ws://127.0.0.1:%d/ws", src.Port()), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.WriteMessage(websocket.TextMessage, []byte("never answered"))
	time.Sleep(100 * time.Millisecond)

	stop()
	select {
	case <-result:
	case <-time.After(5 * time.Second):
		t.Fatal("the source did not stop")
	}
	handlers := make(chan struct{})
	go func() { src.conns.Wait(); close(handlers) }()
	select {
	case <-handlers:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("a connection handler is still running after the source stopped")
	}
}
