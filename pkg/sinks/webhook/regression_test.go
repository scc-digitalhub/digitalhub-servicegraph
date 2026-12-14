// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package webhook

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
)

// A connection error used to dereference a nil response and crash the process.
func TestWebHook_UnreachableTargetDoesNotPanic(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	wh := NewWebHook(*NewConfiguration("http://"+addr+"/hook", nil, nil, 1))
	wh.In() <- "hello"
	close(wh.In())
	wh.AwaitCompletion()
}

// Without an explicit parallelism the sink used to start no workers.
func TestWebHook_DefaultParallelismDeliversWithParams(t *testing.T) {
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.URL.RawQuery
	}))
	defer srv.Close()

	sink, err := (&WebHookProcessor{}).Convert(model.OutputSpec{Kind: "webhook", Spec: map[string]any{
		"url": srv.URL, "params": map[string]any{"topic": "results"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case sink.In() <- "hello":
	case <-time.After(2 * time.Second):
		t.Fatal("sink did not accept an event: no workers running")
	}
	select {
	case q := <-got:
		if q != "topic=results" {
			t.Errorf("expected configured params in the query string, got %q", q)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("webhook was not called")
	}
	close(sink.In())
	sink.AwaitCompletion()
}

// A delivery that fails is repeated when max_retries is set; it used to be
// attempted once and only logged.
func TestWebHook_RetriesFailedDeliveries(t *testing.T) {
	var calls atomic.Int32
	delivered := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		delivered <- string(body)
	}))
	defer srv.Close()

	sink, err := (&WebHookProcessor{}).Convert(model.OutputSpec{Kind: "webhook", Spec: map[string]any{
		"url": srv.URL, "max_retries": 4, "retry_backoff_ms": 5, "timeout": 2,
	}})
	if err != nil {
		t.Fatal(err)
	}
	sink.In() <- "result"
	select {
	case body := <-delivered:
		if body != "result" || calls.Load() != 3 {
			t.Errorf("expected the body on the third attempt, got %q after %d calls", body, calls.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("not delivered after %d calls", calls.Load())
	}
	close(sink.In())
	sink.AwaitCompletion()

	if _, err := (&WebHookProcessor{}).Convert(model.OutputSpec{Kind: "webhook", Spec: map[string]any{"url": srv.URL, "max_retries": -1}}); err == nil {
		t.Error("a negative max_retries must be rejected")
	}
}
