// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"context"
	"net"
	"net/http"
	"sync"

	"github.com/gorilla/websocket"
)

// DialWebSocket dials a WebSocket endpoint with base (websocket.DefaultDialer
// when nil). Unlike the dialer alone, it gives up as soon as ctx ends, also
// during the opening handshake: once the TCP connection is up, the dialer
// otherwise ignores ctx and waits for its HandshakeTimeout (45 s by default).
func DialWebSocket(ctx context.Context, base *websocket.Dialer, url string, header http.Header) (*websocket.Conn, error) {
	if base == nil {
		base = websocket.DefaultDialer
	}
	dialer := *base
	netDial := base.NetDialContext
	if netDial == nil {
		netDial = (&net.Dialer{}).DialContext
	}
	var mu sync.Mutex
	var raw []net.Conn
	dialer.NetDialContext = func(c context.Context, network, addr string) (net.Conn, error) {
		conn, err := netDial(c, network, addr)
		if err == nil {
			mu.Lock()
			raw = append(raw, conn)
			mu.Unlock()
		}
		return conn, err
	}
	// Closing the raw connection is what interrupts a handshake in progress.
	stop := context.AfterFunc(ctx, func() {
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range raw {
			_ = conn.Close()
		}
	})
	conn, _, err := dialer.DialContext(ctx, url, header)
	if !stop() {
		// ctx ended: the connection, if the handshake completed at all, may
		// already have been closed under it.
		if conn != nil {
			_ = conn.Close()
		}
		return nil, ctx.Err()
	}
	return conn, err
}
