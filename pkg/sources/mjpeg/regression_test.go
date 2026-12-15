// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package mjpeg

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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

// max_retries must take effect against a camera that accepts the connection
// and then sends nothing. Every such attempt lasts read_timeout, longer than
// the backoff, and the retry counter used to be reset after any attempt that
// lasted longer than the backoff, so the source retried for ever.
func TestStartAsync_GivesUpOnHangingCamera(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done() // never a frame
	}))
	defer srv.Close()

	conf := NewConfiguration(srv.URL, 1, 1) // read_timeout: 1 s
	conf.MaxRetries = 2
	conf.RetryBackoffMs = 20
	src := NewMJPEGSource(conf)

	done := make(chan error, 1)
	go func() { done <- src.StartAsync(context.Background(), &testFactory{}, newDiscardSink()) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "giving up after 2") {
			t.Fatalf("expected the source to give up, got %v", err)
		}
		if attempts.Load() != 3 {
			t.Errorf("expected 3 attempts (1 + 2 retries), got %d", attempts.Load())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the source is still retrying after %d attempts", attempts.Load())
	}
}

// discardSink accepts and drops everything.
type discardSink struct {
	in   chan any
	done chan struct{}
}

func newDiscardSink() *discardSink {
	s := &discardSink{in: make(chan any), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		for range s.in {
		}
	}()
	return s
}

func (s *discardSink) In() chan<- any   { return s.in }
func (s *discardSink) AwaitCompletion() { <-s.done }

// The boundary is read as a parameter, so other parameters after it (or a
// quoted value) no longer end up inside it.
func TestExtractBoundary(t *testing.T) {
	for contentType, want := range map[string]string{
		"multipart/x-mixed-replace; boundary=frame":                     "frame",
		"multipart/x-mixed-replace; boundary=frame; charset=utf-8":      "frame",
		"multipart/x-mixed-replace;boundary=--myboundary;q=1":           "myboundary",
		`multipart/x-mixed-replace; boundary="my frame"; charset=utf-8`: "my frame",
		"multipart/x-mixed-replace; charset=utf-8; boundary=frame":      "frame",
		"multipart/x-mixed-replace; boundary=a:b/c; x=1":                "a:b/c",
		"image/jpeg": "",
	} {
		if got := extractBoundary(contentType); got != want {
			t.Errorf("extractBoundary(%q) = %q, want %q", contentType, got, want)
		}
	}
}
