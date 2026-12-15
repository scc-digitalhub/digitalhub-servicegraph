// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package wsclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	ws "github.com/gorilla/websocket"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// echoServer answers every message with {"echo": <message>, "n": <count>}.
func echoServer(t *testing.T) string {
	t.Helper()
	upgrader := ws.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			_, message, err := conn.ReadMessage()
			if err != nil {
				return
			}
			reply := `{"echo": ` + string(message) + `, "words": ["a", "b"]}`
			if err := conn.WriteMessage(ws.TextMessage, []byte(reply)); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + srv.URL[len("http"):]
}

func receive(t *testing.T, client *WebSocketClient) streams.Event {
	t.Helper()
	select {
	case out := <-client.Out():
		ev, ok := out.(streams.Event)
		require.True(t, ok, "expected an event, got %T", out)
		return ev
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for the node")
		return nil
	}
}

func TestExpressions(t *testing.T) {
	conf, err := parseConfiguration(map[string]any{
		"url":         echoServer(t),
		"msg_type":    ws.TextMessage,
		"input_expr":  `{"text": body.text.upperAscii(), "tenant": headers["x-tenant"]}`,
		"output_expr": `{"text": body.echo.text, "tenant": body.echo.tenant, "count": size(body.words)}`,
	})
	require.NoError(t, err)
	client, err := NewWebSocketClient(*conf)
	require.NoError(t, err)
	defer close(client.In())

	in, err := streams.NewGenericEvent(context.Background(), []byte(`{"text": "hello"}`), "", "",
		map[string]string{"Content-Type": "application/json", "X-Tenant": "acme"}, nil, 200)
	require.NoError(t, err)
	client.In() <- in

	out := receive(t, client)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.JSONEq(t, `{"text": "HELLO", "tenant": "acme", "count": 2}`, string(out.GetBody()))
	assert.Equal(t, "application/json", out.GetContentType())
}

// An element the input expression cannot process becomes an error event, and
// nothing is sent for it.
func TestInputExpr_Failure(t *testing.T) {
	conf, err := parseConfiguration(map[string]any{
		"url":        echoServer(t),
		"msg_type":   ws.TextMessage,
		"input_expr": `body.missing.field`,
	})
	require.NoError(t, err)
	client, err := NewWebSocketClient(*conf)
	require.NoError(t, err)
	defer close(client.In())

	in, err := streams.NewGenericEvent(context.Background(), []byte(`{}`), "", "", map[string]string{"Content-Type": "application/json"}, nil, 200)
	require.NoError(t, err)
	client.In() <- in

	out := receive(t, client)
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), "input_expr")
}

func TestExpr_Configuration(t *testing.T) {
	tests := []struct {
		name string
		spec map[string]any
		want string
	}{
		{"invalid input", map[string]any{"input_expr": `body.`}, "invalid input_expr"},
		{"invalid output", map[string]any{"output_expr": `nope(1)`}, "invalid output_expr"},
		{"input template and expression", map[string]any{"input_expr": `body`, "input_template": `{{ . }}`}, "both input_template and input_expr"},
		{"output template and expression", map[string]any{"output_expr": `body`, "output_template": `{{ . }}`}, "both output_template and output_expr"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.spec["url"] = "ws://localhost:1"
			tt.spec["msg_type"] = ws.TextMessage
			_, err := parseConfiguration(tt.spec)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}
