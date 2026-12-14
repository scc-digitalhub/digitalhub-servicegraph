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
	time.Sleep(100 * time.Millisecond) // the server has closed the connection

	// Writes to the dead connection fail (possibly not the very first one,
	// which the operating system may still accept); the sink reconnects and
	// the stream continues on the new connection.
	deadline := time.Now().Add(5 * time.Second)
	for connections.Load() < 2 && time.Now().Before(deadline) {
		sink.In() <- "probe"
		time.Sleep(20 * time.Millisecond)
	}
	if connections.Load() < 2 {
		t.Fatal("the sink did not reconnect")
	}
	for len(received) > 0 {
		<-received
	}
	sink.In() <- "after"
	expect("after")

	close(sink.In())
	sink.AwaitCompletion()
}
