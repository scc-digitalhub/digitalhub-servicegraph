// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources"
)

// Every kind documented in the README must be registered in the binary (the
// webhook and websocket sinks used to be documented but not linked in).
func TestDocumentedKindsAreRegistered(t *testing.T) {
	for _, kind := range []string{"http", "websocket", "mjpeg", "rtsp"} {
		if _, err := sources.RegistrySingleton.GetConverter(kind); err != nil {
			t.Errorf("source kind %q is not registered: %v", kind, err)
		}
	}
	for _, kind := range []string{"stdout", "file", "folder", "ignore", "errorlog", "webhook", "websocket", "mjpeg"} {
		if _, err := sinks.RegistrySingleton.GetConverter(kind); err != nil {
			t.Errorf("sink kind %q is not registered: %v", kind, err)
		}
	}
	for _, kind := range []string{"http", "websocket", "openinference", "transform", "media"} {
		if _, err := nodes.RegistrySingleton.GetConverter(kind); err != nil {
			t.Errorf("node kind %q is not registered: %v", kind, err)
		}
	}
}
