// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package mjpeg

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseConfiguration_KeepsRetrySettingsAndDefaults(t *testing.T) {
	conf, err := parseConfiguration(map[string]any{
		"url": "http://camera/stream", "max_retries": 3, "retry_backoff_ms": 250,
	})
	if err != nil {
		t.Fatal(err)
	}
	if conf.MaxRetries != 3 || conf.RetryBackoffMs != 250 {
		t.Errorf("retry settings were dropped: %+v", conf)
	}
	if conf.FrameInterval != 1 || conf.ReadTimeout != 10 {
		t.Errorf("defaults not applied: %+v", conf)
	}
}

func TestFrameNumberHeaderIsDecimal(t *testing.T) {
	ev := NewMJPEGEvent(context.Background(), nil, 1234, "http://camera/stream")
	if got := ev.GetHeader("X-Frame-Number"); got != "1234" {
		t.Errorf("X-Frame-Number = %q, want 1234", got)
	}
}

func TestStart_WithoutOutputReturnsError(t *testing.T) {
	src := NewMJPEGSource(NewConfiguration("http://camera/stream", 1, 1))
	if err := src.Start(context.Background(), nil); err == nil {
		t.Error("Start must fail: the MJPEG source has no request/reply mode")
	}
}

// A camera that accepts the connection and then goes silent must be detected
// through read_timeout so the reconnect loop can take over.
func TestStreamFrames_ReadTimeoutOnStalledStream(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select { // never send a frame
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)

	src := NewMJPEGSource(NewConfiguration(srv.URL, 1, 1)) // read_timeout: 1s
	done := make(chan error, 1)
	go func() { done <- src.streamFrames(context.Background(), make(chan any)) }()
	select {
	case err := <-done:
		if !errors.Is(err, errReadTimeout) {
			t.Fatalf("expected a read timeout, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stalled stream was not detected")
	}
}
