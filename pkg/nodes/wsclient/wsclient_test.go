// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package wsclient

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ws "github.com/gorilla/websocket"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
)

func TestWebSocketClient_ReceiveAndForward(t *testing.T) {
	upgrader := ws.Upgrader{}
	// server that accepts a connection, sends a message, then closes
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Logf("upgrade error: %v", err)
			return
		}
		defer conn.Close()
		// send message to client
		conn.WriteMessage(ws.TextMessage, []byte("hello-from-server"))
		// close
		conn.WriteMessage(ws.CloseMessage, ws.FormatCloseMessage(ws.CloseNormalClosure, "bye"))
	}))
	defer srv.Close()

	wsURL := "ws" + srv.URL[len("http"):]
	conf := NewConfiguration(wsURL, nil, nil, ws.TextMessage)
	client, err := NewWebSocketClient(*conf)
	if err != nil {
		t.Fatalf("NewWebSocketClient error: %v", err)
	}

	// read from client.Out channel with timeout
	select {
	case msg := <-client.Out():
		if msg == nil {
			t.Fatalf("expected message event, got nil")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timeout waiting for message from server")
	}
}

func TestNewConfigurationCopies(t *testing.T) {
	params := map[string]string{"a": "b"}
	headers := map[string]string{"h": "v"}
	conf := NewConfiguration("ws://example", params, headers, ws.TextMessage)
	if conf.URL != "ws://example" {
		t.Fatalf("expected URL copied, got: %s", conf.URL)
	}
	if conf.MsgType != ws.TextMessage {
		t.Fatalf("expected MsgType set")
	}
}

func TestWSProcessorValidate(t *testing.T) {
	proc := &WSProcessor{}
	spec := model.NodeConfig{Kind: "websocket", Spec: map[string]interface{}{"url": ""}}
	if err := proc.Validate(&spec); err == nil {
		t.Fatalf("expected validation error for missing url")
	}
	// valid
	spec = model.NodeConfig{Kind: "websocket", Spec: map[string]interface{}{"url": "ws://example", "msgType": float64(ws.TextMessage)}}
	if err := proc.Validate(&spec); err != nil {
		t.Fatalf("expected no error for valid spec, got %v", err)
	}
	// invalid msgType
	spec = model.NodeConfig{Kind: "websocket", Spec: map[string]interface{}{"url": "ws://example", "msgType": float64(99)}}
	if err := proc.Validate(&spec); err == nil {
		t.Fatalf("expected validation error for invalid msgType")
	}
}

func TestWSProcessorConvert(t *testing.T) {
	upgrader := ws.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Logf("upgrade error: %v", err)
			return
		}
		conn.Close()
	}))
	defer srv.Close()

	wsURL := "ws" + srv.URL[len("http"):]

	proc := &WSProcessor{}

	spec := model.NodeConfig{
		Kind: "websocket",
		Spec: map[string]interface{}{
			"url":     wsURL,
			"msgType": float64(ws.TextMessage),
		},
	}

	flow, err := proc.Convert(&spec)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if flow == nil {
		t.Fatalf("expected flow, got nil")
	}
	wsc, ok := flow.(*WebSocketClient)
	if !ok {
		t.Fatalf("expected WebSocketClient, got %T", flow)
	}
	if wsc.conf.URL != wsURL {
		t.Errorf("expected URL %s, got %s", wsURL, wsc.conf.URL)
	}
	// Close
	close(wsc.In())
}

func TestWebSocketClient_Via(t *testing.T) {
	upgrader := ws.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Logf("upgrade error: %v", err)
			return
		}
		defer conn.Close()
		// Send message
		conn.WriteMessage(ws.TextMessage, []byte("response"))
	}))
	defer srv.Close()

	wsURL := "ws" + srv.URL[len("http"):]

	conf := NewConfiguration(wsURL, nil, nil, ws.TextMessage)
	wsc, err := NewWebSocketClient(*conf)
	if err != nil {
		t.Fatalf("NewWebSocketClient error: %v", err)
	}

	// Mock flow
	mockFlow := &mockFlow{in: make(chan any, 1)}
	result := wsc.Via(mockFlow)

	if result == nil {
		t.Fatalf("expected flow returned")
	}

	// Check if transmitted
	select {
	case msg := <-mockFlow.in:
		if msg == nil {
			t.Errorf("expected message, got nil")
		}
	case <-time.After(2 * time.Second):
		t.Errorf("expected message transmitted")
	}
	// Close
	close(wsc.In())
}

type mockFlow struct {
	in chan any
}

func (m *mockFlow) In() chan<- any {
	return m.in
}

func (m *mockFlow) Out() <-chan any {
	return nil // not used
}

func (m *mockFlow) Via(flow streams.Flow) streams.Flow {
	return nil
}

func (m *mockFlow) To(sink streams.Sink) {
}

// The documented "msg_type" key used to be rejected as an unknown field; the
// historical "msgType" spelling keeps working.
func TestParseConfiguration_MsgTypeKeys(t *testing.T) {
	for _, key := range []string{"msg_type", "msgType"} {
		conf, err := parseConfiguration(map[string]interface{}{"url": "ws://example/ws", key: ws.BinaryMessage, "params": map[string]interface{}{"lang": "it"}})
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if conf.MsgType != ws.BinaryMessage {
			t.Errorf("%s: message type not applied", key)
		}
		if url, _ := conf.dialURL(); url != "ws://example/ws?lang=it" {
			t.Errorf("%s: params not applied to the dial URL: %s", key, url)
		}
	}
}

func TestParseConfiguration_NegativeBackoff(t *testing.T) {
	if _, err := parseConfiguration(map[string]interface{}{"url": "ws://example/ws", "msg_type": ws.TextMessage, "retry_backoff_ms": -1}); err == nil {
		t.Error("a negative retry_backoff_ms must be rejected")
	}
}

// When the node's input ends while it is reconnecting, it must stop
// reconnecting and finish; it used to keep trying for ever, so its flow
// never completed and shutdown waited for its full timeout.
func TestWebSocketClient_FinishesWhenInputEndsDuringReconnect(t *testing.T) {
	upgrader := ws.Upgrader{}
	var accepted atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if accepted.Add(1) > 1 {
			http.Error(w, "down", http.StatusServiceUnavailable) // every reconnection fails
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		conn.Close() // drop the first session at once
	}))
	defer srv.Close()

	conf := NewConfiguration("ws"+strings.TrimPrefix(srv.URL, "http"), nil, nil, ws.TextMessage)
	conf.MaxRetries = -1 // keep trying
	conf.RetryBackoffMs = 50
	client, err := NewWebSocketClient(*conf)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for accepted.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond) // wait until it is reconnecting
	}
	if accepted.Load() < 3 {
		t.Fatal("the client is not reconnecting")
	}

	close(client.In())
	select {
	case _, open := <-client.Out():
		if open {
			t.Fatal("unexpected output")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the node did not finish after its input ended")
	}
}

// When the connection drops, the read loop and the writer both notice; only
// one of them may reconnect. Each used to dial its own connection and close
// the other's, losing the replies in flight on it.
func TestWebSocketClient_ReconnectsOnceWhenBothSidesSeeTheDrop(t *testing.T) {
	upgrader := ws.Upgrader{}
	var sessions atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := sessions.Add(1)
		if n > 1 {
			time.Sleep(150 * time.Millisecond) // reconnecting takes a while
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for i := 1; ; i++ {
			mt, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if n == 1 && i > 3 {
				conn.UnderlyingConn().Close() // the first session breaks
				return
			}
			if conn.WriteMessage(mt, msg) != nil {
				return
			}
		}
	}))
	defer srv.Close()

	conf := NewConfiguration("ws"+strings.TrimPrefix(srv.URL, "http"), nil, nil, ws.TextMessage)
	conf.MaxRetries = 5
	conf.RetryBackoffMs = 50
	client, err := NewWebSocketClient(*conf)
	if err != nil {
		t.Fatal(err)
	}
	received := make(chan struct{})
	go func() {
		defer close(received)
		for range client.Out() {
		}
	}()
	for i := 0; i < 200; i++ {
		client.In() <- fmt.Sprintf("m%d", i)
		time.Sleep(2 * time.Millisecond)
	}
	close(client.In())
	select {
	case <-received:
	case <-time.After(10 * time.Second):
		t.Fatal("the node did not finish")
	}
	if got := sessions.Load(); got != 2 {
		t.Fatalf("expected one reconnection (2 sessions), got %d sessions", got)
	}
}

// When the session ends for good (the reconnection fails), the inputs that
// still come become error events. The read loop used to close the output
// while the writer could still send on it: a data race, and the error event
// was lost.
func TestWebSocketClient_InputsAfterTheSessionEndBecomeErrors(t *testing.T) {
	upgrader := ws.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		conn.Close()
	}))
	conf := NewConfiguration("ws"+strings.TrimPrefix(srv.URL, "http"), nil, nil, ws.TextMessage)
	conf.MaxRetries = 1
	conf.RetryBackoffMs = 10
	client, err := NewWebSocketClient(*conf)
	if err != nil {
		t.Fatal(err)
	}
	srv.Close() // the reconnection fails: the session is over

	outputs := make(chan any, 64)
	go func() {
		for v := range client.Out() {
			outputs <- v
		}
		close(outputs)
	}()
	for i := 0; i < 20; i++ {
		client.In() <- fmt.Sprint("m", i)
		time.Sleep(5 * time.Millisecond)
	}
	close(client.In())

	errorsSeen := 0
	timeout := time.After(10 * time.Second)
	for {
		select {
		case v, open := <-outputs:
			if !open {
				if errorsSeen == 0 {
					t.Fatal("no input was reported as failed")
				}
				return
			}
			if streams.IsError(v) {
				errorsSeen++
			}
		case <-timeout:
			t.Fatal("the node did not finish")
		}
	}
}

// With max_retries: -1, a node still reconnecting when its input ends would
// wait for ever. Closing its factory (the application does it when the run
// ends) aborts the session.
func TestWebSocketFactory_CloseAbortsReconnection(t *testing.T) {
	upgrader := ws.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		conn.Close()
	}))
	factory, err := (&WSProcessor{}).NewFactory(&model.NodeConfig{Spec: map[string]any{
		"url":              "ws" + strings.TrimPrefix(srv.URL, "http"),
		"max_retries":      -1,
		"retry_backoff_ms": 50,
		"msg_type":         1,
	}})
	if err != nil {
		t.Fatal(err)
	}
	node, err := factory.NewFlow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	srv.Close() // the service is gone: every reconnection fails
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		// A write to the dropped connection can still succeed (the operating
		// system buffers it); a later one fails, and the writer then waits
		// for the reconnection.
		for i := 0; i < 5; i++ {
			node.In() <- fmt.Sprint("m", i)
			time.Sleep(20 * time.Millisecond)
		}
		close(node.In())
	}()

	finished := make(chan struct{})
	go func() {
		for range node.Out() {
		}
		close(finished)
	}()
	select {
	case <-finished:
		t.Fatal("the node gave up although it may reconnect without limit")
	case <-time.After(500 * time.Millisecond):
	}
	select {
	case <-sent:
		t.Fatal("the writer was not held by the reconnection")
	default:
	}
	if err := factory.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("the node did not finish after its factory was closed")
	}
}
