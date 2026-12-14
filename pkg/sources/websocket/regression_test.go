// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package websocket

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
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
