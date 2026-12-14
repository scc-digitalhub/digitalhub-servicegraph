// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package webhook

import (
	"net"
	"net/http"
	"net/http/httptest"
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
