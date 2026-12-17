// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package websocket

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
)

func TestFrameType(t *testing.T) {
	jpeg := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}
	cases := []struct {
		contentType string
		body        []byte
		want        int
	}{
		{"text/plain", []byte("hello"), websocket.TextMessage},
		{"text/plain; charset=utf-8", []byte("héllo"), websocket.TextMessage},
		{"application/json", []byte(`{"a":1}`), websocket.TextMessage},
		{"Application/JSON", []byte(`{"a":1}`), websocket.TextMessage},
		{"application/problem+json", []byte(`{"a":1}`), websocket.TextMessage},
		{"application/xml", []byte("<a/>"), websocket.TextMessage},
		{"", []byte("hello"), websocket.TextMessage},
		{"image/jpeg", jpeg, websocket.BinaryMessage},
		{"image/png", []byte("\x89PNG"), websocket.BinaryMessage},
		{"audio/mpeg", []byte("ID3"), websocket.BinaryMessage},
		{"application/octet-stream", []byte("hello"), websocket.BinaryMessage},
		// Textual by type, but not UTF-8: a text message would close the
		// connection at the client.
		{"text/plain", []byte{0xff, 0xfe}, websocket.BinaryMessage},
		{"", jpeg, websocket.BinaryMessage},
	}
	for _, c := range cases {
		if got := frameType(c.contentType, c.body); got != c.want {
			t.Errorf("frameType(%q, %q) = %d, want %d", c.contentType, c.body, got, c.want)
		}
	}
}

// replyFactory answers every message with the event its reply function makes.
type replyFactory struct {
	reply func(ctx context.Context) any
}

func (f *replyFactory) GenerateFlow(ctx context.Context, source streams.Source, sink streams.Sink) (<-chan struct{}, error) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range source.Out() {
			sink.In() <- f.reply(ctx)
		}
		close(sink.In())
		sink.AwaitCompletion()
	}()
	return done, nil
}

// A picture returned by the flow reaches the client as a binary message, and
// JSON as a text message. Before, every result that was not
// application/octet-stream was sent as text, so a browser closed the
// connection on the first picture.
func TestReplyFrames(t *testing.T) {
	jpeg := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0xff, 0xd9}
	replies := []struct {
		contentType string
		body        []byte
		want        int
	}{
		{"image/jpeg", jpeg, websocket.BinaryMessage},
		{"application/json", []byte(`{"boxes":[]}`), websocket.TextMessage},
	}
	for _, r := range replies {
		t.Run(r.contentType, func(t *testing.T) {
			conf := NewConfiguration(0, 10)
			conf.Host = "127.0.0.1"
			src := NewWSSource(conf)
			factory := &replyFactory{reply: func(ctx context.Context) any {
				ev, err := streams.NewGenericEvent(ctx, r.body, "", "", map[string]string{"Content-Type": r.contentType}, nil, 200)
				if err != nil {
					t.Errorf("event: %v", err)
				}
				return ev
			}}
			ctx, stop := context.WithCancel(context.Background())
			stopped := make(chan error, 1)
			go func() { stopped <- src.Start(ctx, factory) }()
			defer func() {
				stop()
				select {
				case <-stopped:
				case <-time.After(5 * time.Second):
					t.Error("source did not stop")
				}
			}()

			var port int
			for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				if port = src.Port(); port > 0 {
					break
				}
			}
			if port == 0 {
				t.Fatal("server failed to bind")
			}
			conn, _, err := websocket.DefaultDialer.Dial(fmt.Sprintf("ws://127.0.0.1:%d/ws", port), nil)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer conn.Close()

			if err := conn.WriteMessage(websocket.BinaryMessage, jpeg); err != nil {
				t.Fatalf("write: %v", err)
			}
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			kind, msg, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if kind != r.want {
				t.Errorf("message type = %d, want %d", kind, r.want)
			}
			if string(msg) != string(r.body) {
				t.Errorf("body = %q, want %q", msg, r.body)
			}
		})
	}
}
