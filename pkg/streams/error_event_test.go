// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package streams

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestNewErrorEvent_BodyIsValidJSON(t *testing.T) {
	// Go network errors contain quotes, which used to break the hand-built JSON.
	ev := NewErrorEvent(context.Background(), errors.New(`Post "http://x": dial tcp: refused`), 502)
	var body map[string]string
	if err := json.Unmarshal(ev.GetBody(), &body); err != nil {
		t.Fatalf("body is not valid JSON: %s", ev.GetBody())
	}
	if body["error"] != `Post "http://x": dial tcp: refused` {
		t.Errorf("unexpected message: %q", body["error"])
	}
	if ev.GetStatus() != 502 || !IsError(ev) {
		t.Errorf("expected an error event with status 502, got %d", ev.GetStatus())
	}
	if ev.GetContentType() != "application/json" {
		t.Errorf("expected JSON content type, got %q", ev.GetContentType())
	}
}

func TestErrorBodyAndStatus(t *testing.T) {
	mk := func(body string, status int) Event {
		ev, _ := NewGenericEvent(context.Background(), []byte(body), "", "", nil, nil, status)
		return ev
	}
	cases := []struct {
		body, want string
		status     int
		wantStatus int
	}{
		{`{"detail":"x"}`, `{"detail":"x"}`, 404, 404},
		{`plain text`, `{"error":"plain text"}`, 422, 422},
		{``, `{"error":"Bad Gateway"}`, 700, 502},
		{`[1,2]`, `{"error":"[1,2]"}`, 500, 500},
	}
	for _, tc := range cases {
		ev := mk(tc.body, tc.status)
		if got := string(ErrorBody(ev)); got != tc.want {
			t.Errorf("ErrorBody(%q) = %s, want %s", tc.body, got, tc.want)
		}
		if got := ErrorStatus(ev); got != tc.wantStatus {
			t.Errorf("ErrorStatus(%d) = %d, want %d", tc.status, got, tc.wantStatus)
		}
	}
	if IsError("text") || IsError(mk("ok", 200)) {
		t.Error("non-error elements reported as errors")
	}
}
