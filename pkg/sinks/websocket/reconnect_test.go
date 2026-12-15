// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package websocket

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ws "github.com/gorilla/websocket"
)

// The sink reconnects when its connection is lost, when asked to; it used to
// log an error for every following message.
func TestWebSocketSink_ReconnectsAfterConnectionLoss(t *testing.T) {
	var connections atomic.Int32
	received := make(chan string, 8)
	upgrader := ws.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		first := connections.Add(1) == 1
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			received <- string(msg)
			if first {
				return // drop the first connection after one message
			}
		}
	}))
	defer srv.Close()

	conf := NewConfiguration("ws"+strings.TrimPrefix(srv.URL, "http"), nil, nil, ws.TextMessage)
	conf.MaxRetries = 3
	conf.RetryBackoffMs = 10
	sink, err := NewWebSocketSink(*conf)
	if err != nil {
		t.Fatal(err)
	}

	expect := func(want string) {
		t.Helper()
		select {
		case got := <-received:
			if got != want {
				t.Fatalf("received %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("message %q was not delivered", want)
		}
	}
	sink.In() <- "one"
	expect("one")

	// The server has dropped the connection. Once the sink has seen it, the
	// next message is sent on a new connection: it is not lost. (A message
	// written in the instant the connection drops, before the sink can know,
	// still can be: WebSocket has no delivery acknowledgement.)
	deadline := time.Now().Add(5 * time.Second)
	for !connectionLost(sink) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !connectionLost(sink) {
		t.Fatal("the sink did not notice that the connection was closed")
	}
	sink.In() <- "after"
	expect("after")
	if connections.Load() != 2 {
		t.Errorf("expected one reconnection, got %d connections", connections.Load())
	}

	close(sink.In())
	sink.AwaitCompletion()
}

// connectionLost reports whether the sink's reader has seen its connection end.
func connectionLost(s *WebSocketSink) bool {
	select {
	case <-s.lost:
		return true
	default:
		return false
	}
}

// With unlimited reconnection and the peer gone for good, the sink must still
// finish when its input ends; it used to retry for ever.
func TestWebSocketSink_FinishesWhenInputEndsWhileReconnecting(t *testing.T) {
	upgrader := ws.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		conn.Close()
	}))
	conf := NewConfiguration("ws"+strings.TrimPrefix(srv.URL, "http"), nil, nil, ws.TextMessage)
	conf.MaxRetries = -1
	conf.RetryBackoffMs = 50
	sink, err := NewWebSocketSink(*conf)
	if err != nil {
		t.Fatal(err)
	}
	srv.Close() // the peer is gone: every reconnection fails

	deadline := time.Now().Add(5 * time.Second)
	for !connectionLost(sink) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	sink.In() <- "undeliverable" // the sink starts reconnecting
	time.Sleep(200 * time.Millisecond)
	close(sink.In())

	done := make(chan struct{})
	go func() { sink.AwaitCompletion(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the sink did not finish after its input ended")
	}
}
